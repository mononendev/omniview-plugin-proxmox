package resource

import (
	"context"
	"errors"
	"strings"
	"time"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"

	"github.com/omniviewdev/systems-broker/pkg/nodebroker"
	"github.com/omniviewdev/systems-broker/pkg/sshaccess"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodeaccess"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// The SSH actions of a node. They serve the plugin's host-key dialog and are
// for people only: hidden from menus and the palette, and never offered to an
// agent, which must not open an SSH connection or approve a host key.
const (
	actionSSHState    = "ssh-state"
	actionSSHCheck    = "ssh-check-host-key"
	actionSSHTrustKey = "ssh-trust-host-key"
)

// notForAgents keeps an action from agents: the host offers an agent only
// actions whose presentation does not opt out.
func notForAgents() *sdkaction.Presentation {
	return &sdkaction.Presentation{Agent: new(false), Palette: new(false)}
}

var sshStateAction = sdkaction.Descriptor{
	ID: actionSSHState, Label: "SSH state", Icon: "key-round", Hidden: true,
	Description: "Read how the node is reached over SSH and whether a host key waits for approval. Never connects over SSH.",
	Scope:       sdkaction.ScopeInstance, Effect: sdkaction.EffectRead, ParamsSchema: noParams(),
	Presentation: notForAgents(),
}

var sshCheckAction = sdkaction.Descriptor{
	ID: actionSSHCheck, Label: "Check SSH host key", Icon: "key-round", Hidden: true,
	Description: "Connect to the node over SSH to learn whether its host key is trusted, and read the state.",
	Scope:       sdkaction.ScopeInstance, Effect: sdkaction.EffectRead, ParamsSchema: noParams(),
	OpenWorld:    true,
	Presentation: notForAgents(),
}

var sshTrustAction = sdkaction.Descriptor{
	ID: actionSSHTrustKey, Label: "Trust SSH host key", Icon: "key-round", Hidden: true,
	Description: "Add the host key the node offered, by its fingerprint, to the first known-hosts file.",
	Scope:       sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite,
	Confirmation: &sdkaction.Confirmation{
		Title: "Trust the SSH host key of {name}?",
		Message: "Trust the key only if its fingerprint is identical to the one the node prints on its own console " +
			"(⋯ > Open shell with > Console (API), or a local login) with ssh-keygen -lf /etc/ssh/ssh_host_<type>_key.pub. " +
			"A wrong key lets someone else read and change everything in the node's shells.",
		Label: "Trust key",
	},
	ParamsSchema: &sdkaction.Schema{
		Properties: map[string]sdkaction.SchemaProperty{
			// The host's confirm shows the value under a narrow label: "fingerprint" broke in two there.
			"fingerprint": {Type: sdkaction.SchemaString, Title: "Key", Description: "SHA256 fingerprint of the offered key, as the state shows it."},
		},
		Required:             []string{"fingerprint"},
		AdditionalProperties: new(false),
	},
	Presentation: notForAgents(),
}

// nodeKind serves the nodes, with the SSH actions.
func nodeKind() *kind {
	k := clusterKind(typeNode, "Nodes", "node", proxmox.ResourceTypeNode, "node")
	k.writes = &kindWrites{
		operations: []resourcev2.Operation{resourcev2.OperationAction},
		descriptors: func() []sdkaction.Descriptor {
			return append([]sdkaction.Descriptor{sshStateAction, sshCheckAction, sshTrustAction, liveAction, brokerRetryAction}, hostActions...)
		},
		action: k.observeAction(sshAction),
	}
	return k
}

// sshAction runs an SSH action on the referenced node.
func sshAction(ctx context.Context, _ *proxmox.Client, request resourcev2.ActionRequest) (resourcev2.Value, error) {
	node, ok := strings.CutPrefix(request.Reference.Address.ID, "node/")
	if !ok || node == "" {
		return resourcev2.Value{}, &resourcev2.ResourceOperationError{Code: "INVALID_REQUEST", Title: "Not a node", Message: "SSH actions run on a node."}
	}
	m, ok := nodeaccess.Lookup(request.Route.Connection)
	if !ok {
		return resourcev2.Value{}, &resourcev2.ResourceOperationError{Code: "CONNECTION_NOT_STARTED", Title: "Connection not started",
			Message: "The cluster's connection is not started, or it was stopped."}
	}
	switch request.Action {
	case actionLive:
		return nodeLive(ctx, request.Route.Connection, node)
	case actionBrokerRetry:
		return brokerRetry(request.Route.Connection, node)
	case actionHostProcesses, actionHostServices, actionHostSockets, actionHostDrives:
		return nodeHostRead(ctx, request.Route.Connection, node, request)
	}
	params, err := actionParams(request.Input)
	if err != nil {
		return resourcev2.Value{}, err
	}
	switch request.Action {
	case actionSSHState:
		state, err := m.State(ctx, node)
		return stateValue(m, state, err)
	case actionSSHCheck:
		state, err := m.Check(ctx, node)
		return stateValue(m, state, err)
	case actionSSHTrustKey:
		fingerprint, err := stringParam(params, "fingerprint", true)
		if err != nil {
			return resourcev2.Value{}, err
		}
		key, err := m.Trust(ctx, node, fingerprint)
		if err != nil {
			return resourcev2.Value{}, operationError(err)
		}
		return resourcev2.ValueFromNative(map[string]any{"trusted": hostKeyValue(&key)})
	default:
		return resourcev2.Value{}, &resourcev2.ResourceOperationError{Code: "UNSUPPORTED", Title: "Unknown action", Message: "Nodes have no action " + request.Action + "."}
	}
}

// stateValue is the answer of the state and check actions. A failure to
// reach the node is part of the state, not an error of the action.
func stateValue(m *nodeaccess.Access, state sshaccess.NodeState, err error) (resourcev2.Value, error) {
	var failure *sshaccess.Error
	switch {
	case errors.As(err, &failure) && failure.Class == sshaccess.ClassNotConfigured:
		return resourcev2.ValueFromNative(map[string]any{"configured": false, "failure": failureValue(failure)})
	case err != nil:
		return resourcev2.Value{}, operationError(err)
	}
	out := map[string]any{
		"configured": true,
		"node":       state.Node,
		"state":      string(state.State),
		"since":      state.Since.UTC().Format(time.RFC3339),
		"sessions":   int64(state.Sessions),
		"shell":      m.DefaultShell(),
	}
	if e := state.Endpoint; e != nil {
		jumps := make([]any, len(e.Jumps))
		for i, j := range e.Jumps {
			jumps[i] = j
		}
		out["endpoint"] = map[string]any{
			"host": e.Host, "port": int64(e.Port), "user": e.User,
			"source": string(e.Source), "detail": e.Detail, "note": e.Note, "jumps": jumps,
		}
	}
	if state.Failure != nil {
		out["failure"] = failureValue(state.Failure)
	}
	if state.HostKey != nil {
		out["hostKey"] = hostKeyValue(state.HostKey)
	}
	out["broker"] = brokerValue(m.Brokers.Status(state.Node))
	return resourcev2.ValueFromNative(out)
}

// brokerValue is the state of the node's broker. It starts nothing.
func brokerValue(status nodebroker.Status) map[string]any {
	out := map[string]any{"state": string(status.State), "version": status.Version}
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
	return out
}

func failureValue(e *sshaccess.Error) map[string]any {
	out := map[string]any{"class": string(e.Class), "title": e.Title, "message": e.Message, "suggestion": e.Suggestion, "retryable": e.Retryable}
	if e.HostKey != nil {
		out["hostKey"] = hostKeyValue(e.HostKey)
	}
	return out
}

func hostKeyValue(k *sshaccess.HostKey) map[string]any {
	return map[string]any{
		"node": k.Node, "hop": k.Hop, "jump": k.Jump, "host": k.Host, "address": k.Address,
		"algorithm": k.Algorithm, "fingerprint": k.Fingerprint, "knownHostsFile": k.KnownHostsFile,
		"knownHostsLine": int64(k.KnownHostsLine), "verify": k.Verify,
	}
}

// operationError words a node access failure for the host.
func operationError(err error) error {
	var failure *sshaccess.Error
	if !errors.As(err, &failure) {
		return err
	}
	code := "UNAVAILABLE"
	switch failure.Class {
	case sshaccess.ClassNotConfigured:
		code = "UNSUPPORTED"
	case sshaccess.ClassClosed:
		code = "CONNECTION_NOT_STARTED"
	case sshaccess.ClassNoApproval:
		code = "CONFLICT"
	case sshaccess.ClassInvalidNode:
		code = "INVALID_REQUEST"
	case sshaccess.ClassUnknownNode:
		code = "NOT_FOUND"
	case sshaccess.ClassLocalFile, sshaccess.ClassApprovalFailed, sshaccess.ClassConfig:
		code = "PROVIDER_ERROR"
	}
	out := &resourcev2.ResourceOperationError{Err: err, Code: code, Title: failure.Title, Message: failure.Message}
	if failure.Suggestion != "" {
		out.Suggestions = []string{failure.Suggestion}
	}
	return out
}
