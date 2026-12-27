package nodeaccess

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/sshaccess"
	"github.com/omniviewdev/systems-broker/pkg/sshsection"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodeaccess/nodeaccesstest"
)

// fakeBroker is a running broker without a node.
type fakeBroker struct {
	done   chan struct{}
	once   sync.Once
	closed atomic.Bool
}

func newFakeBroker() *fakeBroker { return &fakeBroker{done: make(chan struct{})} }

func (f *fakeBroker) Client() *client.Client { return nil }
func (f *fakeBroker) Done() <-chan struct{}  { return f.done }
func (f *fakeBroker) Close()                 { f.closed.Store(true); f.stop() }
func (f *fakeBroker) stop()                  { f.once.Do(func() { close(f.done) }) }

// brokerEnv is a cluster with nodes pve1 and pve2 on one in-process SSH
// server, the broker enabled, and starts that hand out fake brokers.
type brokerEnv struct {
	srv     *nodeaccesstest.Server
	access  *Access
	b       *Brokers
	mu      sync.Mutex
	started []*fakeBroker
	opens   atomic.Int32
	gate    chan struct{}
}

func newBrokerEnv(t *testing.T) *brokerEnv {
	t.Helper()
	dir := nodeaccesstest.PrivateDir(t)
	signer, key := nodeaccesstest.Key(t, dir)
	srv := nodeaccesstest.Start(t, signer.PublicKey())
	known := filepath.Join(dir, "known_hosts")
	if err := os.WriteFile(known, []byte(srv.KnownHostsLine()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	node := sshsection.Node{Address: "127.0.0.1", Port: srv.Port}
	a, err := New("lab", &sshsection.Section{
		User: "root", Agent: new(false), IdentityFiles: []string{key}, KnownHostsFiles: []string{known},
		Nodes: map[string]sshsection.Node{"pve1": node, "pve2": node}, Broker: sshsection.Broker{Enabled: true},
	}, noStatus{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	e := &brokerEnv{srv: srv, access: a, b: a.Brokers}
	e.b.bundled = func() error { return nil }
	e.b.open = func(ctx, _ context.Context, _ string, _ *sshaccess.Lease) (brokerConn, string, error) {
		e.opens.Add(1)
		if e.gate != nil {
			select {
			case <-e.gate:
			case <-ctx.Done():
				return nil, "", ctx.Err()
			}
		}
		f := newFakeBroker()
		e.mu.Lock()
		e.started = append(e.started, f)
		e.mu.Unlock()
		return f, "v-test", nil
	}
	return e
}

func (e *brokerEnv) last() *fakeBroker {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.started[len(e.started)-1]
}

func acquireBroker(t *testing.T, b *Brokers, node string) *BrokerLease {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	lease, err := b.Acquire(ctx, node)
	if err != nil {
		t.Fatalf("Acquire(%s): %v", node, err)
	}
	return lease
}

func waitUntil(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func brokerClass(err error) sshaccess.Class {
	if e, ok := errors.AsType[*sshaccess.Error](err); ok {
		return e.Class
	}
	return ""
}

func TestABrokerIsOffUnlessTheSectionEnablesIt(t *testing.T) {
	a, err := New("lab", &sshsection.Section{User: "root"}, noStatus{})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if _, err := a.Brokers.Acquire(context.Background(), "pve1"); brokerClass(err) != ClassBrokerOff {
		t.Fatalf("Acquire = %v", err)
	}
	if a.Brokers.Status("pve1").State != BrokerOff {
		t.Fatal("a cluster without broker.enabled shows a broker")
	}
}

// Views that need one node's broker at once share one start and one broker.
func TestOneStartServesEveryWaitingView(t *testing.T) {
	e := newBrokerEnv(t)
	e.gate = make(chan struct{})
	var wg sync.WaitGroup
	leases := make(chan *BrokerLease, 5)
	for range 5 {
		wg.Go(func() { leases <- acquireBroker(t, e.b, "pve1") })
	}
	waitUntil(t, func() bool { return e.b.Status("pve1").State == BrokerStarting })
	close(e.gate)
	wg.Wait()
	close(leases)
	for l := range leases {
		l.Release()
	}
	if e.opens.Load() != 1 || e.srv.Accepted() != 1 {
		t.Fatalf("opens %d, SSH connections %d", e.opens.Load(), e.srv.Accepted())
	}
	if s := e.b.Status("pve1"); s.State != BrokerReady || s.Version != "v-test" {
		t.Fatalf("status %+v", s)
	}
}

// A view that leaves does not stop the start for the others, and a broker
// nobody uses closes after the idle time; the next view starts a new one.
func TestAnIdleBrokerClosesAndTheNextViewStartsOne(t *testing.T) {
	e := newBrokerEnv(t)
	e.b.idle = 50 * time.Millisecond
	acquireBroker(t, e.b, "pve1").Release()
	first := e.last()
	waitUntil(t, func() bool { return first.closed.Load() && e.b.Status("pve1").State == BrokerIdle })
	acquireBroker(t, e.b, "pve1").Release()
	if e.opens.Load() != 2 {
		t.Fatalf("opens %d", e.opens.Load())
	}
}

func TestALeaseKeepsTheBrokerPastTheIdleTime(t *testing.T) {
	e := newBrokerEnv(t)
	e.b.idle = 50 * time.Millisecond
	lease := acquireBroker(t, e.b, "pve1")
	time.Sleep(200 * time.Millisecond)
	if e.last().closed.Load() {
		t.Fatal("a broker in use was closed for being idle")
	}
	lease.Release()
}

// A broker that stops, or whose SSH connection ends, is "lost" with a
// reason, and the next view starts a new one.
func TestALostBrokerIsShownAndStartedAgain(t *testing.T) {
	e := newBrokerEnv(t)
	lease := acquireBroker(t, e.b, "pve1")
	e.last().stop()
	waitUntil(t, func() bool { return e.b.Status("pve1").State == BrokerLost })
	if s := e.b.Status("pve1"); s.Failure == nil || s.Failure.Class != ClassBrokerLost {
		t.Fatalf("status %+v", s)
	}
	lease.Release()
	acquireBroker(t, e.b, "pve1").Release()

	e.srv.Drop()
	waitUntil(t, func() bool { return e.b.Status("pve1").State == BrokerLost })
	if !e.last().closed.Load() {
		t.Fatal("the broker of an ended SSH connection was not closed")
	}
	acquireBroker(t, e.b, "pve1").Release()
	if e.opens.Load() != 3 {
		t.Fatalf("opens %d", e.opens.Load())
	}
}

func TestStoppingTheConnectionStopsEveryBroker(t *testing.T) {
	e := newBrokerEnv(t)
	lease := acquireBroker(t, e.b, "pve1")
	e.access.Close()
	if !e.last().closed.Load() {
		t.Fatal("a running broker survived the stop")
	}
	if _, err := e.b.Acquire(context.Background(), "pve2"); brokerClass(err) != ClassBrokerClosed {
		t.Fatalf("Acquire after the stop = %v", err)
	}
	lease.Release()
	waitUntil(t, func() bool { return e.srv.Open() == 0 })
}

// At the limit, an idle broker makes room; brokers in use are never closed
// for another node.
func TestTheBrokerLimitClosesOnlyIdleBrokers(t *testing.T) {
	e := newBrokerEnv(t)
	e.b.maxOpen = 1
	busy := acquireBroker(t, e.b, "pve1")
	if _, err := e.b.Acquire(context.Background(), "pve2"); brokerClass(err) != ClassBrokerLimit {
		t.Fatalf("Acquire over the limit = %v", err)
	}
	busy.Release()
	acquireBroker(t, e.b, "pve2").Release()
	if e.b.Status("pve1").State != BrokerIdle {
		t.Fatalf("pve1: %+v", e.b.Status("pve1"))
	}
}

// A start that fails is the failure of its views alone, with its reason;
// the SSH lease it took is given back.
func TestAFailedStartIsShownAndReleasesItsSSHLease(t *testing.T) {
	e := newBrokerEnv(t)
	e.b.open = func(context.Context, context.Context, string, *sshaccess.Lease) (brokerConn, string, error) {
		return nil, "", startFailure("pve1", errors.New("no"))
	}
	if _, err := e.b.Acquire(context.Background(), "pve1"); brokerClass(err) != ClassBrokerStart {
		t.Fatalf("Acquire = %v", err)
	}
	if s := e.b.Status("pve1"); s.State != BrokerFailed || s.Failure == nil {
		t.Fatalf("status %+v", s)
	}
	state, err := e.access.State(context.Background(), "pve1")
	if err != nil || state.Sessions != 0 {
		t.Fatalf("SSH state %+v, %v", state, err)
	}
}

func TestOwnerIDsAreValidAndDistinct(t *testing.T) {
	a, b := ownerID("lab", "pve1", "root"), ownerID("lab", "pve2", "root")
	if a == b || len(a) < 8 || len(a) > 64 {
		t.Fatalf("%q %q", a, b)
	}
}
