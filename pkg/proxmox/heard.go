package proxmox

import (
	"errors"
	"net/http"
	"sync"
	"time"
)

// heard is what a client knows of its own last answers from the API, for the check of the connection. A busy link
// makes a check that dials a new connection slow (2.4 s at best on a link of 800 ms, one lost packet from 10 s), while
// answers to the plugin's own reads arrive all the time. The answer to a read that arrived a moment ago, with this
// token, on this client, proves what the check asks: the API is there and takes the token.
//
// It is per client, never shared between clients of one API identity or between clusters: a client is made at each
// start and at each change of the configuration, and a new one has heard nothing, so its first check is the real
// call.
type heard struct {
	mu sync.Mutex
	// answeredMono is when the last answer with a 2xx status arrived in full, read with Go's monotonic clock, and
	// answeredWall the same moment on the wall clock; both are zero after a 401 since, and before any answer.
	answeredMono, answeredWall time.Time
	// monoNow and wallNow are the clocks; a test sets them. The wall clock has no monotonic reading.
	monoNow, wallNow func() time.Time
}

func (h *heard) mono() time.Time {
	if h.monoNow != nil {
		return h.monoNow()
	}
	return time.Now()
}

func (h *heard) wall() time.Time {
	if h.wallNow != nil {
		return h.wallNow()
	}
	return time.Now().Round(0)
}

// note records the outcome of a request that carried the client's token. An answer with 2xx is heard, when it
// brought a result: a write that wants no result says nothing more than that the server took it. A 401 says that the
// token no longer works (a revoked or wrong token), and cancels what was heard. A 403 does not: a token that lacks
// one permission is refused one request and is good for others, and would lose this help for ever. Any other failure
// says nothing of the token: a link that fails shows at the next check that has to make the real call, at most
// maxAge later.
func (h *heard) note(err error, hadResult bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err == nil {
		if hadResult {
			h.answeredMono, h.answeredWall = h.mono(), h.wall()
		}
		return
	}
	if api, ok := errors.AsType[*APIError](err); ok && api.StatusCode == http.StatusUnauthorized {
		h.answeredMono, h.answeredWall = time.Time{}, time.Time{}
	}
}

// recent is how long ago the last answer arrived, when that is within maxAge. The age is the larger of what the
// monotonic clock and the wall clock say: on Linux the monotonic clock stands still while a laptop sleeps, so an
// answer from before the sleep would look young, and the wall clock shows it. A wall clock that went back says
// nothing true of the age, so then no answer was heard.
func (h *heard) recent(maxAge time.Duration) (time.Duration, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.answeredMono.IsZero() {
		return 0, false
	}
	mono := h.mono().Sub(h.answeredMono)
	wall := h.wall().Sub(h.answeredWall)
	if wall < 0 || mono < 0 {
		return 0, false
	}
	age := max(mono, wall)
	return age, age <= maxAge
}

// RecentAnswer says how long ago an answer from the API arrived at this client, when it was within maxAge: a 2xx to a
// request with the client's own token, and no 401 since. Only the answer of a request that completed counts.
func (c *Client) RecentAnswer(maxAge time.Duration) (time.Duration, bool) {
	return c.heard.recent(maxAge)
}

// ForgetAnswers drops what the client has heard, so that its next check is the real call: after a start, and whenever
// what the client knows of the API may have changed.
func (c *Client) ForgetAnswers() {
	c.heard.mu.Lock()
	defer c.heard.mu.Unlock()
	c.heard.answeredMono, c.heard.answeredWall = time.Time{}, time.Time{}
}
