package proxmox

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// server answers /version with the status it is told, and counts the requests.
type heardServer struct {
	*httptest.Server
	status atomic.Int32
	calls  atomic.Int32
}

func newHeardServer(t *testing.T) *heardServer {
	t.Helper()
	s := &heardServer{}
	s.status.Store(http.StatusOK)
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		s.calls.Add(1)
		if code := int(s.status.Load()); code != http.StatusOK {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"errors":{}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"version":"9.0","release":"9.0","repoid":"x"}}`))
	}))
	t.Cleanup(s.Close)
	return s
}

func heardClient(t *testing.T, s *heardServer) *Client {
	t.Helper()
	c, err := NewClient(Cluster{ID: "c", URL: s.URL, TokenID: "root@pam!t", TokenSecret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

// A client that heard nothing has no recent answer; a 2xx answer to its token makes one, for a limited time only.
func TestAnAnswerIsRecentOnlyWithinItsAge(t *testing.T) {
	s := newHeardServer(t)
	c := heardClient(t, s)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	c.heard.monoNow = func() time.Time { return now }
	c.heard.wallNow = func() time.Time { return now }
	if _, ok := c.RecentAnswer(15 * time.Second); ok {
		t.Fatal("a client that heard nothing has a recent answer")
	}
	if _, err := c.Version(context.Background()); err != nil {
		t.Fatal(err)
	}
	now = now.Add(7 * time.Second)
	if age, ok := c.RecentAnswer(15 * time.Second); !ok || age != 7*time.Second {
		t.Fatalf("after 7 s: %v %v", age, ok)
	}
	now = now.Add(8 * time.Second)
	if _, ok := c.RecentAnswer(15 * time.Second); !ok {
		t.Fatal("at 15 s the answer is still recent")
	}
	now = now.Add(time.Second)
	if _, ok := c.RecentAnswer(15 * time.Second); ok {
		t.Fatal("an answer of 16 s ago is recent")
	}
}

// A 401 since says that the token no longer works (revoked or wrong), and cancels what was heard. A 403 does not: a
// token that lacks one permission is refused one request and is good for others. Another failure does not either.
func TestOnlyA401CancelsWhatWasHeard(t *testing.T) {
	for _, c := range []struct {
		code     int
		canceled bool
	}{{http.StatusUnauthorized, true}, {http.StatusForbidden, false}, {http.StatusInternalServerError, false}} {
		s := newHeardServer(t)
		client := heardClient(t, s)
		if _, err := client.Version(context.Background()); err != nil {
			t.Fatal(err)
		}
		s.status.Store(int32(c.code))
		if _, err := client.Version(context.Background()); err == nil {
			t.Fatalf("%d: no error", c.code)
		}
		if _, ok := client.RecentAnswer(time.Minute); ok == c.canceled {
			t.Fatalf("%d: recent answer is %v after it", c.code, ok)
		}
	}
}

// Go's monotonic clock stands still while a laptop sleeps on Linux, so an answer from before the sleep looks young on
// it. The age is the larger of the two clocks; a wall clock that went back means that no answer was heard.
func TestTheAgeIsTheLargerOfTheMonotonicAndTheWallClock(t *testing.T) {
	s := newHeardServer(t)
	c := heardClient(t, s)
	mono := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	wall := mono
	c.heard.monoNow = func() time.Time { return mono }
	c.heard.wallNow = func() time.Time { return wall }
	if _, err := c.Version(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The computer slept for an hour: the monotonic clock advanced 2 s, the wall clock an hour.
	mono, wall = mono.Add(2*time.Second), wall.Add(time.Hour)
	if age, ok := c.RecentAnswer(15 * time.Second); ok {
		t.Fatalf("an answer from before the sleep is recent: %v", age)
	}
	// Both agree: recent, with the age of the larger.
	mono, wall = mono.Add(-2*time.Second), wall.Add(-time.Hour+3*time.Second)
	if age, ok := c.RecentAnswer(15 * time.Second); !ok || age != 3*time.Second {
		t.Fatalf("%v %v", age, ok)
	}
	// The wall clock was set back: no answer was heard.
	wall = wall.Add(-time.Minute)
	if _, ok := c.RecentAnswer(time.Hour); ok {
		t.Fatal("an answer is recent after the wall clock went back")
	}
}

// A write that wants no result is not a sign that the API answers the plugin's reads: it is not heard.
func TestAWriteWithoutAResultIsNotHeard(t *testing.T) {
	s := newHeardServer(t)
	c := heardClient(t, s)
	if err := c.post(context.Background(), TaskWrite, "/nodes/n/qemu/1/status/start", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.RecentAnswer(time.Minute); ok {
		t.Fatal("a write without a result was heard")
	}
}

// What one client heard is not heard by another, also of the same API identity, nor after ForgetAnswers.
func TestWhatOneClientHeardIsNotHeardByAnother(t *testing.T) {
	s := newHeardServer(t)
	first, second := heardClient(t, s), heardClient(t, s)
	if _, err := first.Version(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := second.RecentAnswer(time.Minute); ok {
		t.Fatal("a second client answers for the first")
	}
	first.ForgetAnswers()
	if _, ok := first.RecentAnswer(time.Minute); ok {
		t.Fatal("a client that forgot has a recent answer")
	}
}
