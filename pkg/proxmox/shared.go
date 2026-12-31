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
	// actionSlots are reserved for writes and the reads that belong to an action, and the connection check.
	actionSlots = 2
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

// idleConnTimeout is the most the client keeps a connection that nothing uses. pveproxy closes an idle
// keep-alive connection after serverIdle; a request sent on a connection it has just closed is not answered.
var idleConnTimeout = 3 * time.Second

var (
	// serverIdle is pveproxy's keep-alive limit (AnyEvent.pm: timeout = 5).
	serverIdle = 5 * time.Second
	// idleReserve is what stays between the request's arrival and the server's limit.
	idleReserve = 500 * time.Millisecond
)

// idleLimit is how long a connection with a round trip of rtt may stay idle and still be sent a request: the
// request leaves idle after the last answer arrived and reaches the server one round trip after the server
// finished it, which must be before the server closes. Never above idleConnTimeout; 0 when nothing is left.
func idleLimit(rtt time.Duration) time.Duration {
	return max(0, min(idleConnTimeout, serverIdle-rtt-idleReserve))
}

// slotWait is how long a request waits for a free slot before it fails with a PoolBusyError. The request's own
// time limit (requestTimeout) starts when it has its slot.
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

// errIdleLimit is what a connection that is too old for a request answers it: nothing was written, so net/http
// sends the request on a new connection, also a write.
var errIdleLimit = errors.New("connection idle beyond the limit of the server")

// idleConn is a connection to the API that knows its own idle limit, from how long its connect took.
type idleConn struct {
	net.Conn
	limit  time.Duration
	refuse atomic.Bool
}

func (c *idleConn) Write(p []byte) (int, error) {
	if c.refuse.Load() {
		return 0, errIdleLimit
	}
	return c.Conn.Write(p)
}

// dialIdle dials and measures the round trip as the time of the TCP connect.
func dialIdle(ctx context.Context, network, addr string) (net.Conn, error) {
	start := time.Now()
	conn, err := plainDialer.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	return &idleConn{Conn: conn, limit: idleLimit(time.Since(start))}, nil
}

var plainDialer = &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}

// guardIdle marks the connection a request is about to use as unusable when it was idle beyond its limit. It
// is called when the transport has chosen the connection, before anything is written to it.
func guardIdle() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		if !info.Reused || !info.WasIdle {
			return
		}
		raw := info.Conn
		if tc, ok := raw.(*tls.Conn); ok {
			raw = tc.NetConn()
		}
		if ic, ok := raw.(*idleConn); ok && info.IdleTime > ic.limit {
			ic.refuse.Store(true)
		}
	}}
}

// pool is the connections to one API, and how many requests of each class use them at once.
type pool struct {
	transport *http.Transport
	http      *http.Client
	slots     [classes]chan struct{}
}

func newPool(tlsCfg *tls.Config) *pool {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsCfg
	transport.DialContext = dialIdle
	transport.IdleConnTimeout = idleConnTimeout
	transport.MaxIdleConnsPerHost = backgroundSlots + listSlots + actionSlots
	// HTTP/1.1 only, as pveproxy: the idle rule is about one request at a time on a connection.
	transport.ForceAttemptHTTP2 = false
	transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	// The client has no Timeout: the request's own limit starts once it has a slot.
	p := &pool{transport: transport, http: &http.Client{Transport: transport}}
	p.slots[classBackground] = make(chan struct{}, backgroundSlots)
	p.slots[classList] = make(chan struct{}, listSlots)
	p.slots[classAction] = make(chan struct{}, actionSlots)
	return p
}

// acquire waits for a free slot of the class; release gives it back.
func (p *pool) acquire(ctx context.Context, cl class) (release func(), err error) {
	slots := p.slots[cl]
	release = func() { <-slots }
	select {
	case slots <- struct{}{}:
		return release, nil
	default:
	}
	timer := time.NewTimer(slotWait)
	defer timer.Stop()
	select {
	case slots <- struct{}{}:
		return release, nil
	case <-timer.C:
		return nil, &PoolBusyError{Waited: slotWait, Slots: cap(slots)}
	case <-ctx.Done():
		return nil, ctx.Err()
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
