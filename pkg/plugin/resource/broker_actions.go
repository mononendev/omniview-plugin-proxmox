package resource

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
	"github.com/omniviewdev/systems-broker/pkg/nodebroker"
	"github.com/omniviewdev/systems-broker/pkg/sshaccess"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodeaccess"
)

// The actions of a node's broker that only a person asks. None is offered to agents, to automation or to the
// checks: they change what runs or stays on a node, or they connect to it.
const (
	// actionBrokerCancel ends the start of a node's broker, an upload included, at once.
	actionBrokerCancel = "broker-cancel"
	// actionBrokerKept asks the node what it keeps of the broker. A page asks it when a person opens the broker
	// section, never by a timer.
	actionBrokerKept = "broker-kept"
	// actionBrokerRemoveKept removes the broker that this installation keeps on the node.
	actionBrokerRemoveKept = "broker-remove-kept"
)

var brokerCancelAction = sdkaction.Descriptor{
	ID: actionBrokerCancel, Label: "Cancel the broker upload", Icon: "ban", Hidden: true,
	Description: "End the start of the node's systems broker at once, an upload included. Nothing starts it again " +
		"until the person asks with broker-retry.",
	Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead,
	// A guest's page names the node it shows, for the case that the API cannot say where the guest runs.
	ParamsSchema: &sdkaction.Schema{
		Properties:           map[string]sdkaction.SchemaProperty{"node": {Type: sdkaction.SchemaString, Description: "The node whose start to end, used only when the API cannot name a guest's node."}},
		AdditionalProperties: new(false),
	},
	Presentation: notForAgents(),
}

var brokerKeptAction = sdkaction.Descriptor{
	ID: actionBrokerKept, Label: "Broker kept on the node", Icon: "server", Hidden: true,
	Description: "Ask the node over SSH whether a copy of the systems broker is kept in the SSH account's home " +
		"directory, and read the state. Changes nothing on the node.",
	Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead, ParamsSchema: noParams(),
	OpenWorld:    true,
	Presentation: notForAgents(),
}

var brokerRemoveKeptAction = sdkaction.Descriptor{
	ID: actionBrokerRemoveKept, Label: "Remove from the node", Icon: "trash", Hidden: true,
	Description: "Remove this installation's copy of the systems broker from the node, and stop the broker. " +
		"The copy is in the SSH account's home directory, with this installation's reference to it. " +
		"A copy that another program or computer still uses stays until it stops using it.",
	Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite,
	Confirmation: &sdkaction.Confirmation{
		Title: "Remove the broker from {name}?",
		Message: "This removes this plugin's reference to the systems broker in the SSH account's home directory on the node, and the copy " +
			"itself unless another program or computer still uses it. The broker stops on this node, and stays stopped until you press Try again; " +
			"the next start then uploads it again, which takes a while on a slow link.",
		Label: "Remove",
	},
	ParamsSchema: noParams(),
	OpenWorld:    true,
	Presentation: notForAgents(),
}

const (
	// checkKeptTimeout bounds the node's answer to a question; it is a few commands.
	checkKeptTimeout = time.Minute
)

// removeKeptTimeout bounds a removal, which first waits for a broker of ours to stop. A test shortens it.
var removeKeptTimeout = 2 * time.Minute

// brokerCancel ends the start of node's broker and answers the broker's state.
func brokerCancel(connection, node string) (resourcev2.Value, error) {
	m, ok := nodeaccess.Lookup(connection)
	if !ok {
		return resourcev2.Value{}, notStarted()
	}
	m.Cancel(node)
	return resourcev2.ValueFromNative(map[string]any{"broker": brokerValue(m, node)})
}

// brokerKept asks node what it keeps of the broker. A failure to ask is part of the answer.
func brokerKept(ctx context.Context, connection, node string) (resourcev2.Value, error) {
	m, ok := nodeaccess.Lookup(connection)
	if !ok {
		return resourcev2.Value{}, notStarted()
	}
	if state := m.Brokers.Status(node).State; state == nodebroker.Off || state == nodebroker.NotBundled {
		return resourcev2.ValueFromNative(map[string]any{"broker": brokerValue(m, node)})
	}
	ctx, cancel := context.WithTimeout(ctx, checkKeptTimeout)
	defer cancel()
	if _, err := untilDone(ctx, func() (nodebroker.Kept, error) { return m.Brokers.CheckKept(ctx, node) }); err != nil {
		if failure, ok := errors.AsType[*sshaccess.Error](err); ok {
			return resourcev2.ValueFromNative(map[string]any{"broker": brokerValue(m, node), "failure": failureValue(failure)})
		}
		return resourcev2.Value{}, err
	}
	m.Checked(node)
	return resourcev2.ValueFromNative(map[string]any{"broker": brokerValue(m, node)})
}

// brokerRemoveKept removes this installation's copy from node. Nothing starts the broker again before the person
// asks: an open page would upload the copy again at once.
func brokerRemoveKept(ctx context.Context, connection, node string) (resourcev2.Value, error) {
	m, ok := nodeaccess.Lookup(connection)
	if !ok {
		return resourcev2.Value{}, notStarted()
	}
	// The removal does not end with the page that asked it: a person who leaves in the middle would leave a removal that
	// is not known. Its own time bounds it. When that time ends, the old removal script can still run on the node while
	// the person presses Try again; the harm is bounded: the broker is uploaded once more.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeKeptTimeout)
	defer cancel()
	// Only a removal that worked keeps the node stopped; a failed one puts the state back as it was.
	err := m.Remove(node, func() (nodeaccess.Outcome, error) {
		_, err := untilDone(ctx, func() (nodebroker.Kept, error) { return m.Brokers.RemoveKept(ctx, node, nodebroker.RemoveOwn) })
		return removalOutcome(ctx, err), err
	})
	if stopped := m.Stopped(node); err != nil && (stopped == nodeaccess.StopRemovedUnchecked || stopped == nodeaccess.StopRemovalUnknown) {
		// The copy is gone, or it is not known; what the node keeps is not known now. The node stays stopped.
		return resourcev2.ValueFromNative(map[string]any{"broker": brokerValue(m, node)})
	}
	if errors.Is(err, nodeaccess.ErrRemovalRunning) {
		return resourcev2.Value{}, &resourcev2.ResourceOperationError{Code: "CONFLICT", Title: "Removal running", Err: err,
			Message: "A removal is already running on this node."}
	}
	if err != nil {
		if failure, ok := errors.AsType[*sshaccess.Error](err); ok && failure.Class == nodebroker.ClassKept && strings.Contains(failure.Message, "keeps nothing") {
			failure.Message = "Nothing was removed: this installation has no reference on the node. A copy that is still there is not named by it; another program or computer may still use it, or none does any more."
		}
		return resourcev2.Value{}, operationError(err)
	}
	return resourcev2.ValueFromNative(map[string]any{"broker": brokerValue(m, node)})
}

// untilDone returns fn's answer, or ctx's error when ctx ends first. The library's calls to a node that stops
// answering can outlast their context, and a page action must not wait for them; the call ends by itself when its
// connection does.
func untilDone[T any](ctx context.Context, fn func() (T, error)) (T, error) {
	type result struct {
		value T
		err   error
	}
	done := make(chan result, 1)
	go func() {
		value, err := fn()
		done <- result{value, err}
	}()
	select {
	case r := <-done:
		return r.value, r.err
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
}

// removalOutcome says what an error of RemoveKept leaves known. An error of the check after the removal is a removal
// that worked: the library words that check as "checking the broker kept on", and a removal that failed or found a
// problem words otherwise. When the time ended, the library gives only the context's error, for the removal and for
// the check alike, so it is not known if the copy was removed.
func removalOutcome(ctx context.Context, err error) nodeaccess.Outcome {
	if err == nil {
		return nodeaccess.NotRemoved
	}
	if failure, ok := errors.AsType[*sshaccess.Error](err); ok && failure.Class == nodebroker.ClassKept && strings.Contains(failure.Message, "checking the broker kept on") {
		return nodeaccess.Removed
	}
	if ctx.Err() != nil {
		return nodeaccess.RemovalUnknown
	}
	return nodeaccess.NotRemoved
}

// brokerValue is the state of the node's broker, for the pages. It starts nothing and asks the node nothing.
func brokerValue(m *nodeaccess.Access, node string) map[string]any {
	status := m.Brokers.Status(node)
	return brokerFields(status, m.KeepBroker(), m.Stopped(node), m.UploadSeen(node, status.State == nodebroker.Starting && status.Phase == nodebroker.PhaseUploading))
}

// brokerFields is status as the pages read it; keep is the option, stopped why a person keeps the broker stopped.
func brokerFields(status nodebroker.Status, keep bool, stopped nodeaccess.StopReason, seen nodeaccess.UploadSeen) map[string]any {
	out := map[string]any{"state": string(status.State), "version": status.Version, "keepBroker": keep}
	if !status.Since.IsZero() {
		out["since"] = status.Since.UTC().Format(time.RFC3339)
	}
	if status.Failure != nil {
		out["failure"] = failureValue(status.Failure)
	}
	if !status.RetryAt.IsZero() {
		out["retryAt"] = status.RetryAt.UTC().Format(time.RFC3339)
	}
	if status.NeedsRetry {
		out["needsRetry"] = true
	}
	if stopped != "" {
		out["canceled"], out["stopped"] = true, string(stopped)
	}
	if status.State == nodebroker.Starting {
		out["phase"] = string(status.Phase)
		out["bytesSent"], out["bytesTotal"] = min(status.BytesSent, max(status.BytesTotal, 0)), status.BytesTotal
		out["rate"] = status.Rate
		if left, ok := timeLeft(status, seen); ok {
			out["secondsLeft"] = left
		}
	}
	kept := keptValue(status.Kept)
	if stopped == nodeaccess.StopRemovedUnchecked || stopped == nodeaccess.StopRemovalUnknown {
		// The removal worked and the check after it got no answer: what the node keeps is not known.
		kept = map[string]any{"state": string(nodebroker.KeptUnknown)}
	}
	if stopped == nodeaccess.StopRemoved {
		// What the last start said about keeping is no longer true.
		delete(kept, "notKeptBecause")
	}
	out["kept"] = kept
	if stopped == nodeaccess.StopRemoved && (status.Kept.State == nodebroker.KeptKept || status.Kept.State == nodebroker.KeptForeignVersion) {
		// The removal took this installation's reference, and the copy stays: another program or computer uses it.
		out["usedByOthers"] = true
	}
	return out
}

// keptValue is what the node holds of the broker. An unknown state has not been asked yet, or the node could
// not say.
func keptValue(k nodebroker.Kept) map[string]any {
	out := map[string]any{"state": string(k.State)}
	if k.State == nodebroker.KeptKept {
		out["version"], out["size"] = k.Version, k.Size
	}
	if k.State != nodebroker.KeptUnknown {
		out["checkedSecondsAgo"] = int64(k.SinceChecked.Seconds())
	}
	if k.Start.Outcome == bootstrap.KeptNotStored {
		out["notKeptBecause"] = keptReasonWords(k.Start.Reason)
	}
	return out
}

// keptReasonWords is the node's own reason that the broker was not kept, in the person's words.
func keptReasonWords(reason bootstrap.KeptReason) string {
	switch reason {
	case bootstrap.KeptNoSpace:
		return "the file system of the SSH account's home directory has no space left for it"
	case bootstrap.KeptNoHome:
		return "the SSH account has no usable home directory on the node"
	case bootstrap.KeptUnsafe:
		return "the home directory of the SSH account, or the directory the broker is kept in, is not private to that account"
	case bootstrap.KeptPlatform:
		return "only Linux nodes keep the broker"
	case bootstrap.KeptWrite:
		return "the SSH account cannot write to its home directory on the node"
	case bootstrap.KeptNoRef:
		return "this computer could not make the reference file that the broker is kept under"
	}
	return "the node gave no reason"
}

const (
	// maxTimeLeft is the longest time left that is shown, in seconds.
	maxTimeLeft = 15 * 60
	// estimateAfter and estimateShare: the first estimates of an upload are far off, so none is shown before the
	// upload has run this long and this much of it has arrived. The same rule is in the Ceph plugin.
	estimateAfter = 10 * time.Second
	estimateShare = 0.05
)

// timeLeft is the time left of an upload in seconds, rounded so that it does not jump: up to the next 5 s below 30,
// steps of 10 s from 30 s on (the pages show minutes from 90 s on). It is not given before estimateAfter and
// estimateShare, nor above 15 minutes.
func timeLeft(status nodebroker.Status, seen nodeaccess.UploadSeen) (int64, bool) {
	// The rate is all the bytes that arrived on the node over the time since the upload began. The first megabytes go
	// into the buffers of the link at once and arrive late, so a rate that starts after them, or the library's rate of
	// the last seconds, is far off. The same rule is in the Ceph plugin.
	if seen.Age < estimateAfter || status.BytesSent <= 0 || status.BytesTotal <= status.BytesSent ||
		float64(status.BytesSent) < estimateShare*float64(status.BytesTotal) {
		return 0, false
	}
	rate := float64(status.BytesSent) / seen.Age.Seconds()
	seconds := int64(math.Ceil(float64(status.BytesTotal-status.BytesSent) / rate))
	// An upload ends at 15 minutes at the latest, so a time beyond that is the noise of a rate near zero. The same
	// limit is in the Ceph plugin.
	if seconds > maxTimeLeft {
		return 0, false
	}
	// Whole 10 s from 30 s on; below that up to the next 5 s, so that the last seconds, which run slower than the
	// average, never show a time far too short.
	if seconds >= 30 {
		seconds = (seconds + 5) / 10 * 10
	} else {
		seconds = (seconds + 4) / 5 * 5
	}
	return seconds, true
}
