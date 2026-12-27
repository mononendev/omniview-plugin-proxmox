package nodeaccess

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
	"github.com/omniviewdev/systems-broker/pkg/sshaccess"
	"github.com/omniviewdev/systems-broker/pkg/sshsection"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/broker"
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

// A refused login, a refused host key, a failed upload and a node that
// cannot run the broker (another system, no sha256sum or shasum, which ends
// the deployment before it prepares the upload) are never repeated by
// themselves: only the person's Retry starts again.
func TestARefusalWaitsForThePersonsRetry(t *testing.T) {
	for _, failure := range []error{
		&sshaccess.Error{Class: sshaccess.ClassAuth, Node: "pve1", Title: "Login refused"},
		&sshaccess.Error{Class: sshaccess.ClassHostKeyChanged, Node: "pve1", Title: "Host key changed"},
		&sshaccess.Error{Class: sshaccess.ClassHostKeyUnknown, Node: "pve1", Title: "Unknown host key"},
		startFailure("pve1", &bootstrap.Error{Stage: "upload", Err: errors.New("noexec")}),
		startFailure("pve1", &bootstrap.Error{Stage: "discovery", Err: fmt.Errorf("target platform linux/arm64 does not match: %w", bootstrap.ErrUnsupportedTarget)}),
		startFailure("pve1", &bootstrap.Error{Stage: "selection", Err: errors.New("no artifact")}),
		startFailure("pve1", &bootstrap.Error{Stage: "prepare", Err: errors.New("EOF"), Stderr: "sha256sum or shasum is required"}),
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

// A cache this computer cannot write is said as such, with the directory
// below the home directory written short, and waits for Try again; only a
// build without the broker is "not bundled".
func TestACacheProblemIsNotANotBundledBuild(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, ".cache", "omniview-proxmox", "broker")
	failure := loadFailure("pve1", &broker.CacheError{Dir: dir, Err: errors.New("is a directory")})
	if failure.Class != ClassBrokerCache || !strings.Contains(failure.Message, "~/.cache/omniview-proxmox/broker") || strings.Contains(failure.Message, home+"/") {
		t.Fatalf("%+v", failure)
	}
	if loadFailure("pve1", broker.ErrNotBundled).Class != ClassBrokerNotBundled {
		t.Fatal("a build without the broker is not 'not bundled'")
	}
	if upload := startFailure("pve1", &bootstrap.Error{Stage: "prepare", Err: errors.New("EOF")}); !strings.Contains(upload.Suggestion, "noexec") {
		t.Fatalf("no executable directory: %+v", upload)
	}
	e, _ := failingEnv(t, failure)
	_, _ = e.b.Acquire(context.Background(), "pve1")
	if s := e.b.Status("pve1"); s.State != BrokerFailed || !s.NeedsRetry {
		t.Fatalf("status %+v", s)
	}
	e.b.Retry("pve1")
	_, _ = e.b.Acquire(context.Background(), "pve1")
	if e.opens.Load() != 2 {
		t.Fatal("Try again did not load the broker again")
	}
}

// A discovery that failed in transport, such as a session the node refused
// or a connection that dropped, may pass: only a target that answered as an
// unsupported platform waits for the person.
func TestADiscoveryTransportFailureMayPass(t *testing.T) {
	for _, cause := range []error{errors.New("ssh: rejected: administratively prohibited (open failed)"), io.EOF} {
		if !passing(startFailure("pve1", &bootstrap.Error{Stage: "discovery", Err: cause})) {
			t.Errorf("%v waits for the person", cause)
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

// A caller that comes while a start whose callers all left still winds down
// gets a start of its own, not the old one's cancellation.
func TestANewCallerOfACanceledStartGetsANewStart(t *testing.T) {
	e := newBrokerEnv(t)
	release := make(chan struct{})
	e.b.open = func(ctx, _ context.Context, _ string, _ *sshaccess.Lease) (brokerConn, string, error) {
		if e.opens.Add(1) == 1 {
			<-ctx.Done()
			<-release // the first start takes a moment to wind down
			return nil, "", ctx.Err()
		}
		return newFakeBroker(), "v-test", nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() { _, err := e.b.Acquire(ctx, "pve1"); first <- err }()
	waitUntil(t, func() bool { return e.opens.Load() == 1 })
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("first caller: %v", err)
	}
	second := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		lease, err := e.b.Acquire(ctx, "pve1")
		if err == nil {
			lease.Release()
		}
		second <- err
	}()
	time.Sleep(50 * time.Millisecond)
	close(release)
	if err := <-second; err != nil || e.opens.Load() != 2 {
		t.Fatalf("second caller: %v after %d starts", err, e.opens.Load())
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
