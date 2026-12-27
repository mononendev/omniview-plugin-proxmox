// Package nodeaccess keeps the SSH connections of one started Proxmox VE
// connection: at most one per node, opened when a shell needs it, shared by
// every shell on that node, and closed when the last one ends and the node
// stays idle, or when the connection stops.
//
// Authentication, host-key trust, routes and keepalives come from the shared
// systems-broker packages (sshauth, sshconfig, sshroute). The plugin never
// accepts an unknown host key by itself: a dial that meets one fails with
// ClassHostKeyUnknown and keeps the offer, which only [Manager.Trust], called
// for a person's explicit approval, writes to the known-hosts file.
package nodeaccess

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	logging "github.com/omniviewdev/plugin-sdk/log"
	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/pkg/sshauth"
	"github.com/omniviewdev/systems-broker/pkg/sshroute"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/sshsection"
)

// Limits of one manager.
const (
	// IdleTimeout is how long a node's connection stays open with nothing on it.
	IdleTimeout = time.Minute
	// MaxSessionsPerNode is the most leases (shells) one node connection
	// carries. OpenSSH allows 10 sessions per connection by default; the
	// rest is left for a broker.
	MaxSessionsPerNode = 8
	// MaxOpenNodes is the most nodes connected or connecting at once.
	MaxOpenNodes = 16
	// MaxConcurrentDials bounds handshakes in flight, below OpenSSH's
	// MaxStartups, which drops unauthenticated connections above 10.
	MaxConcurrentDials = 3
	// PendingKeyTTL is how long an offered host key can be approved.
	PendingKeyTTL = 10 * time.Minute
)

// State is the state of a node's SSH connection.
type State string

const (
	StateIdle           State = "idle"
	StateConnecting     State = "connecting"
	StateConnected      State = "connected"
	StateHostKeyUnknown State = "host_key_unknown"
	StateFailed         State = "failed"
	StateLost           State = "lost"
)

// Config is what a manager is built from.
type Config struct {
	// Cluster is the cluster ID, for log lines.
	Cluster string
	// SSH is the cluster's ssh section; nil means SSH is not configured.
	SSH *sshsection.Section
	// API reads node addresses.
	API StatusSource
}

// Manager owns the SSH connections of one started connection.
type Manager struct {
	ctx    context.Context
	cancel context.CancelFunc
	ssh    *sshsection.Section
	api    StatusSource
	log    logging.Logger
	dials  chan struct{}

	idleTimeout time.Duration
	maxSessions int
	maxOpen     int
	pendingTTL  time.Duration
	now         func() time.Time

	mu     sync.Mutex
	nodes  map[string]*node
	closed bool
	wg     sync.WaitGroup
}

// node is the state of one node.
type node struct {
	name     string
	current  *connection
	flight   *flight
	state    State
	endpoint *Endpoint
	failure  *Error
	pending  *pendingKey
	since    time.Time
}

// connection is one SSH connection to a node and the leases on it.
type connection struct {
	conn     *sshroute.Conn
	leases   int
	idle     *time.Timer
	lastUsed time.Time
	// ended is closed, and err set, when the connection is over.
	ended chan struct{}
	err   error
	once  sync.Once
}

// end records why c is over, once: the first cause wins. Close ends its
// connections before it closes them, so a shell that sees its connection go
// always reads that the connection was stopped, never that it was lost.
func (c *connection) end(err error) {
	c.once.Do(func() {
		c.err = err
		close(c.ended)
	})
}

// flight is one dial that every caller waiting for the node shares.
type flight struct {
	done   chan struct{}
	cancel context.CancelFunc
	err    error
	// canceled is set when every waiter left: a caller that comes later
	// starts a new dial instead of joining this one.
	canceled bool
	waiters  int
}

type pendingKey struct {
	unknown *sshauth.UnknownHostError
	key     HostKey
	at      time.Time
}

// ErrClosed is the cause of a lease's end when its manager closed.
var ErrClosed = errors.New("nodeaccess: the connection was stopped")

// NewManager builds the manager of a started connection. It connects to
// nothing until a lease is acquired.
func NewManager(cfg Config) *Manager {
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{
		ctx: ctx, cancel: cancel, ssh: cfg.SSH, api: cfg.API,
		log:         logging.Default().Named("proxmox.ssh").With(logging.String("cluster_id", cfg.Cluster)),
		dials:       make(chan struct{}, MaxConcurrentDials),
		idleTimeout: IdleTimeout, maxSessions: MaxSessionsPerNode, maxOpen: MaxOpenNodes, pendingTTL: PendingKeyTTL,
		now:   time.Now,
		nodes: map[string]*node{},
	}
}

// Configured reports whether the cluster has an ssh section.
func (m *Manager) Configured() bool { return m.ssh != nil }

// User is the SSH account on node, as configured; empty without SSH. An
// alias node uses it too.
func (m *Manager) User(node string) string {
	if m.ssh == nil {
		return ""
	}
	return m.ssh.NodeUser(node)
}

// DefaultShell is the shell mode the cluster's Shell button opens.
func (m *Manager) DefaultShell() string {
	if m.ssh == nil {
		return sshsection.ShellTermproxy
	}
	return m.ssh.DefaultShell()
}

// Lease is a share of a node's SSH connection. A shell opens its session
// channel on Client and releases the lease when it ends; a broker can later
// do the same, so one connection serves both. The connection closes once no
// lease holds it and it stays idle.
type Lease struct {
	m    *Manager
	n    *node
	c    *connection
	once sync.Once
}

// Node is the node the lease is for.
func (l *Lease) Node() string { return l.n.name }

// Client is the authenticated SSH client. Never close it: other leases use it.
func (l *Lease) Client() *ssh.Client { return l.c.conn.Client() }

// Ended is closed when the connection is over: lost, closed for being idle
// after the last release, or stopped with the manager.
func (l *Lease) Ended() <-chan struct{} { return l.c.ended }

// Err is why the connection ended, or nil while it lasts: ErrClosed after
// the manager closed, else an *Error of ClassConnectionLost.
func (l *Lease) Err() error {
	select {
	case <-l.c.ended:
		return l.c.err
	default:
		return nil
	}
}

// Release gives the lease back. It is safe to call more than once.
func (l *Lease) Release() {
	l.once.Do(func() { l.m.release(l.n, l.c) })
}

// Acquire returns a lease on node's connection, dialing it when there is
// none. Callers waiting for the same node share one dial. A dial runs as
// long as anyone waits for it; when ctx ends and nobody else waits, the dial
// stops. Errors are *Error, or ctx's error.
func (m *Manager) Acquire(ctx context.Context, name string) (*Lease, error) {
	if m.ssh == nil {
		return nil, NotConfigured(name)
	}
	if !sshsection.ValidNodeName(name) {
		return nil, newError(ClassInvalidNode, name, "Invalid node", "The node name is not valid.", "Open the shell from a node of the cluster.", false, nil)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for {
		if m.closed {
			return nil, closedError(name)
		}
		n := m.node(name)
		if c := n.current; c != nil {
			if c.leases >= m.maxSessions {
				return nil, newError(ClassSessionLimit, name, "Too many shells on this node",
					"The plugin opens at most "+strconv.Itoa(m.maxSessions)+" shells on one node's SSH connection.",
					"Close another shell on "+name+", then try again.", true, nil)
			}
			c.leases++
			c.lastUsed = m.now()
			if c.idle != nil {
				c.idle.Stop()
				c.idle = nil
			}
			return &Lease{m: m, n: n, c: c}, nil
		}
		f := n.flight
		if f == nil || f.canceled {
			if err := m.makeRoom(name); err != nil {
				return nil, err
			}
			f = m.start(n)
		}
		f.waiters++
		m.mu.Unlock()
		select {
		case <-f.done:
		case <-ctx.Done():
		}
		m.mu.Lock()
		f.waiters--
		select {
		case <-f.done:
		default:
			// Only ctx ended: stop the dial if nobody else waits for it.
			if f.waiters == 0 {
				f.canceled = true
				f.cancel()
			}
			return nil, ctx.Err()
		}
		var failure *Error
		if f.err != nil && errors.As(f.err, &failure) {
			return nil, f.err
		}
		// Success, or a dial that stopped because its earlier waiters left
		// while this caller still waits: take the connection or dial again.
	}
}

// makeRoom closes the least recently used idle connection when the manager
// is at its limit of open nodes. The caller holds m.mu.
func (m *Manager) makeRoom(name string) error {
	open := 0
	var oldest *node
	for _, n := range m.nodes {
		if n.current == nil && n.flight == nil {
			continue
		}
		open++
		if c := n.current; c != nil && c.leases == 0 && (oldest == nil || c.lastUsed.Before(oldest.current.lastUsed)) {
			oldest = n
		}
	}
	if open < m.maxOpen {
		return nil
	}
	if oldest == nil {
		return newError(ClassTooManyNodes, name, "Too many nodes open",
			"The plugin keeps at most "+strconv.Itoa(m.maxOpen)+" node connections open, and every one has a shell.",
			"Close the shells on another node, then try again.", true, nil)
	}
	m.drop(oldest, StateIdle)
	return nil
}

// drop detaches n's connection and closes it in the background. The caller
// holds m.mu.
func (m *Manager) drop(n *node, state State) {
	c := n.current
	n.current, n.state, n.since = nil, state, m.now()
	if c.idle != nil {
		c.idle.Stop()
		c.idle = nil
	}
	m.wg.Go(func() { _ = c.conn.Close() })
}

func (m *Manager) node(name string) *node {
	n := m.nodes[name]
	if n == nil {
		n = &node{name: name, state: StateIdle, since: m.now()}
		m.nodes[name] = n
	}
	return n
}

// start begins the dial of n. The caller holds m.mu.
func (m *Manager) start(n *node) *flight {
	ctx, cancel := context.WithCancel(m.ctx)
	f := &flight{done: make(chan struct{}), cancel: cancel}
	n.flight, n.state, n.since = f, StateConnecting, m.now()
	m.wg.Go(func() {
		started := m.now()
		conn, endpoint, err := m.dial(ctx, n.name)
		cancel()
		m.mu.Lock()
		defer m.mu.Unlock()
		defer close(f.done)
		if n.flight != f {
			// A later dial replaced this canceled one and owns the node.
			if err == nil {
				m.wg.Go(func() { _ = conn.Close() })
			}
			f.err = context.Canceled
			return
		}
		n.flight, n.since = nil, m.now()
		if endpoint != nil {
			n.endpoint = endpoint
		}
		switch {
		case err == nil && m.closed:
			m.wg.Go(func() { _ = conn.Close() })
			err = closedError(n.name)
		case err != nil && m.closed:
			err = closedError(n.name)
		}
		f.err = err
		var failure *Error
		switch {
		case err == nil:
			c := &connection{conn: conn, lastUsed: m.now(), ended: make(chan struct{})}
			n.current, n.state, n.failure, n.pending = c, StateConnected, nil, nil
			m.idleLater(n, c)
			m.wg.Go(func() { m.watch(n, c) })
			m.log.Infow(m.ctx, "ssh connected", "node", n.name, "duration_ms", m.now().Sub(started).Milliseconds())
		case errors.As(err, &failure):
			n.failure, n.state = failure, StateFailed
			if failure.Class == ClassClosed {
				n.state = StateIdle
			}
			var unknown *sshauth.UnknownHostError
			if failure.Class == ClassHostKeyUnknown && failure.HostKey != nil && errors.As(err, &unknown) {
				n.state = StateHostKeyUnknown
				n.pending = &pendingKey{unknown: unknown, key: *failure.HostKey, at: m.now()}
			}
			m.log.Warnw(m.ctx, "ssh connect failed", "node", n.name, "error_class", string(failure.Class))
		default:
			// The dial stopped because every waiter left.
			n.state = StateIdle
			m.log.Debugw(m.ctx, "ssh connect canceled", "node", n.name)
		}
	})
	return f
}

// watch records the end of c: a keepalive timeout, a lost connection, or
// the close it was given.
func (m *Manager) watch(n *node, c *connection) {
	err := c.conn.Wait()
	m.mu.Lock()
	defer m.mu.Unlock()
	var lost *Error
	switch {
	case m.closed:
		c.end(ErrClosed)
	case err != nil:
		message := "The SSH connection to " + n.name + " was lost."
		if errors.Is(err, sshroute.ErrKeepaliveTimeout) {
			message = "The SSH connection to " + n.name + " stopped answering keepalives and was closed."
		}
		lost = newError(ClassConnectionLost, n.name, "Connection lost", message, "Open the shell again.", true, err)
		c.end(lost)
	default:
		c.end(newError(ClassConnectionLost, n.name, "Connection closed", "The SSH connection to "+n.name+" was closed.", "Open the shell again.", true, nil))
	}
	if n.current != c {
		return
	}
	n.current, n.since = nil, m.now()
	if c.idle != nil {
		c.idle.Stop()
		c.idle = nil
	}
	if lost != nil {
		n.state, n.failure = StateLost, lost
		m.log.Warnw(m.ctx, "ssh connection lost", "node", n.name, "keepalive", errors.Is(err, sshroute.ErrKeepaliveTimeout))
		return
	}
	n.state = StateIdle
}

func (m *Manager) release(n *node, c *connection) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c.leases--
	c.lastUsed = m.now()
	if n.current == c && c.leases == 0 && !m.closed {
		m.idleLater(n, c)
	}
}

// idleLater closes c after the idle timeout unless a lease takes it first.
// The caller holds m.mu.
func (m *Manager) idleLater(n *node, c *connection) {
	if c.idle != nil {
		c.idle.Stop()
	}
	c.idle = time.AfterFunc(m.idleTimeout, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if n.current == c && c.leases == 0 && !m.closed {
			m.log.Debugw(m.ctx, "ssh connection idle, closing", "node", n.name)
			m.drop(n, StateIdle)
		}
	})
}

// Close ends every dial and connection, and with them every shell on them,
// and waits until they are gone. Later calls do nothing.
func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		m.wg.Wait()
		return
	}
	m.closed = true
	m.cancel()
	for _, n := range m.nodes {
		if n.current != nil {
			n.current.end(ErrClosed)
			m.drop(n, StateIdle)
		}
		n.pending = nil
	}
	m.mu.Unlock()
	m.wg.Wait()
}
