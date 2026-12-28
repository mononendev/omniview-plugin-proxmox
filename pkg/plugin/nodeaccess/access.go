// Package nodeaccess gives each started Proxmox VE connection its SSH
// access: the cluster's ssh section and the shared sshaccess manager that
// keeps one connection per node, with the plugin's words and the node
// addresses of /cluster/status.
package nodeaccess

import (
	"context"
	"log/slog"

	logging "github.com/omniviewdev/plugin-sdk/log"

	"github.com/omniviewdev/systems-broker/pkg/nodebroker"
	"github.com/omniviewdev/systems-broker/pkg/sshaccess"
	"github.com/omniviewdev/systems-broker/pkg/sshsection"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/broker"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// Access is the SSH of one started connection.
type Access struct {
	*sshaccess.Manager

	// Section is the cluster's ssh section; nil means SSH is off.
	Section *sshsection.Section
	// Brokers runs the broker on the nodes; off unless ssh.broker.enabled.
	Brokers *nodebroker.Brokers
}

// StatusSource reads node addresses from the Proxmox VE API.
type StatusSource interface {
	ClusterStatus(ctx context.Context) ([]proxmox.ClusterNode, error)
	APIHost() string
}

// Texts are the plugin's words in the manager's messages.
var Texts = sshaccess.Texts{
	ConfigFile: "clusters.yaml",
	Compare:    "the node's own console (Shell > Console (API), or a local login)",
	Approve:    "Approve it from the node's page: Shell menu > SSH host key.",
}

// brokerTexts are the plugin's words in the brokers' failures.
var brokerTexts = nodebroker.Texts{
	Enable:    "Set broker: {enabled: true} in the cluster's ssh section in clusters.yaml and restart the plugin.",
	Install:   "Install a release of the plugin, or build it with make broker.",
	Closed:    "The Omniview connection to this cluster was stopped.",
	Reconnect: "Connect to the cluster again.",
}

// brokerGrants are the only grants the broker gets, each for the view that
// reads it:
//   - ProcessInventory: the threads of a VM's QEMU process (Host view of a
//     VM), read for the one process the view names;
//   - DriveTopology: drives with serial, WWN, shelf and slot (Disks and
//     drives of a node, volumes in the Host view).
//
// Live values, processes, services, sockets and interfaces need no grant.
var brokerGrants = nodebroker.Grants{ProcessInventory: true, DriveTopology: true}

// New builds the access of the started connection cluster. It connects to
// nothing until a lease is acquired. The manager's records go to the
// plugin's log under proxmox.ssh.
func New(cluster string, section *sshsection.Section, api StatusSource) (*Access, error) {
	log := logging.Default().Named("proxmox.ssh").With(logging.String("cluster_id", cluster))
	m, err := sshaccess.NewManager(&sshaccess.Config{
		Section: section, Resolver: resolver{api: api}, Texts: Texts, Log: slog.New(&logHandler{log: log}),
	})
	if err != nil {
		return nil, err
	}
	brokerLog := logging.Default().Named("proxmox.broker").With(logging.String("cluster_id", cluster))
	return &Access{Manager: m, Section: section, Brokers: nodebroker.New(&nodebroker.Config{
		SSH: m, Section: section, Source: broker.Source, Log: slog.New(&logHandler{log: brokerLog}),
		Owner: "omniview-proxmox", Cluster: cluster, Texts: brokerTexts, Grants: brokerGrants,
	})}, nil
}

// Close stops the connection's brokers, then its SSH connections.
func (a *Access) Close() {
	a.Brokers.Close()
	a.Manager.Close()
}

// Configured reports whether the cluster has an ssh section.
func (a *Access) Configured() bool { return a.Section != nil }

// User is the SSH account on node, as configured; empty without SSH.
func (a *Access) User(node string) string {
	if a.Section == nil {
		return ""
	}
	return a.Section.NodeUser(node)
}

// DefaultShell is the shell mode the cluster's Shell button opens.
func (a *Access) DefaultShell() string {
	if a.Section == nil {
		return sshsection.ShellTermproxy
	}
	return a.Section.DefaultShell()
}

// NotConfigured is the failure of SSH on a cluster without an ssh section.
func NotConfigured(node string) *sshaccess.Error {
	return &sshaccess.Error{
		Class: sshaccess.ClassNotConfigured, Node: node, Title: "SSH not configured",
		Message:    "This cluster has no ssh section in clusters.yaml, so the plugin opens no SSH connection.",
		Suggestion: "Add an ssh section with at least user to the cluster's entry and restart the plugin.",
	}
}

// resolver gives node addresses from /cluster/status: a node's ip there,
// else the API URL for the node that answers the API. A status that cannot
// be read leaves the list incomplete, so names are used, with the reason.
type resolver struct{ api StatusSource }

func (r resolver) Directory(ctx context.Context) (sshaccess.Directory, error) {
	nodes, err := r.api.ClusterStatus(ctx)
	switch {
	case ctx.Err() != nil:
		return sshaccess.Directory{}, ctx.Err()
	case proxmox.IsForbidden(err):
		return sshaccess.Directory{Note: "The API token cannot read /cluster/status: it needs Sys.Audit on /."}, nil
	case err != nil:
		_, class, _ := proxmox.ClassifyError(err)
		return sshaccess.Directory{Note: "Reading /cluster/status failed (" + class + ")."}, nil
	}
	dir := sshaccess.Directory{
		Nodes:    make(map[string]sshaccess.Address, len(nodes)),
		Complete: true,
		Unlisted: "/cluster/status does not list this node, so the plugin does not connect to it.",
	}
	for _, n := range nodes {
		switch {
		case n.IP != "":
			dir.Nodes[n.Name] = sshaccess.Address{Host: n.IP, Source: "cluster status",
				Detail: "ip of " + n.Name + " in /cluster/status (its cluster network address)"}
		case n.Local == 1 && r.api.APIHost() != "":
			dir.Nodes[n.Name] = sshaccess.Address{Host: r.api.APIHost(), Source: "API URL",
				Detail: "host of the API URL, which " + n.Name + " answers"}
		default:
			dir.Nodes[n.Name] = sshaccess.Address{Note: "/cluster/status has no ip for " + n.Name + "."}
		}
	}
	return dir, nil
}
