package resource

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// taskWaitBound is how long a guest write waits for its task. A task still
// running then (a slow shutdown) is reported as started, not failed.
var taskWaitBound = 60 * time.Second

// Privileges a guest write needs, named in FORBIDDEN errors.
const (
	privPowerMgmt = "VM.PowerMgmt"
	privAllocate  = "VM.Allocate"
	privAudit     = "VM.Audit"
	privConfig    = "VM.Config.*"
	privClone     = "VM.Clone"
	privMigrate   = "VM.Migrate"
	// privGuestAgent changed name in PVE 9.
	privGuestAgent = "VM.GuestAgent.Unrestricted (PVE 9) or VM.Monitor (PVE 8)"
)

// action runs a guest action. Lifecycle actions return {message, upid};
// config returns {config, digest, node}.
func (k *kind) action(ctx context.Context, client *proxmox.Client, request resourcev2.ActionRequest) (resourcev2.Value, error) {
	if request.TypeTarget != nil {
		return resourcev2.Value{}, resourcev2.NewError("UNSUPPORTED", "Guest actions act on one guest, not on a type.")
	}
	ref := request.Reference
	if request.ExpectedRevision != nil && !pinnedActions[request.Action] {
		return resourcev2.Value{}, resourcev2.WriteRefused(resourcev2.NewError("UNSUPPORTED", "The action "+request.Action+" cannot be held to a revision."))
	}
	switch request.Action {
	case actionDeleteSnapshot:
		return k.deleteGuestSnapshot(ctx, client, request)
	case actionLive:
		return k.guestLive(ctx, client, request)
	case actionHostView:
		return k.guestHostView(ctx, client, request)
	case actionBrokerRetry:
		return k.guestBrokerRetry(ctx, client, request)
	case actionBrokerCancel:
		return k.guestBrokerCancel(ctx, client, request)
	case actionConfig:
		return k.readConfig(ctx, client, ref)
	case actionUpdateConfig:
		return k.updateConfig(ctx, client, ref, request.Input)
	case actionMigrate:
		return k.migrate(ctx, client, ref, request.Input)
	case actionClone:
		return k.clone(ctx, client, ref, request.Input)
	case actionGuestExec:
		if k.guestType == "qemu" {
			return k.guestExec(ctx, client, ref, request.Input)
		}
	}
	if request.Action == actionPending && k.guestType == "qemu" {
		g, err := k.find(ctx, client, ref)
		if err != nil {
			return resourcev2.Value{}, err
		}
		entries, err := client.VMPending(ctx, g)
		if err != nil {
			return resourcev2.Value{}, &writeError{privilege: privAudit, what: "read pending configuration of " + k.noun + " " + g.ID, err: err}
		}
		return resourcev2.ValueFromNative(map[string]any{"entries": entries})
	}
	for _, a := range k.actions() {
		if a.id == request.Action {
			if err := k.holdToRevision(ctx, client, request); err != nil {
				return resourcev2.Value{}, err
			}
			return k.lifecycle(ctx, client, ref, a)
		}
	}
	return resourcev2.Value{}, &resourcev2.ResourceOperationError{
		Code:    "UNSUPPORTED",
		Title:   "Unsupported action",
		Message: "Action " + request.Action + " is not available for a " + k.noun + ".",
	}
}

// lifecycle runs a status action and waits, bounded, for its task.
func (k *kind) lifecycle(ctx context.Context, client *proxmox.Client, ref resourcev2.ResourceReference, a guestAction) (resourcev2.Value, error) {
	what := a.id + " " + k.noun + " " + ref.Address.ID
	g, err := k.find(ctx, client, ref)
	if err != nil {
		return resourcev2.Value{}, err
	}
	// What a task that fails is compared with; a token that may not read it gets no proof.
	before, digest, beforeErr := stateAndDigest(ctx, client, g)
	upid, err := client.GuestStatusAction(ctx, g, a.id)
	if err != nil {
		return resourcev2.Value{}, &writeError{privilege: privPowerMgmt, what: what, err: err}
	}
	done, err := waitTask(ctx, client, g.Node, upid)
	if err != nil {
		if beforeErr == nil {
			if refused := k.leftAsBefore(ctx, client, g, a, before, digest, err); refused != nil {
				return resourcev2.Value{}, refused
			}
		}
		return resourcev2.Value{}, &writeError{privilege: privPowerMgmt, what: what, err: err}
	}
	message := a.label + " of " + g.Label() + " is still running."
	if done {
		message = a.done + " " + g.Label() + "."
	}
	return resourcev2.ValueFromNative(map[string]any{"message": message, "upid": upid})
}

// stateAndDigest reads how the guest runs and which version its configuration is.
func stateAndDigest(ctx context.Context, client *proxmox.Client, g proxmox.GuestRef) (proxmox.GuestState, string, error) {
	state, err := client.GuestState(ctx, g)
	if err != nil {
		return state, "", err
	}
	_, digest, err := client.GuestConfig(ctx, g)
	return state, digest, err
}

// leftAsBefore is the refusal of a power action whose task failed and left the guest as it was before: it runs, is
// stopped or is paused as it was (proxmox.GuestState.SameRun), and its configuration has the same digest, because a
// start writes pending changes and a cloud-init drive to it before it runs the guest. Proxmox's own reason says why.
// A task that failed once the guest was asked proves nothing (guestWasAsked), nor does any failure other than the
// task's own, nor a state that cannot be read.
func (k *kind) leftAsBefore(ctx context.Context, client *proxmox.Client, g proxmox.GuestRef, a guestAction, before proxmox.GuestState, digest string, err error) error {
	var failed *proxmox.TaskError
	if !errors.As(err, &failed) || guestWasAsked(failed.ExitStatus) {
		return nil
	}
	after, digestAfter, readErr := stateAndDigest(ctx, client, g)
	if readErr != nil || !before.SameRun(after) || digest == "" || digestAfter != digest {
		return nil
	}
	reason := strings.TrimSuffix(strings.TrimSpace(failed.ExitStatus), ".")
	return resourcev2.WriteRefused(&resourcev2.ResourceOperationError{
		Err: err, Code: "CONFLICT", Title: "Refused by Proxmox",
		Message: "Proxmox VE did not " + strings.ToLower(a.label) + " " + g.Label() + ": " + reason + ". The " + k.noun + " is as before.",
	})
}

// guestWasAsked says that a power task failed after the guest or its QEMU was asked: QEMU's "VM quit/powerdown
// failed", which also follows a timeout of the guest agent, pve-container's "container did not stop", and a QMP
// command (stop, cont) that got no answer in time (PVE 8 and 9). The request may still be carried out. A timeout of
// the guest's lock file is none of these: Proxmox had not begun.
func guestWasAsked(exitStatus string) bool {
	return strings.Contains(exitStatus, "powerdown failed") || strings.Contains(exitStatus, "did not stop") ||
		strings.Contains(exitStatus, "qmp command") && strings.Contains(exitStatus, "got timeout")
}

// readConfig is the read-only config action.
func (k *kind) readConfig(ctx context.Context, client *proxmox.Client, ref resourcev2.ResourceReference) (resourcev2.Value, error) {
	g, err := k.find(ctx, client, ref)
	if err != nil {
		return resourcev2.Value{}, err
	}
	config, digest, err := client.GuestConfig(ctx, g)
	if err != nil {
		return resourcev2.Value{}, &writeError{privilege: privAudit, what: "read the configuration of " + k.noun + " " + g.ID, err: err}
	}
	return resourcev2.ValueFromNative(map[string]any{"config": config, "digest": digest, "node": g.Node})
}

// mutate creates or deletes a guest.
func (k *kind) mutate(ctx context.Context, client *proxmox.Client, request resourcev2.MutationRequest) (resourcev2.Record, error) {
	switch request.Operation {
	case "create":
		if request.ExpectedRevision != nil {
			return resourcev2.Record{}, resourcev2.NewError("INVALID_REQUEST",
				"Guest creation takes no expected revision.")
		}
		return k.create(ctx, client, request)
	case "delete":
		return k.delete(ctx, client, request.Reference, request.ExpectedRevision)
	default:
		return resourcev2.Record{}, resourcev2.NewError("UNSUPPORTED", "Guests can only be created or deleted.")
	}
}

// create makes a new guest from the input, an object of config keys to
// values plus the node to create it on, and returns it. The ID names the
// VMID: qemu/100.
func (k *kind) create(ctx context.Context, client *proxmox.Client, request resourcev2.MutationRequest) (resourcev2.Record, error) {
	id := request.Reference.Address.ID
	vmidText, ok := strings.CutPrefix(id, k.guestType+"/")
	vmid, err := strconv.Atoi(vmidText)
	if !ok || err != nil || vmid <= 0 || strconv.Itoa(vmid) != vmidText {
		return resourcev2.Record{}, &resourcev2.ResourceOperationError{
			Code: "INVALID_INPUT", Title: "Invalid ID",
			Message: "Create needs an ID of the form " + k.guestType + "/<vmid>.",
		}
	}
	set, del, digest, err := configChanges(request.Input)
	if err != nil {
		return resourcev2.Record{}, err
	}
	invalid := func(msg string) error {
		return &resourcev2.ResourceOperationError{Code: "INVALID_INPUT", Title: "Invalid configuration", Message: msg}
	}
	if len(del) > 0 || digest != "" {
		return resourcev2.Record{}, invalid("A new guest takes no digest and no empty or null values.")
	}
	if _, ok := set["vmid"]; ok {
		return resourcev2.Record{}, invalid("vmid comes from the ID.")
	}
	node := set["node"]
	if node == "" {
		return resourcev2.Record{}, invalid("node is required: the node to create the guest on.")
	}
	delete(set, "node")
	what := "create " + k.noun + " " + id
	upid, err := client.CreateGuest(ctx, node, k.guestType, vmid, set)
	if err != nil {
		return resourcev2.Record{}, &writeError{privilege: privAllocate, what: what, err: err}
	}
	done, err := waitTask(ctx, client, node, upid)
	if err != nil {
		return resourcev2.Record{}, &writeError{privilege: privAllocate, what: what, err: err}
	}
	if !done {
		return resourcev2.Record{}, stillRunning("Creation of "+k.noun+" "+id, upid)
	}
	// The ID may have been a deleted guest's a moment ago.
	client.ExpireGuest(id)
	return k.get(ctx, client, resourcev2.GetRequest{
		Route: request.Route, Reference: request.Reference, Representation: representationID,
	})
}

// updateConfig applies the input, an object of config keys to values, to the
// guest's config. A null or "" value deletes the key; "digest" is passed
// through to reject concurrent changes.
func (k *kind) updateConfig(ctx context.Context, client *proxmox.Client, ref resourcev2.ResourceReference, input resourcev2.Value) (resourcev2.Value, error) {
	set, del, digest, err := configChanges(input)
	if err != nil {
		return resourcev2.Value{}, err
	}
	g, err := k.find(ctx, client, ref)
	if err != nil {
		return resourcev2.Value{}, err
	}
	if len(set) == 0 && len(del) == 0 {
		return resourcev2.ValueFromNative(map[string]any{"message": "Updated the configuration of " + g.Label() + "."})
	}
	// What a failed edit is compared with: the configuration it started from.
	base := digest
	if base == "" {
		if _, base, err = client.GuestConfig(ctx, g); err != nil {
			return resourcev2.Value{}, &writeError{privilege: privAudit, what: "read the configuration of " + k.noun + " " + g.ID, err: err}
		}
	}
	err = client.UpdateGuestConfig(ctx, g, set, del, digest, base)
	switch {
	case proxmox.ConfigModified(err):
		return resourcev2.Value{}, &resourcev2.ResourceOperationError{
			Err: err, Code: "CONFLICT", Title: "Changed by somebody else",
			Message: "Somebody else changed the configuration of " + g.Label() + " since it was read. Nothing was written: read it again and repeat your edit.",
		}
	case proxmox.WriteNotRun(err):
		return resourcev2.Value{}, &writeError{privilege: privConfig, what: "change the configuration of " + k.noun + " " + g.ID, err: err}
	case err != nil:
		return resourcev2.Value{}, k.maybeSaved(ctx, g, err)
	}
	return resourcev2.ValueFromNative(map[string]any{"message": "Updated the configuration of " + g.Label() + "."})
}

// maybeSaved is the failure of a configuration edit that Proxmox may have
// written in part. Its class is not one that the host takes for a refusal.
func (k *kind) maybeSaved(ctx context.Context, g proxmox.GuestRef, err error) error {
	resLog().Warnw(ctx, "configuration edit failed, outcome not known", append([]any{"kind", k.typ}, resClassFields(err)...)...)
	out := &resourcev2.ResourceOperationError{
		Code: "PROVIDER_ERROR", Title: "Changes may be saved",
		Message: "Some of the changes may be saved: compare the configuration of " + g.Label() + " with your edit. " + proxmoxSaid(err),
	}
	var apiErr *proxmox.APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest {
		out.Fields = invalidFields(apiErr)
	}
	return out
}

// proxmoxSaid is what Proxmox answered, as a sentence: its own message, or
// that no answer came.
func proxmoxSaid(err error) string {
	var apiErr *proxmox.APIError
	if !errors.As(err, &apiErr) {
		return "Proxmox VE did not answer."
	}
	reason, _, _ := strings.Cut(strings.TrimSpace(apiErr.Reason), "\n")
	return "Proxmox VE answered " + strconv.Itoa(apiErr.StatusCode) + ": " + strings.TrimSuffix(reason, ".") + "."
}

// delete destroys the guest, its unreferenced disks and its backup,
// replication and HA entries, and returns its last listing. A guest that is
// not stopped is refused.
func (k *kind) delete(ctx context.Context, client *proxmox.Client, ref resourcev2.ResourceReference, expected *string) (resourcev2.Record, error) {
	what := "delete " + k.noun + " " + ref.Address.ID
	g, err := k.find(ctx, client, ref)
	if err != nil {
		return resourcev2.Record{}, err
	}
	if err := k.expectRevision(expected, g.ID, g.Raw); err != nil {
		return resourcev2.Record{}, err
	}
	// The guest's own state, right before the delete: the list can be some
	// seconds old, and a guest started meanwhile is refused by Proxmox anyway.
	state, err := client.GuestState(ctx, g)
	if err != nil {
		return resourcev2.Record{}, &writeError{privilege: privAudit, what: "read the state of " + k.noun + " " + g.ID, err: err}
	}
	tasks, err := client.ActiveTasks(ctx, g)
	if err != nil {
		return resourcev2.Record{}, &writeError{privilege: privAudit, what: "read the tasks of " + k.noun + " " + g.ID, err: err}
	}
	_, vmid, _ := strings.Cut(g.ID, "/")
	sid := map[string]string{"qemu": "vm:", "lxc": "ct:"}[k.guestType] + vmid
	// For some seconds after its requested state was set to started, HA's
	// manager still says stopped: the requested state tells. HA leaves a guest
	// in error alone, and a read that is not permitted proves nothing.
	requested := ""
	if state.HA.Managed == 1 && state.HA.State != "error" {
		r, managed, err := client.HARequestedState(ctx, g)
		switch {
		case proxmox.IsStatus(err, http.StatusForbidden):
		case err != nil:
			return resourcev2.Record{}, &writeError{privilege: privAudit, what: "read the HA resource of " + k.noun + " " + g.ID, err: err}
		case managed:
			requested = r
		}
	}
	switch {
	case len(tasks) > 0:
		// A backup, a migration or a start may change the guest under the delete.
		return resourcev2.Record{}, &resourcev2.ResourceOperationError{
			Code: "CONFLICT", Title: "Task running",
			Message: "A " + tasks[0].Type + " task of the " + k.noun + " is running (" + tasks[0].UPID + "). Delete it once the task has ended.",
		}
	case state.HA.Managed == 1 && haActs[state.HA.State] != "":
		// HA starts or moves the guest whatever its state says now.
		return resourcev2.Record{}, &resourcev2.ResourceOperationError{
			Code: "CONFLICT", Title: "Started by HA",
			Message: fmt.Sprintf(haActs[state.HA.State], k.noun, sid),
		}
	case requested == "started" || requested == "enabled":
		return resourcev2.Record{}, &resourcev2.ResourceOperationError{
			Code: "CONFLICT", Title: "Started by HA",
			Message: fmt.Sprintf(haStarts, k.noun, sid),
		}
	case state.Status != "stopped":
		return resourcev2.Record{}, k.notStopped(nil)
	case state.Lock != "":
		// CONFLICT, not INVALID_REQUEST: the host takes only the former for
		// proof that nothing was deleted.
		return resourcev2.Record{}, &resourcev2.ResourceOperationError{
			Code: "CONFLICT", Title: "Locked",
			Message: "The " + k.noun + " is locked (" + state.Lock + "). Delete it once Proxmox VE has removed the lock.",
		}
	}
	upid, err := client.DeleteGuest(ctx, g)
	var apiErr *proxmox.APIError
	switch {
	case proxmox.WriteNotRun(err) && errors.As(err, &apiErr) && strings.Contains(apiErr.Reason, " is running"):
		// Started between the read and the delete.
		return resourcev2.Record{}, k.notStopped(err)
	case err != nil:
		return resourcev2.Record{}, &writeError{privilege: privAllocate, what: what, err: err}
	}
	done, err := waitTask(ctx, client, g.Node, upid)
	if err != nil {
		return resourcev2.Record{}, &writeError{privilege: privAllocate, what: what, err: err}
	}
	if !done {
		return resourcev2.Record{}, stillRunning("Deletion of "+k.noun+" "+g.Label(), upid)
	}
	last := proxmox.Entry{ID: g.ID, Raw: g.Raw}
	if ref.Incarnation != nil {
		// find verified it.
		last.Incarnation = *ref.Incarnation
	}
	return k.record(ref, last)
}

// haActs says, for each state of HA's manager in which it starts or moves a
// guest (pve-ha-manager's Manager.pm), why a delete waits and what to do. In
// the other states (stopped, request_stop, freeze, error, and any other word)
// HA leaves a stopped guest alone, and Proxmox deletes it.
var haActs = map[string]string{
	"started":               haStarts,
	"request_start":         haStarts,
	"request_start_balance": haStarts,
	"migrate":               haMoves,
	"relocate":              haMoves,
	"recovery":              haRecovers,
	"fence":                 haRecovers,
}

const (
	haStarts   = "HA keeps the %[1]s started. Set its requested state to stopped (ha-manager set %[2]s --state stopped, or Datacenter › HA), then delete it once it has stopped."
	haMoves    = "HA is moving the %[1]s to another node. Delete it once the move has ended and it is stopped."
	haRecovers = "HA is going to recover the %[1]s on another node, whose node failed. Delete it once HA has recovered it and it is stopped."
)

// notStopped refuses the delete of a guest that runs; cause is Proxmox's own
// refusal, if it was asked. CONFLICT, not INVALID_REQUEST: the host takes
// only the former for proof that nothing was deleted.
func (k *kind) notStopped(cause error) error {
	return &resourcev2.ResourceOperationError{
		Err: cause, Code: "CONFLICT", Title: "Not stopped", Message: "Stop the " + k.noun + " before deleting it.",
	}
}

// find locates the referenced guest of this kind on its current node. When
// the reference names an incarnation, another guest that has the ID by now
// is refused. Proxmox takes no such condition with a write, so a guest
// replaced between this check and the write is not noticed.
func (k *kind) find(ctx context.Context, client *proxmox.Client, ref resourcev2.ResourceReference) (proxmox.GuestRef, error) {
	id := ref.Address.ID
	if !strings.HasPrefix(id, k.guestType+"/") {
		return proxmox.GuestRef{}, &proxmox.GuestNotFoundError{ID: id}
	}
	g, err := client.FindGuest(ctx, id)
	if err != nil {
		return proxmox.GuestRef{}, err
	}
	trace.SpanFromContext(ctx).SetAttributes(attribute.String("proxmox.node", g.Node))
	if ref.Incarnation != nil {
		if err := client.VerifyGuest(ctx, g, *ref.Incarnation); err != nil {
			return proxmox.GuestRef{}, &writeError{privilege: privAudit, what: "read the configuration of " + k.noun + " " + id, err: err}
		}
	}
	return g, nil
}

// configChanges splits an update input into the keys to set (as Proxmox
// form values), the keys to delete and the digest.
func configChanges(input resourcev2.Value) (map[string]string, []string, string, error) {
	invalid := func(msg string) error {
		return &resourcev2.ResourceOperationError{Code: "INVALID_INPUT", Title: "Invalid configuration", Message: msg}
	}
	invalidKey := func(key, msg string) error {
		return &resourcev2.ResourceOperationError{
			Code: "INVALID_INPUT", Title: "Invalid configuration", Message: msg,
			Fields: map[string]string{"/" + escapePointer(key): msg},
		}
	}
	native, err := resourcev2.NativeFromValue(input)
	values, isMap := native.(map[string]any)
	if err != nil || !isMap {
		return nil, nil, "", invalid("The update must be an object of configuration keys to values.")
	}
	set := map[string]string{}
	var del []string
	var digest string
	for key, value := range values {
		if key == "digest" {
			s, ok := value.(string)
			if !ok && value != nil {
				return nil, nil, "", invalidKey(key, "digest must be a string.")
			}
			digest = s
			continue
		}
		if key == "" || key == "delete" {
			return nil, nil, "", invalid("Invalid configuration key " + `"` + key + `".`)
		}
		switch v := value.(type) {
		case nil:
			del = append(del, key)
		case string:
			if v == "" {
				del = append(del, key)
			} else {
				set[key] = v
			}
		case int64:
			set[key] = strconv.FormatInt(v, 10)
		case uint64:
			set[key] = strconv.FormatUint(v, 10)
		case float64:
			set[key] = strconv.FormatFloat(v, 'f', -1, 64)
		case bool:
			set[key] = map[bool]string{true: "1", false: "0"}[v]
		default:
			return nil, nil, "", invalidKey(key, "The value of "+key+" must be a string, number, boolean or null.")
		}
	}
	return set, del, digest, nil
}

// waitTask waits for a guest task for at most taskWaitBound. done is false
// when the bound expired with the task still running. An error that is no
// failure of the task says that its result is not known.
func waitTask(ctx context.Context, client *proxmox.Client, node, upid string) (done bool, err error) {
	taskType := resUPIDType(upid)
	span := trace.SpanFromContext(ctx)
	span.AddEvent("task.accepted", trace.WithAttributes(attribute.String("proxmox.node", node), attribute.String("proxmox.task.type", taskType)))
	resLog().Infow(ctx, "proxmox task accepted", "node", node, "task_type", taskType)
	start := time.Now()
	waitCtx, cancel := context.WithTimeout(ctx, taskWaitBound)
	defer cancel()
	err = client.WaitTask(waitCtx, node, upid)
	waited := time.Since(start).Milliseconds()
	switch {
	case err != nil && ctx.Err() == nil && errors.Is(waitCtx.Err(), context.DeadlineExceeded):
		span.AddEvent("task.still_running", trace.WithAttributes(attribute.Int64("wait_ms", waited)))
		resLog().Warnw(ctx, "proxmox task still running after wait bound", "node", node, "task_type", taskType, "wait_ms", waited, "bound_ms", taskWaitBound.Milliseconds())
		return false, nil
	case err != nil:
		span.AddEvent("task.failed", trace.WithAttributes(attribute.Int64("wait_ms", waited)))
		resLog().Warnw(ctx, "proxmox task failed", append([]any{"node", node, "task_type", taskType, "wait_ms", waited}, resClassFields(err)...)...)
	default:
		resLog().Debugw(ctx, "proxmox task finished", "node", node, "task_type", taskType, "wait_ms", waited)
	}
	var failed *proxmox.TaskError
	if err != nil && !errors.As(err, &failed) && !errors.Is(ctx.Err(), context.Canceled) {
		// Proxmox took the write, so why its task cannot be read is not why
		// the write failed, if it did. The cause is only logged: the SDK drops
		// the message of an error that wraps a deadline.
		err = &resourcev2.ResourceOperationError{
			Code: "TIMEOUT", Title: "Result not known",
			Message: "Proxmox started the task " + upid + ", but its result could not be read. Read the object again before another try.",
		}
	}
	return err == nil, err
}

// stillRunning is a write whose task outlived taskWaitBound: started, but
// its result cannot be read yet.
func stillRunning(what, upid string) error {
	return &resourcev2.ResourceOperationError{
		Code: "TIMEOUT", Title: "Task still running",
		Message: what + " is still running (task " + upid + "). Read the object again once the task has finished.",
	}
}

// writeError is a failed guest write: what it tried and the privilege it
// needs, for ClassifyError.
type writeError struct {
	privilege string
	// what is the attempted operation: "start virtual machine qemu/100".
	what string
	err  error
}

func (e *writeError) Error() string { return e.what + ": " + e.err.Error() }
func (e *writeError) Unwrap() error { return e.err }

// invalidParams is an action input the action cannot use.
func invalidParams(msg string) error {
	return &resourcev2.ResourceOperationError{Code: "INVALID_INPUT", Title: "Invalid parameters", Message: msg}
}

// invalidParam is an invalid value of one parameter; the message is also
// attached to the field the key names.
func invalidParam(key, msg string) error {
	return &resourcev2.ResourceOperationError{
		Code: "INVALID_INPUT", Title: "Invalid parameters", Message: msg,
		Fields: map[string]string{"/" + escapePointer(key): msg},
	}
}

// escapePointer escapes one JSON Pointer reference token (RFC 6901).
func escapePointer(key string) string {
	return strings.NewReplacer("~", "~0", "/", "~1").Replace(key)
}

// actionParams reads an action input as an object; no input is an empty one.
func actionParams(input resourcev2.Value) (map[string]any, error) {
	if input.Kind == "" {
		return map[string]any{}, nil
	}
	native, err := resourcev2.NativeFromValue(input)
	if err != nil {
		return nil, invalidParams("The parameters must be an object.")
	}
	switch params := native.(type) {
	case nil:
		return map[string]any{}, nil
	case map[string]any:
		return params, nil
	default:
		return nil, invalidParams("The parameters must be an object.")
	}
}

// stringParam reads an optional string parameter; required rejects an
// absent or empty one.
func stringParam(params map[string]any, key string, required bool) (string, error) {
	v, ok := params[key]
	if !ok || v == nil {
		if required {
			return "", invalidParam(key, key+" is required.")
		}
		return "", nil
	}
	s, isString := v.(string)
	if !isString {
		return "", invalidParam(key, key+" must be a string.")
	}
	if required && s == "" {
		return "", invalidParam(key, key+" is required.")
	}
	return s, nil
}

// boolParam reads an optional boolean parameter, false when absent.
func boolParam(params map[string]any, key string) (bool, error) {
	v, ok := params[key]
	if !ok || v == nil {
		return false, nil
	}
	b, isBool := v.(bool)
	if !isBool {
		return false, invalidParam(key, key+" must be a boolean.")
	}
	return b, nil
}

// intParam reads an optional integer parameter; present is false when it
// is absent.
func intParam(params map[string]any, key string) (n int64, present bool, err error) {
	v, ok := params[key]
	if !ok || v == nil {
		return 0, false, nil
	}
	switch n := v.(type) {
	case int64:
		return n, true, nil
	case uint64:
		if n <= math.MaxInt64 {
			return int64(n), true, nil
		}
	case float64:
		if n == math.Trunc(n) && n >= math.MinInt64 && n < math.MaxInt64 {
			return int64(n), true, nil
		}
	}
	return 0, false, invalidParam(key, key+" must be an integer.")
}

// stringListParam reads an optional list of strings.
func stringListParam(params map[string]any, key string) ([]string, error) {
	v, ok := params[key]
	if !ok || v == nil {
		return nil, nil
	}
	list, isList := v.([]any)
	if !isList {
		return nil, invalidParam(key, key+" must be a list of strings.")
	}
	out := make([]string, len(list))
	for i, e := range list {
		s, isString := e.(string)
		if !isString {
			return nil, invalidParam(key, key+" must be a list of strings.")
		}
		out[i] = s
	}
	return out, nil
}
