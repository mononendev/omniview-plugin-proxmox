package proxmox

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// bulkRun starts n guests at once, as a host does for a selection (one ActionRequest per row): each finds its
// guest, posts the start and waits for its task, which ends at its fifth status read. The link has a round trip of
// 2*oneWay and the poll interval is scaled with it (1 s at 800 ms).
func bulkRun(t *testing.T, n, pendingMax int, oneWay time.Duration) (wall time.Duration, failed, busy, conns int) {
	t.Helper()
	oldPoll := taskPollInterval
	taskPollInterval = oneWay * 2 * 10 / 8 // 1 s at a round trip of 800 ms
	t.Cleanup(func() { taskPollInterval = oldPoll })
	l := newLab(t, 5*time.Second, oneWay)
	l.mu.Lock()
	l.pendingMax = pendingMax // a server that drops connections while that many have sent nothing yet; 0: none
	l.mu.Unlock()
	var mu sync.Mutex
	polls := map[string]int{}
	l.handler = func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			_, _ = io.Copy(io.Discard, r.Body)
			vmid := strings.Split(r.URL.Path, "/")[6]
			_, _ = fmt.Fprintf(w, `{"data":"UPID:a:00000001:00000002:00000003:qmstart:%s:root@pam:"}`, vmid)
		case strings.Contains(r.URL.Path, "/tasks/"):
			mu.Lock()
			polls[r.URL.Path]++
			k := polls[r.URL.Path]
			mu.Unlock()
			if k >= 5 {
				_, _ = io.WriteString(w, `{"data":{"status":"stopped","exitstatus":"OK"}}`)
				return
			}
			_, _ = io.WriteString(w, `{"data":{"status":"running"}}`)
		default:
			var sb strings.Builder
			for i := range n {
				if i > 0 {
					sb.WriteString(",")
				}
				fmt.Fprintf(&sb, `{"id":"qemu/%d","type":"qemu","vmid":%d,"node":"a"}`, i, i)
			}
			_, _ = io.WriteString(w, `{"data":[`+sb.String()+`]}`)
		}
	}
	c := l.client()
	start := time.Now()
	var wg sync.WaitGroup
	var fmu sync.Mutex
	for i := range n {
		wg.Go(func() {
			ctx := context.Background()
			g, err := c.FindGuest(ctx, fmt.Sprintf("qemu/%d", i))
			var upid string
			if err == nil {
				upid, err = c.GuestStatusAction(ctx, g, "start")
			}
			if err == nil {
				err = c.WaitTask(ctx, "a", upid)
			}
			if err != nil {
				fmu.Lock()
				failed++
				if IsBusy(err) {
					busy++
				}
				fmu.Unlock()
			}
		})
	}
	wg.Wait()
	_, conns, _, _ = l.numbers()
	return time.Since(start), failed, busy, conns
}

// Twenty and forty starts at once at a round trip of 80 ms (the numbers of 800 ms with every time divided by ten):
// no action fails with busy because of its siblings, and the run is not slower than a0d9483 was.
func TestManyActionsAtOnce(t *testing.T) {
	for _, tc := range []struct {
		n       int
		pending int
		limit   time.Duration
	}{{20, 0, bulkLimit20}, {40, 0, bulkLimit40}, {40, 30, bulkLimit40}} {
		wall, failed, busy, conns := bulkRun(t, tc.n, tc.pending, 40*time.Millisecond)
		t.Logf("BULK guests=%d (server drops above %d pending) wall=%v failed=%d busy=%d connections=%d (limit %v)", tc.n, tc.pending, wall.Round(10*time.Millisecond), failed, busy, conns, tc.limit)
		if failed != 0 || busy != 0 {
			t.Fatalf("%d guests: %d reads failed, %d with busy", tc.n, failed, busy)
		}
		if !raceEnabled && wall > tc.limit {
			t.Fatalf("%d guests took %v; a0d9483 took about 1 s", tc.n, wall)
		}
	}
}

// a0d9483 and the code with 64 action slots took 0.9 to 1.1 s for 20 and for 40 guests on a quiet machine and up to
// 2.2 s and 3.3 s on a loaded one, a0d9483 with 58 to 181 connections, the code now with 20 to 41; six action
// slots took 2.2 s and 4.2 s. The limits tell that apart from the rest only loosely, as timing on a shared machine
// can; the number of connections and the failures are exact.
const (
	bulkLimit20 = 2 * time.Second
	bulkLimit40 = 3 * time.Second
)

// With every slot of a class taken and given back one by one, a waiter that waits longer than slotWait in all
// does not fail: the class makes progress. Without a network: the pool alone, so that nothing depends on how fast
// the machine is but the 10 to 1 between the time a slot is held and slotWait.
func TestAWaiterDoesNotFailWhileSlotsMakeProgress(t *testing.T) {
	old := slotWait
	slotWait = 400 * time.Millisecond
	t.Cleanup(func() { slotWait = old })
	p := newPool(&tls.Config{})
	var wg sync.WaitGroup
	var failed atomic.Int32
	for range 15 * backgroundSlots { // 15 rounds of 40 ms: the last waits 600 ms, over slotWait
		wg.Go(func() {
			release, err := p.acquire(context.Background(), classBackground)
			if err != nil {
				failed.Add(1)
				return
			}
			time.Sleep(40 * time.Millisecond)
			release()
		})
	}
	wg.Wait()
	if failed.Load() != 0 {
		t.Fatalf("%d of %d waiters failed", failed.Load(), 15*backgroundSlots)
	}
}

// With no slot given back for slotWait, a waiter fails, with what it waited for.
func TestAWaiterFailsWhenNoSlotIsGivenBack(t *testing.T) {
	old := slotWait
	slotWait = 20 * time.Millisecond
	t.Cleanup(func() { slotWait = old })
	p := newPool(&tls.Config{})
	for range backgroundSlots {
		if _, err := p.acquire(context.Background(), classBackground); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.acquire(context.Background(), classBackground); !IsBusy(err) {
		t.Fatalf("%v", err)
	}
}
