package nodeaccess

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	logging "github.com/omniviewdev/plugin-sdk/log"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/sshaccess"
	"github.com/omniviewdev/systems-broker/pkg/sshsection"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/broker"
)

// Limits of the brokers of one started connection.
const (
	// BrokerIdleTimeout closes a broker that no view has used for this long.
	BrokerIdleTimeout = 5 * time.Minute
	// MaxOpenBrokers is the most brokers running at once; above it the
	// least recently used idle one closes.
	MaxOpenBrokers = 8
	// MaxBrokerStarts is the most brokers starting at once: each uploads the
	// broker and runs on one of the node's SSH sessions.
	MaxBrokerStarts = 3
	// brokerStartTimeout bounds the SSH dial, upload and handshake of one
	// start.
	brokerStartTimeout = 2 * time.Minute
)

// brokerRetryDelays are the waits after one, two, three and more failed
// starts in a row before a view may start the broker again. A start that a
// retry would only repeat (a refused login or key, a failed upload) waits for
// the person's Retry instead.
var brokerRetryDelays = [...]time.Duration{5 * time.Second, 15 * time.Second, time.Minute, 5 * time.Minute}

// BrokerState is what a person sees of a node's broker.
type BrokerState string

const (
	// BrokerOff: ssh.broker.enabled is not set for the cluster.
	BrokerOff BrokerState = "off"
	// BrokerNotBundled: this build of the plugin has no broker.
	BrokerNotBundled BrokerState = "not_bundled"
	// BrokerIdle: not running; it starts when a view needs it.
	BrokerIdle BrokerState = "idle"
	// BrokerStarting: being uploaded and started.
	BrokerStarting BrokerState = "starting"
	// BrokerReady: running.
	BrokerReady BrokerState = "ready"
	// BrokerFailed: the last start failed; Failure says why.
	BrokerFailed BrokerState = "failed"
	// BrokerLost: it stopped while running; Failure says why.
	BrokerLost BrokerState = "lost"
)

// BrokerStatus is the state of one node's broker.
type BrokerStatus struct {
	State   BrokerState
	Since   time.Time
	Version string
	Failure *sshaccess.Error
	// RetryAt is when a view may start the broker again after Failure.
	RetryAt time.Time
	// NeedsRetry: Failure would only repeat; nothing starts the broker until
	// the person asks with Retry.
	NeedsRetry bool
}

// BrokerClass values of the broker's own failures, next to sshaccess's.
const (
	ClassBrokerOff        sshaccess.Class = "broker_off"
	ClassBrokerNotBundled sshaccess.Class = "broker_not_bundled"
	ClassBrokerCache      sshaccess.Class = "broker_cache"
	ClassBrokerStart      sshaccess.Class = "broker_start_failed"
	ClassBrokerLost       sshaccess.Class = "broker_lost"
	ClassBrokerLimit      sshaccess.Class = "broker_limit"
	ClassBrokerClosed     sshaccess.Class = "broker_closed"
)

// brokerConn is a running broker: its client, and its end.
type brokerConn interface {
	Client() *client.Client
	// Done is closed when the broker or its transport ended.
	Done() <-chan struct{}
	Close()
}

// openFunc starts the broker of node over lease. life bounds the broker's
// whole run; ctx bounds the start.
type openFunc func(ctx, life context.Context, node string, lease *sshaccess.Lease) (brokerConn, string, error)

// Brokers runs at most one broker per node of a started connection, over
// the node's shared SSH connection: started when a view first needs it, by
// one start that every waiting view shares, and closed when no view used it
// for BrokerIdleTimeout, when its SSH connection ends, or with the
// connection. A broker never takes part in the API features: its failures
// are only its own views' failures.
type Brokers struct {
	ctx    context.Context
	cancel context.CancelFunc
	ssh    *sshaccess.Manager
	open   openFunc
	// bundled reports whether this build has the broker.
	bundled func() error
	log     logging.Logger

	idle    time.Duration
	maxOpen int
	starts  chan struct{}
	now     func() time.Time

	mu     sync.Mutex
	nodes  map[string]*brokerNode
	closed bool
	wg     sync.WaitGroup
}

type brokerNode struct {
	name    string
	current *brokerSession
	start   *brokerStart
	status  BrokerStatus
	// failure is the last start's failure, kept until its retry time or the
	// person's Retry; failures counts the failed starts in a row.
	failure  error
	failures int
}

type brokerSession struct {
	conn     brokerConn
	lease    *sshaccess.Lease
	cancel   context.CancelFunc
	users    int
	lastUsed time.Time
	idle     *time.Timer
	ended    bool
	// memo holds what views keep about this broker run, such as the last
	// sample that rates are measured from; it ends with the run.
	memo sync.Map
}

type brokerStart struct {
	done chan struct{}
	err  error
	// cancel ends the start when its last waiting caller left; canceled
	// is then set, and a new caller waits for the end and starts anew.
	cancel   context.CancelFunc
	canceled bool
	waiters  int
}

// newBrokers builds the brokers of a cluster whose section enables them.
func newBrokers(cluster string, section *sshsection.Section, ssh *sshaccess.Manager, log logging.Logger) *Brokers {
	ctx, cancel := context.WithCancel(context.Background())
	b := &Brokers{
		ctx: ctx, cancel: cancel, ssh: ssh, log: log, bundled: bundledBroker,
		idle: BrokerIdleTimeout, maxOpen: MaxOpenBrokers, starts: make(chan struct{}, MaxBrokerStarts), now: time.Now,
		nodes: map[string]*brokerNode{},
	}
	b.open = func(ctx, life context.Context, node string, lease *sshaccess.Lease) (brokerConn, string, error) {
		return openBroker(ctx, life, node, ownerID(cluster, node, section.NodeUser(node)), lease)
	}
	return b
}

// BrokerLease is a share of a node's running broker.
type BrokerLease struct {
	b    *Brokers
	n    *brokerNode
	s    *brokerSession
	once sync.Once
}

// Client is the broker client. Never close it: other views use it.
func (l *BrokerLease) Client() *client.Client { return l.s.conn.Client() }

// Memo is a store for this broker run: values kept here are gone when the
// broker stops, so a new run starts without old baselines.
func (l *BrokerLease) Memo() *sync.Map { return &l.s.memo }

// Release gives the lease back. It is safe to call more than once.
func (l *BrokerLease) Release() { l.once.Do(func() { l.b.release(l.n, l.s) }) }

// Acquire returns a lease on node's broker, starting it when none runs.
// Callers that wait for the same node share one start. Errors are
// *sshaccess.Error, or ctx's error.
func (b *Brokers) Acquire(ctx context.Context, node string) (*BrokerLease, error) {
	if b == nil {
		return nil, brokerOff(node)
	}
	if !sshsection.ValidNodeName(node) {
		return nil, brokerError(sshaccess.ClassInvalidNode, node, "Invalid node", "The node name is not valid.", "", false, nil)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for {
		if b.closed {
			return nil, brokerClosed(node)
		}
		n := b.node(node)
		if s := n.current; s != nil && !s.ended {
			s.users++
			s.lastUsed = b.now()
			if s.idle != nil {
				s.idle.Stop()
				s.idle = nil
			}
			return &BrokerLease{b: b, n: n, s: s}, nil
		}
		f := n.start
		if f != nil && f.canceled {
			// Every caller of this start left: it ends for nobody. A new
			// caller starts again once it has wound down.
			b.mu.Unlock()
			select {
			case <-f.done:
			case <-ctx.Done():
			}
			b.mu.Lock()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			continue
		}
		if f == nil {
			if n.failure != nil && (n.status.NeedsRetry || b.now().Before(n.status.RetryAt)) {
				return nil, n.failure
			}
			if err := b.makeRoom(n); err != nil {
				return nil, err
			}
			f = b.begin(n)
		}
		f.waiters++
		b.mu.Unlock()
		select {
		case <-f.done:
		case <-ctx.Done():
		}
		b.mu.Lock()
		f.waiters--
		select {
		case <-f.done:
		default:
			// The start goes on while another caller waits for it.
			if f.waiters == 0 {
				f.cancel()
				f.canceled = true
			}
			return nil, ctx.Err()
		}
		if f.err != nil {
			return nil, f.err
		}
	}
}

// Status is the state of node's broker. It starts nothing.
func (b *Brokers) Status(node string) BrokerStatus {
	if b == nil {
		return BrokerStatus{State: BrokerOff}
	}
	if err := b.bundled(); err != nil {
		return BrokerStatus{State: BrokerNotBundled, Failure: notBundled(node, err)}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if n, ok := b.nodes[node]; ok {
		return n.status
	}
	return BrokerStatus{State: BrokerIdle}
}

// Retry lets the next view start node's broker after a failed start, at
// once: the person asked for it.
func (b *Brokers) Retry(node string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if n, ok := b.nodes[node]; ok && n.failure != nil {
		n.failure, n.failures = nil, 0
		n.status = BrokerStatus{State: BrokerIdle, Since: b.now()}
	}
}

// Close stops every broker and start, and waits until they are gone.
func (b *Brokers) Close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		b.wg.Wait()
		return
	}
	b.closed = true
	b.cancel()
	for _, n := range b.nodes {
		if s := n.current; s != nil {
			b.end(n, s, BrokerIdle, nil)
		}
	}
	b.mu.Unlock()
	b.wg.Wait()
}

func (b *Brokers) node(name string) *brokerNode {
	n := b.nodes[name]
	if n == nil {
		n = &brokerNode{name: name, status: BrokerStatus{State: BrokerIdle, Since: b.now()}}
		b.nodes[name] = n
	}
	return n
}

// makeRoom closes the least recently used idle broker when MaxOpenBrokers
// run. The caller holds b.mu.
func (b *Brokers) makeRoom(starting *brokerNode) error {
	open := 0
	var oldest *brokerNode
	for _, n := range b.nodes {
		if n == starting || (n.current == nil || n.current.ended) && n.start == nil {
			continue
		}
		open++
		if s := n.current; s != nil && !s.ended && s.users == 0 &&
			(oldest == nil || s.lastUsed.Before(oldest.current.lastUsed)) {
			oldest = n
		}
	}
	if open < b.maxOpen {
		return nil
	}
	if oldest == nil {
		return brokerError(ClassBrokerLimit, starting.name, "Too many brokers running",
			"The plugin runs at most "+strconv.Itoa(b.maxOpen)+" brokers in one cluster, and every one is in use.",
			"Close the views of another node, then try again.", true, nil)
	}
	b.end(oldest, oldest.current, BrokerIdle, nil)
	return nil
}

// begin starts n's broker in the background. The caller holds b.mu.
func (b *Brokers) begin(n *brokerNode) *brokerStart {
	ctx, cancel := context.WithTimeout(b.ctx, brokerStartTimeout)
	f := &brokerStart{done: make(chan struct{}), cancel: cancel}
	n.start, n.status = f, BrokerStatus{State: BrokerStarting, Since: b.now()}
	b.wg.Go(func() {
		defer cancel()
		session, version, err := b.run(ctx, n.name)
		b.mu.Lock()
		defer b.mu.Unlock()
		defer close(f.done)
		n.start = nil
		if err == nil && b.closed {
			session.conn.Close()
			session.cancel()
			session.lease.Release()
			err = brokerClosed(n.name)
		}
		if err != nil {
			f.err = err
			if b.closed || errors.Is(err, context.Canceled) {
				n.status = BrokerStatus{State: BrokerIdle, Since: b.now()}
				return
			}
			b.failed(n, err)
			return
		}
		n.failure, n.failures = nil, 0
		session.lastUsed = b.now()
		n.current, n.status = session, BrokerStatus{State: BrokerReady, Since: b.now(), Version: version}
		b.idleLater(n, session)
		b.wg.Go(func() { b.watch(n, session) })
		b.log.Infow(b.ctx, "broker started", "node", n.name, "version", version)
	})
	return f
}

// failed keeps a start's failure and when a view may start again. The
// caller holds b.mu.
func (b *Brokers) failed(n *brokerNode, err error) {
	n.failures++
	failure, _ := errors.AsType[*sshaccess.Error](err)
	n.failure = err
	n.status = BrokerStatus{State: BrokerFailed, Since: b.now(), Failure: failure, NeedsRetry: !passing(err)}
	if !n.status.NeedsRetry {
		n.status.RetryAt = b.now().Add(brokerRetryDelays[min(n.failures, len(brokerRetryDelays))-1])
	}
	if failure != nil && failure.Class == ClassBrokerNotBundled {
		n.status.State = BrokerNotBundled
	}
	b.log.Warnw(b.ctx, "broker start failed", "node", n.name, "error_class", string(classOf(err)),
		"needs_retry", n.status.NeedsRetry)
}

// passing reports whether a failed start may pass by itself: the network,
// a busy node or a broker that did not come up. A refused login or host key,
// a missing passphrase, a failed upload, a node that cannot run the broker
// (it answered as another system or architecture, or has no sha256sum or
// shasum, which ends the deployment as it prepares the upload) and every
// failure not known to pass would only repeat, and wait for the person. A
// discovery that failed in transport may pass.
func passing(err error) bool {
	e, ok := errors.AsType[*sshaccess.Error](err)
	if !ok {
		return false
	}
	switch e.Class {
	case sshaccess.ClassNetwork, sshaccess.ClassConnectionLost, sshaccess.ClassNotAnswering,
		sshaccess.ClassSessionLimit, sshaccess.ClassTooManyNodes, ClassBrokerLimit:
		return true
	case ClassBrokerStart:
		if _, refused := errors.AsType[*client.Error](err); refused {
			return false
		}
		stage, ok := errors.AsType[*bootstrap.Error](err)
		switch {
		case !ok:
			return true
		case stage.Stage == "discovery":
			// Only a node that answered as another platform repeats; a
			// session refused or lost on the way may pass.
			return !errors.Is(err, bootstrap.ErrUnsupportedTarget)
		case stage.Stage == "selection":
			return false
		default:
			return stageWords(stage.Stage) != stageWords("upload")
		}
	default:
		return false
	}
}

// run starts the broker of node: an SSH lease, then the deployment over it.
// ctx bounds the start; it ends when the start's callers all left.
func (b *Brokers) run(ctx context.Context, node string) (*brokerSession, string, error) {
	if err := b.bundled(); err != nil {
		return nil, "", notBundled(node, err)
	}
	select {
	case b.starts <- struct{}{}:
		defer func() { <-b.starts }()
	case <-b.ctx.Done():
		return nil, "", brokerClosed(node)
	case <-ctx.Done():
		return nil, "", context.Canceled
	}
	ended := func(err error) error {
		switch {
		case b.ctx.Err() != nil:
			return brokerClosed(node)
		case errors.Is(ctx.Err(), context.Canceled):
			return context.Canceled
		default:
			return err
		}
	}
	lease, err := b.ssh.Acquire(ctx, node)
	if err != nil {
		return nil, "", ended(err)
	}
	// Until it is up, the broker ends with the start: at its deadline, or
	// when its callers all left.
	life, stop := context.WithCancel(b.ctx)
	unlink := context.AfterFunc(ctx, stop)
	conn, version, err := b.open(ctx, life, node, lease)
	if err == nil && !unlink() {
		conn.Close()
		err = ctx.Err()
	}
	if err != nil {
		stop()
		lease.Release()
		return nil, "", ended(err)
	}
	return &brokerSession{conn: conn, lease: lease, cancel: stop}, version, nil
}

// watch ends s when the broker or its SSH connection ends.
func (b *Brokers) watch(n *brokerNode, s *brokerSession) {
	var failure *sshaccess.Error
	select {
	case <-s.conn.Done():
		failure = brokerError(ClassBrokerLost, n.name, "Broker stopped",
			"The broker on "+n.name+" stopped.", "Open the view again to start it again.", true, nil)
	case <-s.lease.Ended():
		failure = brokerError(ClassBrokerLost, n.name, "Broker stopped",
			"The SSH connection to "+n.name+" ended, and the broker with it.", "Open the view again.", true, s.lease.Err())
	case <-b.ctx.Done():
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if s.ended || b.closed {
		return
	}
	b.log.Warnw(b.ctx, "broker lost", "node", n.name)
	b.end(n, s, BrokerLost, failure)
}

// end stops s and records state. The caller holds b.mu.
func (b *Brokers) end(n *brokerNode, s *brokerSession, state BrokerState, failure *sshaccess.Error) {
	if s.ended {
		return
	}
	s.ended = true
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	if n.current == s {
		n.current = nil
		n.status = BrokerStatus{State: state, Since: b.now(), Failure: failure}
	}
	b.wg.Go(func() {
		s.conn.Close()
		s.cancel()
		s.lease.Release()
	})
}

func (b *Brokers) release(n *brokerNode, s *brokerSession) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s.users--
	s.lastUsed = b.now()
	if s.users == 0 && !s.ended && !b.closed {
		b.idleLater(n, s)
	}
}

// idleLater closes s after the idle timeout unless a lease takes it first.
// The caller holds b.mu.
func (b *Brokers) idleLater(n *brokerNode, s *brokerSession) {
	if s.idle != nil {
		s.idle.Stop()
	}
	s.idle = time.AfterFunc(b.idle, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if s.users == 0 && !s.ended && !b.closed {
			b.log.Debugw(b.ctx, "broker idle, closing", "node", n.name)
			b.end(n, s, BrokerIdle, nil)
		}
	})
}

// bundledBroker reports whether this build has the broker. It writes
// nothing: only a start writes the broker to the cache.
func bundledBroker() error { return broker.Bundled() }

// ownerID names this plugin's broker sessions of one cluster, node and
// account on the node, so that bootstrap's cleanup of stale sessions never
// touches another program's.
func ownerID(cluster, node, user string) string {
	digest := sha256.Sum256([]byte(cluster + "\x00" + node + "\x00" + user))
	return "omniview-proxmox-" + hex.EncodeToString(digest[:12])
}

// grantSet is the broker's optional read authority.
type grantSet struct{ ProcessInventory, DriveTopology bool }

// brokerGrants are the only grants the broker gets, each for the view that
// reads it:
//   - ProcessInventory: the threads of a VM's QEMU process (Host view of a
//     VM), read for the one process the view names;
//   - DriveTopology: drives with serial, WWN, shelf and slot (Disks and
//     drives of a node, volumes in the Host view).
//
// Live values, processes, services, sockets and interfaces need no grant.
var brokerGrants = grantSet{ProcessInventory: true, DriveTopology: true}

// openBroker deploys the bundled broker over lease's SSH client and dials it.
// The broker is read-only: it gets brokerGrants and nothing else: no
// filesystem roots, no service or process control, no package authority and
// no remote cache.
func openBroker(ctx, life context.Context, node, owner string, lease *sshaccess.Lease) (brokerConn, string, error) {
	bundle, err := broker.Load()
	if err != nil {
		return nil, "", loadFailure(node, err)
	}
	conn, err := bootstrap.ConnectExec(life, &bootstrap.ExecOptions{
		Open: func(context.Context) (bootstrap.ExecTransport, error) {
			return bootstrap.NewSSHTransport(lease.Client()), nil
		},
		Manifest:              bundle.Manifest,
		ArtifactDir:           bundle.Dir,
		Protocol:              broker.Protocol,
		ExpectedOS:            broker.Platform,
		ExpectedArch:          broker.Arch,
		OwnerID:               owner,
		AllowProcessInventory: brokerGrants.ProcessInventory,
		AllowDriveTopology:    brokerGrants.DriveTopology,
	})
	if err != nil {
		return nil, "", startFailure(node, err)
	}
	// The client lives as long as the broker; the start's deadline bounds
	// only its handshake.
	abort := context.AfterFunc(ctx, func() { _ = conn.Close() })
	c, err := client.Dial(life, conn, client.Options{})
	if !abort() && err == nil {
		_ = c.Close()
		err = ctx.Err()
	}
	if err != nil {
		_ = conn.Close()
		return nil, "", startFailure(node, err)
	}
	done := make(chan struct{})
	go func() { _ = conn.Wait(); close(done) }()
	return &deployed{conn: conn, client: c, done: done}, bundle.Artifact.Version, nil
}

type deployed struct {
	conn   *bootstrap.Connection
	client *client.Client
	done   chan struct{}
}

func (d *deployed) Client() *client.Client { return d.client }
func (d *deployed) Done() <-chan struct{}  { return d.done }
func (d *deployed) Close() {
	_ = d.client.Close()
	_ = d.conn.Close()
}

func brokerError(class sshaccess.Class, node, title, message, suggestion string, retryable bool, err error) *sshaccess.Error {
	return &sshaccess.Error{Class: class, Node: node, Title: title, Message: message, Suggestion: suggestion,
		Retryable: retryable, Err: err}
}

func brokerOff(node string) *sshaccess.Error {
	return brokerError(ClassBrokerOff, node, "Broker not enabled",
		"This cluster does not let the plugin run the broker on its nodes.",
		"Set broker: {enabled: true} in the cluster's ssh section in clusters.yaml and restart the plugin.", false, nil)
}

func notBundled(node string, err error) *sshaccess.Error {
	return brokerError(ClassBrokerNotBundled, node, "Broker not bundled",
		"This build of the plugin does not contain the broker.",
		"Install a release of the plugin, or build it with make broker.", false, err)
}

// loadFailure words a broker that could not be written to this computer's
// cache for a start: a build without it is not bundled; a cache that cannot
// take it says where, with the home directory written as ~.
func loadFailure(node string, err error) *sshaccess.Error {
	cache, ok := errors.AsType[*broker.CacheError](err)
	if !ok {
		return notBundled(node, err)
	}
	dir := "the user cache directory"
	if cache.Dir != "" {
		dir = cache.Dir
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if rest, below := strings.CutPrefix(dir, home+string(filepath.Separator)); below {
				dir = filepath.Join("~", rest)
			}
		}
	}
	return brokerError(ClassBrokerCache, node, "Broker cache not writable",
		"The plugin could not write the broker to "+dir+" on this computer before starting it on "+node+".",
		"Check that this account can write there and that no other file or directory is in the way, then press Try again.", false, err)
}

func brokerClosed(node string) *sshaccess.Error {
	return brokerError(ClassBrokerClosed, node, "Connection stopped",
		"The Omniview connection to this cluster was stopped.", "Connect to the cluster again.", false, nil)
}

// startFailure words a failed deployment or handshake. The node's own text
// (stderr) is never shown; the stage is.
func startFailure(node string, err error) *sshaccess.Error {
	message := "Starting the broker on " + node + " failed."
	if stage, ok := errors.AsType[*bootstrap.Error](err); ok {
		message = "Starting the broker on " + node + " failed while " + stageWords(stage.Stage) + "."
	}
	if remote, ok := errors.AsType[*client.Error](err); ok {
		message = "The broker on " + node + " refused the plugin's client (" + remote.Code.String() + ")."
	}
	suggestion := "Check that the node runs Linux on amd64 and that its SSH account can write to /tmp or its home directory."
	if stage, ok := errors.AsType[*bootstrap.Error](err); ok && stageWords(stage.Stage) == stageWords("upload") {
		suggestion = "The broker needs a directory that the SSH account can write and run programs from: /tmp or its home directory. " +
			"Check that one of them is not mounted noexec and has free space."
	}
	return brokerError(ClassBrokerStart, node, "Broker did not start", message, suggestion, true, err)
}

func stageWords(stage string) string {
	switch stage {
	case "discovery", "selection":
		return "checking the node's system"
	case "prepare", "upload", "artifact":
		return "uploading the broker"
	case "transport", "start", "script", "authority":
		return "starting it"
	default:
		return "in stage " + stage
	}
}

func classOf(err error) sshaccess.Class {
	if e, ok := errors.AsType[*sshaccess.Error](err); ok {
		return e.Class
	}
	return "other"
}
