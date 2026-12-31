package resource

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

const pollInterval = 10 * time.Second

// source provides a best-effort snapshot followed by polling differences.
func (k *kind) source(ctx context.Context, client *proxmox.Client, request resourcev2.SourceRequest, emit resourcev2.SourceEmitter) error {
	p := pollSource{kind: k, client: client, target: request.Target, binding: request.Representation, emit: emit, maxBatchItems: int(request.Limits.MaxBatchItems)}
	if err := p.poll(ctx, true); err != nil {
		return err
	}
	if p.terminal {
		return nil
	}
	timer := time.NewTimer(nextPoll(time.Now()))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			if err := p.poll(ctx, false); err != nil {
				return err
			}
			if p.terminal {
				return nil
			}
			timer.Reset(nextPoll(time.Now()))
		}
	}
}

// nextPoll is the time until the next poll: the sources of every kind poll at
// the same moments, the multiples of pollInterval, so that what they read of
// /cluster/resources is read once for all of them (polled).
func nextPoll(now time.Time) time.Duration {
	return now.Truncate(pollInterval).Add(pollInterval).Sub(now)
}

// staleLimit is how long a source keeps its data while its polls are skipped; then it ends with the reason.
var staleLimit = time.Minute

var staleText = map[string]string{
	"busy":      "The Proxmox API did not take a request for over a minute: the list is not current.",
	"no-answer": "No Proxmox node answered a Ceph read for over a minute: the list is not current.",
}

// unansweredReason says why a failed list tells nothing of the cluster: the API's connections were all taken
// ("busy"), or no node answered a Ceph read ("no-answer"); false for any other error.
func unansweredReason(err error) (string, bool) {
	if proxmox.IsBusy(err) {
		return "busy", true
	}
	var ceph *proxmox.CephUnavailableError
	if errors.As(err, &ceph) && ceph.NoAnswer() {
		return "no-answer", true
	}
	return "", false
}

type polledKey struct{}

// polled marks the reads of a source's poll as one round that began now: they
// share the one read of /cluster/resources that the sources of the round
// start (RecentClusterResources). A Get or a list that a person asked for
// reads it again.
func polled(ctx context.Context, client *proxmox.Client) context.Context {
	return proxmox.WithRound(context.WithValue(ctx, polledKey{}, true), client.Now())
}

// clusterResources is ClusterResources, shared by the sources that poll at
// once.
func clusterResources(ctx context.Context, client *proxmox.Client, typ proxmox.ResourceType) ([]proxmox.ClusterResource, error) {
	if shared, _ := ctx.Value(polledKey{}).(bool); shared {
		return client.RecentClusterResources(ctx, typ)
	}
	return client.ClusterResources(ctx, typ)
}

type seenEntry struct {
	raw json.RawMessage
	// facts is the encoding of the entry's derived facts, which change apart
	// from its body.
	facts       []byte
	incarnation string
	reference   resourcev2.ResourceReference
}

type pollSource struct {
	kind          *kind
	client        *proxmox.Client
	target        resourcev2.ReadTarget
	binding       resourcev2.Representation
	emit          resourcev2.SourceEmitter
	seen          map[string]seenEntry
	maxBatchItems int
	terminal      bool
	// skipped counts the polls in a row that found the API busy; lastRead is when the source last listed.
	skipped   int
	firstSkip time.Time
	// degraded is whether the snapshot was sent empty for want of an answer: the first list that works says so.
	degraded bool
	lastRead time.Time
	// Counts of the poll in progress, for its span.
	pollEntries, pollChanges int
}

// terminate ends the source: the host gets reset and the poll loop stops.
func (p *pollSource) terminate(ctx context.Context, reason, reasonText, cause string, causeErr error) error {
	trace.SpanFromContext(ctx).AddEvent("source.terminal", trace.WithAttributes(attribute.String("reason", cause)))
	fields := []any{"kind", p.kind.typ, "reason", cause}
	if causeErr != nil {
		fields = append(fields, resClassFields(causeErr)...)
	}
	resLog().Warnw(ctx, "source terminated", fields...)
	if err := p.emit.Reset(ctx, reason, reasonText); err != nil {
		return err
	}
	p.terminal = true
	return nil
}

// poll is one list-and-diff of the source, as a span.
func (p *pollSource) poll(ctx context.Context, initial bool) error {
	ctx, span := proxmox.Tracer().Start(ctx, "proxmox.source.poll")
	span.SetAttributes(attribute.String("proxmox.kind", p.kind.typ), attribute.Bool("initial", initial))
	p.pollEntries, p.pollChanges = 0, 0
	start := time.Now()
	err := p.pollOnce(ctx, initial)
	span.SetAttributes(attribute.Int("entries", p.pollEntries), attribute.Int("changes", p.pollChanges))
	if p.terminal {
		span.SetAttributes(attribute.Bool("terminal", true))
	}
	p.kind.resEndSpan(span, err)
	outcome, _, _ := proxmox.ClassifyError(err)
	switch {
	case outcome == "success" && p.terminal:
		outcome = "terminated"
	case outcome == "success":
		outcome = "ok"
	case outcome == "failure":
		outcome = "failed"
	}
	proxmox.SourcePoll(outcome)
	resLog().Debugw(ctx, "source poll", "kind", p.kind.typ, "initial", initial, "entries", p.pollEntries, "changes", p.pollChanges,
		"outcome", outcome, "duration_ms", time.Since(start).Milliseconds())
	return err
}

func (p *pollSource) pollOnce(ctx context.Context, initial bool) error {
	entries, err := p.kind.fetch(polled(ctx, p.client), p.client)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if reason, ok := unansweredReason(err); ok {
			// Either the API's connections are all taken by reads that have not ended, or no node answered a
			// Ceph read at all. Neither says anything true of the cluster: the source keeps what it has, and this
			// poll is over. Polls that go on failing end the source after staleLimit, so that nobody reads old
			// data without a sign.
			p.skipped++
			if p.firstSkip.IsZero() {
				p.firstSkip = time.Now()
			}
			age := time.Duration(0)
			if !p.lastRead.IsZero() {
				age = time.Since(p.lastRead)
			}
			resLog().Warnw(ctx, "source poll skipped: "+reason, "kind", p.kind.typ, "skipped", p.skipped,
				"data_age_ms", age.Milliseconds())
			trace.SpanFromContext(ctx).AddEvent("source.poll.skipped")
			if time.Since(p.firstSkip) >= staleLimit {
				return p.terminate(ctx, resourcev2.SourceResetSourceInvalidated, staleText[reason], "stale_"+reason, err)
			}
			if !initial {
				return nil
			}
			// A source that has nothing yet: busy fails its open without ending it, so that the host opens it
			// again; a Ceph that no node answered opens empty, and says so in its coverage until one does.
			if reason == "busy" {
				return p.kind.ClassifyError(err)
			}
			p.seen, p.degraded = map[string]seenEntry{}, true
			if err := p.emit.Snapshot(ctx, nil); err != nil {
				return err
			}
			return p.emit.EndSnapshot(ctx, resourcev2.SourceCoverage{
				Enumeration: resourcev2.EnumerationUnknown, Consistency: resourcev2.ConsistencyBestEffort,
				Limitations: []string{"No Proxmox node has answered yet; the list is empty until one does."},
			}, resourcev2.ContinuityBestEffort)
		}
		if proxmox.IsStatus(err, http.StatusUnauthorized) || proxmox.IsStatus(err, http.StatusForbidden) {
			resLog().Warnw(ctx, "source poll rejected", append([]any{"kind", p.kind.typ}, resClassFields(err)...)...)
			return p.kind.ClassifyError(err)
		}
		return p.terminate(ctx, resourcev2.SourceResetSourceInvalidated, "Unable to list Proxmox resources.", "list_failed", err)
	}
	p.pollEntries = len(entries)
	p.skipped, p.firstSkip, p.lastRead = 0, time.Time{}, time.Now()
	current := make(map[string]seenEntry, len(entries))
	observations := make([]resourcev2.SourceObservation, 0, len(entries))
	var changes []resourcev2.SourceChange
	for _, e := range entries {
		prev, known := p.seen[e.ID]
		facts, err := json.Marshal(e.Derived)
		if err != nil {
			return err
		}
		if known && prev.incarnation == e.Incarnation && bytes.Equal(prev.raw, e.Raw) && bytes.Equal(prev.facts, facts) {
			current[e.ID] = prev
			continue
		}
		rec, err := p.kind.record(reference(p.target.Provider, p.target.Authority, p.target.Type, e.ID), e)
		if err != nil {
			return err
		}
		if rec.Representation != p.binding {
			return p.terminate(ctx, resourcev2.SourceResetBindingChanged, "Source binding changed.", "binding_changed", nil)
		}
		current[e.ID] = seenEntry{raw: e.Raw, facts: facts, incarnation: e.Incarnation, reference: rec.Reference}
		observation := resourcev2.SourceObservation{Record: resourcev2.CompactSourceRecord(rec), Derived: rec.Derived}
		if initial {
			observations = append(observations, observation)
		} else {
			changes = append(changes, resourcev2.SourceChange{Kind: resourcev2.SourceChangeUpsert, Observation: &observation})
		}
	}
	if initial {
		p.pollChanges = len(observations)
		if err := p.emit.Snapshot(ctx, observations); err != nil {
			return err
		}
		coverage := resourcev2.SourceCoverage{Enumeration: resourcev2.EnumerationExhausted, Consistency: resourcev2.ConsistencyBestEffort, Limitations: []string{"10s polling diff; intermediate states between polls are not observed"}}
		if err := p.emit.EndSnapshot(ctx, coverage, resourcev2.ContinuityBestEffort); err != nil {
			return err
		}
	} else {
		for id, prev := range p.seen {
			if _, ok := current[id]; !ok {
				ref := prev.reference
				changes = append(changes, resourcev2.SourceChange{Kind: resourcev2.SourceChangeRemove, Reference: &ref})
			}
		}
		p.pollChanges = len(changes)
		var coverage *resourcev2.SourceCoverage
		if p.degraded {
			coverage = &resourcev2.SourceCoverage{Enumeration: resourcev2.EnumerationExhausted, Consistency: resourcev2.ConsistencyBestEffort, Limitations: []string{"10s polling diff; intermediate states between polls are not observed"}}
			if len(changes) == 0 {
				if err := p.emit.Changes(ctx, nil, coverage); err != nil {
					return err
				}
			}
			p.degraded = false
		}
		for len(changes) > 0 {
			n := min(len(changes), p.maxBatchItems)
			if err := p.emitChanges(ctx, changes[:n], coverage); err != nil {
				return err
			}
			coverage = nil
			changes = changes[n:]
		}
	}
	p.seen = current
	return nil
}

// emitChanges splits batches rejected by the SDK's resource limits. A single
// change that exceeds a limit remains an error.
func (p *pollSource) emitChanges(ctx context.Context, changes []resourcev2.SourceChange, coverage *resourcev2.SourceCoverage) error {
	err := p.emit.Changes(ctx, changes, coverage)
	if err == nil || len(changes) == 1 || resourcev2.ErrorCode(err) != "RESOURCE_LIMIT" {
		return err
	}
	trace.SpanFromContext(ctx).AddEvent("batch.split", trace.WithAttributes(attribute.Int("size", len(changes))))
	resLog().Debugw(ctx, "source change batch split", "kind", p.kind.typ, "size", len(changes))
	mid := len(changes) / 2
	if err := p.emitChanges(ctx, changes[:mid], coverage); err != nil {
		return err
	}
	return p.emitChanges(ctx, changes[mid:], nil)
}
