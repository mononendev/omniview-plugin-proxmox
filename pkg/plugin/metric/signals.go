package metric

import (
	"context"
	"slices"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	sdksignals "github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	sdkmetric "github.com/omniviewdev/plugin-sdk/pkg/v1/metric"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// signalsProvider serves the RRD archives as signals: the newest sample of a
// series, or its history.
type signalsProvider struct {
	connections resourcev2.ConnectionContextProvider
	now         func() time.Time
}

var (
	_ sdksignals.Provider                  = (*signalsProvider)(nil)
	_ resourcev2.ConnectionContextConsumer = (*signalsProvider)(nil)
)

// BindConnectionContextProvider takes the registry of the connections.
func (p *signalsProvider) BindConnectionContextProvider(connections resourcev2.ConnectionContextProvider) {
	p.connections = connections
}

func signalSource(connection string) sdksignals.Source {
	return sdksignals.Source{PluginID: pluginID, ConnectionID: connection, Native: true}
}

// Describe lists the series, each with the types that have it. It reads nothing.
func (p *signalsProvider) Describe(_ context.Context, request sdksignals.DescribeRequest) (sdksignals.Catalog, error) {
	var out []sdksignals.Descriptor
	for _, key := range []string{keyNode, keyVM, keyContainer} {
		target := sdksignals.Target{Provider: pluginID, Type: key}
		for _, s := range kinds[key].series {
			i := slices.IndexFunc(out, func(d sdksignals.Descriptor) bool { return d.ID == s.id })
			if i >= 0 {
				out[i].Applies.Targets = append(out[i].Applies.Targets, target)
				continue
			}
			out = append(out, sdksignals.Descriptor{
				ID: s.id, Kind: sdksignals.KindSeries, Unit: unit.ID(s.unit), Display: s.name,
				Applies: sdksignals.Applies{Targets: []sdksignals.Target{target}},
				Source:  signalSource(request.Connection), MinInterval: currentWindow,
			})
		}
	}
	return sdksignals.Catalog{Descriptors: out, Epoch: "1"}, nil
}

// Query answers a current read or a range. What another read asks is unsupported.
func (p *signalsProvider) Query(ctx context.Context, request sdksignals.QueryRequest) (sdksignals.QueryResponse, error) {
	if err := request.Validate(); err != nil {
		return sdksignals.QueryResponse{}, sdksignals.Invalid(err)
	}
	if request.Window.Rows != nil {
		return noData(sdksignals.KindLogs, sdksignals.StatusUnsupported), nil
	}
	// Each subject is a request to Proxmox.
	if len(request.Subjects) > maxTargets {
		return sdksignals.QueryResponse{}, sdksignals.TooLarge(nil)
	}
	if p.connections == nil {
		return sdksignals.QueryResponse{}, sdksignals.Unavailable(nil)
	}
	ctx, cancel := context.WithTimeout(ctx, request.Deadline)
	defer cancel()

	now := p.now()
	frame := proxmox.RRDHour
	if w := request.Window.Range; w != nil {
		// The first slot holds the samples of the step before it.
		frame = proxmox.TimeframeFor(now.Sub(time.UnixMicro(w.From - w.Step)))
	}
	asked := make([]sdkmetric.ResourceMetricTarget, len(request.Subjects))
	for i, subject := range request.Subjects {
		// A subject that is no resource of this plugin keeps an empty type, which has no metrics.
		if ref := subject.Subject.Reference; ref != nil && subject.Subject.Part == nil && subject.PluginID == pluginID {
			asked[i].Reference = *ref
		}
	}

	var targets []*resolved
	var reads [][]proxmox.RRDPoint
	err := p.connections.WithConnection(ctx, request.Subjects[0].Subject.Route, func(ctx context.Context, conn types.Connection) error {
		client, err := proxmox.ClientForConnection(&conn)
		if err != nil {
			return err
		}
		ctx, span := proxmox.Tracer().Start(ctx, "proxmox.signals.query", trace.WithAttributes(attribute.Int("targets", len(asked))))
		st := &queryStats{}
		targets, reads = fetch(ctx, client, asked, frame, st)
		span.SetAttributes(attribute.Int("reads", st.reads), attribute.Int("points", st.points))
		proxmox.EndSpan(span, nil)
		return nil
	})
	if err != nil {
		if ctx.Err() == nil {
			logger().Debugw(ctx, "signals connection unavailable", errFields(err)...)
			return sdksignals.QueryResponse{}, sdksignals.Unavailable(err)
		}
		// The deadline passed before the connection was lent: every pair failed.
		targets, reads = make([]*resolved, len(asked)), make([][]proxmox.RRDPoint, len(asked))
		for i, t := range asked {
			targets[i] = &resolved{kind: kinds[t.Reference.Address.Type], status: statusFailed}
		}
	}
	if request.Window.Range != nil {
		return rangeFrames(request, targets, reads)
	}
	return currentFrames(request, targets, reads, now)
}

func noData(kind sdksignals.Kind, status sdksignals.Status) sdksignals.QueryResponse {
	return sdksignals.QueryResponse{Frames: []sdksignals.Frame{sdksignals.NoData(kind, status, "")}}
}

// seriesOf is the series that a signal ID names, of any type.
func seriesOf(id string) (series, bool) {
	if s, ok := find(nodeSeries, id); ok {
		return s, true
	}
	return find(guestSeries, id)
}

// currentFrames makes a frame of each signal, with a row for each subject.
func currentFrames(request sdksignals.QueryRequest, targets []*resolved, reads [][]proxmox.RRDPoint, now time.Time) (sdksignals.QueryResponse, error) {
	age := request.Window.Current.MaxSampleAge
	if age <= 0 || age > maxSampleAge {
		age = maxSampleAge
	}
	var out sdksignals.QueryResponse
	for _, id := range request.Signals {
		described, known := seriesOf(id)
		if !known {
			out.Frames = append(out.Frames, sdksignals.NoData(sdksignals.KindNumeric, sdksignals.StatusUnsupported, ""))
			continue
		}
		b := sdksignals.NewNumeric(sdksignals.NumericSpec{
			Source: signalSource(request.Connection), Rows: len(targets),
			Signal: id, Display: described.name, Unit: unit.ID(described.unit), IdentityScope: sdksignals.ScopeName,
		})
		for i, t := range targets {
			n, err := b.AddSubject(request.Subjects[i].PluginID, request.Subjects[i].Subject)
			if err != nil {
				return sdksignals.QueryResponse{}, sdksignals.Invalid(err)
			}
			s, has := find(t.kind.series, id)
			switch {
			case !has:
				b.NoValue(n, sdksignals.StatusUnsupported, 0)
			case t.status != "":
				b.NoValue(n, sdksignals.Status(t.status), 0)
			default:
				if p, ok := newest(reads[i], s); ok && now.Sub(p.Time) <= age {
					b.Value(n, p.Values[s.field], p.Time.UnixMicro())
				} else {
					b.NoValue(n, sdksignals.StatusMissing, 0)
				}
			}
		}
		frame, err := b.Frame()
		if err != nil {
			return sdksignals.QueryResponse{}, err
		}
		out.Frames = append(out.Frames, frame)
	}
	return out, nil
}

// newest is the last recorded sample of s.
func newest(points []proxmox.RRDPoint, s series) (proxmox.RRDPoint, bool) {
	for _, p := range slices.Backward(points) {
		if v, ok := p.Values[s.field]; ok && finite(v) {
			return p, true
		}
	}
	return proxmox.RRDPoint{}, false
}

// rangeFrames makes a frame of each pair that has a history. A pair without
// one is answered by the status of a frame that names no pair.
func rangeFrames(request sdksignals.QueryRequest, targets []*resolved, reads [][]proxmox.RRDPoint) (sdksignals.QueryResponse, error) {
	var out sdksignals.QueryResponse
	var none sdksignals.Status
	for i, t := range targets {
		for _, id := range request.Signals {
			s, has := find(t.kind.series, id)
			switch {
			case !has:
				if none == "" {
					none = sdksignals.StatusUnsupported
				}
				continue
			case t.status != "":
				// Of several reasons, one that a person can act on is told.
				if none != sdksignals.StatusDenied {
					none = sdksignals.Status(t.status)
				}
				continue
			}
			frame, err := seriesFrame(request, request.Subjects[i], s, reads[i])
			if err != nil {
				return sdksignals.QueryResponse{}, err
			}
			out.Frames = append(out.Frames, frame)
		}
	}
	if none != "" {
		out.Frames = append(out.Frames, sdksignals.NoData(sdksignals.KindSeries, none, ""))
	}
	return out, nil
}

// seriesFrame puts the samples of s on the steps of the window. Proxmox chooses
// the resolution of an archive, so a step can hold several samples, of which it
// has the mean, or none, and then it has no point. A step whose samples were
// not recorded (a stopped guest) is a gap. Without a step the samples are the
// points.
func seriesFrame(request sdksignals.QueryRequest, subject sdksignals.QuerySubject, s series, points []proxmox.RRDPoint) (sdksignals.Frame, error) {
	w := request.Window.Range
	spec := sdksignals.SeriesSpec{
		Source: signalSource(request.Connection), Rows: min(len(points), sdksignals.MaxPoints),
		Signal: s.id, Display: s.name, Unit: unit.ID(s.unit), IdentityScope: sdksignals.ScopeName,
	}
	type slot struct {
		at, count int64
		sum       float64
	}
	var slots []slot
	for _, p := range points {
		at := p.Time.UnixMicro()
		if at > w.To || at <= w.From-w.Step && at != w.From {
			continue
		}
		if w.Step > 0 {
			at = w.From + (at-w.From+w.Step-1)/w.Step*w.Step
		}
		if at > w.To {
			continue
		}
		if len(slots) == 0 || slots[len(slots)-1].at < at {
			slots = append(slots, slot{at: at})
		}
		if v, ok := p.Values[s.field]; ok && finite(v) {
			last := &slots[len(slots)-1]
			last.sum += v
			last.count++
			spec.ObservedAt = p.Time.UnixMicro()
		}
	}
	b := sdksignals.NewSeries(spec)
	b.Window(w.From, w.To)
	if _, err := b.AddSubject(subject.PluginID, subject.Subject); err != nil {
		return sdksignals.Frame{}, sdksignals.Invalid(err)
	}
	for _, slot := range slots {
		if slot.count == 0 {
			b.Gap(slot.at)
		} else {
			b.Point(slot.at, slot.sum/float64(slot.count))
		}
	}
	return b.Frame()
}
