package metric

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	sdksignals "github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	sdkmetric "github.com/omniviewdev/plugin-sdk/pkg/v1/metric"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// The signals of a node, a virtual machine and a container: the same RRD series as the finite metrics, served through
// the host's signals capability, which is what a plugin's page reads (`useSignalQuery`). A current read is answered by
// the newest recorded sample, a range read by the RRD samples on the grid that the host asks for.

const (
	// signalsProviderID names the plugin's own RRD reader as the provider of its native signals.
	signalsProviderID = "rrd"
	// signalsEpoch changes when the catalog does.
	signalsEpoch = "1"
	// minSignalInterval is the quickest the host may read a signal again: the RRD has a sample a minute.
	minSignalInterval = 30 * time.Second
)

var errNotBound = errors.New("the connections are not bound")

// lender runs use with the Proxmox client of a configured connection.
type lender func(ctx context.Context, route resourcev2.AccessRoute, use func(context.Context, *proxmox.Client) error) error

type signalProvider struct {
	connections resourcev2.ConnectionContextProvider
	// lend is the connection's client; nil lends it through connections.
	lend lender
	now  func() time.Time
}

var (
	_ sdksignals.Provider                  = (*signalProvider)(nil)
	_ resourcev2.ConnectionContextConsumer = (*signalProvider)(nil)
)

// registerSignals adds the signals capability, which reads the RRD as the finite metrics do.
func registerSignals(plugin *sdk.Plugin) error {
	return signalsplugin.RegisterPlugin(plugin, &signalProvider{now: time.Now})
}

// BindConnectionContextProvider takes the registry of the connections, which the client of a read comes from.
func (p *signalProvider) BindConnectionContextProvider(connections resourcev2.ConnectionContextProvider) {
	p.connections = connections
}

func (p *signalProvider) client(ctx context.Context, route resourcev2.AccessRoute, use func(context.Context, *proxmox.Client) error) error {
	if p.lend != nil {
		return p.lend(ctx, route, use)
	}
	if p.connections == nil {
		return errNotBound
	}
	return p.connections.WithConnection(ctx, route, func(ctx context.Context, conn types.Connection) error {
		client, err := proxmox.ClientForConnection(&conn)
		if err != nil {
			logger().Debugw(ctx, "signal client unavailable", errFields(err)...)
			return err
		}
		return use(ctx, client)
	})
}

func signalSource(connection string) sdksignals.Source {
	return sdksignals.Source{PluginID: pluginID, ConnectionID: connection, ProviderID: signalsProviderID, Native: true}
}

// signalSeries is every series once, in the order a node and then a guest list them.
var signalSeries = func() []series {
	var out []series
	for _, s := range append(slices.Clone(nodeSeries), guestSeries...) {
		if !slices.ContainsFunc(out, func(o series) bool { return o.id == s.id }) {
			out = append(out, s)
		}
	}
	return out
}()

// signalTypes are the resource keys in a fixed order.
var signalTypes = []string{keyNode, keyVM, keyContainer}

// Describe returns one series signal for each metric, applied to the types that record it. It reads nothing.
func (p *signalProvider) Describe(_ context.Context, request sdksignals.DescribeRequest) (sdksignals.Catalog, error) {
	source := signalSource(request.Connection)
	descriptors := make([]sdksignals.Descriptor, 0, len(signalSeries))
	for _, s := range signalSeries {
		var targets []sdksignals.Target
		for _, key := range signalTypes {
			if _, ok := find(kinds[key].series, s.id); ok {
				targets = append(targets, sdksignals.Target{Provider: pluginID, Type: key})
			}
		}
		descriptors = append(descriptors, sdksignals.Descriptor{
			ID: s.id, Kind: sdksignals.KindSeries, Unit: unit.ID(s.unit), Display: s.name,
			Applies: sdksignals.Applies{Targets: targets}, Source: source, MinInterval: minSignalInterval,
		})
	}
	return sdksignals.Catalog{Descriptors: descriptors, Epoch: signalsEpoch}, nil
}

// Query answers a current read with a numeric frame for each signal, and a range read with a series for each pair on
// the request's grid. Rows are not served.
func (p *signalProvider) Query(ctx context.Context, request sdksignals.QueryRequest) (sdksignals.QueryResponse, error) {
	if err := request.Validate(); err != nil {
		return sdksignals.QueryResponse{}, sdksignals.Invalid(err)
	}
	window := request.Window
	if window.Current == nil && window.Range == nil {
		return sdksignals.QueryResponse{}, sdksignals.Unsupported(errors.New("the RRD holds no rows"))
	}
	// A grid answer has a point for every slot of every pair, and the host refuses a response of more points than
	// MaxPoints: such a read is refused before Proxmox is asked. A range without a step has the RRD's own samples.
	if r := window.Range; r != nil && r.Step > 0 && int64(len(request.Subjects)*len(request.Signals))*((r.To-r.From)/r.Step+1) > sdksignals.MaxPoints {
		return sdksignals.QueryResponse{}, sdksignals.TooLarge(errors.New("the range has more points than a response holds"))
	}
	if request.Deadline > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, request.Deadline)
		defer cancel()
	}

	query := sdkmetric.ResourceMetricsQuery{
		Source: source(request.Connection), Shape: shapeCurrent, MetricIDs: request.Signals,
		Targets: make([]sdkmetric.ResourceMetricTarget, 0, len(request.Subjects)),
	}
	if r := window.Range; r != nil {
		query.Shape, query.StartTime, query.EndTime = shapeRange, time.UnixMicro(r.From), time.UnixMicro(r.To)
	}
	for i, subject := range request.Subjects {
		if ours(subject) {
			query.Targets = append(query.Targets, sdkmetric.ResourceMetricTarget{
				Token: strconv.Itoa(i), Reference: *subject.Subject.Reference, Route: subject.Subject.Route,
			})
		}
	}
	if len(query.Targets) > maxTargets {
		return sdksignals.QueryResponse{}, sdksignals.TooLarge(errors.New("the read names more resources than one query reads"))
	}
	results := map[[2]string]sdkmetric.ResourceMetricResult{}
	if len(query.Targets) > 0 {
		var response *sdkmetric.ResourceMetricsResponse
		err := p.client(ctx, request.Subjects[0].Subject.Route, func(ctx context.Context, client *proxmox.Client) error {
			response = run(ctx, client, query, p.now())
			return nil
		})
		switch {
		case err != nil && ctx.Err() == nil:
			return sdksignals.QueryResponse{}, sdksignals.Unavailable(err)
		case response != nil:
			for _, result := range response.Results {
				results[[2]string{result.ResourceToken, result.MetricID}] = result
			}
		}
	}
	// A pair of this plugin that has no result was not read: its read ended with the context.
	resultOf := func(subject int, signal string) sdkmetric.ResourceMetricResult {
		if result, ok := results[[2]string{strconv.Itoa(subject), signal}]; ok {
			return result
		}
		if ours(request.Subjects[subject]) {
			return sdkmetric.ResourceMetricResult{Status: statusFailed}
		}
		return sdkmetric.ResourceMetricResult{Status: statusUnsupported}
	}
	if window.Range != nil {
		return seriesFrames(request, resultOf)
	}
	return numericFrames(request, resultOf)
}

// ours says whether a subject is a resource of this plugin, which the RRD may know.
func ours(subject sdksignals.QuerySubject) bool {
	return subject.PluginID == pluginID && subject.Subject.Reference != nil && subject.Subject.Part == nil
}

// statusOf reads a finite status as a signal status; one it does not know is a failure.
func statusOf(status string) sdksignals.Status {
	switch s := sdksignals.Status(status); s {
	case sdksignals.StatusOK, sdksignals.StatusMissing, sdksignals.StatusUnsupported, sdksignals.StatusDenied:
		return s
	}
	return sdksignals.StatusFailed
}

func describe(id string) (series, bool) { return find(signalSeries, id) }

// numericFrames has a frame for each signal, with a row for each subject: its newest sample, or why there is none.
func numericFrames(request sdksignals.QueryRequest, resultOf func(int, string) sdkmetric.ResourceMetricResult) (sdksignals.QueryResponse, error) {
	response := sdksignals.QueryResponse{Frames: make([]sdksignals.Frame, 0, len(request.Signals))}
	for _, id := range request.Signals {
		spec := sdksignals.NumericSpec{Source: signalSource(request.Connection), Signal: id, Rows: len(request.Subjects), IdentityScope: sdksignals.ScopeName}
		if s, ok := describe(id); ok {
			spec.Display, spec.Unit = s.name, unit.ID(s.unit)
		}
		builder := sdksignals.NewNumeric(spec)
		for i, subject := range request.Subjects {
			n, err := builder.AddSubject(subject.PluginID, subject.Subject)
			if err != nil {
				return sdksignals.QueryResponse{}, sdksignals.Invalid(err)
			}
			result := resultOf(i, id)
			if status := statusOf(result.Status); status != sdksignals.StatusOK || result.Value == nil {
				if status == sdksignals.StatusOK {
					status = sdksignals.StatusMissing
				}
				builder.NoValue(n, status, 0)
				continue
			}
			var observed int64
			if result.ObservedAt != nil {
				observed = result.ObservedAt.UnixMicro()
			}
			builder.Value(n, *result.Value, observed)
		}
		frame, err := builder.Frame()
		if err != nil {
			return sdksignals.QueryResponse{}, err
		}
		response.Frames = append(response.Frames, frame)
	}
	return response, nil
}

// seriesFrames has a series for each pair. On the request's grid each slot is the mean of the samples that fall in it,
// and a gap where there is none; a range without a step has the samples at their own times. A pair that has no samples
// in the range has a series without values; one that could not be read is a frame of no data, which says why.
func seriesFrames(request sdksignals.QueryRequest, resultOf func(int, string) sdkmetric.ResourceMetricResult) (sdksignals.QueryResponse, error) {
	window := request.Window.Range
	var sums []float64
	var counts []int
	if window.Step > 0 {
		slots := int((window.To-window.From)/window.Step) + 1
		sums, counts = make([]float64, slots), make([]int, slots)
	}
	response := sdksignals.QueryResponse{Frames: make([]sdksignals.Frame, 0, len(request.Subjects)*len(request.Signals))}
	for i, subject := range request.Subjects {
		for _, id := range request.Signals {
			result := resultOf(i, id)
			s, known := describe(id)
			status := statusOf(result.Status)
			if !known {
				status = sdksignals.StatusUnsupported
			}
			if status != sdksignals.StatusOK && status != sdksignals.StatusMissing {
				response.Frames = append(response.Frames, sdksignals.NoData(sdksignals.KindSeries, status, ""))
				continue
			}
			spec := sdksignals.SeriesSpec{
				Source: signalSource(request.Connection), Signal: id, Display: s.name, Unit: unit.ID(s.unit), IdentityScope: sdksignals.ScopeName,
			}
			var frame sdksignals.Frame
			var err error
			if window.Step > 0 {
				frame, err = gridSeries(spec, *window, subject, result.Points, sums, counts)
			} else {
				frame, err = rawSeries(spec, *window, subject, result.Points)
			}
			if err != nil {
				return sdksignals.QueryResponse{}, err
			}
			response.Frames = append(response.Frames, frame)
		}
	}
	return response, nil
}

// gridSeries puts the samples in the slots of the window's grid; sums and counts have a place for each slot.
func gridSeries(spec sdksignals.SeriesSpec, window sdksignals.Window, subject sdksignals.QuerySubject, points []sdkmetric.ResourceMetricPoint, sums []float64, counts []int) (sdksignals.Frame, error) {
	clear(sums)
	clear(counts)
	for _, point := range points {
		at := point.Time.UnixMicro()
		if point.Value == nil || at < window.From || at > window.To {
			continue
		}
		slot := (at - window.From) / window.Step
		sums[slot] += *point.Value
		counts[slot]++
	}
	spec.Rows = len(sums)
	builder := sdksignals.NewGridSeries(spec, sdksignals.Grid{From: window.From, Step: window.Step})
	if _, err := builder.AddSubject(subject.PluginID, subject.Subject); err != nil {
		return sdksignals.Frame{}, sdksignals.Invalid(err)
	}
	for slot := range sums {
		if counts[slot] == 0 {
			builder.Gap()
		} else {
			builder.Point(sums[slot] / float64(counts[slot]))
		}
	}
	return builder.Frame()
}

// rawSeries has the samples inside the window at their own times.
func rawSeries(spec sdksignals.SeriesSpec, window sdksignals.Window, subject sdksignals.QuerySubject, points []sdkmetric.ResourceMetricPoint) (sdksignals.Frame, error) {
	spec.Rows = len(points)
	builder := sdksignals.NewSeries(spec)
	if _, err := builder.AddSubject(subject.PluginID, subject.Subject); err != nil {
		return sdksignals.Frame{}, sdksignals.Invalid(err)
	}
	builder.Window(window.From, window.To)
	for _, point := range points {
		at := point.Time.UnixMicro()
		if point.Value != nil && at >= window.From && at <= window.To {
			builder.Point(at, *point.Value)
		}
	}
	return builder.Frame()
}
