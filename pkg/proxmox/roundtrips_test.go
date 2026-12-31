package proxmox

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// lab is a fake pveproxy that counts what crosses to it: connections, TLS handshakes, requests, and the round
// trips of every connection (1 for the TCP connect, then one for each time the client sends after it heard from
// the server: a new connection with TLS 1.3 and its first request costs 3, a request on a warm one costs 1).
// Optionally a proxy with a one-way delay stands between client and server.
type lab struct {
	t   *testing.T
	srv *httptest.Server
	// url is what the client connects to.
	url string

	mu         sync.Mutex
	requests   int
	byPath     map[string]int
	handshakes int
	conns      int
	flights    int
	stale      int // requests that reached a connection the server had closed
	handler    http.HandlerFunc

	// pendingMax, when above 0, makes the server drop a new connection while that many have not sent a request
	// yet, as pveproxy does under a burst of handshakes; dropAll drops every one. drops counts them.
	pendingMax int
	dropAll    bool
	pending    int
	drops      int
}

type labConn struct {
	net.Conn
	l      *lab
	lastOp int // 0 none, 1 read, 2 write
}

func (c *labConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.l.mu.Lock()
		if c.lastOp != 1 {
			c.l.flights++
		}
		c.lastOp = 1
		c.l.mu.Unlock()
	}
	return n, err
}

func (c *labConn) Write(p []byte) (int, error) {
	c.l.mu.Lock()
	c.lastOp = 2
	c.l.mu.Unlock()
	return c.Conn.Write(p)
}

type labListener struct {
	net.Listener
	l *lab
}

func (l labListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.l.mu.Lock()
	if l.l.dropAll || l.l.pendingMax > 0 && l.l.pending >= l.l.pendingMax {
		l.l.drops++
		l.l.mu.Unlock()
		_ = c.Close()
		return l.Accept()
	}
	l.l.conns++
	l.l.pending++
	l.l.mu.Unlock()
	return &labConn{Conn: c, l: l.l}, nil
}

// newLab starts the server. idle is how long it keeps an idle connection (0: for ever); oneWay is the delay of
// each direction of the proxy in front of it (0: no proxy).
func newLab(t *testing.T, idle, oneWay time.Duration) *lab {
	t.Helper()
	l := &lab{t: t, byPath: map[string]int{}}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		if first := r.Context().Value(pendKey{}).(*atomic.Int32).Add(1) == 1; first {
			l.pending--
		}
		l.requests++
		l.byPath[r.Method+" "+r.URL.Path]++
		h := l.handler
		l.mu.Unlock()
		if h != nil {
			h(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"data":[]}`)
	}))
	srv.Listener = labListener{Listener: srv.Listener, l: l}
	srv.Config.IdleTimeout = idle
	srv.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		return context.WithValue(context.WithValue(ctx, connKey{}, new(atomic.Int32)), pendKey{}, new(atomic.Int32))
	}
	srv.TLS = &tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		l.mu.Lock()
		l.handshakes++
		l.mu.Unlock()
		return nil, nil
	}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	l.srv, l.url = srv, srv.URL
	if oneWay > 0 {
		l.url = "https://" + delayProxy(t, srv.Listener.Addr().String(), oneWay, &l.stale, &l.mu)
	}
	return l
}

var labSeq atomic.Int32

// selfSigned is a certificate for 127.0.0.1 that no test trusts.
func selfSigned(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "other"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// client is a client of the lab with a token of its own, so that it shares its connections with no other test.
func (l *lab) client() *Client {
	l.t.Helper()
	c, err := NewClient(Cluster{ID: "c", URL: l.url, TokenID: "root@pam!t", TokenSecret: fmt.Sprint("s", labSeq.Add(1)), InsecureSkipVerify: true})
	if err != nil {
		l.t.Fatal(err)
	}
	l.t.Cleanup(c.Close)
	return c
}

// numbers are what the lab counted, as one row of a table.
func (l *lab) numbers() (requests, conns, handshakes, roundTrips int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.requests, l.conns, l.handshakes, l.conns + l.flights
}

func (l *lab) log(what string) {
	r, c, h, rt := l.numbers()
	l.t.Logf("ROUNDTRIPS %-44s requests=%d connections=%d handshakes=%d roundtrips=%d", what, r, c, h, rt)
}

// delayProxy relays TCP with a one-way delay in each direction. When the server's side is closed, the client's
// side is closed after the delay, as a real link tells it; what the client sent meanwhile is lost and counts as stale.
func delayProxy(t *testing.T, target string, oneWay time.Duration, stale *int, mu *sync.Mutex) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				time.Sleep(oneWay) // the connect
				server, err := net.Dial("tcp", target)
				if err != nil {
					_ = client.Close()
					return
				}
				var serverClosed atomic.Bool
				pump := func(src, dst net.Conn, toServer bool) {
					type chunk struct {
						at   time.Time
						data []byte
					}
					queue := make(chan chunk, 1024)
					go func() {
						for c := range queue {
							time.Sleep(time.Until(c.at))
							if c.data == nil {
								_ = dst.Close()
								if toServer {
									_ = src.Close()
								}
								continue
							}
							if toServer && serverClosed.Load() {
								mu.Lock()
								*stale++
								mu.Unlock()
								_ = client.Close()
								continue
							}
							if _, err := dst.Write(c.data); err != nil {
								_ = client.Close()
							}
						}
					}()
					buf := make([]byte, 32<<10)
					for {
						n, err := src.Read(buf)
						if n > 0 {
							queue <- chunk{time.Now().Add(oneWay), append([]byte(nil), buf[:n]...)}
						}
						if err != nil {
							if !toServer {
								serverClosed.Store(true)
								queue <- chunk{at: time.Now().Add(oneWay)}
							}
							close(queue)
							return
						}
					}
				}
				go pump(client, server, true)
				go pump(server, client, false)
			}()
		}
	}()
	return ln.Addr().String()
}

func roundOf(c *Client) context.Context { return WithRound(context.Background(), c.Now()) }

// One 10 s round of an idle cluster: the Node, Storage, Virtual machine and Container sources and the Task source
// poll at the same moment. Today: three /cluster/resources reads and the task list at once, four connections.
func TestAPollRoundSharesOneReadAndFewConnections(t *testing.T) {
	l := newLab(t, 0, 0)
	l.handler = func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond)
		if r.URL.Path == "/api2/json/cluster/tasks" {
			_, _ = io.WriteString(w, `{"data":[{"upid":"UPID:a:1"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":[{"id":"node/a","type":"node","node":"a"},{"id":"qemu/1","type":"qemu"},{"id":"lxc/2","type":"lxc"},{"id":"storage/a/s","type":"storage"}]}`)
	}
	c := l.client()
	ctx := roundOf(c)
	var wg sync.WaitGroup
	for _, typ := range []ResourceType{ResourceTypeNode, ResourceTypeStorage, ResourceTypeVM, ResourceTypeVM} {
		wg.Go(func() {
			if got, err := c.RecentClusterResources(ctx, typ); err != nil || len(got) == 0 {
				t.Errorf("%s: %v, %v", typ, got, err)
			}
		})
	}
	wg.Go(func() {
		if _, err := c.ClusterTasks(ctx); err != nil {
			t.Error(err)
		}
	})
	wg.Wait()
	l.log("poll round: 4 sources + tasks")
	requests, conns, _, _ := l.numbers()
	if requests != 2 || conns > 2 {
		t.Fatalf("a round took %d requests on %d connections; want the one list and the task list on at most 2", requests, conns)
	}
}

// The types come out as the typed read gives them.
func TestTheSharedReadGivesEachTypeItsEntries(t *testing.T) {
	l := newLab(t, 0, 0)
	l.handler = func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":[{"id":"node/a","type":"node"},{"id":"qemu/1","type":"qemu"},{"id":"lxc/2","type":"lxc"},{"id":"storage/a/s","type":"storage"},{"id":"sdn/a/z","type":"sdn"}]}`)
	}
	c := l.client()
	want := map[ResourceType]int{ResourceTypeNode: 1, ResourceTypeVM: 2, ResourceTypeStorage: 1}
	for typ, n := range want {
		if got, err := c.RecentClusterResources(context.Background(), typ); err != nil || len(got) != n {
			t.Errorf("%s: %d entries, %v; want %d", typ, len(got), err, n)
		}
	}
}

// The current and the range query of a page ask for the same RRD samples, and the lookups of their guests read the
// same list: one request each.
func TestMetricQueriesOfOnePageShareTheirReads(t *testing.T) {
	l := newLab(t, 0, 0)
	l.handler = func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(30 * time.Millisecond)
		if r.URL.Path == "/api2/json/cluster/resources" {
			_, _ = io.WriteString(w, `{"data":[{"id":"qemu/1","type":"qemu","node":"a"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":[{"time":1700000000,"cpu":0.5}]}`)
	}
	c := l.client()
	var wg sync.WaitGroup
	for range 2 { // current and range
		wg.Go(func() {
			if _, err := c.RecentClusterResources(context.Background(), ResourceTypeVM); err != nil {
				t.Error(err)
			}
			if _, err := c.GuestRRD(context.Background(), "a", "qemu", 1, RRDHour); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	l.log("metrics page: current + range")
	if got := l.byPath["GET /api2/json/cluster/resources"] + l.byPath["GET /api2/json/nodes/a/qemu/1/rrddata"]; got != 2 {
		t.Fatalf("%d requests for one list and one RRD read", got)
	}
}

// A connection idle for longer than the client's limit is never used again; one inside the limit is.
func TestAConnectionIdleBeyondTheLimitIsNotUsed(t *testing.T) {
	oldIdle, oldReserve := serverIdle, idleReserve
	serverIdle, idleReserve = 650*time.Millisecond, 500*time.Millisecond // a limit of 150 ms
	t.Cleanup(func() { serverIdle, idleReserve = oldIdle, oldReserve })
	l := newLab(t, 0, 0)
	c := l.client()
	get := func() {
		if _, err := c.ClusterTasks(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	get()
	get()
	if _, conns, _, _ := l.numbers(); conns != 1 {
		t.Fatalf("two requests in a row opened %d connections", conns)
	}
	time.Sleep(400 * time.Millisecond)
	get()
	if _, conns, _, _ := l.numbers(); conns != 2 {
		t.Fatalf("a request after the idle limit used the old connection (%d connections)", conns)
	}
}

// The server closes an idle connection 300 ms after it answered; the answer takes 30 ms to arrive and so does the
// news of the close. A request sent 270 ms after the answer arrived reaches the server 300 ms after it answered, a
// moment after it closed, and the client does not know yet. The client's limit (150 ms) is below: it never sends it.
func TestServerClosesJustBeforeARequest(t *testing.T) {
	oldIdle, oldReserve := serverIdle, idleReserve
	serverIdle, idleReserve = 300*time.Millisecond, 150*time.Millisecond // a limit of 150 ms
	t.Cleanup(func() { serverIdle, idleReserve = oldIdle, oldReserve })
	l := newLab(t, 300*time.Millisecond, 30*time.Millisecond)
	c := l.client()
	if _, err := c.ClusterTasks(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(270 * time.Millisecond)
	// A write on that moment: a lost one cannot be sent again, so it must not meet a closed connection.
	if err := c.post(context.Background(), TaskWrite, "/nodes/a/qemu/1/status/start", nil, nil); err != nil {
		t.Fatalf("the write after the server closed the connection: %v", err)
	}
	time.Sleep(270 * time.Millisecond)
	if _, err := c.ClusterTasks(context.Background()); err != nil {
		t.Fatal(err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stale != 0 || l.byPath["POST /api2/json/nodes/a/qemu/1/status/start"] != 1 {
		t.Fatalf("%d requests met a closed connection, %d writes arrived", l.stale, l.byPath["POST /api2/json/nodes/a/qemu/1/status/start"])
	}
}

// The server closes every connection after 100 requests, with or without saying so: 250 reads in a row all
// succeed, on 3 connections when it says so.
func TestHundredRequestLimit(t *testing.T) {
	for _, announce := range []bool{true, false} {
		t.Run(fmt.Sprint("announced=", announce), func(t *testing.T) {
			l := newLab(t, 0, 0)
			l.handler = func(w http.ResponseWriter, r *http.Request) {
				n := r.Context().Value(connKey{}).(*atomic.Int32).Add(1)
				if n >= 100 {
					if announce {
						w.Header().Set("Connection", "close")
					} else {
						conn, buf, err := w.(http.Hijacker).Hijack()
						if err != nil {
							return
						}
						_, _ = io.WriteString(buf, "HTTP/1.1 200 OK\r\nContent-Length: 11\r\n\r\n{\"data\":[]}")
						_ = buf.Flush()
						_ = conn.Close()
						return
					}
				}
				_, _ = io.WriteString(w, `{"data":[]}`)
			}
			c := l.client()
			for i := range 250 {
				if _, err := c.ClusterTasks(context.Background()); err != nil {
					t.Fatalf("request %d: %v", i+1, err)
				}
			}
			l.log(fmt.Sprint("250 reads, announced=", announce))
			// A silent close can reach the client a moment after its next request chose the connection: net/http then
			// sends that read again on a new one, so one more connection, never one more request.
			if _, conns, _, _ := l.numbers(); conns != 3 && (announce || conns != 4) {
				t.Fatalf("%d connections for 250 requests at 100 a connection", conns)
			}
		})
	}
}

type connKey struct{}

type pendKey struct{}

// The server reads a write and drops the connection without answering: the write is sent once and the caller gets
// the error. The same when the connection is gone before anything was written.
func TestAWriteWhoseAnswerIsLostIsSentOnce(t *testing.T) {
	for _, name := range []string{"body read, then dropped", "connection gone before the write"} {
		t.Run(name, func(t *testing.T) {
			l := newLab(t, 0, 0)
			c := l.client()
			if _, err := c.ClusterTasks(context.Background()); err != nil { // a warm connection
				t.Fatal(err)
			}
			if name == "connection gone before the write" {
				l.srv.CloseClientConnections()
				time.Sleep(50 * time.Millisecond)
			} else {
				l.mu.Lock()
				l.handler = func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodPost {
						_, _ = io.WriteString(w, `{"data":[]}`)
						return
					}
					_, _ = io.Copy(io.Discard, r.Body)
					conn, _, _ := w.(http.Hijacker).Hijack()
					_ = conn.Close()
				}
				l.mu.Unlock()
			}
			err := c.post(context.Background(), TaskWrite, "/nodes/a/qemu/1/status/start", nil, nil)
			l.mu.Lock()
			sent := l.byPath["POST /api2/json/nodes/a/qemu/1/status/start"]
			l.mu.Unlock()
			if name == "body read, then dropped" {
				if err == nil || sent != 1 {
					t.Fatalf("lost answer: error %v, %d requests at the server; want the error and exactly one request", err, sent)
				}
				return
			}
			// Nothing was written to the old connection: sending it again on a new one is safe, and it arrives once.
			if err != nil || sent != 1 {
				t.Fatalf("closed connection: error %v, %d requests at the server", err, sent)
			}
		})
	}
}

// The server's certificate changes between two connections: the second is checked as the first was, and fails.
// Each connection does its own handshake (no session is kept).
func TestAChangedCertificateIsRefusedOnTheNextConnection(t *testing.T) {
	l := newLab(t, 0, 0)
	pemFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(pemFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: l.srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	var swapped atomic.Bool
	otherCert := selfSigned(t)
	l.srv.TLS.GetCertificate = nil
	l.srv.TLS.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) {
		l.mu.Lock()
		l.handshakes++
		l.mu.Unlock()
		if swapped.Load() {
			return &tls.Config{Certificates: []tls.Certificate{otherCert}}, nil
		}
		return nil, nil
	}
	c, err := NewClient(Cluster{ID: "c", URL: l.url, TokenID: "root@pam!t", TokenSecret: "cert", CAFile: pemFile})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.ClusterTasks(context.Background()); err != nil {
		t.Fatalf("with the trusted certificate: %v", err)
	}
	swapped.Store(true)
	l.srv.CloseClientConnections()
	time.Sleep(50 * time.Millisecond)
	var refused *tls.CertificateVerificationError
	_, err = c.ClusterTasks(context.Background())
	if !errors.As(err, &refused) {
		t.Fatalf("the changed certificate was accepted: %v (handshakes %d, conns %d)", err, l.handshakes, l.conns)
	}
	if _, _, handshakes, _ := l.numbers(); handshakes != 2 {
		t.Fatalf("%d handshakes for two connections", handshakes)
	}
}

// One caller of a shared read gives up: the others still get it. When all give up, the read ends.
func TestCancelOfOneCallerDoesNotCancelTheRead(t *testing.T) {
	l := newLab(t, 0, 0)
	release := make(chan struct{})
	var canceled atomic.Int32
	l.handler = func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
			_, _ = io.WriteString(w, `{"data":[{"id":"node/a","type":"node"}]}`)
		case <-r.Context().Done():
			canceled.Add(1)
		}
	}
	c := l.client()
	first, cancelFirst := context.WithCancel(context.Background())
	firstDone := make(chan error, 1)
	go func() { _, err := c.RecentClusterResources(first, ResourceTypeNode); firstDone <- err }()
	time.Sleep(50 * time.Millisecond)
	secondDone := make(chan error, 1)
	var got []ClusterResource
	go func() {
		var err error
		got, err = c.RecentClusterResources(context.Background(), ResourceTypeNode)
		secondDone <- err
	}()
	time.Sleep(50 * time.Millisecond)
	cancelFirst()
	if err := <-firstDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("the caller that gave up: %v", err)
	}
	close(release)
	if err := <-secondDone; err != nil || len(got) != 1 {
		t.Fatalf("the caller that stayed: %v, %v", got, err)
	}
	if requests, _, _, _ := l.numbers(); requests != 1 || canceled.Load() != 0 {
		t.Fatalf("%d requests, %d canceled", requests, canceled.Load())
	}

	// All callers give up: the request is canceled.
	l.mu.Lock()
	l.handler = func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		canceled.Add(1)
	}
	l.mu.Unlock()
	l.srv.CloseClientConnections()
	only, cancelOnly := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancelOnly()
	time.Sleep(time.Millisecond)
	c.shared.resources.invalidate()
	if _, err := c.RecentClusterResources(only, ResourceTypeNode); err == nil {
		t.Fatal("a read that nobody waits for returned")
	}
	deadline := time.Now().Add(2 * time.Second)
	for canceled.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if canceled.Load() == 0 {
		t.Fatal("the read went on after every caller had given up")
	}
}

// After a write, the next list read is a new request, also when an older read is still running: that one is not
// joined by a reader that comes after the write.
func TestAWriteDropsTheSharedListAndAnOlderReadIsNotJoined(t *testing.T) {
	l := newLab(t, 0, 0)
	var lists atomic.Int32
	slow := make(chan struct{})
	l.handler = func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_, _ = io.WriteString(w, `{"data":"UPID:a:1"}`)
			return
		}
		n := lists.Add(1)
		if n == 1 {
			<-slow // the older read, still running
		}
		_, _ = fmt.Fprintf(w, `{"data":[{"id":"qemu/1","type":"qemu","status":"read%d"}]}`, n)
	}
	c := l.client()
	older := make(chan []ClusterResource, 1)
	go func() { got, _ := c.RecentClusterResources(context.Background(), ResourceTypeVM); older <- got }()
	time.Sleep(50 * time.Millisecond)
	if err := c.post(context.Background(), TaskWrite, "/nodes/a/qemu/1/status/start", nil, nil); err != nil {
		t.Fatal(err)
	}
	got, err := c.RecentClusterResources(context.Background(), ResourceTypeVM)
	if err != nil || len(got) != 1 || lists.Load() != 2 {
		t.Fatalf("the list after the write: %v, %v after %d list reads; want a new read", got, err, lists.Load())
	}
	// A third read right after shares the second.
	if _, err := c.RecentClusterResources(context.Background(), ResourceTypeVM); err != nil || lists.Load() != 2 {
		t.Fatalf("%v after %d list reads", err, lists.Load())
	}
	close(slow)
	<-older

	// The end of the guest's task drops it again.
	c.shared.resources.invalidate()
	before := lists.Load()
	if _, err := c.RecentClusterResources(context.Background(), ResourceTypeVM); err != nil || lists.Load() != before+1 {
		t.Fatalf("after an invalidation: %v, %d reads", err, lists.Load()-before)
	}
}

// Sources that start at different moments do not share an old read: one that began before the round of the
// reader's by more than shareWindow is read again; one within it is shared.
func TestSourcesStartedAtDifferentTimesDoNotShareAnOldRead(t *testing.T) {
	l := newLab(t, 0, 0)
	c := l.client()
	k := &clock{now: testStart}
	c.SetClock(k.get)
	read := func(at time.Duration) {
		t.Helper()
		ctx := WithRound(context.Background(), testStart.Add(at))
		k.mu.Lock()
		k.now = testStart.Add(at)
		k.mu.Unlock()
		if _, err := c.RecentClusterResources(ctx, ResourceTypeNode); err != nil {
			t.Fatal(err)
		}
	}
	read(0)
	read(500 * time.Millisecond)
	read(1900 * time.Millisecond)
	if requests, _, _, _ := l.numbers(); requests != 1 {
		t.Fatalf("readers within the window made %d requests", requests)
	}
	read(5 * time.Second) // a source that opened 5 s later
	read(5*time.Second + 300*time.Millisecond)
	read(10 * time.Second) // the next round
	if requests, _, _, _ := l.numbers(); requests != 3 {
		t.Fatalf("%d requests for three moments", requests)
	}
}

// A round with the Ceph pages open: the list, the tasks and seven Ceph reads start at the same moment. Parallel
// reads beyond the pool's four wait for a warm connection instead of each opening one.
func TestACephPageRoundOpensFewConnections(t *testing.T) {
	l := newLab(t, 0, 0)
	l.handler = func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond)
		_, _ = io.WriteString(w, `{"data":[]}`)
	}
	c := l.client()
	ctx := roundOf(c)
	var wg sync.WaitGroup
	for _, sub := range []string{"status", "pool", "osd", "mon", "mgr", "mds", "fs"} {
		wg.Go(func() {
			if err := c.get(ctx, "/nodes/a/ceph/"+sub, nil, new(any)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Go(func() { _, _ = c.RecentClusterResources(ctx, ResourceTypeNode) })
	wg.Go(func() { _, _ = c.RecentClusterResources(ctx, ResourceTypeVM) })
	wg.Go(func() { _, _ = c.RecentClusterResources(ctx, ResourceTypeStorage) })
	wg.Wait()
	l.log("ceph pages round: 7 ceph + 3 lists")
	if requests, conns, _, _ := l.numbers(); requests != 8 || conns > backgroundSlots+listSlots {
		t.Fatalf("%d requests on %d connections", requests, conns)
	}
}
