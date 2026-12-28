package metric

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	sdksignals "github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/signalstest"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// signalRig serves the fake RRD to a signals provider; hold keeps every read waiting until it is released.
type signalRig struct {
	fake *fakeRRD
	url  string
	mu   sync.Mutex
	gate chan struct{}
}

func newSignalRig(t *testing.T) (*signalRig, *signalProvider) {
	t.Helper()
	rig := &signalRig{fake: &fakeRRD{}}
	srv := httptest.NewServer(rig.fake)
	t.Cleanup(srv.Close)
	rig.url = srv.URL
	return rig, &signalProvider{now: func() time.Time { return now }, lend: rig.lend}
}

// lend makes a client of its own for each read, so that no connection outlives the read that opened it.
func (r *signalRig) lend(ctx context.Context, route resourcev2.AccessRoute, use func(context.Context, *proxmox.Client) error) error {
	r.mu.Lock()
	gate := r.gate
	r.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	client, err := proxmox.NewClient(proxmox.Cluster{ID: route.Connection, URL: r.url, TokenID: "root@pam!t", TokenSecret: "s"})
	if err != nil {
		return err
	}
	defer client.Close()
	return use(ctx, client)
}

func (r *signalRig) hold() func() {
	gate := make(chan struct{})
	r.mu.Lock()
	r.gate = gate
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.gate == gate {
			r.gate = nil
			close(gate)
		}
	}
}

func signalSubject(typ, id string) sdksignals.QuerySubject {
	t := target("", typ, id)
	return sdksignals.QuerySubject{PluginID: pluginID, Subject: resourcev2.Subject{Route: t.Route, Reference: &t.Reference}}
}

// The fake RRD's minute m before now holds cpu m/100 and memory m (the node's memused, the guest's mem); minutes 3 and
// 1 have neither.
func minute(m int) int64 { return now.Add(-time.Duration(m) * time.Minute).UnixMicro() }

func TestSignalsKeepTheContract(t *testing.T) {
	rig, provider := newSignalRig(t)
	fixtures := signalstest.Fixtures{
		Connection: "c",
		Subjects:   []sdksignals.QuerySubject{signalSubject(keyNode, "node/ares"), signalSubject(keyVM, "qemu/101")},
		At:         now.UnixMicro(),
		Window:     sdksignals.Window{From: minute(70), To: minute(1), Step: time.Minute.Microseconds()},
		Hold:       rig.hold,
	}
	for subject := range fixtures.Subjects {
		fixtures.Numbers = append(fixtures.Numbers,
			signalstest.Number{Signal: "cpu", Subject: subject, Value: 0.02, ObservedAt: minute(2)},
			signalstest.Number{Signal: "memory", Subject: subject, Value: 2, ObservedAt: minute(2)},
		)
		cpu := signalstest.SeriesPoints{Signal: "cpu", Subject: subject}
		memory := signalstest.SeriesPoints{Signal: "memory", Subject: subject}
		for m := 70; m >= 1; m-- {
			gap := m == 3 || m == 1
			cpu.Points = append(cpu.Points, signalstest.Point{At: minute(m), Value: float64(m) / 100, Gap: gap})
			memory.Points = append(memory.Points, signalstest.Point{At: minute(m), Value: float64(m), Gap: gap})
		}
		fixtures.Series = append(fixtures.Series, cpu, memory)
	}
	signalstest.Run(t, provider, fixtures)
}

func query(subjects []sdksignals.QuerySubject, window sdksignals.ReadWindow, signals ...string) sdksignals.QueryRequest {
	return sdksignals.QueryRequest{Connection: "c", Subjects: subjects, Signals: signals, Window: window, Deadline: 10 * time.Second}
}

func TestACurrentReadSaysWhyAMetricHasNoValue(t *testing.T) {
	rig, provider := newSignalRig(t)
	node, other := signalSubject(keyNode, "node/ares"), signalSubject("proxmox::v1::Storage", "storage/ares/local")
	response, err := provider.Query(t.Context(), query([]sdksignals.QuerySubject{node, other}, sdksignals.ReadWindow{Current: &sdksignals.CurrentRead{At: now.UnixMicro()}}, "cpu", "disk_read"))
	if err != nil {
		t.Fatal(err)
	}
	if err := response.Validate(); err != nil {
		t.Fatal(err)
	}
	status := func(frame, row int) sdksignals.Status {
		return sdksignals.StatusFromCode(int(response.Frames[frame].Fields[2].Codes[row]))
	}
	if got := response.Frames[0].Fields[1].Numbers[0]; got != 0.02 || status(0, 0) != sdksignals.StatusOK {
		t.Fatalf("the node's cpu is %v (%s), want 0.02", got, status(0, 0))
	}
	// A node records no disk I/O, and a storage has no RRD of its own here.
	for frame, row := range map[int]int{1: 0} {
		if got := status(frame, row); got != sdksignals.StatusUnsupported {
			t.Fatalf("frame %d row %d is %s, want unsupported", frame, row, got)
		}
	}
	if got := status(0, 1); got != sdksignals.StatusUnsupported {
		t.Fatalf("the storage's cpu is %s, want unsupported", got)
	}

	rig.fake.status = http.StatusForbidden
	response, err = provider.Query(t.Context(), query([]sdksignals.QuerySubject{node}, sdksignals.ReadWindow{Current: &sdksignals.CurrentRead{At: now.UnixMicro()}}, "cpu"))
	if err != nil {
		t.Fatal(err)
	}
	if got := status(0, 0); got != sdksignals.StatusDenied {
		t.Fatalf("a forbidden read is %s, want denied", got)
	}
}

// guests returns n guests, qemu/101, qemu/102 and so on.
func guests(n int) []sdksignals.QuerySubject {
	out := make([]sdksignals.QuerySubject, n)
	for i := range out {
		out[i] = signalSubject(keyVM, "qemu/"+strconv.Itoa(101+i))
	}
	return out
}

func TestARangeWhoseAnswerCannotFitIsRefusedBeforeProxmoxIsAsked(t *testing.T) {
	rig, provider := newSignalRig(t)
	// 2 subjects × 3 signals × 1,681 slots of 24 minutes over four weeks: 10,086 points, more than a response holds.
	window := sdksignals.Window{From: now.Add(-28 * 24 * time.Hour).UnixMicro(), To: now.UnixMicro(), Step: (24 * time.Minute).Microseconds()}
	_, err := provider.Query(t.Context(), query(guests(2), sdksignals.ReadWindow{Range: &window}, "cpu", "memory", "net_in"))
	if sdksignals.ProviderErrorKindOf(err) != sdksignals.FailTooLarge {
		t.Fatalf("the read is answered with %v, want too large", err)
	}
	if len(rig.fake.requests) != 0 {
		t.Fatalf("Proxmox was asked: %v", rig.fake.requests)
	}
	// The same window for one subject and signal fits.
	if _, err := provider.Query(t.Context(), query(guests(1), sdksignals.ReadWindow{Range: &window}, "cpu")); err != nil {
		t.Fatal(err)
	}
}

func TestMoreTargetsThanAQueryReadsAreRefusedBeforeProxmoxIsAsked(t *testing.T) {
	rig, provider := newSignalRig(t)
	_, err := provider.Query(t.Context(), query(guests(maxTargets+1), sdksignals.ReadWindow{Current: &sdksignals.CurrentRead{At: now.UnixMicro()}}, "cpu"))
	if sdksignals.ProviderErrorKindOf(err) != sdksignals.FailTooLarge {
		t.Fatalf("the read is answered with %v, want too large", err)
	}
	if len(rig.fake.requests) != 0 {
		t.Fatalf("Proxmox was asked: %v", rig.fake.requests)
	}
	if _, err := provider.Query(t.Context(), query(guests(maxTargets), sdksignals.ReadWindow{Current: &sdksignals.CurrentRead{At: now.UnixMicro()}}, "cpu")); err != nil {
		t.Fatal(err)
	}
}

func TestARangeIsOnTheGridThatWasAsked(t *testing.T) {
	_, provider := newSignalRig(t)
	// Ten-minute slots over the last hour: each is the mean of the samples in it.
	step := (10 * time.Minute).Microseconds()
	window := sdksignals.Window{From: minute(60), To: minute(10), Step: step}
	response, err := provider.Query(t.Context(), query([]sdksignals.QuerySubject{signalSubject(keyVM, "qemu/101")}, sdksignals.ReadWindow{Range: &window}, "cpu"))
	if err != nil {
		t.Fatal(err)
	}
	if err := response.Validate(); err != nil {
		t.Fatal(err)
	}
	frame := response.Frames[0]
	if !frame.Fields[0].OnGrid() || frame.Fields[0].Grid.From != window.From || frame.Fields[0].Grid.Step != step || frame.Rows != 6 {
		t.Fatalf("the series is not on the grid that was asked: %+v rows %d", frame.Fields[0].Grid, frame.Rows)
	}
	// The slot of minute 60 holds minutes 60 to 51, the last slot only minute 10.
	if got := frame.Fields[1].Numbers[0]; got < 0.555-1e-9 || got > 0.555+1e-9 {
		t.Fatalf("the first slot is %v, want 0.555", got)
	}
	if got := frame.Fields[1].Numbers[5]; got != 0.10 {
		t.Fatalf("the last slot is %v, want 0.10", got)
	}
}
