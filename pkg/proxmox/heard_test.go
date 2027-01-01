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
	c.heard.now = func() time.Time { return now }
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

// A 401 or 403 since says that the token no longer works, and cancels what was heard. Another failure does not.
func TestARefusalOfTheTokenCancelsWhatWasHeard(t *testing.T) {
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		s := newHeardServer(t)
		c := heardClient(t, s)
		if _, err := c.Version(context.Background()); err != nil {
			t.Fatal(err)
		}
		s.status.Store(int32(code))
		if _, err := c.Version(context.Background()); err == nil {
			t.Fatalf("%d: no error", code)
		}
		if _, ok := c.RecentAnswer(time.Minute); ok {
			t.Fatalf("%d: an answer is recent after the refusal", code)
		}
	}
	s := newHeardServer(t)
	c := heardClient(t, s)
	if _, err := c.Version(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.status.Store(http.StatusInternalServerError)
	if _, err := c.Version(context.Background()); err == nil {
		t.Fatal("no error")
	}
	if _, ok := c.RecentAnswer(time.Minute); !ok {
		t.Fatal("a failing server, which says nothing of the token, cancelled the answer")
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
