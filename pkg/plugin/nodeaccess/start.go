package nodeaccess

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/nodebroker"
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
	// stopped: a person canceled; nothing starts the broker again before Retry.
	stopped bool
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
	if err != nil && ctx.Err() == nil && person.Err() == nil && errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
		return nil, ErrStarting
	}
	if err != nil && ctx.Err() == nil && person.Err() != nil {
		return nil, ErrCanceled
	}
	return lease, err
}

// hold makes sure that a goroutine waits for the start of node, and that the page's ask renews its time. The
// caller holds s.mu.
func (s *starter) hold(h *held, node string) {
	if h.holding && h.hold.Err() == nil {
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

// cancel ends the start of node at once, and every wait for it. The broker is not started again before retry.
func (s *starter) cancel(node string) {
	s.mu.Lock()
	h := s.node(node)
	h.stopped = true
	h.cancel()
	s.mu.Unlock()
}

// retry lets the node start again after a cancel and after a failure.
func (s *starter) retry(node string) {
	s.mu.Lock()
	h := s.node(node)
	if h.stopped {
		h.stopped = false
		h.person, h.cancel = context.WithCancel(s.life)
	}
	s.mu.Unlock()
	s.src.Retry(node)
}

// canceled reports whether a person canceled the start of node and has not asked again.
func (s *starter) canceled(node string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.nodes[node]
	return h != nil && h.stopped
}
