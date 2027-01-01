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
	// answeredAt is when the last answer with a 2xx status arrived in full, for a request with the client's token;
	// zero after a 401 or 403 since, and before any.
	answeredAt time.Time
	// now is the clock; a test sets it.
	now func() time.Time
}

func (h *heard) clock() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

// note records the outcome of a request that carried the client's token. An answer with 2xx is heard. A 401 or 403
// says that the token no longer works, and cancels what was heard. Any other failure says nothing of the token: a
// link that fails shows at the next check that has to make the real call, at most maxAge later.
func (h *heard) note(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err == nil {
		h.answeredAt = h.clock()
		return
	}
	if api, ok := errors.AsType[*APIError](err); ok && (api.StatusCode == http.StatusUnauthorized || api.StatusCode == http.StatusForbidden) {
		h.answeredAt = time.Time{}
	}
}

// recent is how long ago the last answer arrived, when that is within maxAge.
func (h *heard) recent(maxAge time.Duration) (time.Duration, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.answeredAt.IsZero() {
		return 0, false
	}
	age := h.clock().Sub(h.answeredAt)
	return age, age >= 0 && age <= maxAge
}

// RecentAnswer says how long ago an answer from the API arrived at this client, when it was within maxAge: a 2xx to a
// request with the client's own token, and no 401 or 403 since. Only the answer of a request that completed counts.
func (c *Client) RecentAnswer(maxAge time.Duration) (time.Duration, bool) {
	return c.heard.recent(maxAge)
}

// ForgetAnswers drops what the client has heard, so that its next check is the real call: after a start, and whenever
// what the client knows of the API may have changed.
func (c *Client) ForgetAnswers() {
	c.heard.mu.Lock()
	defer c.heard.mu.Unlock()
	c.heard.answeredAt = time.Time{}
}
