package nodeaccess

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/nodebroker"
)

// uploadNode is a node whose broker takes `upload` to start, as the library's Brokers do over a slow link: one start
// for all callers, ended when its last waiting caller leaves, with the bytes that arrived in Status. After
// `failing` failed starts it waits for Retry, as the library does after two failed uploads.
type uploadNode struct {
	mu       sync.Mutex
	upload   time.Duration
	total    int64
	failing  int
	start    *fakeStart
	ready    bool
	failure  error
	retryAt  time.Time
	waits    bool
	starts   int
	canceled int
	failed   int
	streak   int
}

type fakeStart struct {
	begun   time.Time
	cancel  context.CancelFunc
	done    chan struct{}
	waiters int
	// canceled: every caller of this start left, so it ends for nobody, as the library's start does; a new caller
	// waits until it has wound down and starts again.
	canceled bool
	err      error
}

var errLink = errors.New("the link stalled")

func (n *uploadNode) Acquire(ctx context.Context, _ string) (*nodebroker.Lease, error) {
	n.mu.Lock()
	for {
		if n.ready {
			n.mu.Unlock()
			return nil, nil
		}
		if n.failure != nil && (n.waits || time.Now().Before(n.retryAt)) {
			err := n.failure
			n.mu.Unlock()
			return nil, err
		}
		f := n.start
		if f != nil && f.canceled {
			n.mu.Unlock()
			<-f.done
			n.mu.Lock()
			continue
		}
		if f == nil {
			f = n.begin()
		}
		f.waiters++
		n.mu.Unlock()
		select {
		case <-f.done:
		case <-ctx.Done():
		}
		n.mu.Lock()
		f.waiters--
		select {
		case <-f.done:
			if f.err != nil {
				n.mu.Unlock()
				return nil, f.err
			}
			continue
		default:
		}
		if f.waiters == 0 {
			f.cancel()
			f.canceled = true
			n.canceled++
		}
		n.mu.Unlock()
		return nil, ctx.Err()
	}
}

// begin starts the upload; the caller holds n.mu.
func (n *uploadNode) begin() *fakeStart {
	ctx, cancel := context.WithCancel(context.Background())
	f := &fakeStart{begun: time.Now(), cancel: cancel, done: make(chan struct{})}
	n.start = f
	n.starts++
	go func() {
		timer := time.NewTimer(n.upload)
		defer timer.Stop()
		var err error
		select {
		case <-timer.C:
		case <-ctx.Done():
			err = ctx.Err()
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		n.start = nil
		switch {
		case err != nil:
			f.err = err
		case n.failed < n.failing:
			n.failed++
			f.err, n.failure = errLink, errLink
			n.streak++
			n.retryAt, n.waits = time.Now().Add(5*time.Second), n.streak >= 2
		default:
			n.ready = true
		}
		close(f.done)
	}()
	return f
}

func (n *uploadNode) Status(string) nodebroker.Status {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch {
	case n.ready:
		return nodebroker.Status{State: nodebroker.Ready}
	case n.start != nil:
		sent := int64(float64(n.total) * float64(time.Since(n.start.begun)) / float64(n.upload))
		return nodebroker.Status{State: nodebroker.Starting, Phase: nodebroker.PhaseUploading, BytesSent: min(sent, n.total), BytesTotal: n.total}
	}
	return nodebroker.Status{State: nodebroker.Idle}
}

func (n *uploadNode) Retry(string) {
	n.mu.Lock()
	n.failure, n.waits, n.streak = nil, false, 0
	n.mu.Unlock()
}

func (n *uploadNode) counts() (starts, canceled int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.starts, n.canceled
}

// ask is one poll of a page: an action that waits for the broker.
func ask(s *starter) error {
	lease, err := s.acquire(context.Background(), "pve1")
	if err == nil && lease != nil {
		lease.Release()
	}
	return err
}

func newNode(upload time.Duration) *uploadNode {
	return &uploadNode{upload: upload, total: 6_200_000}
}

// A page polls every 2 s. Over a slow link the upload takes minutes, to the 15 of the library's own limit; no
// single action waits that long, and the page's own waits are over after seconds. The start must go on and end
// in a running broker, and be one start.
func TestAnUploadOfMinutesGoesOnWhilePagesAsk(t *testing.T) {
	for _, upload := range []time.Duration{100 * time.Second, 14 * time.Minute} {
		t.Run(upload.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				node := newNode(upload)
				life, stop := context.WithCancel(context.Background())
				defer stop()
				s := newStarter(node, life, StartWait, ViewGrace)
				began := time.Now()
				var last int64
				asked := 0
				for {
					err := ask(s)
					if err == nil {
						break
					}
					if !errors.Is(err, ErrStarting) {
						t.Fatalf("after %v: %v", time.Since(began), err)
					}
					asked++
					if got := node.Status("pve1").BytesSent; got < last {
						t.Fatalf("progress went back: %d after %d", got, last)
					} else {
						last = got
					}
					time.Sleep(2 * time.Second)
				}
				if took := time.Since(began); took < upload || took > upload+StartWait+2*time.Second {
					t.Fatalf("the broker was there after %v, the upload takes %v", took, upload)
				}
				if starts, canceled := node.counts(); starts != 1 || canceled != 0 {
					t.Fatalf("%d starts, %d ended early, want one start that ran to its end", starts, canceled)
				}
				if last == 0 || asked < int(upload/(StartWait+2*time.Second)) {
					t.Fatalf("the page saw %d bytes in %d asks", last, asked)
				}
			})
		})
	}
}

// A person who looks away for a moment, less than the grace, finds the upload where it was.
func TestAPageThatLeavesForAMomentKeepsTheUpload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node := newNode(10 * time.Minute)
		life, stop := context.WithCancel(context.Background())
		defer stop()
		s := newStarter(node, life, StartWait, ViewGrace)
		if err := ask(s); !errors.Is(err, ErrStarting) {
			t.Fatal(err)
		}
		before := node.Status("pve1").BytesSent
		time.Sleep(ViewGrace - StartWait - time.Second)
		if err := ask(s); !errors.Is(err, ErrStarting) {
			t.Fatal(err)
		}
		if after := node.Status("pve1").BytesSent; after <= before {
			t.Fatalf("%d bytes after the absence, %d before", after, before)
		}
		if starts, canceled := node.counts(); starts != 1 || canceled != 0 {
			t.Fatalf("%d starts, %d ended early", starts, canceled)
		}
	})
}

// A page that is closed for good does not leave the upload running to its end: after the grace nobody wants it.
func TestAnUploadNobodyAsksForAnyMoreEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node := newNode(10 * time.Minute)
		life, stop := context.WithCancel(context.Background())
		defer stop()
		s := newStarter(node, life, StartWait, ViewGrace)
		if err := ask(s); !errors.Is(err, ErrStarting) {
			t.Fatal(err)
		}
		time.Sleep(ViewGrace + time.Second)
		synctest.Wait()
		if starts, canceled := node.counts(); starts != 1 || canceled != 1 {
			t.Fatalf("%d starts, %d ended early; want the one start ended", starts, canceled)
		}
		// A person who comes back starts it again.
		if err := ask(s); !errors.Is(err, ErrStarting) {
			t.Fatal(err)
		}
		if starts, _ := node.counts(); starts != 2 {
			t.Fatalf("%d starts after the person came back", starts)
		}
	})
}

// A person's cancel ends the upload at once, also when a page waits for it, and nothing starts it again before Retry.
func TestACancelByAPersonEndsTheUploadAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node := newNode(10 * time.Minute)
		life, stop := context.WithCancel(context.Background())
		defer stop()
		s := newStarter(node, life, StartWait, ViewGrace)
		if err := ask(s); !errors.Is(err, ErrStarting) {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		waiting := make(chan error, 1)
		go func() { waiting <- ask(s) }()
		synctest.Wait()
		cancelled := time.Now()
		s.cancel("pve1")
		synctest.Wait()
		if err := <-waiting; !errors.Is(err, ErrCanceled) {
			t.Fatalf("the waiting page got %v", err)
		}
		if time.Since(cancelled) != 0 {
			t.Fatalf("the upload ended %v after the cancel", time.Since(cancelled))
		}
		if starts, canceled := node.counts(); starts != 1 || canceled != 1 {
			t.Fatalf("%d starts, %d ended early", starts, canceled)
		}
		if s.stopped("pve1") == "" {
			t.Fatal("not shown as canceled")
		}
		for range 100 {
			if err := ask(s); !errors.Is(err, ErrCanceled) {
				t.Fatalf("a page asked again after the cancel: %v", err)
			}
			time.Sleep(2 * time.Second)
		}
		if starts, _ := node.counts(); starts != 1 {
			t.Fatalf("a page started the upload again after the cancel: %d starts", starts)
		}
		s.retry("pve1")
		if err := ask(s); !errors.Is(err, ErrStarting) {
			t.Fatalf("after Retry: %v", err)
		}
		if starts, _ := node.counts(); starts != 2 || (s.stopped("pve1") != "") {
			t.Fatalf("%d starts after Retry, canceled=%v", starts, (s.stopped("pve1") != ""))
		}
	})
}

// When the connection to the cluster stops, the upload stops with it.
func TestStoppingTheConnectionEndsTheUpload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node := newNode(10 * time.Minute)
		life, stop := context.WithCancel(context.Background())
		s := newStarter(node, life, StartWait, ViewGrace)
		if err := ask(s); !errors.Is(err, ErrStarting) {
			t.Fatal(err)
		}
		stop()
		synctest.Wait()
		if _, canceled := node.counts(); canceled != 1 {
			t.Fatalf("the upload went on after the connection stopped: %d ended", canceled)
		}
	})
}

// After two failed uploads the node waits for the person: pages that ask for ten minutes start nothing, and the
// failure they get is the library's own. Retry starts the third.
func TestTwoFailedUploadsThenRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node := newNode(100 * time.Second)
		node.failing = 2
		life, stop := context.WithCancel(context.Background())
		defer stop()
		s := newStarter(node, life, StartWait, ViewGrace)
		for range 330 {
			err := ask(s)
			if err != nil && !errors.Is(err, ErrStarting) && !errors.Is(err, errLink) {
				t.Fatal(err)
			}
			time.Sleep(2 * time.Second)
		}
		if err := ask(s); !errors.Is(err, errLink) {
			t.Fatalf("a page got %v while the node waits for the person", err)
		}
		if starts, _ := node.counts(); starts != 2 {
			t.Fatalf("%d uploads in eleven minutes of asking, want the 2 that failed", starts)
		}
		s.retry("pve1")
		if err := ask(s); !errors.Is(err, ErrStarting) {
			t.Fatalf("after Retry: %v", err)
		}
		time.Sleep(100 * time.Second)
		if err := ask(s); err != nil {
			t.Fatalf("the third upload: %v", err)
		}
		if starts, _ := node.counts(); starts != 3 {
			t.Fatalf("%d uploads", starts)
		}
	})
}

// A removal that fails leaves the node as it was: a node that nobody stopped is not stopped, and every page can
// start it. A removal that works keeps it stopped, as removed, until Retry. A Retry during a removal waits for it.
func TestOnlyARemovalThatWorkedKeepsTheNodeStopped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node := newNode(100 * time.Second)
		life, stop := context.WithCancel(context.Background())
		defer stop()
		s := newStarter(node, life, StartWait, ViewGrace)
		if err := ask(s); !errors.Is(err, ErrStarting) {
			t.Fatal(err)
		}
		failure := errors.New("node unreachable")
		if err := s.remove("pve1", func() (Outcome, error) { return NotRemoved, failure }); err != failure {
			t.Fatal(err)
		}
		if s.stopped("pve1") != "" {
			t.Fatalf("a failed removal left the node %q", s.stopped("pve1"))
		}
		if err := ask(s); !errors.Is(err, ErrStarting) {
			t.Fatalf("a page after a failed removal got %v", err)
		}
		// A node that a person had stopped stays stopped, for the reason it had.
		s.cancel("pve1")
		if err := s.remove("pve1", func() (Outcome, error) { return NotRemoved, failure }); err != failure {
			t.Fatal(err)
		}
		if s.stopped("pve1") != StopCanceled {
			t.Fatalf("after a failed removal of a canceled node: %q", s.stopped("pve1"))
		}
		s.retry("pve1")

		release := make(chan struct{})
		removed := make(chan error, 1)
		go func() { removed <- s.remove("pve1", func() (Outcome, error) { <-release; return Removed, nil }) }()
		synctest.Wait()
		if s.stopped("pve1") != StopRemoving {
			t.Fatalf("during the removal: %q", s.stopped("pve1"))
		}
		if err := ask(s); !errors.Is(err, ErrCanceled) {
			t.Fatalf("a page during the removal got %v", err)
		}
		retried := make(chan struct{})
		go func() { s.retry("pve1"); close(retried) }()
		synctest.Wait()
		select {
		case <-retried:
			t.Fatal("Retry did not wait for the removal")
		default:
		}
		close(release)
		if err := <-removed; err != nil {
			t.Fatal(err)
		}
		<-retried
		if s.stopped("pve1") != "" {
			t.Fatalf("Retry after the removal left %q", s.stopped("pve1"))
		}
		if err := s.remove("pve1", func() (Outcome, error) { return Removed, nil }); err != nil {
			t.Fatal(err)
		}
		if s.stopped("pve1") != StopRemoved {
			t.Fatalf("after a removal that worked: %q", s.stopped("pve1"))
		}
		if err := ask(s); !errors.Is(err, ErrCanceled) {
			t.Fatalf("a page after the removal got %v", err)
		}
	})
}

// The grace counts from the end of the last ask, which can take StartWait: a person away for just under the grace
// since they last were there does not lose the upload.
func TestTheGraceCountsFromTheEndOfTheLastAsk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node := newNode(10 * time.Minute)
		life, stop := context.WithCancel(context.Background())
		defer stop()
		s := newStarter(node, life, StartWait, ViewGrace)
		if err := ask(s); !errors.Is(err, ErrStarting) {
			t.Fatal(err)
		}
		time.Sleep(ViewGrace - time.Second)
		synctest.Wait()
		if _, canceled := node.counts(); canceled != 0 {
			t.Fatal("the upload ended before the grace since the end of the ask")
		}
	})
}

// A cancel, a retry and a removal of a node that no page has asked for make no record, and a name that is no node
// of the cluster is forgotten.
func TestNamesThatAreNoNodesLeaveNoRecord(t *testing.T) {
	life, stop := context.WithCancel(context.Background())
	defer stop()
	s := newStarter(newNode(time.Second), life, StartWait, ViewGrace)
	s.cancel("nope")
	s.retry("nope")
	if len(s.nodes) != 0 {
		t.Fatalf("%d records", len(s.nodes))
	}
}

// Closing the connection's access ends the starts it holds.
func TestClosingTheAccessEndsItsStarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := mustNew(t)
		node := newNode(10 * time.Minute)
		a.starts.src = node
		if _, err := a.AcquireBroker(context.Background(), "pve1"); !errors.Is(err, ErrStarting) {
			t.Fatal(err)
		}
		a.Close()
		synctest.Wait()
		if _, canceled := node.counts(); canceled != 1 {
			t.Fatalf("the upload went on after Close: %d ended", canceled)
		}
	})
}

// A second removal while one runs is refused and changes nothing: the state belongs to the one that runs.
func TestASecondRemovalIsRefusedWhileOneRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node := newNode(time.Second)
		life, stop := context.WithCancel(context.Background())
		defer stop()
		s := newStarter(node, life, StartWait, ViewGrace)
		release := make(chan struct{})
		first := make(chan error, 1)
		go func() { first <- s.remove("pve1", func() (Outcome, error) { <-release; return Removed, nil }) }()
		synctest.Wait()
		ran := false
		if err := s.remove("pve1", func() (Outcome, error) { ran = true; return Removed, nil }); !errors.Is(err, ErrRemovalRunning) || ran {
			t.Fatalf("second removal: %v, ran=%v", err, ran)
		}
		if s.stopped("pve1") != StopRemoving {
			t.Fatalf("the second removal changed the state: %q", s.stopped("pve1"))
		}
		close(release)
		if err := <-first; err != nil {
			t.Fatal(err)
		}
		if s.stopped("pve1") != StopRemoved {
			t.Fatalf("after the first: %q", s.stopped("pve1"))
		}
	})
}

// A cancel ends only a start that is under way. A broker that runs serves other views and is left alone.
func TestACancelNeverStopsARunningBroker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node := newNode(time.Second)
		life, stop := context.WithCancel(context.Background())
		defer stop()
		s := newStarter(node, life, StartWait, ViewGrace)
		if err := ask(s); !errors.Is(err, ErrStarting) && err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Second)
		if err := ask(s); err != nil {
			t.Fatalf("the broker did not start: %v", err)
		}
		s.cancel("pve1")
		if s.stopped("pve1") != "" {
			t.Fatal("a cancel stopped a running broker")
		}
		if err := ask(s); err != nil {
			t.Fatalf("a page after the cancel: %v", err)
		}
	})
}

// A removal that worked but whose check afterwards failed keeps the node stopped, with the state not known, until a
// check answers. It is not a failed removal: the next view must not upload the broker again.
func TestARemovalThatWorkedButWasNotCheckedKeepsTheNodeStopped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node := newNode(time.Second)
		life, stop := context.WithCancel(context.Background())
		defer stop()
		s := newStarter(node, life, StartWait, ViewGrace)
		if err := ask(s); !errors.Is(err, ErrStarting) && err != nil {
			t.Fatal(err)
		}
		noAnswer := errors.New("no answer to the check")
		if err := s.remove("pve1", func() (Outcome, error) { return Removed, noAnswer }); err != noAnswer {
			t.Fatalf("%v", err)
		}
		if s.stopped("pve1") != StopRemovedUnchecked {
			t.Fatalf("%q", s.stopped("pve1"))
		}
		if err := ask(s); !errors.Is(err, ErrCanceled) {
			t.Fatalf("a page after it got %v", err)
		}
		s.checked("pve1")
		if s.stopped("pve1") != StopRemoved {
			t.Fatalf("after a check: %q", s.stopped("pve1"))
		}
	})
}

// The age of an upload counts from the first page that saw it, and starts again after a pause.
func TestTheAgeOfAnUploadCountsFromTheWatcherThatSawItBeforeAnyPage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node := newNode(10 * time.Minute)
		life, stop := context.WithCancel(context.Background())
		defer stop()
		s := newStarter(node, life, StartWait, ViewGrace)
		// The only page asks once and leaves; the watcher goes on, so the age does not depend on later pages.
		if err := ask(s); !errors.Is(err, ErrStarting) {
			t.Fatal(err)
		}
		// The ask waited StartWait, then 20 s went by: the upload began at the start, before the page's wait.
		time.Sleep(20 * time.Second)
		seen := s.uploadSeen("pve1", true)
		if want := StartWait + 20*time.Second; seen.Age < want-watchEvery || seen.Age > want+watchEvery {
			t.Fatalf("after %v: %+v", want, seen)
		}
		if seen := s.uploadSeen("pve1", false); seen != (UploadSeen{}) {
			t.Fatalf("not uploading: %+v", seen)
		}
	})
}

// The watcher does not invent an upload: before the first look there is no age, and a node that was never asked for has none.
func TestThereIsNoAgeWithoutAWatcher(t *testing.T) {
	life, stop := context.WithCancel(context.Background())
	defer stop()
	s := newStarter(newNode(time.Second), life, StartWait, ViewGrace)
	if seen := s.uploadSeen("pve1", true); seen != (UploadSeen{}) {
		t.Fatalf("%+v", seen)
	}
}

// A removal that ran out of time, with the outcome not known, keeps the node stopped, and a check that answers turns it
// into a plain stop: the check cannot tell whether this installation's reference was taken.
func TestARemovalOfUnknownOutcomeKeepsTheNodeStopped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node := newNode(time.Second)
		life, stop := context.WithCancel(context.Background())
		defer stop()
		s := newStarter(node, life, StartWait, ViewGrace)
		if err := ask(s); !errors.Is(err, ErrStarting) && err != nil {
			t.Fatal(err)
		}
		late := errors.New("out of time")
		if err := s.remove("pve1", func() (Outcome, error) { return RemovalUnknown, late }); err != late {
			t.Fatalf("%v", err)
		}
		if s.stopped("pve1") != StopRemovalUnknown {
			t.Fatalf("%q", s.stopped("pve1"))
		}
		if err := ask(s); !errors.Is(err, ErrCanceled) {
			t.Fatalf("a page after it got %v", err)
		}
		s.checked("pve1")
		if s.stopped("pve1") != StopStopped {
			t.Fatalf("after a check: %q", s.stopped("pve1"))
		}
		s.retry("pve1")
		if s.stopped("pve1") != "" {
			t.Fatalf("after Try again: %q", s.stopped("pve1"))
		}
	})
}

// A holder that is leaving, because the last start ended, must not be taken for the holder of the next start: the
// page that begins it would stop waiting after StartWait and the start would end for nobody.
func TestAHolderThatIsLeavingIsNotTrustedForTheNextStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node := newNode(100 * time.Second)
		life, stop := context.WithCancel(context.Background())
		defer stop()
		s := newStarter(node, life, StartWait, ViewGrace)
		// The state a holder leaves while it returns from the end of a start: still marked, its context alive.
		s.mu.Lock()
		h := s.node("pve1")
		h.holding = true
		h.hold = context.Background()
		h.timer = time.AfterFunc(time.Hour, func() {})
		s.mu.Unlock()
		if err := ask(s); !errors.Is(err, ErrStarting) {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Second)
		if err := ask(s); err != nil {
			t.Fatalf("the start ended for nobody when the page stopped waiting: %v", err)
		}
		if starts, canceled := node.counts(); starts != 1 || canceled != 0 {
			t.Fatalf("%d starts, %d ended early", starts, canceled)
		}
	})
}
