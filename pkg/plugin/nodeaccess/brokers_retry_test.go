package nodeaccess

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
	"github.com/omniviewdev/systems-broker/pkg/sshaccess"
	"github.com/omniviewdev/systems-broker/pkg/sshsection"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodeaccess/nodeaccesstest"
)

// clock is a test's time, moved by hand.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func failingEnv(t *testing.T, failure error) (*brokerEnv, *clock) {
	t.Helper()
	e := newBrokerEnv(t)
	c := &clock{now: time.Unix(1_800_000_000, 0)}
	e.b.now = c.Now
	e.b.open = func(context.Context, context.Context, string, *sshaccess.Lease) (brokerConn, string, error) {
		e.opens.Add(1)
		return nil, "", failure
	}
	return e, c
}

// A failure that may pass is tried again only after 5 s, 15 s, 60 s, then
// every 5 minutes, however often a view asks.
func TestAFailedStartIsTriedAgainOnlyAfterItsDelay(t *testing.T) {
	e, c := failingEnv(t, startFailure("pve1", &bootstrap.Error{Stage: "start", Err: errors.New("x")}))
	for _, delay := range []time.Duration{5 * time.Second, 15 * time.Second, time.Minute, 5 * time.Minute, 5 * time.Minute} {
		before := e.opens.Load()
		for range 3 {
			if _, err := e.b.Acquire(context.Background(), "pve1"); brokerClass(err) != ClassBrokerStart {
				t.Fatalf("Acquire = %v", err)
			}
		}
		if got := e.opens.Load() - before; got != 1 {
			t.Fatalf("%d starts before the %v delay, want 1", got, delay)
		}
		s := e.b.Status("pve1")
		if s.NeedsRetry || !s.RetryAt.Equal(c.Now().Add(delay)) {
			t.Fatalf("status %+v, want a retry at +%v", s, delay)
		}
		c.Add(delay - time.Millisecond)
		if _, err := e.b.Acquire(context.Background(), "pve1"); err == nil || e.opens.Load()-before != 1 {
			t.Fatalf("started before the delay passed")
		}
		c.Add(time.Millisecond)
	}
}

// A refused login, a refused host key and a failed upload are never repeated
// by themselves: only the person's Retry starts again.
func TestARefusalWaitsForThePersonsRetry(t *testing.T) {
	for _, failure := range []error{
		&sshaccess.Error{Class: sshaccess.ClassAuth, Node: "pve1", Title: "Login refused"},
		&sshaccess.Error{Class: sshaccess.ClassHostKeyChanged, Node: "pve1", Title: "Host key changed"},
		&sshaccess.Error{Class: sshaccess.ClassHostKeyUnknown, Node: "pve1", Title: "Unknown host key"},
		startFailure("pve1", &bootstrap.Error{Stage: "upload", Err: errors.New("noexec")}),
	} {
		e, c := failingEnv(t, failure)
		for range 3 {
			_, _ = e.b.Acquire(context.Background(), "pve1")
			c.Add(time.Hour)
		}
		if e.opens.Load() != 1 || !e.b.Status("pve1").NeedsRetry {
			t.Fatalf("%v: %d starts, status %+v", failure, e.opens.Load(), e.b.Status("pve1"))
		}
		e.b.Retry("pve1")
		_, _ = e.b.Acquire(context.Background(), "pve1")
		if e.opens.Load() != 2 {
			t.Fatalf("%v: Retry did not start again", failure)
		}
	}
}

// A key the node refuses costs one login, not one per poll.
func TestARefusedKeyLogsInOnce(t *testing.T) {
	dir := nodeaccesstest.PrivateDir(t)
	_, key := nodeaccesstest.Key(t, dir)
	other, _ := nodeaccesstest.Key(t, nodeaccesstest.PrivateDir(t))
	srv := nodeaccesstest.Start(t, other.PublicKey())
	known := filepath.Join(dir, "known_hosts")
	if err := os.WriteFile(known, []byte(srv.KnownHostsLine()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := New("lab", &sshsection.Section{
		User: "root", Agent: new(false), IdentityFiles: []string{key}, KnownHostsFiles: []string{known},
		Nodes: map[string]sshsection.Node{"pve1": {Address: "127.0.0.1", Port: srv.Port}}, Broker: sshsection.Broker{Enabled: true},
	}, noStatus{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	a.Brokers.bundled = func() error { return nil }
	for range 10 {
		if _, err := a.Brokers.Acquire(context.Background(), "pve1"); brokerClass(err) != sshaccess.ClassAuth {
			t.Fatalf("Acquire = %v", err)
		}
	}
	if srv.Accepted() != 1 {
		t.Fatalf("%d logins for 10 polls", srv.Accepted())
	}
}

// A start whose every caller left is ended, not finished for nobody.
func TestAStartWhoseCallersLeftEnds(t *testing.T) {
	e := newBrokerEnv(t)
	e.gate = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := e.b.Acquire(ctx, "pve1"); done <- err }()
	waitUntil(t, func() bool { return e.opens.Load() == 1 })
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Acquire = %v", err)
	}
	waitUntil(t, func() bool { return e.b.Status("pve1").State == BrokerIdle })
	if s := e.b.Status("pve1"); s.Failure != nil || s.NeedsRetry {
		t.Fatalf("a left start is kept as a failure: %+v", s)
	}
}
