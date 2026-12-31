package proxmox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// Four reads that never end hold the four slots of the background pool. A write and the reads of an action go
// through their own pool at once; a fifth background read gives up with a text that says why, and does not wait
// for the 30 s of its own time limit.
func TestSlowBackgroundReadsDoNotHoldUpAnAction(t *testing.T) {
	old := slotWait
	slotWait = 200 * time.Millisecond
	t.Cleanup(func() { slotWait = old })
	l := newLab(t, 0, 0)
	release := make(chan struct{})
	l.handler = func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api2/json/hang/") {
			<-release
		}
		if r.URL.Path == "/api2/json/cluster/tasks" {
			_, _ = io.WriteString(w, `{"data":[]}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":{"status":"running"}}`)
	}
	c := l.client()
	var wg sync.WaitGroup
	for i := range backgroundSlots {
		wg.Go(func() { _ = c.get(context.Background(), fmt.Sprint("/hang/", i), nil, new(any)) })
	}
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	if err := c.post(context.Background(), TaskWrite, "/nodes/a/qemu/1/status/start", nil, nil); err != nil {
		t.Fatalf("the write behind four slow reads: %v", err)
	}
	if _, err := c.GuestState(context.Background(), GuestRef{ID: "qemu/1", Node: "a"}); err != nil {
		t.Fatalf("the read of an action behind four slow reads: %v", err)
	}
	if took := time.Since(start); took > 150*time.Millisecond {
		t.Fatalf("the action waited %s", took)
	}
	err := c.get(context.Background(), "/hang/5", nil, new(any))
	var busy *PoolBusyError
	if !errors.As(err, &busy) || !strings.Contains(err.Error(), "no free connection") {
		t.Fatalf("the fifth read: %v; want a PoolBusyError with its reason", err)
	}
	if _, class, _ := ClassifyError(err); class != "busy" {
		t.Fatalf("class %q", class)
	}
	close(release)
	wg.Wait()
	if _, err := c.ClusterTasks(context.Background()); err != nil {
		t.Fatalf("after the slow reads ended: %v", err)
	}
}

// A slow answer is waited for and delivered.
func TestASlowAnswerIsDelivered(t *testing.T) {
	l := newLab(t, 0, 0)
	l.handler = func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(400 * time.Millisecond)
		_, _ = io.WriteString(w, `{"data":[]}`)
	}
	if _, err := l.client().ClusterTasks(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// Open consoles are not the pool's: five of them stream while the API goes on.
func TestOpenConsolesDoNotBlockThePlugin(t *testing.T) {
	l := newLab(t, 0, 0)
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	l.handler = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stream" {
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-stop
			return
		}
		_, _ = io.WriteString(w, `{"data":[]}`)
	}
	c := l.client()
	ws := c.websocketHTTPClient()
	for range 5 {
		resp, err := ws.Get(l.url + "/stream")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
	}
	done := make(chan error, 1)
	go func() { _, err := c.ClusterTasks(context.Background()); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("five open consoles blocked an API read")
	}
}

func TestClientsOfOneIdentityShareAPoolAndTheLastOneClosesIt(t *testing.T) {
	cluster := Cluster{ID: "c", URL: "https://127.0.0.1:1", TokenID: "root@pam!t", TokenSecret: "registry-secret"}
	key := keyOf(cluster, nil)
	a, err := NewClient(cluster)
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewClient(cluster)
	if err != nil {
		t.Fatal(err)
	}
	if a.shared != b.shared {
		t.Fatal("two clients of one identity have two pools")
	}
	other := cluster
	other.TokenSecret = "another"
	c, err := NewClient(other)
	if err != nil {
		t.Fatal(err)
	}
	if c.shared == a.shared {
		t.Fatal("another token shares the pool and the reads of the first")
	}
	c.Close()
	a.Close()
	a.Close() // a second Close gives nothing back again
	registry.Lock()
	_, held := registry.m[key]
	registry.Unlock()
	if !held {
		t.Fatal("the pool was closed while a client holds it")
	}
	b.Close()
	registry.Lock()
	_, held = registry.m[key]
	_, heldOther := registry.m[keyOf(other, nil)]
	registry.Unlock()
	if held || heldOther {
		t.Fatal("a pool without clients is still registered")
	}
	if strings.Contains(fmt.Sprintf("%v %x", key, key), "registry-secret") {
		t.Fatal("the key shows the token")
	}
}

// A client that fails to build holds no pool; one that is dropped without Close gives its share back.
func TestNoReferenceLeaksFromAFailedOrForgottenClient(t *testing.T) {
	bad := Cluster{ID: "c", URL: "https://127.0.0.1:1", TokenID: "root@pam!t", TokenSecret: "leak-check", CAFile: filepathMissing}
	if _, err := NewClient(bad); err == nil {
		t.Fatal("a missing CA file built a client")
	}
	registry.Lock()
	_, held := registry.m[keyOf(bad, nil)]
	registry.Unlock()
	if held {
		t.Fatal("a failed client holds a pool")
	}

	ok := Cluster{ID: "c", URL: "https://127.0.0.1:1", TokenID: "root@pam!t", TokenSecret: "forgotten"}
	func() {
		if _, err := NewClient(ok); err != nil {
			t.Fatal(err)
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		registry.Lock()
		_, held = registry.m[keyOf(ok, nil)]
		registry.Unlock()
		if !held {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("a client that nobody holds kept its pool")
}

const filepathMissing = "/nonexistent/ca.pem"

// A token or CA that changes in the cluster file replaces the client of a connection and closes the old pool.
func TestAChangedTokenReplacesThePool(t *testing.T) {
	l := newLab(t, 0, 0)
	cluster := Cluster{ID: "c", URL: l.url, TokenID: "root@pam!t", TokenSecret: "old-token", InsecureSkipVerify: true}
	old, err := NewClient(cluster)
	if err != nil {
		t.Fatal(err)
	}
	cluster.TokenSecret = "new-token"
	fresh, err := NewClient(cluster)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	old.Close()
	registry.Lock()
	_, oldHeld := registry.m[old.shared.key]
	registry.Unlock()
	if oldHeld || old.shared == fresh.shared {
		t.Fatal("the pool of the old token is still in use")
	}
}
