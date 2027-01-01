package resource

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/types"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// clusterServer is a Proxmox VE API that answers /version after delay with status, and counts TCP connections and
// requests.
type clusterServer struct {
	*httptest.Server
	delay    atomic.Int64
	status   atomic.Int32
	conns    atomic.Int32
	requests atomic.Int32
}

func newClusterServer(t *testing.T) *clusterServer { return newClusterServerTLS(t, false) }

func newClusterServerTLS(t *testing.T, tls bool) *clusterServer {
	t.Helper()
	s := &clusterServer{}
	s.status.Store(http.StatusOK)
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		select {
		case <-time.After(time.Duration(s.delay.Load())):
		case <-r.Context().Done():
			return
		}
		if code := int(s.status.Load()); code != http.StatusOK {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"errors":{}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"version":"9.0","release":"9.0","repoid":"x"}}`))
	}))
	s.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			s.conns.Add(1)
		}
	}
	if tls {
		s.StartTLS()
	} else {
		s.Start()
	}
	t.Cleanup(s.Close)
	return s
}

func clientOf(t *testing.T, s *clusterServer, id string) *proxmox.Client {
	t.Helper()
	c, err := proxmox.NewClient(proxmox.Cluster{ID: id, URL: s.URL, TokenID: "root@pam!t", TokenSecret: "s", InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func runCheck(t *testing.T, client *proxmox.Client, limit time.Duration) types.ConnectionStatus {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	status, err := checkConnection(ctx, types.Connection{ID: "c"}, client)
	if err != nil {
		t.Fatal(err)
	}
	return status
}

// A link that is full answers a check slowly. The answer of a read that arrived a moment ago is the answer of the
// check: with a server that now needs longer than the limit, the check is connected, says how long ago, and dials no
// new connection and sends no request.
func TestACheckIsAnsweredByARecentAnswerWithoutANewConnection(t *testing.T) {
	for _, tls := range []bool{false, true} {
		t.Run(map[bool]string{false: "plain", true: "TLS"}[tls], func(t *testing.T) { recentAnswerWithoutANewConnection(t, tls) })
	}
}

func recentAnswerWithoutANewConnection(t *testing.T, tls bool) {
	s := newClusterServerTLS(t, tls)
	client := clientOf(t, s, "c")
	if st := runCheck(t, client, 2*time.Second); st.Status != types.ConnectionStatusConnected || strings.Contains(st.Details, "answered") {
		t.Fatalf("the first check is the real call: %+v", st)
	}
	// Any read of the plugin makes an answer: here the version again.
	if _, err := client.Version(context.Background()); err != nil {
		t.Fatal(err)
	}
	conns, requests := s.conns.Load(), s.requests.Load()
	s.delay.Store(int64(3 * time.Second))
	st := runCheck(t, client, 200*time.Millisecond)
	if st.Status != types.ConnectionStatusConnected || !strings.Contains(st.Details, "answered 0 s ago") {
		t.Fatalf("%+v", st)
	}
	if s.conns.Load() != conns || s.requests.Load() != requests {
		t.Fatalf("the check used the network: %d new connections, %d new requests", s.conns.Load()-conns, s.requests.Load()-requests)
	}
}

// After the age limit the real call is made, and on a full link it times out as before.
func TestACheckMakesTheRealCallWhenTheAnswerIsTooOld(t *testing.T) {
	short := answerMaxAge
	answerMaxAge = 100 * time.Millisecond
	t.Cleanup(func() { answerMaxAge = short })
	s := newClusterServer(t)
	client := clientOf(t, s, "c")
	if _, err := client.Version(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	s.delay.Store(int64(3 * time.Second))
	before := s.requests.Load()
	st := runCheck(t, client, 200*time.Millisecond)
	if st.Status == types.ConnectionStatusConnected || s.requests.Load() == before {
		t.Fatalf("an old answer served as the answer of the check: %+v", st)
	}
}

// A 401 since then cancels it: the next check is the real call, and says that the token was rejected.
func TestARefusalOfTheTokenMakesTheNextCheckARealCall(t *testing.T) {
	s := newClusterServer(t)
	client := clientOf(t, s, "c")
	if _, err := client.Version(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.status.Store(http.StatusUnauthorized)
	if _, err := client.Version(context.Background()); err == nil {
		t.Fatal("no error")
	}
	before := s.requests.Load()
	st := runCheck(t, client, 2*time.Second)
	if st.Status != types.ConnectionStatusUnauthorized || s.requests.Load() != before+1 {
		t.Fatalf("%+v, %d requests", st, s.requests.Load()-before)
	}
}

// A second cluster does not answer for the first: what one client heard is its own, whatever the server or the token.
func TestASecondClusterDoesNotAnswerForTheFirst(t *testing.T) {
	first, second := newClusterServer(t), newClusterServer(t)
	a, b := clientOf(t, first, "a"), clientOf(t, second, "b")
	if _, err := a.Version(context.Background()); err != nil {
		t.Fatal(err)
	}
	second.delay.Store(int64(3 * time.Second))
	before := second.requests.Load()
	st := runCheck(t, b, 200*time.Millisecond)
	if st.Status == types.ConnectionStatusConnected {
		t.Fatalf("the second cluster was answered for by the first: %+v", st)
	}
	if second.requests.Load() == before {
		t.Fatal("the second cluster made no real call")
	}
}

// After a start, and with no answer heard, the check is the real call, and its details do not say "answered".
func TestTheFirstCheckOfAClientIsTheRealCall(t *testing.T) {
	s := newClusterServer(t)
	client := clientOf(t, s, "c")
	before := s.requests.Load()
	st := runCheck(t, client, 2*time.Second)
	if s.requests.Load() != before+1 || strings.Contains(st.Details, "answered") {
		t.Fatalf("%+v", st)
	}
}

// An answer that the client heard during the start is not the answer of the first check after it: the start forgets
// what it heard, so that the check is the real call.
func TestTheAnswersOfAStartAreNotTheAnswerOfTheFirstCheck(t *testing.T) {
	l := newNetLab(t, func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case strings.HasSuffix(p, "/version"):
			_, _ = io.WriteString(w, `{"data":{"version":"8.2","release":"8.2","repoid":"x"}}`)
		case strings.HasSuffix(p, "/cluster/resources"):
			_, _ = io.WriteString(w, `{"data":[{"id":"node/a","type":"node","node":"a","status":"online"}]}`)
		case strings.HasSuffix(p, "/cluster/status"):
			_, _ = io.WriteString(w, `{"data":[{"type":"cluster","name":"x","quorate":1,"cluster-id":"cid"},{"type":"node","name":"a","local":1}]}`)
		case strings.HasSuffix(p, "/ceph/status"):
			http.Error(w, "binary not installed: /usr/bin/ceph-mon", http.StatusInternalServerError)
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
	if age, ok := c.RecentAnswer(time.Minute); ok {
		t.Fatalf("the start left an answer heard %v ago; the first check must be the real call", age)
	}
}
