package metric

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	logging "github.com/omniviewdev/plugin-sdk/log"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	sdkmetric "github.com/omniviewdev/plugin-sdk/pkg/v1/metric"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// queryTimeout bounds one query.
const queryTimeout = 30 * time.Second

func logger() logging.Logger { return logging.Default().Named("proxmox.metric") }

// errFields classifies err for a log line; it never carries the error text,
// which may come from the Proxmox API.
func errFields(err error) []any {
	outcome, class, status := proxmox.ClassifyError(err)
	kv := []any{"outcome", outcome, "error_class", class}
	if status > 0 {
		kv = append(kv, "http_response_status_code", status)
	}
	return kv
}

// Result statuses of the finite protocol.
const (
	statusOK          = "ok"
	statusMissing     = "missing"
	statusUnsupported = "unsupported"
	statusDenied      = "denied"
	statusFailed      = "failed"
)

// source is the native source of a connection.
func source(connection string) sdkmetric.MetricSourceRef {
	return sdkmetric.MetricSourceRef{PluginID: pluginID, ConnectionID: connection, Native: true}
}

func connectionOf(pc *types.PluginContext) (*types.Connection, error) {
	if pc == nil || pc.Context == nil || pc.Connection == nil || pc.Connection.ID == "" {
		return nil, resourcev2.NewError("INVALID_REQUEST", "Metrics need a caller context and a connection.")
	}
	return pc.Connection, pc.Context.Err()
}

// catalog lists the metrics of one resource key.
func catalog(pc *types.PluginContext, req sdkmetric.ResourceMetricsCatalogRequest) (*sdkmetric.ResourceMetricsCatalog, error) {
	conn, err := connectionOf(pc)
	if err != nil {
		return nil, err
	}
	src := source(conn.ID)
	if req.Source != src {
		return nil, resourcev2.NewError("INVALID_REQUEST", "The catalog source does not match the selected connection.")
	}
	out := &sdkmetric.ResourceMetricsCatalog{Source: src, MaxTargets: maxTargets, MaxSampleAge: maxSampleAge}
	k, ok := kinds[req.ResourceKey]
	if !ok {
		return out, nil
	}
	out.Metrics = make([]sdkmetric.FiniteMetricDescriptor, len(k.series))
	for i, s := range k.series {
		out.Metrics[i] = sdkmetric.FiniteMetricDescriptor{
			ID: s.id, Name: s.name, ResourceKey: req.ResourceKey, Unit: s.unit,
			Shapes: []string{shapeCurrent, shapeRange}, Description: s.description,
		}
	}
	return out, nil
}

// queryResources answers one result for every target and metric.
func queryResources(pc *types.PluginContext, q sdkmetric.ResourceMetricsQuery) (*sdkmetric.ResourceMetricsResponse, error) {
	conn, err := connectionOf(pc)
	if err != nil {
		return nil, err
	}
	if q.Source != source(conn.ID) {
		return nil, resourcev2.NewError("INVALID_REQUEST", "The query source does not match the selected connection.")
	}
	client, err := proxmox.ClientForConnection(conn)
	if err != nil {
		logger().Debugw(pc.Context, "metric client unavailable", errFields(err)...)
		return nil, resourcev2.NewError("UNAVAILABLE", "Cannot create the Proxmox API client ("+describeClass(err)+").")
	}
	ctx, cancel := context.WithTimeout(pc.Context, queryTimeout)
	defer cancel()
	return run(ctx, client, q, time.Now()), nil
}

// queryStats is what a query learned, for its span.
type queryStats struct {
	targets, reads, points int
}

// run answers q; now anchors the RRD windows.
func run(ctx context.Context, client *proxmox.Client, q sdkmetric.ResourceMetricsQuery, now time.Time) *sdkmetric.ResourceMetricsResponse {
	ctx, span := proxmox.Tracer().Start(ctx, "proxmox.metric.query", trace.WithAttributes(
		attribute.String("shape", q.Shape), attribute.Int("targets", len(q.Targets)),
	))
	st := &queryStats{targets: len(q.Targets)}
	resp := execute(ctx, client, q, now, st)
	span.SetAttributes(attribute.Int("reads", st.reads), attribute.Int("points", st.points))
	proxmox.EndSpan(span, nil)
	return resp
}

// resolved is a target whose node and guest are known.
type resolved struct {
	token  string
	kind   kind
	key    string
	node   string
	vmid   int
	status string // non-empty when the target cannot be read
	msg    string
}

// fetch resolves the targets and reads the RRD archive of each, one read per
// target and a few at a time. A target that could not be read has a status.
func fetch(ctx context.Context, client *proxmox.Client, asked []sdkmetric.ResourceMetricTarget, frame proxmox.RRDTimeframe, st *queryStats) ([]*resolved, [][]proxmox.RRDPoint) {
	targets := make([]*resolved, len(asked))
	guestNodes, lookupErr := guestNodes(ctx, client, asked)
	for i, t := range asked {
		targets[i] = resolveTarget(t, guestNodes, lookupErr)
	}

	reads := make([][]proxmox.RRDPoint, len(targets))
	errs := make([]error, len(targets))
	sem := make(chan struct{}, rrdConcurrency)
	var wg sync.WaitGroup
	for i, t := range targets {
		if t.status != "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				errs[i] = ctx.Err()
				return
			}
			if t.kind.guestType == "" {
				reads[i], errs[i] = client.NodeRRD(ctx, t.node, frame)
			} else {
				reads[i], errs[i] = client.GuestRRD(ctx, t.node, t.kind.guestType, t.vmid, frame)
			}
		}()
	}
	wg.Wait()

	for i, t := range targets {
		if t.status != "" {
			continue
		}
		st.reads++
		st.points += len(reads[i])
		if err := errs[i]; err != nil {
			logger().Debugw(ctx, "metric read failed", append([]any{"kind", t.key}, errFields(err)...)...)
			t.status, t.msg = statusFailed, describeError(err, t)
			if proxmox.IsStatus(err, http.StatusForbidden) || proxmox.IsStatus(err, http.StatusUnauthorized) {
				t.status = statusDenied
			}
		}
	}
	return targets, reads
}

func execute(ctx context.Context, client *proxmox.Client, q sdkmetric.ResourceMetricsQuery, now time.Time, st *queryStats) *sdkmetric.ResourceMetricsResponse {
	start, end := q.StartTime, q.EndTime
	frame := proxmox.RRDHour
	if q.Shape == shapeRange {
		if end.After(now) {
			end = now
		}
		frame = proxmox.TimeframeFor(now.Sub(start))
	}
	targets, reads := fetch(ctx, client, q.Targets, frame, st)

	results := make([]sdkmetric.ResourceMetricResult, 0, len(targets)*len(q.MetricIDs))
	for i, t := range targets {
		for _, id := range q.MetricIDs {
			res := sdkmetric.ResourceMetricResult{ResourceToken: t.token, MetricID: id, IdentityScope: "name"}
			s, known := find(t.kind.series, id)
			switch {
			case !known:
				res.Status, res.Message = statusUnsupported, "The metric is not available for this resource."
			case t.status != "":
				res.Status, res.Message = t.status, t.msg
			case q.Shape == shapeCurrent:
				fillCurrent(&res, reads[i], s)
			default:
				fillRange(&res, reads[i], s, start, end)
			}
			results = append(results, res)
		}
	}
	return &sdkmetric.ResourceMetricsResponse{Results: results, Complete: true}
}

func find(all []series, id string) (series, bool) {
	for _, s := range all {
		if s.id == id {
			return s, true
		}
	}
	return series{}, false
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// fillCurrent sets the newest recorded sample of s, or "missing" when there
// is none (a guest that has not run during the window).
func fillCurrent(res *sdkmetric.ResourceMetricResult, points []proxmox.RRDPoint, s series) {
	for i := len(points) - 1; i >= 0; i-- {
		if v, ok := points[i].Values[s.field]; ok && finite(v) {
			at := points[i].Time
			res.Status, res.Value, res.ObservedAt, res.Window = statusOK, &v, &at, currentWindow
			return
		}
	}
	res.Status, res.Message = statusMissing, "No sample has been recorded in the last hour."
}

// fillRange sets the samples of s inside [start, end], oldest first.
func fillRange(res *sdkmetric.ResourceMetricResult, points []proxmox.RRDPoint, s series, start, end time.Time) {
	out := make([]sdkmetric.ResourceMetricPoint, 0, len(points))
	for _, p := range points {
		if p.Time.Before(start) || p.Time.After(end) {
			continue
		}
		if v, ok := p.Values[s.field]; ok && finite(v) {
			out = append(out, sdkmetric.ResourceMetricPoint{Time: p.Time, Value: &v})
		}
	}
	if len(out) == 0 {
		res.Status, res.Message = statusMissing, "No sample was recorded in the requested range."
		return
	}
	res.Status, res.Points = statusOK, out
}

// guestNodes maps the guest IDs of the targets to their node with one
// /cluster/resources call, or reports why it failed. It makes no call when no
// target is a guest.
func guestNodes(ctx context.Context, client *proxmox.Client, targets []sdkmetric.ResourceMetricTarget) (map[string]string, error) {
	need := false
	for _, t := range targets {
		if k, ok := kinds[t.Reference.Address.Type]; ok && k.guestType != "" {
			need = true
			break
		}
	}
	if !need {
		return nil, nil
	}
	guests, err := client.RecentClusterResources(ctx, proxmox.ResourceTypeVM)
	if err != nil {
		return nil, &lookupError{op: "locate the guests", cause: err}
	}
	trace.SpanFromContext(ctx).AddEvent("guest.lookup.scan", trace.WithAttributes(attribute.Int("scanned", len(guests))))
	nodes := make(map[string]string, len(guests))
	for _, g := range guests {
		var entry struct {
			Node string `json:"node"`
		}
		if err := json.Unmarshal(g.Raw, &entry); err == nil {
			nodes[g.ID] = entry.Node
		}
	}
	return nodes, nil
}

// resolveTarget reads the node and vmid from the reference ID ("node/apollo",
// "qemu/100"); guests take their node from the batch lookup.
func resolveTarget(t sdkmetric.ResourceMetricTarget, nodes map[string]string, lookupErr error) *resolved {
	r := &resolved{token: t.Token, key: t.Reference.Address.Type}
	k, ok := kinds[r.key]
	if !ok {
		r.status, r.msg = statusUnsupported, "No Proxmox metrics for this resource type."
		return r
	}
	r.kind = k
	id := t.Reference.Address.ID
	if k.guestType == "" {
		r.node = strings.TrimPrefix(id, "node/")
		if r.node == "" || r.node == id {
			r.status, r.msg = statusMissing, "Cannot tell which node to read from the resource ID."
		}
		return r
	}
	vmid, err := strconv.Atoi(strings.TrimPrefix(id, k.guestType+"/"))
	if err != nil || !strings.HasPrefix(id, k.guestType+"/") {
		r.status, r.msg = statusMissing, "Cannot tell which guest to read from the resource ID."
		return r
	}
	r.vmid = vmid
	switch node, found := nodes[id]; {
	case lookupErr != nil:
		r.status, r.msg = statusFailed, lookupErr.Error()
		if proxmox.IsStatus(lookupErr, http.StatusForbidden) || proxmox.IsStatus(lookupErr, http.StatusUnauthorized) {
			r.status = statusDenied
		}
	case !found || node == "":
		r.status, r.msg = statusMissing, "The guest is not in the cluster."
	default:
		r.node = node
	}
	return r
}

// describeClass names a failure without its error text, which comes from the
// Proxmox API.
func describeClass(err error) string {
	_, class, status := proxmox.ClassifyError(err)
	if status > 0 {
		return fmt.Sprintf("%s, HTTP %d", class, status)
	}
	return class
}

// lookupError is a failed API lookup whose text carries the class only.
type lookupError struct {
	op    string
	cause error
}

func (e *lookupError) Error() string { return e.op + " failed (" + describeClass(e.cause) + ")" }
func (e *lookupError) Unwrap() error { return e.cause }

// describeError names the privilege a 403 is missing; other failures show
// their class only.
func describeError(err error, t *resolved) string {
	if proxmox.IsStatus(err, http.StatusForbidden) {
		if t.kind.guestType == "" {
			return fmt.Sprintf("the API token needs Sys.Audit on /nodes/%s to read metrics", t.node)
		}
		return fmt.Sprintf("the API token needs VM.Audit on /vms/%d to read metrics", t.vmid)
	}
	return "reading metrics failed (" + describeClass(err) + ")"
}
