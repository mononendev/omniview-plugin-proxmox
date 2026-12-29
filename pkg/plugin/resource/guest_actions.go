package resource

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// agentPollInterval is how often guest-exec reads the command's status.
var agentPollInterval = time.Second

// Bounds of the guest-exec timeout, in seconds.
const (
	guestExecDefaultTimeout = 30
	guestExecMaxTimeout     = 100
)

// migrate moves the guest to the target node.
func (k *kind) migrate(ctx context.Context, client *proxmox.Client, ref resourcev2.ResourceReference, input resourcev2.Value) (resourcev2.Value, error) {
	params, err := actionParams(input)
	if err != nil {
		return resourcev2.Value{}, err
	}
	target, err := stringParam(params, "target", true)
	if err != nil {
		return resourcev2.Value{}, err
	}
	form := url.Values{"target": {target}}
	flags := map[string]string{"restart": "restart"}
	if k.guestType == "qemu" {
		flags = map[string]string{"online": "online", "withLocalDisks": "with-local-disks"}
	}
	for param, field := range flags {
		set, err := boolParam(params, param)
		if err != nil {
			return resourcev2.Value{}, err
		}
		if set {
			form.Set(field, "1")
		}
	}
	g, err := k.find(ctx, client, ref)
	if err != nil {
		return resourcev2.Value{}, err
	}
	what := "migrate " + k.noun + " " + g.ID + " to " + target
	upid, err := client.MigrateGuest(ctx, g, form)
	if err != nil {
		return resourcev2.Value{}, &writeError{privilege: privMigrate, what: what, err: err}
	}
	done, err := waitTask(ctx, client, g.Node, upid)
	if err != nil {
		return resourcev2.Value{}, &writeError{privilege: privMigrate, what: what, err: err}
	}
	message := "Migration of " + g.Label() + " to " + target + " is still running."
	if done {
		message = "Migrated " + g.Label() + " to " + target + "."
	}
	return resourcev2.ValueFromNative(map[string]any{"message": message, "upid": upid})
}

// clone copies the guest to a new VMID.
func (k *kind) clone(ctx context.Context, client *proxmox.Client, ref resourcev2.ResourceReference, input resourcev2.Value) (resourcev2.Value, error) {
	params, err := actionParams(input)
	if err != nil {
		return resourcev2.Value{}, err
	}
	newid, ok, err := intParam(params, "newid")
	if err != nil {
		return resourcev2.Value{}, err
	}
	if !ok || newid < 100 {
		return resourcev2.Value{}, invalidParam("newid", "newid is required and must be at least 100.")
	}
	form := url.Values{"newid": {strconv.FormatInt(newid, 10)}}
	nameField := "name"
	if k.guestType == "lxc" {
		nameField = "hostname"
	}
	for param, field := range map[string]string{"name": nameField, "target": "target", "storage": "storage"} {
		v, err := stringParam(params, param, false)
		if err != nil {
			return resourcev2.Value{}, err
		}
		if v != "" {
			form.Set(field, v)
		}
	}
	if _, present := params["full"]; present {
		full, err := boolParam(params, "full")
		if err != nil {
			return resourcev2.Value{}, err
		}
		form.Set("full", map[bool]string{true: "1", false: "0"}[full])
	}
	g, err := k.find(ctx, client, ref)
	if err != nil {
		return resourcev2.Value{}, err
	}
	newID := k.guestType + "/" + strconv.FormatInt(newid, 10)
	what := "clone " + k.noun + " " + g.ID + " to " + newID
	upid, err := client.CloneGuest(ctx, g, form)
	if err != nil {
		return resourcev2.Value{}, &writeError{privilege: privClone, what: what, err: err}
	}
	done, err := waitTask(ctx, client, g.Node, upid)
	if err != nil {
		return resourcev2.Value{}, &writeError{privilege: privClone, what: what, err: err}
	}
	// The ID may have been a deleted guest's a moment ago.
	client.ExpireGuest(newID)
	message := "Clone of " + g.Label() + " to " + newID + " is still running."
	if done {
		message = "Cloned " + g.Label() + " to " + newID + "."
	}
	return resourcev2.ValueFromNative(map[string]any{"message": message, "upid": upid, "newID": newID})
}

// guestExec runs a command through the QEMU guest agent and polls until it
// exits or the timeout ends.
func (k *kind) guestExec(ctx context.Context, client *proxmox.Client, ref resourcev2.ResourceReference, input resourcev2.Value) (resourcev2.Value, error) {
	params, err := actionParams(input)
	if err != nil {
		return resourcev2.Value{}, err
	}
	command, err := stringListParam(params, "command")
	if err != nil {
		return resourcev2.Value{}, err
	}
	if len(command) == 0 || command[0] == "" {
		return resourcev2.Value{}, invalidParam("command", "command is required: the program and its arguments.")
	}
	inputData, err := stringParam(params, "inputData", false)
	if err != nil {
		return resourcev2.Value{}, err
	}
	timeout, ok, err := intParam(params, "timeoutSeconds")
	if err != nil {
		return resourcev2.Value{}, err
	}
	if !ok {
		timeout = guestExecDefaultTimeout
	}
	if timeout < 1 || timeout > guestExecMaxTimeout {
		return resourcev2.Value{}, invalidParam("timeoutSeconds", "timeoutSeconds must be between 1 and 100.")
	}
	g, err := k.find(ctx, client, ref)
	if err != nil {
		return resourcev2.Value{}, err
	}
	what := "run a command through the guest agent of " + k.noun + " " + g.ID
	pid, err := client.AgentExec(ctx, g, command, inputData)
	var apiErr *proxmox.APIError
	switch {
	case errors.As(err, &apiErr) && apiErr.StatusCode >= 400 && apiErr.StatusCode < 500 && apiErr.StatusCode != http.StatusRequestTimeout:
		// Proxmox checks the parameters and the privilege before it hands the
		// command to the agent: such an answer is its class's refusal.
		return resourcev2.Value{}, &writeError{privilege: privGuestAgent, what: what, err: err}
	case err != nil:
		// The agent can take the command after Proxmox gave up waiting.
		resLog().Warnw(ctx, "guest agent command failed, outcome not known", append([]any{"kind", k.typ}, resClassFields(err)...)...)
		return resourcev2.Value{}, &resourcev2.ResourceOperationError{
			Code: "PROVIDER_ERROR", Title: "Command may have run",
			Message: "The command may have run in " + g.Label() + ": " + proxmoxSaid(err) + " Running it again can run it twice.",
		}
	}
	span := trace.SpanFromContext(ctx)
	span.AddEvent("agent.exec.started", trace.WithAttributes(attribute.Int64("timeout_seconds", timeout)))
	waitCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	ticker := time.NewTicker(agentPollInterval)
	defer ticker.Stop()
	var status proxmox.AgentExecStatus
	polls := 0
	for {
		polls++
		status, err = client.AgentExecStatus(waitCtx, g, pid)
		if err != nil {
			if ctx.Err() == nil && errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
				span.AddEvent("agent.exec.timeout", trace.WithAttributes(attribute.Int("polls", polls)))
				resLog().Warnw(ctx, "guest agent command still running at timeout", "kind", k.typ, "timeout_seconds", timeout, "polls", polls)
				break
			}
			// The command runs: that its result cannot be read says nothing of it.
			resLog().Warnw(ctx, "guest agent command result unreadable", append([]any{"kind", k.typ}, resClassFields(err)...)...)
			return resourcev2.Value{}, &resourcev2.ResourceOperationError{
				Code: "TIMEOUT", Title: "Result not known",
				Message: "The guest agent of " + g.Label() + " started the command (PID " + strconv.FormatInt(pid, 10) + "), but its result could not be read. " + proxmoxSaid(err),
			}
		}
		if status.Exited == 1 {
			resLog().Debugw(ctx, "guest agent command exited", "kind", k.typ, "polls", polls)
			break
		}
		select {
		case <-ctx.Done():
			return resourcev2.Value{}, ctx.Err()
		case <-waitCtx.Done():
		case <-ticker.C:
			continue
		}
		span.AddEvent("agent.exec.timeout", trace.WithAttributes(attribute.Int("polls", polls)))
		resLog().Warnw(ctx, "guest agent command still running at timeout", "kind", k.typ, "timeout_seconds", timeout, "polls", polls)
		break
	}
	out := map[string]any{
		"exited":          status.Exited == 1,
		"stdout":          status.OutData,
		"stderr":          status.ErrData,
		"stdoutTruncated": status.OutTruncated == 1,
		"stderrTruncated": status.ErrTruncated == 1,
		"pid":             pid,
	}
	if status.Exited == 1 && status.ExitCode != nil {
		out["exitCode"] = int64(*status.ExitCode)
	}
	return resourcev2.ValueFromNative(out)
}
