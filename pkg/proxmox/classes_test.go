package proxmox

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"
)

// pollRound is what one 10 s round of a cluster with its Ceph pages open asks at the same moment: the one list,
// the task list and three Ceph reads.
func pollRound(c *Client) {
	ctx := WithRound(context.Background(), c.Now())
	var wg sync.WaitGroup
	wg.Go(func() { _, _ = c.RecentClusterResources(ctx, ResourceTypeNode) })
	wg.Go(func() { _, _ = c.RecentClusterResources(ctx, ResourceTypeVM) })
	wg.Go(func() { _, _ = c.ClusterTasks(ctx) })
	for _, sub := range []string{"status", "pool", "osd"} {
		wg.Go(func() { _ = c.get(ctx, "/nodes/a/ceph/"+sub, nil, new(any)) })
	}
	wg.Wait()
}

func listHandler(w http.ResponseWriter, r *http.Request) {
	time.Sleep(10 * time.Millisecond)
	switch {
	case r.Method == http.MethodPost:
		_, _ = io.WriteString(w, `{"data":"UPID:a:1:2:3:qmstart:1:root@pam:"}`)
	case r.URL.Path == "/api2/json/cluster/tasks":
		_, _ = io.WriteString(w, `{"data":[{"upid":"UPID:a:1"}]}`)
	case r.URL.Path == "/api2/json/cluster/resources":
		_, _ = io.WriteString(w, `{"data":[{"id":"node/a","type":"node","node":"a"},{"id":"qemu/1","type":"qemu","node":"a"}]}`)
	default:
		_, _ = io.WriteString(w, `{"data":{"status":"stopped"}}`)
	}
}

// A person's action (find the guest, start it, read the task once) shortly after a poll round meets the
// connections that the round opened: three round trips, as on 0.5.3, not a new connection on a pool of its own.
func TestAnActionAfterARoundUsesTheWarmConnections(t *testing.T) {
	for _, gap := range []time.Duration{500 * time.Millisecond, 2 * time.Second} {
		l := newLab(t, 5*time.Second, 20*time.Millisecond)
		l.handler = listHandler
		c := l.client()
		pollRound(c)
		time.Sleep(gap)
		_, conns0, _, rt0 := l.numbers()
		ctx := context.Background()
		if _, err := c.FindGuest(ctx, "qemu/1"); err != nil {
			t.Fatal(err)
		}
		if err := c.post(ctx, TaskWrite, "/nodes/a/qemu/1/status/start", nil, nil); err != nil {
			t.Fatal(err)
		}
		if err := c.get(forAction(ctx), "/nodes/a/tasks/x/status", nil, nil); err != nil {
			t.Fatal(err)
		}
		_, conns1, _, rt1 := l.numbers()
		t.Logf("ROUNDTRIPS action %v after a round: new connections=%d roundtrips=%d", gap, conns1-conns0, rt1-rt0)
		if conns1 != conns0 || rt1-rt0 != 3 {
			t.Fatalf("an action %v after a round: %d new connections, %d round trips; want 0 and 3", gap, conns1-conns0, rt1-rt0)
		}
	}
}

// Four reads that never end hold all background slots. The shared list, the connection check and an action still
// run at once; a fifth background read fails with its reason.
func TestHangingReadsStarveNeitherListNorActionNorCheck(t *testing.T) {
	old := slotWait
	slotWait = 300 * time.Millisecond
	t.Cleanup(func() { slotWait = old })
	l := newLab(t, 0, 0)
	release := make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	l.handler = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api2/json/nodes/x/disks/list" {
			<-release
		}
		listHandler(w, r)
	}
	c := l.client()
	var wg sync.WaitGroup
	for range backgroundSlots {
		wg.Go(func() { _ = c.get(context.Background(), "/nodes/x/disks/list", nil, nil) })
	}
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	if got, err := c.RecentClusterResources(WithRound(context.Background(), c.Now()), ResourceTypeNode); err != nil || len(got) != 1 {
		t.Fatalf("the shared list behind four hanging reads: %v, %v", got, err)
	}
	if _, err := c.Version(context.Background()); err != nil {
		t.Fatalf("the check behind four hanging reads: %v", err)
	}
	if _, err := c.FindGuest(context.Background(), "qemu/1"); err != nil {
		t.Fatalf("an action read: %v", err)
	}
	if err := c.post(context.Background(), TaskWrite, "/nodes/a/qemu/1/status/start", nil, nil); err != nil {
		t.Fatalf("a write: %v", err)
	}
	if took := time.Since(start); took > 250*time.Millisecond {
		t.Fatalf("they waited %s", took)
	}
	if err := c.get(context.Background(), "/nodes/y/disks/list", nil, nil); !IsBusy(err) {
		t.Fatalf("a fifth background read: %v", err)
	}
	once.Do(func() { close(release) })
	wg.Wait()
}

// A write that finds no slot was not sent, and says so: the caller must not call it possibly done.
func TestAWriteThatFoundNoSlotWasNotRun(t *testing.T) {
	old := slotWait
	slotWait = 100 * time.Millisecond
	t.Cleanup(func() { slotWait = old })
	l := newLab(t, 0, 0)
	var puts atomic.Int32
	l.handler = func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			puts.Add(1)
		}
		_, _ = io.WriteString(w, `{"data":null}`)
	}
	c := l.client()
	for range actionSlots { // every action slot is held by a request that has not ended
		release, err := c.shared.pool.acquire(context.Background(), classAction)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
	}
	err := c.put(context.Background(), ConfigWrite, "/nodes/a/qemu/1/config", nil, nil)
	if !IsBusy(err) || !WriteNotRun(err) || puts.Load() != 0 {
		t.Fatalf("err %v, not run %v, %d puts at the server", err, WriteNotRun(err), puts.Load())
	}
}

// An entry of a type the plugin does not use that cannot be decoded does not break the lists; one of a type it
// uses still does, as it always did.
func TestAnAlienEntryDoesNotBreakTheLists(t *testing.T) {
	l := newLab(t, 0, 0)
	var body atomic.Value
	body.Store(`{"data":[{"id":"node/a","type":"node"},{"id":5,"type":"network"},{"id":"qemu/1","type":"qemu"},{"type":7}]}`)
	l.handler = func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, body.Load().(string)) }
	c := l.client()
	// The last entry has a type that is no string: it is not known to be unused, so it fails the list.
	if _, err := c.RecentClusterResources(context.Background(), ResourceTypeVM); err == nil {
		t.Fatal("an entry without a readable type was left out in silence")
	}
	body.Store(`{"data":[{"id":"node/a","type":"node"},{"id":5,"type":"network"},{"id":"qemu/1","type":"qemu"}]}`)
	c.shared.resources.invalidate()
	got, err := c.RecentClusterResources(context.Background(), ResourceTypeVM)
	if err != nil || len(got) != 1 {
		t.Fatalf("%v, %v", got, err)
	}
	body.Store(`{"data":[{"id":"node/a","type":"node"},{"id":9,"type":"qemu"}]}`)
	c.shared.resources.invalidate()
	if _, err := c.RecentClusterResources(context.Background(), ResourceTypeNode); err == nil {
		t.Fatal("a guest entry that does not decode vanished in silence")
	}
}

// The RRD answer is shared as one read, and each caller has its own copy.
func TestTheSharedRRDAnswerIsACopy(t *testing.T) {
	l := newLab(t, 0, 0)
	l.handler = func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(50 * time.Millisecond)
		_, _ = io.WriteString(w, `{"data":[{"time":1700000000,"cpu":0.5}]}`)
	}
	c := l.client()
	var wg sync.WaitGroup
	got := make([][]RRDPoint, 2)
	for i := range got {
		wg.Go(func() { got[i], _ = c.NodeRRD(context.Background(), "a", RRDHour) })
	}
	wg.Wait()
	if l.byPath["GET /api2/json/nodes/a/rrddata"] != 1 {
		t.Fatalf("%d reads", l.byPath["GET /api2/json/nodes/a/rrddata"])
	}
	got[0][0].Values["cpu"] = 99
	got[0][0].Time = time.Time{}
	if got[1][0].Values["cpu"] != 0.5 || got[1][0].Time.IsZero() {
		t.Fatal("one caller changed the answer of the other")
	}
}

// The read that callers share has nothing of the first caller's context but its trace: neither its round nor its
// class.
func TestASharedReadHasNothingOfTheFirstCallersContext(t *testing.T) {
	var g flights[int]
	type k struct{}
	ctx := context.WithValue(forAction(WithRound(context.Background(), time.Now())), k{}, 1)
	var seen context.Context
	_, err := g.do(ctx, "x", time.Now(), time.Now(), func(c context.Context) (int, error) { seen = c; return 1, nil })
	if err != nil {
		t.Fatal(err)
	}
	if isAction(seen) || seen.Value(k{}) != nil {
		t.Fatal("the shared read runs with the first caller's values")
	}
	if _, ok := roundStart(seen); ok {
		t.Fatal("the shared read has the first caller's round")
	}
	_ = trace.SpanFromContext(seen)
}

func TestIdleLimitFollowsTheRoundTrip(t *testing.T) {
	for _, tc := range []struct{ rtt, want time.Duration }{
		{0, 4500 * time.Millisecond},
		{800 * time.Millisecond, 3700 * time.Millisecond},
		{1600 * time.Millisecond, 2900 * time.Millisecond},
		{3 * time.Second, 1500 * time.Millisecond},
		{5 * time.Second, 0},
	} {
		if got := idleLimit(5*time.Second, tc.rtt); got != tc.want {
			t.Errorf("rtt %v: limit %v, want %v", tc.rtt, got, tc.want)
		}
	}
}

// The limit of a connection comes from how long its connect took: a slow connect leaves less idle time. A request
// after it is sent on a new connection, also a write, and arrives once.
func TestAConnectionIsReusedOnlyInsideItsLimit(t *testing.T) {
	oldIdle, oldReserve, oldDialer := serverIdle, idleReserve, plainDialer
	serverIdle, idleReserve = time.Second, 100*time.Millisecond
	d := *plainDialer
	d.Control = func(string, string, syscall.RawConn) error { time.Sleep(150 * time.Millisecond); return nil }
	plainDialer = &d
	t.Cleanup(func() { serverIdle, idleReserve, plainDialer = oldIdle, oldReserve, oldDialer })
	l := newLab(t, 0, 0)
	c := l.client()
	get := func() {
		t.Helper()
		if _, err := c.ClusterTasks(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	get()
	time.Sleep(500 * time.Millisecond) // inside 1000-150-100 = 750 ms
	get()
	if _, conns, _, _ := l.numbers(); conns != 1 {
		t.Fatalf("%d connections inside the limit", conns)
	}
	time.Sleep(900 * time.Millisecond)
	if err := c.post(context.Background(), TaskWrite, "/nodes/a/qemu/1/status/start", nil, nil); err != nil {
		t.Fatalf("a write after the limit: %v", err)
	}
	if _, conns, _, _ := l.numbers(); conns != 2 {
		t.Fatalf("%d connections after the limit", conns)
	}
	if l.byPath["POST /api2/json/nodes/a/qemu/1/status/start"] != 1 {
		t.Fatal("the write did not arrive exactly once")
	}
}

// With a round trip as long as the server's limit nothing is left: no idle reuse at all, and every request works.
func TestNoReuseWhenNothingIsLeft(t *testing.T) {
	old := serverIdle
	serverIdle = 300 * time.Millisecond // below the reserve
	t.Cleanup(func() { serverIdle = old })
	l := newLab(t, 0, 0)
	c := l.client()
	for range 3 {
		if _, err := c.ClusterTasks(context.Background()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, conns, _, _ := l.numbers(); conns != 3 {
		t.Fatalf("%d connections for three requests", conns)
	}
}

var _ = errors.New
var _ net.Conn

// slowDial makes every connect take rtt, as on a link with that round trip: the client measures its idle limit
// from it.
func slowDial(t *testing.T, rtt time.Duration) {
	t.Helper()
	old := plainDialer
	d := *plainDialer
	d.Control = func(string, string, syscall.RawConn) error { time.Sleep(rtt); return nil }
	plainDialer = &d
	t.Cleanup(func() { plainDialer = old })
}

// A person's action some time after a poll round, at two round trips: never more round trips than 0.5.3 (3 while
// its connection lived, 5 on a new one), and no request meets a connection that the server closed. The times are a
// fifth of the real ones (the server closes at 1 s, not 5 s; round trips of 40 and 160 ms are 200 and 800 ms), which
// keeps their proportions: the limit is 0.86 s at 40 ms (4.3 s of the real 200 ms) and 0.74 s at 160 ms (3.7 s).
func TestAnActionAtAnyGapNeverCostsMoreThanBefore(t *testing.T) {
	oldIdle, oldReserve := serverIdle, idleReserve
	serverIdle, idleReserve = time.Second, 100*time.Millisecond
	t.Cleanup(func() { serverIdle, idleReserve = oldIdle, oldReserve })
	for _, tc := range []struct {
		rtt  time.Duration
		gap  time.Duration
		want int // most round trips
	}{
		{40 * time.Millisecond, 100 * time.Millisecond, 3},
		{40 * time.Millisecond, 400 * time.Millisecond, 3},
		{40 * time.Millisecond, 700 * time.Millisecond, 3},
		{40 * time.Millisecond, 1200 * time.Millisecond, 5},
		{160 * time.Millisecond, 600 * time.Millisecond, 3},
		{160 * time.Millisecond, 900 * time.Millisecond, 5},
	} {
		t.Run(fmt.Sprint(tc.rtt, "/", tc.gap), func(t *testing.T) {
			slowDial(t, tc.rtt)
			l := newLab(t, time.Second, tc.rtt/2)
			l.handler = listHandler
			c := l.client()
			pollRound(c)
			time.Sleep(tc.gap)
			_, _, _, rt0 := l.numbers()
			ctx := context.Background()
			if _, err := c.FindGuest(ctx, "qemu/1"); err != nil {
				t.Fatal(err)
			}
			if err := c.post(ctx, TaskWrite, "/nodes/a/qemu/1/status/start", nil, nil); err != nil {
				t.Fatal(err)
			}
			if err := c.get(forAction(ctx), "/nodes/a/tasks/x/status", nil, nil); err != nil {
				t.Fatal(err)
			}
			_, _, _, rt1 := l.numbers()
			l.mu.Lock()
			stale := l.stale
			l.mu.Unlock()
			t.Logf("ROUNDTRIPS action rtt=%v gap=%v roundtrips=%d stale=%d", tc.rtt, tc.gap, rt1-rt0, stale)
			if rt1-rt0 > tc.want || stale != 0 {
				t.Fatalf("%d round trips (most %d), %d requests met a closed connection", rt1-rt0, tc.want, stale)
			}
		})
	}
}

// A write with a large body is sent once whether its connection is warm or has just expired: the connection is
// chosen before anything is written, so a body that does not fit a buffer cannot fail on it.
func TestALargeWriteIsSentOnce(t *testing.T) {
	oldIdle, oldReserve := serverIdle, idleReserve
	serverIdle, idleReserve = 650*time.Millisecond, 500*time.Millisecond // a limit of 150 ms
	t.Cleanup(func() { serverIdle, idleReserve = oldIdle, oldReserve })
	for _, gap := range []time.Duration{20 * time.Millisecond, 400 * time.Millisecond} {
		l := newLab(t, 0, 0)
		l.handler = func(w http.ResponseWriter, r *http.Request) {
			n, _ := io.Copy(io.Discard, r.Body)
			_, _ = fmt.Fprintf(w, `{"data":%d}`, n)
		}
		c := l.client()
		if _, err := c.ClusterTasks(context.Background()); err == nil {
			t.Log("tasks answered")
		}
		time.Sleep(gap)
		form := url.Values{"description": {strings.Repeat("a", 300<<10)}}
		var n int
		if err := c.post(context.Background(), TaskWrite, "/nodes/a/qemu/1/config", form, &n); err != nil {
			t.Fatalf("gap %v: %v", gap, err)
		}
		l.mu.Lock()
		got := l.byPath["POST /api2/json/nodes/a/qemu/1/config"]
		l.mu.Unlock()
		if got != 1 || n < 300<<10 {
			t.Fatalf("gap %v: %d writes at the server, %d bytes", gap, got, n)
		}
	}
}

// The pool speaks HTTP/1.1 even to a server that offers HTTP/2 and to a TLS configuration that asks for it: the
// idle rule is about one request at a time on a connection.
func TestTheClientSpeaksHTTP11(t *testing.T) {
	var proto atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proto.Store(int32(r.ProtoMajor))
		_, _ = io.WriteString(w, `{"data":[]}`)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	p := newPool(&tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2", "http/1.1"}})
	resp, err := p.http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if proto.Load() != 1 || resp.ProtoMajor != 1 {
		t.Fatalf("the server saw HTTP/%d, the client HTTP/%d", proto.Load(), resp.ProtoMajor)
	}
}

// A Ceph read that finds the API busy ends at once: another node would wait for the same slots. Were it tried on
// the next nodes, the last word would be that of all of them (a CephUnavailableError). Nothing here depends on speed.
func TestACephReadStopsAtABusyPool(t *testing.T) {
	old := slotWait
	slotWait = time.Millisecond
	t.Cleanup(func() { slotWait = old })
	l := newLab(t, 0, 0)
	l.handler = func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":[{"id":"node/a","type":"node","node":"a","status":"online"},{"id":"node/b","type":"node","node":"b","status":"online"},{"id":"node/c","type":"node","node":"c","status":"online"}]}`)
	}
	c := l.client()
	for range backgroundSlots { // every background slot is held
		release, err := c.shared.pool.acquire(context.Background(), classBackground)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
	}
	_, err := c.CephPools(context.Background())
	var unavailable *CephUnavailableError
	if !IsBusy(err) || errors.As(err, &unavailable) {
		t.Fatalf("%v; want the busy error itself, not a Ceph error that holds one per node", err)
	}
}

// A connection that no request took (its request found another one free first) closes at its limit, not later: the
// server closes it then, and a write on it would be lost.
func TestAConnectionNoRequestTookClosesAtItsLimit(t *testing.T) {
	oldIdle, oldReserve := serverIdle, idleReserve
	serverIdle, idleReserve = 1200*time.Millisecond, 100*time.Millisecond // a limit of 1.1 s
	t.Cleanup(func() { serverIdle, idleReserve = oldIdle, oldReserve })
	l := newLab(t, 0, 0)
	c := l.client()
	conn, err := c.shared.pool.dialTLS(context.Background(), "tcp", l.srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	time.Sleep(1700 * time.Millisecond)
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("an unused connection was still open after its limit: %v", err)
	}
}

// A slow request is not cut because another request that used the connection before it gave it back: the
// connection is idle only when no request uses it. Six readers pass connections to each other while four slow
// writes (350 ms, over the limit of 200 ms) run: every write that arrives is reported as done.
func TestASlowRequestIsNotCutWhenAnotherOneGivesTheConnectionBack(t *testing.T) {
	oldIdle, oldReserve := serverIdle, idleReserve
	serverIdle, idleReserve = 300*time.Millisecond, 100*time.Millisecond // a limit of 200 ms
	t.Cleanup(func() { serverIdle, idleReserve = oldIdle, oldReserve })
	l := newLab(t, 0, 0)
	var arrived atomic.Int32
	l.handler = func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			arrived.Add(1)
			time.Sleep(350 * time.Millisecond)
		}
		_, _ = io.WriteString(w, `{"data":"UPID:a"}`)
	}
	c := l.client()
	stop := make(chan struct{})
	var readers sync.WaitGroup
	for range 6 {
		readers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					_ = c.get(context.Background(), "/cluster/tasks", nil, nil)
				}
			}
		})
	}
	var failed atomic.Int32
	var first atomic.Value
	var writers sync.WaitGroup
	for range 4 {
		writers.Go(func() {
			for range 6 {
				if err := c.post(context.Background(), TaskWrite, "/nodes/a/qemu/1/status/start", nil, nil); err != nil {
					failed.Add(1)
					first.CompareAndSwap(nil, err.Error())
				}
			}
		})
	}
	writers.Wait()
	close(stop)
	readers.Wait()
	if failed.Load() != 0 {
		t.Fatalf("%d of %d writes that arrived were reported as failed: %v", failed.Load(), arrived.Load(), first.Load())
	}
}

// A connection that the server drops while it is made is not a write that may have run: nothing was sent.
func TestAWriteThatFoundNoConnectionWasNotRun(t *testing.T) {
	l := newLab(t, 0, 0)
	l.mu.Lock()
	l.dropAll = true
	l.mu.Unlock()
	c := l.client()
	err := c.post(context.Background(), TaskWrite, "/nodes/a/qemu/1/status/start", nil, nil)
	if err == nil || !WriteNotRun(err) || IsBusy(err) {
		t.Fatalf("%v, not run %v", err, WriteNotRun(err))
	}
	if l.byPath["POST /api2/json/nodes/a/qemu/1/status/start"] != 0 {
		t.Fatal("the write reached the server")
	}
}

// A burst of 40 connections at once does not make the server drop any: a pool makes at most maxDials at once, so
// of the 30 that this server takes unanswered, no more than 16 are pending.
func TestABurstOfActionsMakesNoMoreThanSixteenConnectionsAtOnce(t *testing.T) {
	l := newLab(t, 5*time.Second, 20*time.Millisecond)
	l.mu.Lock()
	l.pendingMax = 30
	l.mu.Unlock()
	l.handler = func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(50 * time.Millisecond)
		_, _ = io.WriteString(w, `{"data":"UPID:a"}`)
	}
	c := l.client()
	var wg sync.WaitGroup
	var failed atomic.Int32
	for range 40 {
		wg.Go(func() {
			if err := c.post(context.Background(), TaskWrite, "/nodes/a/qemu/1/status/start", nil, nil); err != nil {
				failed.Add(1)
			}
		})
	}
	wg.Wait()
	l.mu.Lock()
	drops := l.drops
	l.mu.Unlock()
	if failed.Load() != 0 || drops != 0 {
		t.Fatalf("%d of 40 actions failed, %d connections dropped", failed.Load(), drops)
	}
}

// A request that waits for a connection stops waiting when it is cancelled.
func TestACancelEndsTheWaitForAConnection(t *testing.T) {
	l := newLab(t, 0, 0)
	c := l.client()
	for range maxDials {
		c.shared.pool.dials <- struct{}{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := c.get(ctx, "/cluster/tasks", nil, nil)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
}

// A storage's content comes in any order from the server and is the same entry each time.
func TestAStoragesContentHasOneOrder(t *testing.T) {
	l := newLab(t, 0, 0)
	var order atomic.Int32
	l.handler = func(w http.ResponseWriter, r *http.Request) {
		content := []string{"iso,vztmpl,backup", "backup,iso,vztmpl", "vztmpl,backup,iso"}[order.Add(1)%3]
		_, _ = io.WriteString(w, `{"data":[{"id":"storage/a/s","type":"storage","storage":"s","node":"a","content":"`+content+`","shared":0}]}`)
	}
	c := l.client()
	var first json.RawMessage
	for range 3 {
		c.shared.resources.invalidate()
		got, err := c.RecentClusterResources(context.Background(), ResourceTypeStorage)
		if err != nil || len(got) != 1 {
			t.Fatal(got, err)
		}
		if first == nil {
			first = got[0].Raw
		} else if string(first) != string(got[0].Raw) {
			t.Fatalf("%s\n%s", first, got[0].Raw)
		}
	}
	if !strings.Contains(string(first), `"content":"backup,iso,vztmpl"`) {
		t.Fatalf("%s", first)
	}
}

// A server that accepts the connection and never answers the handshake holds a dial slot only for the handshake
// limit: after it, healthy requests are served again.
func TestSilentServersDoNotBlockThePoolForEver(t *testing.T) {
	old := handshakeTimeout
	handshakeTimeout = 300 * time.Millisecond
	t.Cleanup(func() { handshakeTimeout = old })
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sl := &stallLn{Listener: ln, n: maxDials}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, `{"data":[]}`) }))
	srv.Listener = sl
	srv.StartTLS()
	defer func() {
		sl.mu.Lock()
		for _, c := range sl.held {
			_ = c.Close()
		}
		sl.mu.Unlock()
		srv.Close()
	}()
	c, err := NewClient(Cluster{ID: "c", URL: srv.URL, TokenID: "root@pam!t", TokenSecret: "silent", InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []error
	for i := range maxDials { // each dial hangs and times out; half of the requests are writes
		wg.Go(func() {
			var err error
			if i%2 == 0 {
				err = c.get(forAction(context.Background()), "/x", nil, nil)
			} else {
				err = c.post(context.Background(), TaskWrite, "/nodes/a/qemu/1/status/start", nil, nil)
			}
			mu.Lock()
			errs = append(errs, err)
			mu.Unlock()
			if i%2 == 1 && !WriteNotRun(err) {
				t.Errorf("a write that found no connection: %v", err)
			}
		})
	}
	wg.Wait()
	for _, err := range errs {
		outcome, class, _ := ClassifyError(err)
		if err == nil || !strings.Contains(err.Error(), "did not answer the TLS handshake within 300ms") || outcome != "failure" || class != "network" {
			t.Fatalf("%v: %s, %s", err, outcome, class)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.get(forAction(ctx), "/x", nil, nil); err != nil {
		t.Fatalf("a healthy request after the silent dials ended: %v", err)
	}
}

// A server that accepts TCP and never answers the TLS handshake, for the first n connections.
type stallLn struct {
	net.Listener
	n    int
	seen atomic.Int32
	mu   sync.Mutex
	held []net.Conn
}

func (l *stallLn) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if int(l.seen.Add(1)) <= l.n {
			l.mu.Lock()
			l.held = append(l.held, c)
			l.mu.Unlock()
			continue
		}
		return c, nil
	}
}

// Sorting a storage's content changes the bytes of that value and nothing else of the entry.
func TestSortingContentLeavesTheRestOfTheEntryAlone(t *testing.T) {
	const rest = `"maxdisk":12345678901234567890,"name":"<b>&x</b>","disk":1.5e3 , "a" : "\u00e9"`
	for _, tc := range []struct{ in, want string }{
		{`{"id":"s","type":"storage",` + rest + `,"content":"vztmpl,iso,backup"}`, `{"id":"s","type":"storage",` + rest + `,"content":"backup,iso,vztmpl"}`},
		{`{"content": "b,a" ,"id":"s"}`, `{"content": "a,b" ,"id":"s"}`},
		{`{"content":"a,b","id":"s"}`, `{"content":"a,b","id":"s"}`},
		{`{"content":5,"id":"s"}`, `{"content":5,"id":"s"}`},
		{`{"id":"s"}`, `{"id":"s"}`},
	} {
		if got := string(sortedContent(json.RawMessage(tc.in))); got != tc.want {
			t.Errorf("\n got %s\nwant %s", got, tc.want)
		}
	}
}
