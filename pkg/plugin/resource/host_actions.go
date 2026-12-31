package resource

import (
	"context"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"

	"github.com/omniviewdev/systems-broker/pkg/nodebroker"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/hostview"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodeaccess"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// The views of what runs on a node, read through its broker when a person
// opens them. Like the live action they start the broker, so they are for
// people only and never offered to agents; no view is watched, and none
// reads more than the one node or guest it is opened on.
const (
	actionHostProcesses = "host-processes"
	actionHostServices  = "host-services"
	actionHostSockets   = "host-sockets"
	actionHostDrives    = "host-drives"
	actionHostView      = "host-view"
)

// hostReadTimeout bounds one host view's reads of a running broker: a node
// with tens of thousands of processes or sockets needs seconds.
const hostReadTimeout = 30 * time.Second

// hostFilters are the filters each view takes.
var hostFilters = map[string][]string{
	actionHostProcesses: {"name", "pid", "guest", "state"},
	actionHostServices:  {"name", "pid", "state"},
	actionHostSockets:   {"name", "pid", "guest", "state"},
	actionHostDrives:    {"name", "guest"},
	actionHostView:      {"name", "pid", "state"},
}

var filterProperties = map[string]sdkaction.SchemaProperty{
	"name":  {Type: sdkaction.SchemaString, Description: "Show only rows whose name holds this text, in any case."},
	"pid":   {Type: sdkaction.SchemaInteger, Minimum: sdkaction.Number("1"), Maximum: sdkaction.Number("4294967295"), Description: "Show only this process, or what it owns."},
	"guest": {Type: sdkaction.SchemaString, Description: "Show only rows of this guest: qemu/300, lxc/201 or a VMID."},
	"state": {Type: sdkaction.SchemaString, Description: "Show only rows in this state: a process state (S, R, D), a socket state (LISTEN) or a service state (failed)."},
}

// hostParams is the schema of a view's filters.
func hostParams(action string) *sdkaction.Schema {
	props := map[string]sdkaction.SchemaProperty{}
	for _, key := range hostFilters[action] {
		props[key] = filterProperties[key]
	}
	return &sdkaction.Schema{Properties: props, AdditionalProperties: new(false)}
}

func hostDescriptor(id, label, description string) sdkaction.Descriptor {
	return sdkaction.Descriptor{
		ID: id, Label: label, Icon: "server", Hidden: true,
		Description: description + " At most " + strconv.Itoa(hostview.MaxRows) + " rows, filtered before the cut. " +
			"Read through the node's systems broker, which starts when the cluster's ssh section enables it; while it starts, the answer carries the progress of the upload.",
		Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead, ParamsSchema: hostParams(id),
		OpenWorld: true, Presentation: notForAgents(),
	}
}

var (
	hostProcessesAction = hostDescriptor(actionHostProcesses, "Node processes",
		"List the node's processes with the guest that owns each, those using the most CPU (as the broker last measured it) first, then the most memory. "+
			"Command lines only when the cluster's ssh.broker.command_lines allows them.")
	hostServicesAction = hostDescriptor(actionHostServices, "Node services", "List the node's systemd services and their states, failed ones first.")
	hostSocketsAction  = hostDescriptor(actionHostSockets, "Node sockets", "List the node's sockets with the processes and guests that own them, listening ones first.")
	hostDrivesAction   = hostDescriptor(actionHostDrives, "Node disks and drives",
		"List the node's block devices with their drive, its shelf and slot when an enclosure tells them, and the guest a volume belongs to.")
	hostViewAction = hostDescriptor(actionHostView, "Host view",
		"Show what the node runs for this guest: the processes of its control group, a VM's QEMU threads, its network interfaces and its volumes.")
)

// hostActions are the node's views.
var hostActions = []sdkaction.Descriptor{hostProcessesAction, hostServicesAction, hostSocketsAction, hostDrivesAction}

// guestFilter is a guest as a person names it: qemu/300, lxc/201 or a VMID.
var guestFilter = regexp.MustCompile(`^(?:(qemu|lxc)/)?([1-9][0-9]{2,8})$`)

// maxFilterText bounds a name or state filter.
const maxFilterText = 256

// hostQuery reads a view's filters from its input.
func hostQuery(action string, input resourcev2.Value) (hostview.Query, error) {
	var q hostview.Query
	params, err := actionParams(input)
	if err != nil {
		return q, err
	}
	for key := range params {
		if !slices.Contains(hostFilters[action], key) {
			return q, invalidParam(key, "This view has no filter "+key+".")
		}
	}
	if q.Name, err = stringParam(params, "name", false); err != nil {
		return q, err
	}
	if q.State, err = stringParam(params, "state", false); err != nil {
		return q, err
	}
	if len(q.Name) > maxFilterText || len(q.State) > maxFilterText {
		return q, invalidParams("A filter is at most " + strconv.Itoa(maxFilterText) + " bytes.")
	}
	q.Name, q.State = strings.TrimSpace(q.Name), strings.TrimSpace(q.State)
	if action == actionHostSockets && q.State != "" {
		q.State = strings.ToUpper(strings.ReplaceAll(q.State, "-", "_"))
		if !slices.Contains(hostview.SocketStates, q.State) {
			return q, invalidParam("state", "A socket state is one of "+strings.Join(hostview.SocketStates, ", ")+".")
		}
	}
	pid, present, err := intParam(params, "pid")
	if err != nil {
		return q, err
	}
	if present {
		if pid < 1 || pid > math.MaxUint32 {
			return q, invalidParam("pid", "A PID is a whole number from 1.")
		}
		q.PID = uint32(pid)
	}
	guest, err := stringParam(params, "guest", false)
	if err != nil {
		return q, err
	}
	if guest = strings.TrimSpace(guest); guest != "" {
		m := guestFilter.FindStringSubmatch(guest)
		if m == nil {
			return q, invalidParam("guest", "A guest is qemu/300, lxc/201 or a VMID of 100 or more.")
		}
		q.Guest.Type = m[1]
		q.Guest.VMID, _ = strconv.Atoi(m[2])
	}
	return q, nil
}

// nodeHostRead runs one of the node's views.
func nodeHostRead(ctx context.Context, connection, node string, request resourcev2.ActionRequest) (resourcev2.Value, error) {
	q, err := hostQuery(request.Action, request.Input)
	if err != nil {
		return resourcev2.Value{}, err
	}
	return liveRead(ctx, connection, node, hostReadTimeout, func(ctx context.Context, m *nodeaccess.Access, lease *nodebroker.Lease) (map[string]any, error) {
		switch request.Action {
		case actionHostProcesses:
			return hostview.Processes(ctx, hostview.Of(lease.Client()), q, commandLines(m))
		case actionHostServices:
			return hostview.Services(ctx, hostview.Of(lease.Client()), q)
		case actionHostSockets:
			return hostview.Sockets(ctx, hostview.Of(lease.Client()), q)
		default:
			return hostview.Drives(ctx, lease.Client(), q)
		}
	})
}

// guestBrokerRetry is broker-retry for the node a guest runs on.
func (k *kind) guestBrokerRetry(ctx context.Context, client *proxmox.Client, request resourcev2.ActionRequest) (resourcev2.Value, error) {
	g, _, err := k.guestOnNode(ctx, client, request)
	if err != nil {
		return resourcev2.Value{}, err
	}
	return brokerRetry(request.Route.Connection, g.Node)
}

// guestBrokerCancel is broker-cancel for the node a guest runs on.
//
// The node is the one the API names for the guest. Only when the API fails does the node that the page shows
// stand in, so that a person can still end an upload; a start that is not under way there ends nothing.
func (k *kind) guestBrokerCancel(ctx context.Context, client *proxmox.Client, request resourcev2.ActionRequest) (resourcev2.Value, error) {
	node, err := k.guestCancelNode(ctx, client, request)
	if err != nil {
		return resourcev2.Value{}, err
	}
	return brokerCancel(request.Route.Connection, node)
}

// guestCancelNode is the node a guest's cancel ends the start on.
func (k *kind) guestCancelNode(ctx context.Context, client *proxmox.Client, request resourcev2.ActionRequest) (string, error) {
	params, err := actionParams(request.Input)
	if err != nil {
		return "", err
	}
	g, _, apiErr := k.guestOnNode(ctx, client, request)
	if apiErr == nil {
		return g.Node, nil
	}
	node, err := stringParam(params, "node", false)
	if err != nil {
		return "", err
	}
	if node == "" {
		return "", apiErr
	}
	return node, nil
}

// guestHostView is the Host view of a guest on its node.
func (k *kind) guestHostView(ctx context.Context, client *proxmox.Client, request resourcev2.ActionRequest) (resourcev2.Value, error) {
	q, err := hostQuery(actionHostView, request.Input)
	if err != nil {
		return resourcev2.Value{}, err
	}
	g, vmid, err := k.guestOnNode(ctx, client, request)
	if err != nil {
		if value, ok := startingWithoutAPI(request, err); ok {
			return value, nil
		}
		return resourcev2.Value{}, err
	}
	guest := hostview.Guest{Type: k.guestType, VMID: vmid}
	return liveRead(ctx, request.Route.Connection, g.Node, hostReadTimeout, func(ctx context.Context, m *nodeaccess.Access, lease *nodebroker.Lease) (map[string]any, error) {
		answer, err := hostview.GuestView(ctx, lease.Client(), guest, q, commandLines(m))
		if answer != nil {
			answer["node"] = g.Node
		}
		return answer, err
	})
}

// commandLines reports whether the cluster lets people see command lines.
func commandLines(m *nodeaccess.Access) bool {
	return m.Section != nil && m.Section.Broker.CommandLines
}
