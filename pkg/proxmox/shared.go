package proxmox

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptrace"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/trace"
)

// Slots of one API identity's connections, by what a request is for. Every class uses the same transport and
// so the same warm connections; a class only bounds how many of its requests run at once, so that no class
// can starve another: slow background reads never hold up the shared list, a person's action or the
// connection check.
const (
	// backgroundSlots bound the reads of facts, RRD, Ceph and the guest config.
	backgroundSlots = 4
	// listSlots is reserved for GET /cluster/resources, which every source needs: the read that is current, and one
	// that a write made stale and that has not ended yet.
	listSlots = 2
	// actionSlots are reserved for writes and the reads that belong to an action, and the connection check. The
	// plugin sets no Chosen list (it has no planner), so a bulk action over a selection reaches it as one
	// ActionRequest per row; the SDK runs such calls concurrently ("Calls may run concurrently",
	// action_access.go) and bounds nothing itself, so the host decides how many are at once: 20 starts at the
	// same time are normal. Each runs find, start and then a status read a second until its task ends: a few
	// slots would make such a selection several times slower than it was, so the slots are not a bound between
	// actions: they are the SDK's MaxChosen, and only keep an action from waiting behind reads.
	actionSlots = 64
	// NodePartReads bounds the node-part facts reads, which take background slots.
	NodePartReads = 2
)

type class int

const (
	classBackground class = iota
	classList
	classAction
	classes
)

var (
	// serverIdle is pveproxy's keep-alive limit (AnyEvent.pm: timeout = 5), until a server says another in a
	// Keep-Alive header.
	serverIdle = 5 * time.Second
	// idleReserve is what stays between the request's arrival and the server's limit.
	idleReserve = 500 * time.Millisecond
)

// idleLimit is how long a connection to a server that closes idle connections after server, with a round trip of
// rtt, may stay idle and still be sent a request: the request leaves idle after the last answer arrived and
// reaches the server one round trip after the server finished it, which must be before the server closes. 0 when
// nothing is left.
func idleLimit(server, rtt time.Duration) time.Duration {
	return max(0, server-rtt-idleReserve)
}

// slotWait is how long a request waits for a free slot while no slot of its class is given back, before it
// fails with a PoolBusyError. A request whose class makes progress keeps waiting. The request's own time limit
// (requestTimeout) starts when it has its slot.
var slotWait = 15 * time.Second

// shareWindow is how much older than the moment of its caller a read may be and still be shared with it: the
// readers of one poll round start within it, a later round or a reader who comes later reads anew.
var shareWindow = 2 * time.Second

// PoolBusyError is a request that found every slot of its class taken until it gave up. Nothing was sent.
type PoolBusyError struct {
	Waited time.Duration
	Slots  int
}

func (e *PoolBusyError) Error() string {
	return fmt.Sprintf("proxmox api: no free connection after %s: %d requests are still waiting for an answer", e.Waited.Round(time.Millisecond), e.Slots)
}

// IsBusy says whether err is a request that found no free slot: nothing was sent, and nothing is known of the API.
func IsBusy(err error) bool { return isBusy(err) }

// isBusy says whether err is a request that found no free slot.
func isBusy(err error) bool {
	var busy *PoolBusyError
	return errors.As(err, &busy)
}

// notSentError is a failure to make a connection: nothing of any request was written. A write that fails so was
// never sent.
type notSentError struct{ err error }

func (e *notSentError) Error() string { return e.err.Error() }
func (e *notSentError) Unwrap() error { return e.err }

// idleConn is a connection to the API that closes itself before the server does: when nothing has used it for
// the limit that its connect time leaves. The transport then never offers it to a request, so a request is never
// written to a connection that is about to be closed, whatever its body.
type idleConn struct {
	net.Conn
	rtt    time.Duration
	server time.Duration

	mu   sync.Mutex
	last time.Time
	// busy counts the requests that use the connection: it is idle only when none does. The transport puts a
	// connection back as soon as its answer is read, so a second request can take it while the first has not
	// given it back yet.
	busy   int
	closed bool
	timer  *time.Timer
}

func (c *idleConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.mu.Lock()
		c.last = time.Now()
		c.mu.Unlock()
	}
	return n, err
}

func (c *idleConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.last = time.Now()
	c.mu.Unlock()
	return c.Conn.Write(p)
}

func (c *idleConn) Close() error {
	c.mu.Lock()
	c.closed = true
	if c.timer != nil {
		c.timer.Stop()
	}
	c.mu.Unlock()
	return c.Conn.Close()
}

func (c *idleConn) limit() time.Duration { return idleLimit(c.server, c.rtt) }

// use marks the connection as taken by one more request.
func (c *idleConn) use() {
	c.mu.Lock()
	c.busy++
	if c.timer != nil {
		c.timer.Stop()
	}
	c.mu.Unlock()
}

// release gives the connection back from one request; it is idle again, from the last byte that crossed it, when
// no request is left.
func (c *idleConn) release() {
	c.mu.Lock()
	if c.busy > 0 {
		c.busy--
	}
	if c.busy == 0 && !c.closed {
		c.resetLocked(max(0, c.limit()-time.Since(c.last)))
	}
	c.mu.Unlock()
}

func (c *idleConn) resetLocked(d time.Duration) {
	if c.timer == nil {
		c.timer = time.AfterFunc(d, c.expire)
		return
	}
	c.timer.Reset(d)
}

func (c *idleConn) expire() {
	c.mu.Lock()
	if c.busy > 0 || c.closed {
		c.mu.Unlock()
		return
	}
	if idle := time.Since(c.last); idle < c.limit() {
		c.resetLocked(c.limit() - idle)
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.mu.Unlock()
	_ = c.Conn.Close()
}

// dialHandoff is how long a new connection may wait for the request that dialed it, whatever its limit: the
// transport hands it over at once. One that no request takes (its request found an idle connection first) is
// closed at its limit after that.
const dialHandoff = time.Second

// newIdleConn wraps a connection that is ready for requests, whose connect took rtt: its limit runs from now.
func newIdleConn(conn net.Conn, rtt time.Duration) *idleConn {
	c := &idleConn{Conn: conn, rtt: rtt, server: serverIdle, last: time.Now()}
	c.arm()
	return c
}

func (c *idleConn) arm() {
	c.mu.Lock()
	c.last = time.Now()
	c.resetLocked(max(c.limit(), dialHandoff))
	c.mu.Unlock()
}

// handshakeTimeout is how long the TLS handshake of a new connection may take.
var handshakeTimeout = 10 * time.Second

// maxDials bounds the connections that a pool makes at once, handshakes included: pveproxy drops connections
// when too many are waiting for their first request (some of 64 at once, none of 320 at 16, on a real one).
// A dial that waits for a slot while its request is served by a connection that came free still runs afterwards:
// net/http ends the context of a dial only when the idle connections are all closed, not when the request is
// served, and the plugin cannot tell from the dial which request it was for. Its connection joins the idle pool
// and closes at its limit.
const maxDials = 16

// dialIdle dials a connection that no TLS follows here (the one to a proxy) and measures the round trip as the
// time of the TCP connect.
func dialIdle(ctx context.Context, network, addr string) (net.Conn, error) {
	start := time.Now()
	conn, err := plainDialer.DialContext(ctx, network, addr)
	if err != nil {
		return nil, &notSentError{err}
	}
	return newIdleConn(conn, time.Since(start)), nil
}

// dialTLS makes a connection with its TLS handshake, at most maxDials at once. Its idle limit runs from the end
// of the handshake. It is checked as the transport would: the certificate always, no session is kept. A failure
// to make it is a notSentError, and is not tried again here: a retry into the same burst fails the same way.
func (p *pool) dialTLS(ctx context.Context, network, addr string) (net.Conn, error) {
	select {
	case p.dials <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-p.dials }()
	start := time.Now()
	raw, err := plainDialer.DialContext(ctx, network, addr)
	if err != nil {
		return nil, &notSentError{err}
	}
	rtt := time.Since(start)
	cfg := p.tlsCfg.Clone()
	if cfg.ServerName == "" {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			host = addr
		}
		cfg.ServerName = host
	}
	// HTTP/1.1 only, as pveproxy: the idle rule is about one request at a time on a connection.
	cfg.NextProtos = []string{"http/1.1"}
	ic := &idleConn{Conn: raw, rtt: rtt, server: serverIdle, last: time.Now()}
	conn := tls.Client(ic, cfg)
	// Go's own TLS path bounds the handshake at 10 s; this one must too, or a server that accepts and says nothing
	// holds a dial slot for ever. The TCP connect has its 30 s from the dialer, as in 0.5.3.
	hctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	if err := conn.HandshakeContext(hctx); err != nil {
		_ = raw.Close()
		if ctx.Err() == nil && hctx.Err() != nil {
			// Its own limit, not the caller's: say so, and not as a deadline that the caller set.
			err = fmt.Errorf("the server accepted the connection but did not answer the TLS handshake within %s", handshakeTimeout)
		}
		return nil, &notSentError{err}
	}
	ic.arm()
	return conn, nil
}

var plainDialer = &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}

// connTrack follows the connections one request used (more than one when the transport sent it again).
type connTrack struct {
	mu    sync.Mutex
	conns []*idleConn
}

// trace marks each connection the transport chooses as taken before anything is written to it.
func (t *connTrack) trace() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		raw := info.Conn
		if tc, ok := raw.(*tls.Conn); ok {
			raw = tc.NetConn()
		}
		if ic, ok := raw.(*idleConn); ok {
			ic.use()
			t.mu.Lock()
			t.conns = append(t.conns, ic)
			t.mu.Unlock()
		}
	}}
}

// done gives the connections back, once the answer is read.
func (t *connTrack) done() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, c := range t.conns {
		c.release()
	}
}

// pool is the connections to one API, and how many requests of each class use them at once.
type pool struct {
	transport *http.Transport
	http      *http.Client
	slots     [classes]chan struct{}
	dials     chan struct{}
	tlsCfg    *tls.Config
	// released counts the slots given back, so that a waiter can tell progress from a stall.
	released [classes]atomic.Uint64
}

func newPool(tlsCfg *tls.Config) *pool {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsCfg
	transport.DialContext = dialIdle
	// The connections close themselves (idleConn).
	transport.IdleConnTimeout = 0
	transport.MaxIdleConnsPerHost = backgroundSlots + listSlots + actionSlots
	// HTTP/1.1 only, as pveproxy: the idle rule is about one request at a time on a connection.
	transport.ForceAttemptHTTP2 = false
	transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	// The client has no Timeout: the request's own limit starts once it has a slot.
	p := &pool{transport: transport, http: &http.Client{Transport: transport}, dials: make(chan struct{}, maxDials), tlsCfg: tlsCfg}
	transport.DialTLSContext = p.dialTLS
	p.slots[classBackground] = make(chan struct{}, backgroundSlots)
	p.slots[classList] = make(chan struct{}, listSlots)
	p.slots[classAction] = make(chan struct{}, actionSlots)
	return p
}

// acquire waits for a free slot of the class; release gives it back. It gives up only when no slot of the class
// was given back during slotWait: while the slots make progress, the request keeps its place in the queue.
func (p *pool) acquire(ctx context.Context, cl class) (release func(), err error) {
	slots := p.slots[cl]
	release = func() { <-slots; p.released[cl].Add(1) }
	select {
	case slots <- struct{}{}:
		return release, nil
	default:
	}
	seen := p.released[cl].Load()
	started := time.Now()
	timer := time.NewTimer(slotWait)
	defer timer.Stop()
	for {
		select {
		case slots <- struct{}{}:
			return release, nil
		case <-timer.C:
			if now := p.released[cl].Load(); now != seen {
				seen = now
				timer.Reset(slotWait)
				continue
			}
			return nil, &PoolBusyError{Waited: time.Since(started), Slots: cap(slots)}
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// apiKey is a hash of everything that makes two clients the same API identity: the same server, token, trust and
// TLS mode. It holds no secret in clear.
type apiKey [sha256.Size]byte

func keyOf(c Cluster, ca []byte) apiKey {
	h := sha256.New()
	for _, part := range [][]byte{[]byte(c.URL), []byte(c.TokenID), []byte(c.TokenSecret), ca} {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(part)))
		h.Write(n[:])
		h.Write(part)
	}
	if c.InsecureSkipVerify {
		h.Write([]byte{1})
	} else {
		h.Write([]byte{0})
	}
	var k apiKey
	h.Sum(k[:0])
	return k
}

// apiShared is what the clients of one API identity share: the connections, and the reads that sources, pages and
// timers would otherwise repeat.
type apiShared struct {
	key  apiKey
	refs int // guarded by registry
	pool *pool
	// resources is the whole /cluster/resources list, shared by moment; a write drops it.
	resources flights[[]ClusterResource]
	// rrd shares the RRD reads of one path and timeframe.
	rrd flights[[]RRDPoint]
}

var registry = struct {
	sync.Mutex
	m map[apiKey]*apiShared
}{m: map[apiKey]*apiShared{}}

func acquireShared(key apiKey, tlsCfg *tls.Config) *apiShared {
	registry.Lock()
	defer registry.Unlock()
	if s, ok := registry.m[key]; ok {
		s.refs++
		return s
	}
	s := &apiShared{key: key, refs: 1, pool: newPool(tlsCfg)}
	registry.m[key] = s
	return s
}

func (s *apiShared) release() {
	registry.Lock()
	s.refs--
	last := s.refs == 0
	if last && registry.m[s.key] == s {
		delete(registry.m, s.key)
	}
	registry.Unlock()
	if last {
		s.pool.transport.CloseIdleConnections()
	}
}

// clientRef gives a client's reference back once: when it is closed, or when it is collected without it.
type clientRef struct {
	once   sync.Once
	shared *apiShared
}

func (r *clientRef) release() { r.once.Do(r.shared.release) }

func newClientRef(c *Client, s *apiShared) *clientRef {
	ref := &clientRef{shared: s}
	runtime.AddCleanup(c, func(r *clientRef) { r.release() }, ref)
	return ref
}

type roundKey struct{}

// WithRound marks the reads of one poll round, which began at start: they share a read that began no earlier than
// shareWindow before it, whichever source asks first.
func WithRound(ctx context.Context, start time.Time) context.Context {
	return context.WithValue(ctx, roundKey{}, start)
}

func roundStart(ctx context.Context) (time.Time, bool) {
	t, ok := ctx.Value(roundKey{}).(time.Time)
	return t, ok
}

type actionKey struct{}

// forAction marks the reads that belong to a person's action: they use the action pool.
func forAction(ctx context.Context) context.Context { return context.WithValue(ctx, actionKey{}, true) }

func isAction(ctx context.Context) bool { v, _ := ctx.Value(actionKey{}).(bool); return v }

// flight is one read that callers share.
type flight[V any] struct {
	started time.Time
	gen     uint64
	done    chan struct{}
	val     V
	err     error
	waiters int
	cancel  context.CancelFunc
}

// flights shares reads by moment: a caller joins the newest read of its key that is running or that began no
// earlier than shareWindow before its reference moment, and that no invalidate has dropped. A read that failed is
// not kept. A caller whose context ends leaves; the read goes on for the others and ends when none is left.
type flights[V any] struct {
	mu  sync.Mutex
	gen uint64
	m   map[string]*flight[V]
}

// invalidate drops every read: one that began before is never joined by a caller that comes after.
func (g *flights[V]) invalidate() {
	g.mu.Lock()
	g.gen++
	clear(g.m)
	g.mu.Unlock()
}

func (g *flights[V]) do(ctx context.Context, key string, now, ref time.Time, read func(context.Context) (V, error)) (V, error) {
	g.mu.Lock()
	f := g.m[key]
	if f == nil || f.gen != g.gen || f.started.Before(ref.Add(-shareWindow)) {
		// The read belongs to no caller: it has the first one's trace, and nothing else of its context (its
		// round, its class, its values).
		rctx, cancel := context.WithCancel(trace.ContextWithSpan(context.Background(), trace.SpanFromContext(ctx)))
		f = &flight[V]{started: now, gen: g.gen, done: make(chan struct{}), cancel: cancel}
		if g.m == nil {
			g.m = map[string]*flight[V]{}
		}
		for k, e := range g.m {
			select {
			case <-e.done:
				if e.started.Before(ref.Add(-shareWindow)) {
					delete(g.m, k)
				}
			default:
			}
		}
		g.m[key] = f
		go func() {
			v, err := read(rctx)
			g.mu.Lock()
			f.val, f.err = v, err
			if err != nil && g.m[key] == f {
				delete(g.m, key)
			}
			g.mu.Unlock()
			close(f.done)
			cancel()
		}()
	}
	f.waiters++
	g.mu.Unlock()

	select {
	case <-f.done:
	case <-ctx.Done():
		select {
		case <-f.done:
		default:
			g.mu.Lock()
			f.waiters--
			if f.waiters == 0 {
				f.cancel()
				if g.m[key] == f {
					delete(g.m, key)
				}
			}
			g.mu.Unlock()
			var zero V
			return zero, ctx.Err()
		}
	}
	return f.val, f.err
}
