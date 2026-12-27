package resource

import (
	"context"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"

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

func hostDescriptor(id, label, description string) sdkaction.Descriptor {
	return sdkaction.Descriptor{
		ID: id, Label: label, Icon: "server", Hidden: true,
		Description: description + " Read through the node's systems broker, which starts when the cluster's ssh section enables it.",
		Scope:       sdkaction.ScopeInstance, Effect: sdkaction.EffectRead, ParamsSchema: noParams(),
		OpenWorld: true, Presentation: notForAgents(),
	}
}

var (
	hostProcessesAction = hostDescriptor(actionHostProcesses, "Node processes",
		"List the node's processes with the guest that owns each. Command lines only when the cluster's ssh.broker.command_lines allows them.")
	hostServicesAction = hostDescriptor(actionHostServices, "Node services", "List the node's systemd services and their states.")
	hostSocketsAction  = hostDescriptor(actionHostSockets, "Node sockets", "List the node's sockets with the processes and guests that own them.")
	hostDrivesAction   = hostDescriptor(actionHostDrives, "Node disks and drives",
		"List the node's block devices with their drive, its shelf and slot when an enclosure tells them, and the guest a volume belongs to.")
	hostViewAction = hostDescriptor(actionHostView, "Host view",
		"Show what the node runs for this guest: its processes, a VM's QEMU threads, its network interfaces and its volumes.")
)

// hostActions are the node's views.
var hostActions = []sdkaction.Descriptor{hostProcessesAction, hostServicesAction, hostSocketsAction, hostDrivesAction}

// nodeHostRead runs one of the node's views.
func nodeHostRead(ctx context.Context, connection, node, action string) (resourcev2.Value, error) {
	return liveRead(ctx, connection, node, func(ctx context.Context, m *nodeaccess.Access, lease *nodeaccess.BrokerLease) (map[string]any, error) {
		switch action {
		case actionHostProcesses:
			return hostview.Processes(ctx, lease.Client(), commandLines(m))
		case actionHostServices:
			return hostview.Services(ctx, lease.Client())
		case actionHostSockets:
			return hostview.Sockets(ctx, lease.Client())
		default:
			return hostview.Drives(ctx, lease.Client())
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

// guestHostView is the Host view of a guest on its node.
func (k *kind) guestHostView(ctx context.Context, client *proxmox.Client, request resourcev2.ActionRequest) (resourcev2.Value, error) {
	g, vmid, err := k.guestOnNode(ctx, client, request)
	if err != nil {
		return resourcev2.Value{}, err
	}
	guest := hostview.Guest{Type: k.guestType, VMID: vmid}
	return liveRead(ctx, request.Route.Connection, g.Node, func(ctx context.Context, m *nodeaccess.Access, lease *nodeaccess.BrokerLease) (map[string]any, error) {
		answer, err := hostview.GuestView(ctx, lease.Client(), guest, commandLines(m))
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
