package resource

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/nodebroker"
	"github.com/omniviewdev/systems-broker/pkg/observation"
	"github.com/omniviewdev/systems-broker/pkg/sshaccess"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/hostview"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/live"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodeaccess"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// actionLive reads what the node's broker measures now, for an open page.
// It starts the broker when the cluster enables it, so it is for people
// only, like the SSH actions.
const actionLive = "live"

// actionBrokerRetry lets views start a node's broker again after a failed
// start, at once. Only a person asks it: it is never offered to agents.
const actionBrokerRetry = "broker-retry"

var brokerRetryAction = sdkaction.Descriptor{
	ID: actionBrokerRetry, Label: "Try the broker again", Icon: "refresh", Hidden: true,
	Description: "Let the next view start the node's systems broker again after a failed start. " +
		"A refused login, a refused host key and a failed upload are never tried again without it.",
	Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead, ParamsSchema: noParams(),
	Presentation: notForAgents(),
}

// brokerRetry forgets node's failed or canceled start and answers the broker's state.
func brokerRetry(connection, node string) (resourcev2.Value, error) {
	m, ok := nodeaccess.Lookup(connection)
	if !ok {
		return resourcev2.Value{}, notStarted()
	}
	m.Retry(node)
	return resourcev2.ValueFromNative(map[string]any{"broker": brokerValue(m, node)})
}

func notStarted() error {
	return &resourcev2.ResourceOperationError{Code: "CONNECTION_NOT_STARTED", Title: "Connection not started",
		Message: "The cluster's connection is not started, or it was stopped."}
}

var liveAction = sdkaction.Descriptor{
	ID: actionLive, Label: "Live values", Icon: "activity", Hidden: true,
	Description: "Read the values the node's systems broker measures now, with the node's time of measurement. " +
		"Starts the broker on the node when the cluster's ssh section enables it; a start can take minutes over a slow link, and the answer then " +
		"says how much of the upload arrived, so the page asks again. A page polls it at most every 2 s.",
	Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead, ParamsSchema: noParams(),
	OpenWorld:    true,
	Presentation: notForAgents(),
}

// brokerReadTimeout bounds one read of live values from a running broker.
const brokerReadTimeout = 10 * time.Second

// liveRead runs read on the broker of node, for at most timeout once the
// broker runs. A broker that is off, not bundled, does not start, is still
// starting or was canceled is part of the answer, not a failure of the
// action: the page shows why there are no values. A start can take minutes
// over a slow link and the action does not wait for it: the answer carries
// the progress, and the page asks again.
func liveRead(ctx context.Context, connection, node string, timeout time.Duration, read func(context.Context, *nodeaccess.Access, *nodebroker.Lease) (map[string]any, error)) (resourcev2.Value, error) {
	m, ok := nodeaccess.Lookup(connection)
	if !ok {
		return resourcev2.Value{}, notStarted()
	}
	lease, err := m.AcquireBroker(ctx, node)
	if err != nil {
		if failure, ok := errors.AsType[*sshaccess.Error](err); ok {
			return resourcev2.ValueFromNative(map[string]any{"available": false, "broker": brokerValue(m, node), "failure": failureValue(failure)})
		}
		if errors.Is(err, nodeaccess.ErrStarting) || errors.Is(err, nodeaccess.ErrCanceled) {
			return resourcev2.ValueFromNative(map[string]any{"available": false, "broker": brokerValue(m, node)})
		}
		return resourcev2.Value{}, err
	}
	defer lease.Release()
	// The host's deadline for an action is ten minutes; a read of a running
	// broker needs seconds, and the broker refuses more than five minutes. The
	// start has no part in this limit: it ended before.
	readCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	answer, err := read(readCtx, m, lease)
	if err != nil {
		if ctx.Err() == nil && errors.Is(readCtx.Err(), context.DeadlineExceeded) {
			resLog().Warnw(ctx, "broker read failed", "node", node, "error_class", "timeout", "timeout_ms", timeout.Milliseconds())
			return resourcev2.Value{}, &resourcev2.ResourceOperationError{Code: "TIMEOUT", Title: "Read took too long", Err: err,
				Message: "The broker on " + node + " did not finish this read in " + timeout.String() + ". Use a filter to read less."}
		}
		return resourcev2.Value{}, liveError(node, err)
	}
	answer["available"] = true
	answer["broker"] = brokerValue(m, node)
	return resourcev2.ValueFromNative(answer)
}

// liveError words a failed read of a running broker; the broker's own text
// stays in the log.
func liveError(node string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	// The log keeps the cause as a class; the broker's own text stays out.
	class := "other"
	if remote, ok := errors.AsType[*client.Error](err); ok {
		class = remote.Code.String()
	} else if errors.Is(err, hostview.ErrNoCgroupSelector) {
		class = "no_cgroup_selector"
	}
	resLog().Warnw(context.Background(), "broker read failed", "node", node, "error_class", class)
	if errors.Is(err, hostview.ErrNoCgroupSelector) {
		return &resourcev2.ResourceOperationError{Code: "UNSUPPORTED", Title: "Broker too old", Err: err,
			Message: "The broker on " + node + " cannot read the processes of one control group, so it would list every process of the node. " +
				"Install a release of the plugin whose broker reads them."}
	}
	message := "The broker on " + node + " could not read the values."
	if remote, ok := errors.AsType[*client.Error](err); ok {
		switch remote.Code {
		case v1.Code_UNSUPPORTED:
			message = "The broker on " + node + " cannot read these values on this node."
		case v1.Code_RESOURCE_EXHAUSTED:
			return &resourcev2.ResourceOperationError{Code: "TOO_MANY", Title: "Too many to read", Err: err,
				Message: "The broker on " + node + " has more to send than one read carries. Use a filter to read less."}
		}
	}
	return &resourcev2.ResourceOperationError{Code: "UNAVAILABLE", Title: "Live values not read", Message: message, Err: err}
}

// nodeLive reads a node's values.
func nodeLive(ctx context.Context, connection, node string) (resourcev2.Value, error) {
	return liveRead(ctx, connection, node, brokerReadTimeout, func(ctx context.Context, _ *nodeaccess.Access, lease *nodebroker.Lease) (map[string]any, error) {
		return live.Node(ctx, lease.Memo(), func(ctx context.Context) (*observation.NodeHealthSample, error) {
			return observation.ReadNodeHealth(ctx, lease.Client())
		}, time.Now())
	})
}

// guestOnNode finds the referenced guest, its node and its vmid.
func (k *kind) guestOnNode(ctx context.Context, client *proxmox.Client, request resourcev2.ActionRequest) (proxmox.GuestRef, int, error) {
	g, err := k.find(ctx, client, request.Reference)
	if err != nil {
		return g, 0, apiReadError(err)
	}
	lastNodes.Store(request.Route.Connection+"/"+request.Reference.Address.ID, g.Node)
	_, id, _ := strings.Cut(g.ID, "/")
	vmid, err := strconv.Atoi(id)
	if err != nil {
		return g, 0, resourcev2.NewError("INVALID_REQUEST", "The guest has no numeric ID.")
	}
	return g, vmid, nil
}

// apiReadError words a failure to ask Proxmox VE where a guest runs, from its class and never with the generic
// sentence of the host. A passing cause (the link, the time, a busy or failing API) is UNAVAILABLE or TIMEOUT: the page
// asks again by itself. A refusal (the token may not, the guest is not there) is FORBIDDEN or NOT_FOUND: it does not.
func apiReadError(err error) error {
	if _, ok := errors.AsType[*resourcev2.ResourceOperationError](err); ok {
		return err
	}
	fail := func(code, title, message string) error {
		return &resourcev2.ResourceOperationError{Code: code, Title: title, Message: message, Err: err}
	}
	const asking = "The plugin asks Proxmox VE on which node a guest runs before it reads the node's broker. "
	var notFound *proxmox.GuestNotFoundError
	switch {
	case proxmox.IsBusy(err):
		return fail("UNAVAILABLE", "Proxmox VE is busy", asking+"Requests to Proxmox VE are still waiting for an answer, so the node is not known now.")
	case proxmox.IsStatus(err, http.StatusUnauthorized):
		return fail("FORBIDDEN", "API token rejected", asking+"Proxmox VE rejected the API token (HTTP 401). Check token_id and token_secret.")
	case proxmox.IsStatus(err, http.StatusForbidden):
		return fail("FORBIDDEN", "API token not allowed", asking+"The API token may not read this (HTTP 403). Grant it at least PVEAuditor on /.")
	case errors.As(err, &notFound):
		return fail("NOT_FOUND", "Guest not found", "Proxmox VE does not list this guest any more.")
	}
	_, class, status := proxmox.ClassifyError(err)
	switch class {
	case "deadline_exceeded":
		return fail("TIMEOUT", "Proxmox VE did not answer in time", asking+"Proxmox VE did not answer in time (the link may be down or slow).")
	case "network":
		return fail("UNAVAILABLE", "Proxmox VE not reachable", asking+"Proxmox VE could not be reached (network error: the link may be down).")
	case "replaced":
		return fail("NOT_FOUND", "Guest replaced", "Another guest now has this guest's ID in Proxmox VE: this one was replaced. Open the new one from the list.")
	case "api":
		// Asking again cannot change a refusal of the request itself: not found, not supported, or a request that Proxmox VE
		// refuses. A server that fails (5xx) may pass.
		switch {
		case status == http.StatusNotFound:
			return fail("NOT_FOUND", "Not found in Proxmox VE", asking+"Proxmox VE has no such object (HTTP 404).")
		case status == http.StatusNotImplemented:
			return fail("UNSUPPORTED", "Not supported by Proxmox VE", asking+"This Proxmox VE does not support the request (HTTP 501).")
		case status >= 400 && status < 500 && status != http.StatusRequestTimeout && status != http.StatusTooEarly && status != http.StatusTooManyRequests:
			return fail("INVALID_REQUEST", "Refused by Proxmox VE", fmt.Sprintf(asking+"Proxmox VE refused the request (HTTP %d).", status))
		}
		return fail("UNAVAILABLE", "Proxmox VE answered with an error", fmt.Sprintf(asking+"Proxmox VE answered with an error (HTTP %d).", status))
	}
	return fail("UNAVAILABLE", "Proxmox VE could not be asked", asking+"The request to Proxmox VE failed for a reason that the plugin cannot name.")
}

// lastNodes is the node that the API last named for each guest, by connection and guest ID.
var lastNodes sync.Map

// startingWithoutAPI answers a guest's read while the API fails, when the broker of the node that the API last named
// for the guest is starting: its state, with the progress, does not depend on the API, and a page that keeps asking
// keeps the start held. Any other failure of the API stays the answer.
func startingWithoutAPI(request resourcev2.ActionRequest, apiErr error) (resourcev2.Value, bool) {
	// A refusal (not found, not allowed) says that the page's guest is not to be read: the start of a node is not its answer.
	if op, ok := errors.AsType[*resourcev2.ResourceOperationError](apiErr); !ok || (op.Code != "UNAVAILABLE" && op.Code != "TIMEOUT") {
		return resourcev2.Value{}, false
	}
	node, ok := lastNodes.Load(request.Route.Connection + "/" + request.Reference.Address.ID)
	m, found := nodeaccess.Lookup(request.Route.Connection)
	if !ok || !found {
		return resourcev2.Value{}, false
	}
	name := node.(string)
	if m.Brokers.Status(name).State != nodebroker.Starting {
		return resourcev2.Value{}, false
	}
	m.Keep(name)
	value, err := resourcev2.ValueFromNative(map[string]any{"available": false, "broker": brokerValue(m, name)})
	return value, err == nil
}

// guestLive reads the values of a guest's control group on its node.
func (k *kind) guestLive(ctx context.Context, client *proxmox.Client, request resourcev2.ActionRequest) (resourcev2.Value, error) {
	g, vmid, err := k.guestOnNode(ctx, client, request)
	if err != nil {
		if value, ok := startingWithoutAPI(request, err); ok {
			return value, nil
		}
		return resourcev2.Value{}, err
	}
	path, err := live.GroupPath(k.guestType, vmid)
	if err != nil {
		return resourcev2.Value{}, resourcev2.NewError("INVALID_REQUEST", err.Error())
	}
	return liveRead(ctx, request.Route.Connection, g.Node, brokerReadTimeout, func(ctx context.Context, _ *nodeaccess.Access, lease *nodebroker.Lease) (map[string]any, error) {
		answer, err := live.Guest(ctx, lease.Memo(), path, func(ctx context.Context, selection *v1.ResourceGroupSelection, fields ...string) (*observation.ResourceGroupSample, error) {
			return observation.ReadResourceGroups(ctx, lease.Client(), selection, fields...)
		}, time.Now())
		if answer != nil {
			answer["node"] = g.Node
		}
		return answer, err
	})
}
