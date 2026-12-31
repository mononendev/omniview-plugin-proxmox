package proxmox

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"net/http"
	"runtime"
	"sync"
	"time"
)

// poolSlots is how many requests of one pool run at once, so how many connections the pool opens; a request
// beyond waits for a connection that is warm, which costs a round trip, instead of opening a new one, which
// costs three.
const poolSlots = 4

// idleConnTimeout is how long the client keeps a connection that nothing uses. pveproxy closes an idle
// keep-alive connection after 5 s; a request sent on a connection it has just closed is not answered. The
// connection must be dropped here first, with room for the round trip of the request that would use it (idle plus
// round trip stays below 5 s up to a round trip of 2 s).
var idleConnTimeout = 3 * time.Second

// slotWait is how long a request waits for a free slot of its pool before it fails with a PoolBusyError. The
// request's own time limit (requestTimeout) starts when it has its slot.
var slotWait = 15 * time.Second

// shareWindow is how much older than the moment of its caller a read may be and still be shared with it: the
// readers of one poll round start within it, a later round or a reader who comes later reads anew.
var shareWindow = 2 * time.Second

// PoolBusyError is a request that found every slot of its pool taken until it gave up.
type PoolBusyError struct {
	Waited time.Duration
	Slots  int
}

func (e *PoolBusyError) Error() string {
	return fmt.Sprintf("proxmox api: no free connection after %s: %d requests are still waiting for an answer", e.Waited.Round(time.Second), e.Slots)
}

// pool is the connections to one API with a bound on the requests that use them at once.
type pool struct {
	transport *http.Transport
	http      *http.Client
	slots     chan struct{}
}

func newPool(tlsCfg *tls.Config) *pool {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsCfg
	transport.IdleConnTimeout = idleConnTimeout
	transport.MaxIdleConnsPerHost = poolSlots
	// The client has no Timeout: the request's own limit starts once it has a slot.
	return &pool{transport: transport, http: &http.Client{Transport: transport}, slots: make(chan struct{}, poolSlots)}
}

// acquire waits for a free slot; release gives it back.
func (p *pool) acquire(ctx context.Context) (release func(), err error) {
	release = func() { <-p.slots }
	select {
	case p.slots <- struct{}{}:
		return release, nil
	default:
	}
	timer := time.NewTimer(slotWait)
	defer timer.Stop()
	select {
	case p.slots <- struct{}{}:
		return release, nil
	case <-timer.C:
		return nil, &PoolBusyError{Waited: slotWait, Slots: cap(p.slots)}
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
// timers would otherwise repeat. User actions have their own pool so that they never wait behind slow reads.
type apiShared struct {
	key        apiKey
	refs       int // guarded by registry
	background *pool
	action     *pool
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
	s := &apiShared{key: key, refs: 1, background: newPool(tlsCfg), action: newPool(tlsCfg.Clone())}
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
		s.background.transport.CloseIdleConnections()
		s.action.transport.CloseIdleConnections()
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
		rctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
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
