package resource

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// netLab is a fake pveproxy that counts connections, handshakes, requests and round trips (1 for the connect and
// 1 for each flight of data the server receives after it sent: a new connection with its first request is 3, a
// request on a warm one 1).
type netLab struct {
	t       *testing.T
	mu      sync.Mutex
	handler http.HandlerFunc
	url     string

	requests, conns, handshakes, flights int
}

type netConn struct {
	net.Conn
	l       *netLab
	reading bool
}

func (c *netConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.l.mu.Lock()
		if !c.reading {
			c.l.flights++
		}
		c.reading = true
		c.l.mu.Unlock()
	}
	return n, err
}

func (c *netConn) Write(p []byte) (int, error) {
	c.l.mu.Lock()
	c.reading = false
	c.l.mu.Unlock()
	return c.Conn.Write(p)
}

type netListener struct {
	net.Listener
	l *netLab
}

func (l netListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.l.mu.Lock()
		l.l.conns++
		l.l.mu.Unlock()
		c = &netConn{Conn: c, l: l.l}
	}
	return c, err
}

func newNetLab(t *testing.T, handler http.HandlerFunc) *netLab {
	t.Helper()
	l := &netLab{t: t, handler: handler}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		l.requests++
		l.mu.Unlock()
		l.handler(w, r)
	}))
	srv.Listener = netListener{Listener: srv.Listener, l: l}
	srv.Config.ErrorLog = nil
	srv.StartTLS()
	srv.TLS.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) {
		l.mu.Lock()
		l.handshakes++
		l.mu.Unlock()
		return nil, nil
	}
	t.Cleanup(srv.Close)
	l.url = srv.URL
	return l
}

func (l *netLab) numbers() (requests, conns, handshakes, roundTrips int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.requests, l.conns, l.handshakes, l.conns + l.flights
}

var netLabSeq atomic.Int32

func (l *netLab) cluster() proxmox.Cluster {
	return proxmox.Cluster{ID: "c", URL: l.url, TokenID: "root@pam!t", TokenSecret: fmt.Sprint("s", netLabSeq.Add(1)), InsecureSkipVerify: true}
}

// The connect of a cluster: Version, the Ceph probe, the quorum. One connection, one handshake, no request more
// than a0d9483 made.
func TestConnectCostsOneConnection(t *testing.T) {
	for _, ceph := range []bool{true, false} {
		t.Run(fmt.Sprint("ceph=", ceph), func(t *testing.T) {
			l := newNetLab(t, func(w http.ResponseWriter, r *http.Request) {
				p := r.URL.Path
				switch {
				case strings.HasSuffix(p, "/version"):
					_, _ = io.WriteString(w, `{"data":{"version":"8.2","release":"8.2","repoid":"x"}}`)
				case strings.HasSuffix(p, "/cluster/resources"):
					_, _ = io.WriteString(w, `{"data":[{"id":"node/a","type":"node","node":"a","status":"online"},{"id":"node/b","type":"node","node":"b","status":"online"}]}`)
				case strings.HasSuffix(p, "/ceph/status"):
					if !ceph {
						http.Error(w, "binary not installed: /usr/bin/ceph-mon", http.StatusInternalServerError)
						return
					}
					_, _ = io.WriteString(w, `{"data":{"fsid":"abc"}}`)
				case strings.HasSuffix(p, "/cluster/status"):
					_, _ = io.WriteString(w, `{"data":[{"type":"cluster","name":"x","quorate":1,"cluster-id":"cid"},{"type":"node","name":"a","local":1}]}`)
				default:
					_, _ = io.WriteString(w, `{"data":[]}`)
				}
			})
			cluster := l.cluster()
			c, err := proxmox.NewClient(cluster)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			lc := lifecycle(func() ([]string, error) { return nil, nil }, &cephState{byConnection: map[string]cephProbe{}})
			file := filepath.Join(t.TempDir(), "c.yaml")
			_ = os.WriteFile(file, []byte("clusters:\n  - id: c\n    url: "+l.url+"\n    token_id: root@pam!t\n    token_secret: "+cluster.TokenSecret+"\n    insecure_skip_verify: true\n"), 0o600)
			conn := types.Connection{ID: "c", Data: map[string]any{dataConfigFile: file}}
			if err := lc.OnStart(context.Background(), conn, c); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = lc.OnStop(context.Background(), conn, c) }()
			r, conns, h, rt := l.numbers()
			t.Logf("ROUNDTRIPS connect ceph=%v requests=%d connections=%d handshakes=%d roundtrips=%d", ceph, r, conns, h, rt)
			if conns != 1 || h != 1 {
				t.Fatalf("%d connections, %d handshakes; a0d9483 made 1 and 1", conns, h)
			}
		})
	}
}

// The first poll of a source that finds the API busy fails without ending it; a later poll that finds it busy
// keeps what the source has, sends nothing, and the next poll that works goes on from there.
func TestABusyPoolNeverEndsASource(t *testing.T) {
	busy := &proxmox.PoolBusyError{Waited: time.Second, Slots: 2}
	var fail atomic.Bool
	k := &kind{typ: "t", list: func(context.Context, *proxmox.Client) ([]proxmox.Entry, error) {
		if fail.Load() {
			return nil, busy
		}
		return []proxmox.Entry{{ID: "a", Raw: []byte(`{"id":"a"}`)}}, nil
	}, label: "T", noun: "t"}

	fail.Store(true)
	first := &recordingSource{}
	p := pollSource{kind: k, emit: first}
	err := p.poll(context.Background(), true)
	var opErr *resourcev2.ResourceOperationError
	if !errors.As(err, &opErr) || p.terminal || first.reset != "" {
		t.Fatalf("first poll: %v, terminal %v, reset %q", err, p.terminal, first.reset)
	}

	fail.Store(false)
	sink := &recordingSource{}
	p = pollSource{kind: k, emit: sink, maxBatchItems: 10, target: resourcev2.ReadTarget{Type: "t"}, binding: resourcev2.Representation{}}
	p.seen = map[string]seenEntry{"a": {raw: []byte(`{"id":"a"}`)}}
	fail.Store(true)
	for range 3 {
		if err := p.poll(context.Background(), false); err != nil {
			t.Fatal(err)
		}
	}
	if p.terminal || sink.reset != "" || len(sink.changes) != 0 || len(p.seen) != 1 || p.skipped != 3 {
		t.Fatalf("busy polls: terminal %v, reset %q, %d change frames, %d seen, %d skipped", p.terminal, sink.reset, len(sink.changes), len(p.seen), p.skipped)
	}
}

func TestABusyPoolIsNotAnUnreachableCluster(t *testing.T) {
	f := classifyConnectionError(&proxmox.PoolBusyError{Slots: 2})
	if f.status != types.ConnectionStatusPending || f.code != "BUSY" || strings.Contains(f.details, "reach") {
		t.Fatalf("%+v", f)
	}
	if !proxmox.WriteNotRun(fmt.Errorf("x: %w", &proxmox.PoolBusyError{})) {
		t.Fatal("a write that never got a slot is not known as not run")
	}
	err := (&kind{noun: "guest"}).ClassifyError(&writeError{privilege: privConfig, what: "change the configuration of guest qemu/1", err: &proxmox.PoolBusyError{Slots: 2}})
	var opErr *resourcev2.ResourceOperationError
	if !errors.As(err, &opErr) || opErr.Code != "UNAVAILABLE" || !strings.Contains(opErr.Message, "Nothing was changed") {
		t.Fatalf("%v", err)
	}
}

// Of the node-part reads, at most NodePartReads run at once, so that the other background reads keep slots.
func TestNodePartReadsTakeAtMostTwoSlots(t *testing.T) {
	var now, peak atomic.Int32
	var nodes []string
	for i := range 6 {
		nodes = append(nodes, fmt.Sprintf(`{"id":"node/n%d","type":"node","node":"n%d","status":"online"}`, i, i))
	}
	l := newNetLab(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/cluster/resources"):
			_, _ = io.WriteString(w, `{"data":[`+strings.Join(nodes, ",")+`]}`)
		case strings.HasSuffix(r.URL.Path, "/certificates/info"), strings.HasSuffix(r.URL.Path, "/disks/zfs"), strings.HasSuffix(r.URL.Path, "/disks/list"):
			n := now.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			time.Sleep(40 * time.Millisecond)
			now.Add(-1)
			_, _ = io.WriteString(w, `{"data":[]}`)
		default:
			http.Error(w, "Permission check failed", http.StatusForbidden)
		}
	})
	c, err := proxmox.NewClient(l.cluster())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := kindOf(typeNode).list(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if peak.Load() != 2 {
		t.Fatalf("%d node-part reads at once; want 2", peak.Load())
	}
}

// Polls that go on being skipped end the source after staleLimit, with a reason that is true, so that nobody reads
// old data without a sign; until then the source keeps what it has. A Ceph read that no node answered is skipped
// the same way; one that no node was online for ends the source at once, as it always did (a node that answered "Ceph is not here" too: see TestCephNoAnswer).
func TestSkippedPollsEndTheSourceAfterAMinute(t *testing.T) {
	old := staleLimit
	staleLimit = 150 * time.Millisecond
	t.Cleanup(func() { staleLimit = old })
	lost := &proxmox.CephUnavailableError{Errs: []error{errors.New("a: Get: connection reset"), &proxmox.APIError{StatusCode: 595, Reason: "no route to host"}}}
	noNode := &proxmox.CephUnavailableError{}
	for _, tc := range []struct {
		name     string
		err      error
		skipped  bool
		wantText string
	}{
		{"busy", &proxmox.PoolBusyError{Slots: 4}, true, "did not take a request"},
		{"no node answered", lost, true, "No Proxmox node answered"},
		{"no node online", noNode, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := &kind{typ: "t", list: func(context.Context, *proxmox.Client) ([]proxmox.Entry, error) { return nil, tc.err }}
			sink := &recordingSource{}
			p := pollSource{kind: k, emit: sink, lastRead: time.Now(), seen: map[string]seenEntry{"a": {}}}
			if err := p.poll(context.Background(), false); err != nil {
				t.Fatal(err)
			}
			if tc.skipped == p.terminal {
				t.Fatalf("first poll: terminal %v", p.terminal)
			}
			if !tc.skipped {
				return
			}
			if len(sink.changes) != 0 || sink.reset != "" {
				t.Fatalf("a skipped poll sent %d change frames, reset %q", len(sink.changes), sink.reset)
			}
			time.Sleep(200 * time.Millisecond)
			if err := p.poll(context.Background(), false); err != nil {
				t.Fatal(err)
			}
			if !p.terminal || sink.reset != resourcev2.SourceResetSourceInvalidated {
				t.Fatalf("after the limit: terminal %v, reset %q", p.terminal, sink.reset)
			}
		})
	}
}

// A Ceph source that is opened while no node answers opens empty and says so, and does not end each time the host
// opens it again; the first list that works fills it and says that it is whole; polls that fail for a minute end it.
func TestACephSourceOpenedWithoutAnAnswerOpensEmptyAndSaysSo(t *testing.T) {
	old := staleLimit
	staleLimit = 150 * time.Millisecond
	t.Cleanup(func() { staleLimit = old })
	var down atomic.Bool
	down.Store(true)
	k := &kind{typ: "t", label: "T", noun: "t", list: func(context.Context, *proxmox.Client) ([]proxmox.Entry, error) {
		if down.Load() {
			return nil, &proxmox.CephUnavailableError{Errs: []error{errors.New("a: connection reset")}}
		}
		return []proxmox.Entry{{ID: "a", Raw: []byte(`{"id":"a"}`)}}, nil
	}}
	sink := &recordingSource{}
	p := pollSource{kind: k, emit: sink, maxBatchItems: 10, target: resourcev2.ReadTarget{Type: "t"}, binding: nativeRepresentation()}
	if err := p.poll(context.Background(), true); err != nil || p.terminal || sink.reset != "" {
		t.Fatalf("first poll: %v, terminal %v, reset %q", err, p.terminal, sink.reset)
	}
	if len(sink.observations) != 0 || sink.coverage.Enumeration != resourcev2.EnumerationUnknown || len(sink.coverage.Limitations) != 1 ||
		!strings.Contains(sink.coverage.Limitations[0], "No Proxmox node has answered yet") {
		t.Fatalf("snapshot %d records, coverage %+v", len(sink.observations), sink.coverage)
	}
	// Still down: skipped, then ended after the limit.
	if err := p.poll(context.Background(), false); err != nil || p.terminal {
		t.Fatalf("second poll: %v, terminal %v", err, p.terminal)
	}
	// Up: the list comes with the word that it is whole.
	down.Store(false)
	if err := p.poll(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if len(sink.changes) != 1 || len(sink.changes[0]) != 1 || sink.coverages[0] == nil || sink.coverages[0].Enumeration != resourcev2.EnumerationExhausted {
		t.Fatalf("changes %v, coverages %v", sink.changes, sink.coverages)
	}
	// Down for good: it ends, with the reason.
	down.Store(true)
	p.degraded = false
	for range 3 {
		time.Sleep(100 * time.Millisecond)
		_ = p.poll(context.Background(), false)
	}
	if !p.terminal || sink.reset != resourcev2.SourceResetSourceInvalidated {
		t.Fatalf("terminal %v, reset %q", p.terminal, sink.reset)
	}
}

// A storage's content in another order is not a change.
func TestAStoragesContentInAnotherOrderIsNoChange(t *testing.T) {
	var n atomic.Int32
	l := newNetLab(t, func(w http.ResponseWriter, r *http.Request) {
		content := []string{"iso,backup,vztmpl", "vztmpl,iso,backup"}[n.Add(1)%2]
		_, _ = io.WriteString(w, `{"data":[{"id":"storage/a/s","type":"storage","storage":"s","node":"a","content":"`+content+`"}]}`)
	})
	c, err := proxmox.NewClient(l.cluster())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	k := &kind{typ: "t", label: "T", noun: "t", list: func(ctx context.Context, client *proxmox.Client) ([]proxmox.Entry, error) {
		all, err := client.ClusterResources(ctx, proxmox.ResourceTypeStorage)
		if err != nil {
			return nil, err
		}
		out := make([]proxmox.Entry, len(all))
		for i, e := range all {
			out[i] = e.Entry
		}
		return out, nil
	}}
	sink := &recordingSource{}
	p := pollSource{kind: k, client: c, emit: sink, maxBatchItems: 10, target: resourcev2.ReadTarget{Type: "t"}, binding: nativeRepresentation()}
	for i := range 4 {
		if err := p.poll(context.Background(), i == 0); err != nil {
			t.Fatal(err)
		}
	}
	if len(sink.observations) != 1 || len(sink.changes) != 0 {
		t.Fatalf("%d records, %d change frames; want 1 and none", len(sink.observations), len(sink.changes))
	}
}

// A write that could not make its connection says that nothing was changed.
func TestAWriteWithoutAConnectionSaysNothingWasChanged(t *testing.T) {
	c, err := proxmox.NewClient(proxmox.Cluster{ID: "c", URL: "https://127.0.0.1:1", TokenID: "root@pam!t", TokenSecret: "refused"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, err = c.GuestStatusAction(context.Background(), proxmox.GuestRef{ID: "qemu/1", Node: "a"}, "start")
	if err == nil || !proxmox.WriteNotRun(err) {
		t.Fatalf("%v, not run %v", err, proxmox.WriteNotRun(err))
	}
	got := (&kind{noun: "guest"}).ClassifyError(&writeError{privilege: privConfig, what: "start guest qemu/1", err: err})
	var opErr *resourcev2.ResourceOperationError
	if !errors.As(got, &opErr) || !strings.Contains(opErr.Message, "Nothing was changed") || strings.Contains(opErr.Message, "127.0.0.1") {
		t.Fatalf("%v", got)
	}
}
