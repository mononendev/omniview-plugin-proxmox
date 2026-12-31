package proxmox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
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
// connections that the round opened: three round trips, as on a0d9483, not a new connection on a pool of its own.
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

// A person's action at 0.5, 2, 4 and 6 s after a poll round, at a round trip of 200 ms and of 800 ms: never more
// round trips than a0d9483 (3 while its connection lived, 5 on a new one), and no request meets a connection that
// the server closed. At 800 ms the limit is 3.7 s: a request at 3.5 s reuses the connection, one at 4.2 s does not.
func TestAnActionAtAnyGapNeverCostsMoreThanBefore(t *testing.T) {
	for _, tc := range []struct {
		rtt  time.Duration
		gap  time.Duration
		want int // most round trips
	}{
		{200 * time.Millisecond, 500 * time.Millisecond, 3},
		{200 * time.Millisecond, 2 * time.Second, 3},
		{200 * time.Millisecond, 4 * time.Second, 3},
		{200 * time.Millisecond, 6 * time.Second, 5},
		{800 * time.Millisecond, 3500 * time.Millisecond, 3},
		{800 * time.Millisecond, 4200 * time.Millisecond, 5},
	} {
		t.Run(fmt.Sprint(tc.rtt, "/", tc.gap), func(t *testing.T) {
			slowDial(t, tc.rtt)
			l := newLab(t, 5*time.Second, tc.rtt/2)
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
			t.Logf("ROUNDTRIPS action rtt=%v gap=%v roundtrips=%d stale=%d", tc.rtt, tc.gap, rt1-rt0, l.stale)
			l.mu.Lock()
			stale := l.stale
			l.mu.Unlock()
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

// A server that says how long it keeps an idle connection is believed: with "timeout=3" the connection is reused
// after 1.5 s, which the default of 1 s would not allow.
func TestTheServersKeepAliveHeaderSetsTheLimit(t *testing.T) {
	oldIdle, oldReserve := serverIdle, idleReserve
	serverIdle, idleReserve = time.Second, 100*time.Millisecond
	t.Cleanup(func() { serverIdle, idleReserve = oldIdle, oldReserve })
	for _, header := range []string{"", "timeout=3, max=100"} {
		l := newLab(t, 0, 0)
		l.handler = func(w http.ResponseWriter, r *http.Request) {
			if header != "" {
				w.Header().Set("Keep-Alive", header)
			}
			_, _ = io.WriteString(w, `{"data":[]}`)
		}
		c := l.client()
		for range 2 {
			if _, err := c.ClusterTasks(context.Background()); err != nil {
				t.Fatal(err)
			}
			time.Sleep(1500 * time.Millisecond)
		}
		want := 2
		if header != "" {
			want = 1
		}
		if _, conns, _, _ := l.numbers(); conns != want {
			t.Fatalf("keep-alive %q: %d connections, want %d", header, conns, want)
		}
	}
}

// The transport speaks HTTP/1.1 even to a server that offers HTTP/2: the idle rule is about one request at a time.
func TestTheClientSpeaksHTTP11(t *testing.T) {
	var proto atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proto.Store(int32(r.ProtoMajor))
		_, _ = io.WriteString(w, `{"data":[]}`)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	c, err := NewClient(Cluster{ID: "c", URL: srv.URL, TokenID: "root@pam!t", TokenSecret: "h2", InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.ClusterTasks(context.Background()); err != nil {
		t.Fatal(err)
	}
	if proto.Load() != 1 {
		t.Fatalf("the server saw HTTP/%d", proto.Load())
	}
}

// A Ceph read that finds the API busy ends at once: another node would wait for the same slots.
func TestACephReadStopsAtABusyPool(t *testing.T) {
	old := slotWait
	slotWait = 300 * time.Millisecond
	t.Cleanup(func() { slotWait = old })
	l := newLab(t, 0, 0)
	release := make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	l.handler = func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/disks/list"):
			<-release
		case r.URL.Path == "/api2/json/cluster/resources":
			_, _ = io.WriteString(w, `{"data":[{"id":"node/a","type":"node","node":"a","status":"online"},{"id":"node/b","type":"node","node":"b","status":"online"},{"id":"node/c","type":"node","node":"c","status":"online"}]}`)
		}
	}
	c := l.client()
	var wg sync.WaitGroup
	for range backgroundSlots {
		wg.Go(func() { _ = c.get(context.Background(), "/nodes/x/disks/list", nil, nil) })
	}
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	_, err := c.CephPools(context.Background())
	took := time.Since(start)
	var unavailable *CephUnavailableError
	if !IsBusy(err) || errors.As(err, &unavailable) && len(unavailable.Errs) > 1 || took > 500*time.Millisecond {
		t.Fatalf("after %v: %v; want busy after one wait, not one per node", took, err)
	}
	once.Do(func() { close(release) })
	wg.Wait()
}

func TestCephNoAnswer(t *testing.T) {
	answered := &APIError{StatusCode: 500, Reason: "binary not installed: /usr/bin/ceph-mon", proxmoxBody: true}
	for _, tc := range []struct {
		name string
		errs []error
		want bool
	}{
		{"lost connection", []error{io.ErrUnexpectedEOF}, true},
		{"595 of the proxy", []error{&APIError{StatusCode: 595, Reason: "no route to host", proxmoxBody: true}}, true},
		{"timeout and a node that answered", []error{context.DeadlineExceeded, answered}, false},
		{"a node that answered", []error{answered}, false},
		{"no node online", nil, false},
	} {
		if got := (&CephUnavailableError{Errs: tc.errs}).NoAnswer(); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}
