package nodeaccess

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/nodebroker"
	"github.com/omniviewdev/systems-broker/pkg/sshaccess"
)

// A start of a node's broker can take minutes: over a slow link the upload alone is 100 s, and the library
// lets it run to 15 min while bytes arrive. The library ends a start when the last caller that waits for it
// leaves, and a page's action is short and ends when the person looks away. So a page never waits for the
// whole start: it asks, waits a few seconds, and reads the progress from Status. The start itself is held by
// the plugin until it ends, the person cancels it, or no page has asked for the node for a while.
const (
	// StartWait is how long one page action waits for a start before it answers with the progress.
	StartWait = 3 * time.Second
	// ViewGrace is how long a start goes on when no page asks for the node any more: a person who leaves the
	// page for a moment keeps the upload; one who closed it for good does not leave it running to its end.
	// A page that waits for a start keeps asking, also while its window is hidden.
	ViewGrace = 3 * time.Minute
)

// ErrStarting is Acquire's answer when the broker is not running yet and its start goes on: Status has the
// phase and the bytes.
var ErrStarting = errors.New("the broker is starting")

// ErrCanceled is Acquire's answer after a person canceled the start of a node's broker, until Retry.
var ErrCanceled = errors.New("the start of the broker was canceled")

// StopReason is why a person's action keeps a node's broker stopped.
type StopReason string

const (
	// StopCanceled: the person canceled the start.
	StopCanceled StopReason = "canceled"
	// StopRemoving: a removal from the node is running.
	StopRemoving StopReason = "removing"
	// StopRemoved: the person removed the broker from the node.
	StopRemoved StopReason = "removed"
	// StopRemovedUnchecked: the removal worked, but the check after it got no answer, so what the node keeps is not
	// known until the next check.
	StopRemovedUnchecked StopReason = "removed_unchecked"
	// StopRemovalUnknown: the removal ran out of time, and it is not known if the copy was removed.
	StopRemovalUnknown StopReason = "removal_unknown"
	// StopStopped: stopped at the person's request, after a removal whose outcome a later check did not settle.
	StopStopped StopReason = "stopped"
)

// Outcome is what a removal knows of itself when it ends with an error.
type Outcome int

const (
	// NotRemoved: the removal failed, and nothing changed.
	NotRemoved Outcome = iota
	// Removed: the removal itself worked; the error is of the check after it.
	Removed
	// RemovalUnknown: the time ran out, and it is not known if the copy was removed.
	RemovalUnknown
)

// ErrRemovalRunning is the answer to a removal that is asked while another one runs on the node.
var ErrRemovalRunning = errors.New("a removal is already running on this node")

// source is the part of the library's Brokers that the starter uses; tests give a node that uploads in fake time.
type source interface {
	Acquire(ctx context.Context, node string) (*nodebroker.Lease, error)
	Status(node string) nodebroker.Status
	Retry(node string)
}

// starter holds the starts of one cluster's brokers.
type starter struct {
	src   source
	life  context.Context
	wait  time.Duration
	grace time.Duration

	mu    sync.Mutex
	nodes map[string]*held
}

// held is what the starter knows of one node.
type held struct {
	// person ends everything that waits for a start of the node; a new one is made after Cancel and Retry.
	person context.Context
	cancel context.CancelFunc
	// stopped: a person canceled or removed the broker; nothing starts it again before Retry. reason says which.
	stopped bool
	reason  StopReason
	// removing is closed when the removal that is running ends; Retry waits for it.
	removing chan struct{}
	// uploadSince is when the watcher of the start first saw it upload; zero when it does not.
	uploadSince time.Time
	// holding: a goroutine waits for the start, so that a page that leaves does not end it.
	holding bool
	hold    context.Context
	timer   *time.Timer
}

func newStarter(src source, life context.Context, wait, grace time.Duration) *starter {
	return &starter{src: src, life: life, wait: wait, grace: grace, nodes: map[string]*held{}}
}

// node returns the record of name; the caller holds s.mu.
func (s *starter) node(name string) *held {
	h := s.nodes[name]
	if h == nil {
		h = &held{}
		h.person, h.cancel = context.WithCancel(s.life)
		s.nodes[name] = h
	}
	return h
}

// acquire gives a lease on node's broker. When the broker does not run, it starts, and the start is held for the
// node until it ends, however many pages come and go; the page waits at most s.wait for it.
func (s *starter) acquire(ctx context.Context, node string) (*nodebroker.Lease, error) {
	s.mu.Lock()
	h := s.node(node)
	if h.stopped {
		s.mu.Unlock()
		return nil, ErrCanceled
	}
	s.hold(h, node)
	person := h.person
	s.mu.Unlock()

	waitCtx, cancel := context.WithTimeout(ctx, s.wait)
	defer cancel()
	// A cancel by the person ends the wait too, so that the start loses its last waiter at once.
	defer context.AfterFunc(person, cancel)()
	lease, err := s.src.Acquire(waitCtx, node)
	s.touch(node)
	if failure, ok := errors.AsType[*sshaccess.Error](err); ok && (failure.Class == sshaccess.ClassUnknownNode || failure.Class == sshaccess.ClassInvalidNode) {
		s.forget(node)
	}
	if err != nil && ctx.Err() == nil && person.Err() == nil && errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
		return nil, ErrStarting
	}
	if err != nil && ctx.Err() == nil && person.Err() != nil {
		return nil, ErrCanceled
	}
	return lease, err
}

// forget drops the record of a name that is no node of the cluster, so that a request cannot fill the map.
func (s *starter) forget(node string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := s.nodes[node]; h != nil && !h.stopped {
		h.cancel()
		delete(s.nodes, node)
	}
}

// touch renews the grace at the end of a page's ask, so that it counts from the last moment someone was there.
func (s *starter) touch(node string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := s.nodes[node]; h != nil && h.holding && h.hold.Err() == nil {
		h.timer.Reset(s.grace)
	}
}

// hold makes sure that a goroutine waits for the start of node, and that the page's ask renews its time. The
// caller holds s.mu.
func (s *starter) hold(h *held, node string) {
	// A holder is trusted only while the start it waits for is under way. Before that a holder may be one that has just
	// got the end of the last start and is leaving; relying on it would leave the new start with no waiter once the
	// page that began it stops waiting, and the start would end for nobody. A second holder is harmless.
	if h.holding && h.hold.Err() == nil && s.src.Status(node).State == nodebroker.Starting {
		h.timer.Reset(s.grace)
		return
	}
	if s.src.Status(node).State == nodebroker.Ready {
		return
	}
	ctx, release := context.WithCancel(h.person)
	h.holding, h.hold = true, ctx
	timer := time.AfterFunc(s.grace, release)
	h.timer = timer
	go s.watch(ctx, node)
	go func() {
		lease, err := s.src.Acquire(ctx, node)
		if err == nil && lease != nil {
			// The broker runs; it closes after its idle timeout unless a page leases it. Nothing waits for it here.
			lease.Release()
		}
		timer.Stop()
		release()
		s.mu.Lock()
		if h.timer == timer {
			h.holding = false
		}
		s.mu.Unlock()
	}()
}

// cancel ends the start of node at once, and every wait for it. The broker is not started again before retry. It
// ends only a start that is under way: a broker that runs serves other views, which must not go dark, and a node that
// no page has asked for has no start and gets no record from a name that only a request gave.
func (s *starter) cancel(node string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.nodes[node]
	if h == nil || h.stopped || s.src.Status(node).State != nodebroker.Starting {
		return
	}
	h.stopped, h.reason = true, StopCanceled
	h.cancel()
}

// remove runs removal, which deletes the broker from node, with the node stopped: a start would upload it again at
// once. removal says what is known when it fails: that the removal itself worked and only the check after it failed,
// or that the time ran out. A removal that worked keeps the node stopped, as removed, or as removed with an unknown
// state when the check failed, and one of unknown outcome keeps it stopped too; one that failed puts the state back as it was before. A second removal while one runs is refused with ErrRemovalRunning. A retry during the removal waits for its end.
func (s *starter) remove(node string, removal func() (Outcome, error)) error {
	s.mu.Lock()
	h := s.nodes[node]
	if h == nil {
		h = s.node(node)
	}
	if h.removing != nil {
		s.mu.Unlock()
		return ErrRemovalRunning
	}
	was, wasReason := h.stopped, h.reason
	done := make(chan struct{})
	h.removing = done
	if !was {
		h.stopped = true
	}
	h.reason = StopRemoving
	h.cancel()
	s.mu.Unlock()

	outcome, err := removal()

	s.mu.Lock()
	defer s.mu.Unlock()
	h.removing = nil
	close(done)
	switch {
	case err == nil:
		h.stopped, h.reason = true, StopRemoved
	case outcome == Removed:
		h.stopped, h.reason = true, StopRemovedUnchecked
	case outcome == RemovalUnknown:
		h.stopped, h.reason = true, StopRemovalUnknown
	case was:
		h.reason = wasReason
	default:
		h.stopped, h.reason = false, ""
		h.person, h.cancel = context.WithCancel(s.life)
	}
	return err
}

// retry lets the node start again after a cancel, a removal and a failure. During a removal it waits for it.
func (s *starter) retry(node string) {
	s.mu.Lock()
	h := s.nodes[node]
	var wait chan struct{}
	if h != nil {
		wait = h.removing
	}
	s.mu.Unlock()
	if wait != nil {
		<-wait
	}
	s.mu.Lock()
	if h != nil && h.stopped && h.removing == nil {
		h.stopped, h.reason = false, ""
		h.person, h.cancel = context.WithCancel(s.life)
	}
	s.mu.Unlock()
	s.src.Retry(node)
}

// checked says that the node answered a check, which ends the unknown state of a removal.
func (s *starter) checked(node string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.nodes[node]
	switch {
	case h == nil:
	case h.reason == StopRemovedUnchecked:
		h.reason = StopRemoved
	case h.reason == StopRemovalUnknown:
		// The check shows what the node keeps, but not whether this installation's reference was taken.
		h.reason = StopStopped
	}
}

// stopped says why a person keeps the node's broker stopped, or "" when nobody does.
func (s *starter) stopped(node string) StopReason {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := s.nodes[node]; h != nil && h.stopped {
		return h.reason
	}
	return ""
}

// UploadSeen is how long a start has been uploading: since the plugin's own watcher of the start first saw the upload
// phase, which the library gives no time for. It is seen up to watchEvery late, so the age is up to that short, and the
// rate of the upload (all bytes that arrived over this age) up to that much too high, which shows a time left that
// much too short at worst. Zero when the start does not upload now.
type UploadSeen struct {
	Age time.Duration
}

// watchEvery is how often the watcher of a start looks at its phase.
const watchEvery = 500 * time.Millisecond

// watch looks at node's start while it is held, and notes when its upload begins, whether or not a page is open.
func (s *starter) watch(ctx context.Context, node string) {
	tick := time.NewTicker(watchEvery)
	defer tick.Stop()
	for {
		status := s.src.Status(node)
		uploading := status.State == nodebroker.Starting && status.Phase == nodebroker.PhaseUploading
		s.mu.Lock()
		if h := s.nodes[node]; h != nil {
			switch {
			case !uploading:
				h.uploadSince = time.Time{}
			case h.uploadSince.IsZero():
				h.uploadSince = time.Now()
			}
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// uploadSeen is how long node's upload has been seen, or zero when it is not uploading now or the watcher has not
// seen it yet.
func (s *starter) uploadSeen(node string, uploading bool) UploadSeen {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.nodes[node]
	if h == nil || !uploading || h.uploadSince.IsZero() {
		return UploadSeen{}
	}
	return UploadSeen{Age: time.Since(h.uploadSince)}
}
