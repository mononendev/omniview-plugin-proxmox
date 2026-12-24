package metric

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	sdkmetric "github.com/omniviewdev/plugin-sdk/pkg/v1/metric"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// body is a resource body as the host passes it.
func body(fields map[string]any) *resourcev2.Value {
	v, err := resourcev2.ValueFromNative(fields)
	if err != nil {
		panic(err)
	}
	return &v
}

// now anchors every test; the fake RRD holds one sample per minute for the
// last 70 minutes, with cpu = minute/100 and gaps (nulls) at minutes 3 and 1.
var now = time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)

type fakeRRD struct {
	mu       sync.Mutex
	requests []string // "path?timeframe"
	status   int
}

func (f *fakeRRD) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api2/json")
	f.requests = append(f.requests, path+"?"+r.URL.Query().Get("timeframe"))
	if f.status != 0 {
		w.WriteHeader(f.status)
		return
	}
	if path == "/cluster/resources" {
		_, _ = w.Write([]byte(`{"data":[{"id":"lxc/1000","type":"lxc","vmid":1000,"node":"ares"},{"id":"qemu/101","type":"qemu","vmid":101,"node":"ares"}]}`))
		return
	}
	var b strings.Builder
	b.WriteString(`{"data":[`)
	for m := 70; m >= 1; m-- {
		ts := now.Add(-time.Duration(m) * time.Minute).Unix()
		if m < 70 {
			b.WriteByte(',')
		}
		if m == 3 || m == 1 {
			fmt.Fprintf(&b, `{"time":%d,"cpu":null,"mem":null}`, ts)
			continue
		}
		fmt.Fprintf(&b, `{"time":%d,"cpu":%g,"iowait":0.01,"memused":%d,"memtotal":4096,"mem":%d,"maxmem":8192,`+
			`"netin":10,"netout":20,"diskread":30,"diskwrite":40,"loadavg":1.5,"rootused":100,"roottotal":200}`,
			ts, float64(m)/100, m, m)
	}
	// The newest sample has not been consolidated yet.
	fmt.Fprintf(&b, `,{"time":%d}]}`, now.Unix())
	_, _ = w.Write([]byte(b.String()))
}

func (f *fakeRRD) lastRequest() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[len(f.requests)-1]
}

func newFake(t *testing.T) (*fakeRRD, *proxmox.Client) {
	t.Helper()
	f := &fakeRRD{}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	client, err := proxmox.NewClient(proxmox.Cluster{ID: "c", URL: srv.URL, TokenID: "root@pam!t", TokenSecret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	return f, client
}

func target(token, typ, id string) sdkmetric.ResourceMetricTarget {
	return sdkmetric.ResourceMetricTarget{
		Token: token,
		Reference: resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{
			Provider: pluginID, Authority: "c", Type: typ, Scope: []resourcev2.ScopeEntry{}, ID: id,
		}},
		Route: resourcev2.AccessRoute{Connection: "c"},
	}
}

func current(targets []sdkmetric.ResourceMetricTarget, ids ...string) sdkmetric.ResourceMetricsQuery {
	return sdkmetric.ResourceMetricsQuery{
		Source: source("c"), Targets: targets, MetricIDs: ids, Shape: shapeCurrent,
	}
}

func ranged(targets []sdkmetric.ResourceMetricTarget, start, end time.Time, ids ...string) sdkmetric.ResourceMetricsQuery {
	return sdkmetric.ResourceMetricsQuery{
		Source: source("c"), Targets: targets, MetricIDs: ids, Shape: shapeRange,
		StartTime: start, EndTime: end, Step: time.Minute,
	}
}

// answer runs q and holds the response to the SDK's own rules.
func answer(t *testing.T, client *proxmox.Client, q sdkmetric.ResourceMetricsQuery) map[[2]string]sdkmetric.ResourceMetricResult {
	t.Helper()
	resp := run(context.Background(), client, q, now)
	if err := sdkmetric.ValidateResourceMetricsResponse(q, resp); err != nil {
		t.Fatalf("response is not valid: %v", err)
	}
	if !resp.Complete || len(resp.Results) != len(q.Targets)*len(q.MetricIDs) {
		t.Fatalf("response is not complete: %+v", resp)
	}
	out := map[[2]string]sdkmetric.ResourceMetricResult{}
	for _, r := range resp.Results {
		out[[2]string{r.ResourceToken, r.MetricID}] = r
	}
	return out
}

func TestRangeKeepsTheRatioAndFiltersToTheWindow(t *testing.T) {
	f, client := newFake(t)
	got := answer(t, client, ranged(
		[]sdkmetric.ResourceMetricTarget{target("n", keyNode, "node/ares")},
		now.Add(-10*time.Minute), now.Add(-2*time.Minute), "cpu", "memory"))

	if req := f.lastRequest(); req != "/nodes/ares/rrddata?hour" {
		t.Errorf("requested %s", req)
	}
	cpu := got[[2]string{"n", "cpu"}]
	if cpu.Status != statusOK || cpu.Value != nil {
		t.Fatalf("cpu = %+v", cpu)
	}
	// Minutes 10..2 are in the window; minute 3 has no sample.
	if len(cpu.Points) != 8 {
		t.Fatalf("cpu points = %+v", cpu.Points)
	}
	if first := cpu.Points[0]; !first.Time.Equal(now.Add(-10*time.Minute)) || *first.Value != 0.10 {
		t.Errorf("first point = %v %v, want ratio 0.10 at -10m", first.Time, *first.Value)
	}
	if last := cpu.Points[len(cpu.Points)-1]; !last.Time.Equal(now.Add(-2*time.Minute)) || *last.Value != 0.02 {
		t.Errorf("last point = %v %v, want ratio 0.02 at -2m", last.Time, *last.Value)
	}
	if mem := got[[2]string{"n", "memory"}]; *mem.Points[0].Value != 10 {
		t.Errorf("node memory read %v, want memused", *mem.Points[0].Value)
	}
}

func TestRangeTimeframeFollowsTheStart(t *testing.T) {
	f, client := newFake(t)
	for _, tc := range []struct {
		back time.Duration
		want string
	}{
		{time.Hour, "hour"},
		{6 * time.Hour, "day"},
		{24 * time.Hour, "day"},
		{7 * 24 * time.Hour, "week"},
		{30 * 24 * time.Hour, "month"},
		{365 * 24 * time.Hour, "year"},
	} {
		answer(t, client, ranged(
			[]sdkmetric.ResourceMetricTarget{target("v", keyVM, "qemu/101")}, now.Add(-tc.back), now, "cpu"))
		if got := f.lastRequest(); got != "/nodes/ares/qemu/101/rrddata?"+tc.want {
			t.Errorf("start %v requested %s, want timeframe %s", tc.back, got, tc.want)
		}
	}
}

func TestCurrentIsTheLatestRecordedSample(t *testing.T) {
	_, client := newFake(t)
	ids := make([]string, len(guestSeries))
	for i, s := range guestSeries {
		ids[i] = s.id
	}
	got := answer(t, client, current([]sdkmetric.ResourceMetricTarget{target("c", keyContainer, "lxc/1000")}, ids...))

	// The newest sample is empty and minute 3 is null, so cpu comes from minute 2.
	cpu := got[[2]string{"c", "cpu"}]
	if cpu.Status != statusOK || *cpu.Value != 0.02 || !cpu.ObservedAt.Equal(now.Add(-2*time.Minute)) || cpu.Window != time.Minute {
		t.Errorf("cpu = %+v", cpu)
	}
	if cpu.Points != nil {
		t.Errorf("current result carries points: %+v", cpu.Points)
	}
	for id, want := range map[string]float64{"memory": 2, "memory_total": 8192, "net_in": 10, "net_out": 20, "disk_read": 30, "disk_write": 40} {
		if r := got[[2]string{"c", id}]; r.Status != statusOK || *r.Value != want {
			t.Errorf("%s = %+v, want %v", id, r, want)
		}
	}
}

func TestNodeMetricsAndGuestOnlyMetrics(t *testing.T) {
	_, client := newFake(t)
	got := answer(t, client, current([]sdkmetric.ResourceMetricTarget{target("n", keyNode, "node/ares")},
		"iowait", "load", "rootfs", "rootfs_total", "memory_total", "disk_read"))
	for id, want := range map[string]float64{"iowait": 0.01, "load": 1.5, "rootfs": 100, "rootfs_total": 200, "memory_total": 4096} {
		if r := got[[2]string{"n", id}]; r.Status != statusOK || *r.Value != want {
			t.Errorf("%s = %+v, want %v", id, r, want)
		}
	}
	if r := got[[2]string{"n", "disk_read"}]; r.Status != statusUnsupported || r.Value != nil {
		t.Errorf("disk_read on a node = %+v, want unsupported", r)
	}
}

func TestGuestNodesComeFromOneClusterReadPerBatch(t *testing.T) {
	f, client := newFake(t)
	got := answer(t, client, current([]sdkmetric.ResourceMetricTarget{
		target("a", keyContainer, "lxc/1000"), target("b", keyVM, "qemu/101"), target("c", keyVM, "qemu/999"),
	}, "cpu"))
	f.mu.Lock()
	lookups := 0
	for _, r := range f.requests {
		if strings.HasPrefix(r, "/cluster/resources") {
			lookups++
		}
	}
	f.mu.Unlock()
	if lookups != 1 {
		t.Errorf("cluster lookups = %d, want 1 for the batch", lookups)
	}
	if got[[2]string{"a", "cpu"}].Status != statusOK || got[[2]string{"b", "cpu"}].Status != statusOK {
		t.Errorf("known guests = %+v %+v", got[[2]string{"a", "cpu"}], got[[2]string{"b", "cpu"}])
	}
	if r := got[[2]string{"c", "cpu"}]; r.Status != statusMissing || r.Value != nil {
		t.Errorf("unknown guest = %+v, want missing", r)
	}
}

func TestNoClusterReadWithoutGuests(t *testing.T) {
	f, client := newFake(t)
	answer(t, client, current([]sdkmetric.ResourceMetricTarget{target("n", keyNode, "node/ares")}, "cpu"))
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.requests {
		if strings.HasPrefix(r, "/cluster/resources") {
			t.Errorf("node-only query read %s", r)
		}
	}
}

func TestForbiddenIsDeniedAndNamesThePrivilege(t *testing.T) {
	f, client := newFake(t)
	f.status = http.StatusForbidden
	got := answer(t, client, current([]sdkmetric.ResourceMetricTarget{target("n", keyNode, "node/ares")}, "cpu"))
	if r := got[[2]string{"n", "cpu"}]; r.Status != statusDenied || !strings.Contains(r.Message, "Sys.Audit on /nodes/ares") {
		t.Errorf("node = %+v", r)
	}
	// With the guest lookup refused the guest cannot be located either.
	got = answer(t, client, current([]sdkmetric.ResourceMetricTarget{target("v", keyVM, "qemu/101")}, "cpu"))
	if r := got[[2]string{"v", "cpu"}]; r.Status != statusDenied {
		t.Errorf("guest = %+v", r)
	}
}

func TestUnknownResourceTypeIsUnsupported(t *testing.T) {
	_, client := newFake(t)
	got := answer(t, client, current([]sdkmetric.ResourceMetricTarget{target("s", "proxmox::v1::Storage", "storage/ares/local")}, "cpu"))
	if r := got[[2]string{"s", "cpu"}]; r.Status != statusUnsupported {
		t.Errorf("storage = %+v", r)
	}
}

func TestQueryNeedsAConnectionOfTheSource(t *testing.T) {
	if _, err := queryResources(&types.PluginContext{Context: context.Background()}, current(nil)); err == nil {
		t.Error("query without a connection was answered")
	}
	pc := &types.PluginContext{Context: context.Background(), Connection: &types.Connection{ID: "other"}}
	if _, err := queryResources(pc, current([]sdkmetric.ResourceMetricTarget{target("n", keyNode, "node/ares")}, "cpu")); err == nil {
		t.Error("query for another connection's source was answered")
	}
}

func TestCatalogIsAdmittedAndFinite(t *testing.T) {
	pc := &types.PluginContext{Context: context.Background(), Connection: &types.Connection{ID: "c"}}
	units := map[string]string{
		"cpu": "ratio", "iowait": "ratio", "memory": "bytes", "memory_total": "bytes", "rootfs": "bytes", "rootfs_total": "bytes",
		"net_in": "bytes_per_second", "net_out": "bytes_per_second", "disk_read": "bytes_per_second",
		"disk_write": "bytes_per_second", "load": "count",
	}
	for key, want := range map[string]string{
		keyNode:      "cpu,iowait,memory,memory_total,rootfs,rootfs_total,net_in,net_out,load",
		keyVM:        "cpu,memory,memory_total,net_in,net_out,disk_read,disk_write",
		keyContainer: "cpu,memory,memory_total,net_in,net_out,disk_read,disk_write",
	} {
		c, err := catalog(pc, sdkmetric.ResourceMetricsCatalogRequest{Source: source("c"), ResourceKey: key})
		if err != nil {
			t.Fatal(err)
		}
		if err := sdkmetric.ValidateResourceMetricsCatalog(c); err != nil {
			t.Errorf("%s: %v", key, err)
		}
		if c.MaxTargets != 64 || c.MaxSampleAge != 3*time.Minute || !c.Source.Native || c.Source.PluginID != "proxmox" {
			t.Errorf("%s catalog = %+v", key, c)
		}
		var ids []string
		for _, d := range c.Metrics {
			ids = append(ids, d.ID)
			if d.Unit != units[d.ID] || len(d.Shapes) != 2 || d.ResourceKey != key {
				t.Errorf("%s descriptor %+v", key, d)
			}
		}
		if strings.Join(ids, ",") != want {
			t.Errorf("%s metrics %v, want %s", key, ids, want)
		}
	}
	if _, err := catalog(pc, sdkmetric.ResourceMetricsCatalogRequest{Source: source("other"), ResourceKey: keyNode}); err == nil {
		t.Error("catalog of another connection's source was answered")
	}
}
