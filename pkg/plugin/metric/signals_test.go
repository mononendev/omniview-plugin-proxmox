package metric

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	sdksignals "github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/signalstest"
	"github.com/omniviewdev/plugin-sdk/pkg/types"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// lender lends one connection, and waits while it is held.
type lender struct {
	conn types.Connection
	mu   sync.Mutex
	gate chan struct{}
}

func (l *lender) WithConnection(ctx context.Context, _ resourcev2.AccessRoute, use func(context.Context, types.Connection) error) error {
	l.mu.Lock()
	gate := l.gate
	l.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return use(ctx, l.conn)
}

func (l *lender) hold() func() {
	gate := make(chan struct{})
	l.mu.Lock()
	l.gate = gate
	l.mu.Unlock()
	return func() {
		l.mu.Lock()
		l.gate = nil
		l.mu.Unlock()
		close(gate)
	}
}

func newSignals(t *testing.T) (*fakeRRD, *lender, *signalsProvider) {
	t.Helper()
	f := &fakeRRD{}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	file := filepath.Join(t.TempDir(), "clusters.yaml")
	config := "clusters:\n  - id: c\n    url: " + srv.URL + "\n    token_id: root@pam!t\n    token_secret: s\n"
	if err := os.WriteFile(file, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	l := &lender{conn: types.Connection{ID: "c", Data: map[string]any{proxmox.ConnectionDataConfigFile: file}}}
	p := &signalsProvider{now: func() time.Time { return now }}
	p.BindConnectionContextProvider(l)
	return f, l, p
}

func subject(typ, id string) sdksignals.QuerySubject {
	ref := target("", typ, id).Reference
	return sdksignals.QuerySubject{PluginID: pluginID, Subject: resourcev2.Subject{
		Route: resourcev2.AccessRoute{Connection: "c"}, Reference: &ref,
	}}
}

func TestSignalsRefuseMoreSubjectsThanOneReadTakes(t *testing.T) {
	f, _, p := newSignals(t)
	subjects := make([]sdksignals.QuerySubject, maxTargets+1)
	for i := range subjects {
		subjects[i] = subject(keyVM, fmt.Sprintf("qemu/%d", 100+i))
	}
	_, err := p.Query(t.Context(), sdksignals.QueryRequest{
		Connection: "c", Subjects: subjects, Signals: []string{"cpu"},
		Window: sdksignals.ReadWindow{Current: &sdksignals.CurrentRead{}}, Deadline: time.Second,
	})
	var refused *sdksignals.ProviderError
	if !errors.As(err, &refused) || refused.Kind() != sdksignals.FailTooLarge {
		t.Fatalf("got %v", err)
	}
	if len(f.requests) != 0 {
		t.Fatalf("Proxmox was asked %v", f.requests)
	}
	// As many subjects as one read takes are read.
	ask(t, p, query(sdksignals.ReadWindow{Current: &sdksignals.CurrentRead{}}, []string{"cpu"}, subjects[:maxTargets]...))
}

func micro(minutesAgo int) int64 {
	return now.Add(-time.Duration(minutesAgo) * time.Minute).UnixMicro()
}

func query(window sdksignals.ReadWindow, signals []string, subjects ...sdksignals.QuerySubject) sdksignals.QueryRequest {
	return sdksignals.QueryRequest{Connection: "c", Subjects: subjects, Signals: signals, Window: window, Deadline: time.Minute}
}

func ask(t *testing.T, p *signalsProvider, request sdksignals.QueryRequest) []sdksignals.Frame {
	t.Helper()
	response, err := p.Query(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if err := response.Validate(); err != nil {
		t.Fatalf("response is not valid: %v", err)
	}
	return response.Frames
}

func TestSignalsKeepTheContract(t *testing.T) {
	_, l, p := newSignals(t)
	signalstest.Run(t, p, signalstest.Fixtures{
		Connection: "c",
		Subjects:   []sdksignals.QuerySubject{subject(keyNode, "node/ares"), subject(keyVM, "qemu/101"), subject(keyContainer, "lxc/404")},
		At:         now.UnixMicro(),
		Window:     sdksignals.Window{From: micro(5), To: micro(2), Step: time.Minute.Microseconds()},
		Numbers: []signalstest.Number{
			{Signal: "cpu", Subject: 0, Value: 0.02, ObservedAt: micro(2)},
			{Signal: "memory", Subject: 1, Value: 2, ObservedAt: micro(2)},
			{Signal: "cpu", Subject: 2, Gap: true}, // not in the cluster
		},
		Series: []signalstest.SeriesPoints{{
			Signal: "cpu", Subject: 1, ObservedAt: micro(2),
			Points: []signalstest.Point{
				{At: micro(5), Value: 0.05}, {At: micro(4), Value: 0.04}, {At: micro(3), Gap: true}, {At: micro(2), Value: 0.02},
			},
		}},
		Hold: l.hold,
	})
}

func TestARangeCoarserThanTheArchiveHasTheMeanOfEachStep(t *testing.T) {
	_, _, p := newSignals(t)
	step := 5 * time.Minute
	frames := ask(t, p, query(sdksignals.ReadWindow{Range: &sdksignals.Window{
		From: micro(20), To: micro(5), Step: step.Microseconds(),
	}}, []string{"memory"}, subject(keyNode, "node/ares")))
	times, values := frames[0].Fields[0], frames[0].Fields[1]
	// The fake holds the minutes before now as the value, so a step ends with the mean of its five minutes.
	for i, want := range []float64{22, 17, 12, 7} {
		if times.TimeAt(i) != micro(20-5*i) || values.Numbers[i] != want {
			t.Errorf("slot %d = %d %v, want %d %v", i, times.TimeAt(i), values.Numbers[i], micro(20-5*i), want)
		}
	}
	if frames[0].Rows != 4 {
		t.Errorf("rows = %d", frames[0].Rows)
	}
}

func TestARangeFinerThanTheArchiveHasNoPointBetweenItsSamples(t *testing.T) {
	_, _, p := newSignals(t)
	frames := ask(t, p, query(sdksignals.ReadWindow{Range: &sdksignals.Window{
		From: micro(10), To: micro(5), Step: (20 * time.Second).Microseconds(),
	}}, []string{"memory"}, subject(keyNode, "node/ares")))
	if frames[0].Rows != 6 || frames[0].Fields[1].IsNull(1) {
		t.Fatalf("frame = %+v", frames[0])
	}
}

func TestSignalsSayThatTheTokenMayNotReadMetrics(t *testing.T) {
	f, _, p := newSignals(t)
	f.status = http.StatusForbidden
	for name, window := range map[string]sdksignals.ReadWindow{
		"current": {Current: &sdksignals.CurrentRead{At: now.UnixMicro()}},
		"range":   {Range: &sdksignals.Window{From: micro(5), To: micro(2), Step: time.Minute.Microseconds()}},
	} {
		frame := ask(t, p, query(window, []string{"cpu"}, subject(keyNode, "node/ares")))[0]
		denied := frame.Meta.Status == sdksignals.StatusDenied
		if window.Current != nil {
			denied = int(frame.Fields[2].Codes[0]) == sdksignals.StatusDenied.Code()
		}
		if !denied {
			t.Errorf("%s: frame = %+v", name, frame)
		}
	}
}

func TestASampleThatIsTooOldIsNoCurrentValue(t *testing.T) {
	_, _, p := newSignals(t)
	p.now = func() time.Time { return now.Add(10 * time.Minute) }
	frame := ask(t, p, query(sdksignals.ReadWindow{Current: &sdksignals.CurrentRead{At: now.UnixMicro()}},
		[]string{"cpu"}, subject(keyNode, "node/ares")))[0]
	if !frame.Fields[1].IsNull(0) || int(frame.Fields[2].Codes[0]) != sdksignals.StatusMissing.Code() {
		t.Errorf("frame = %+v", frame)
	}
}
