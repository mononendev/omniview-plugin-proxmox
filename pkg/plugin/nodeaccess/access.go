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
	"github.com/omniviewdev/systems-broker/pkg/sshroute"
	"github.com/omniviewdev/systems-broker/pkg/sshsection"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/broker"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// Source is the broker that the plugin embeds; tests replace it with a stand-in that has no program to run.
var Source = broker.Source

// Access is the SSH of one started connection.
type Access struct {
	*sshaccess.Manager

	// Section is the cluster's ssh section; nil means SSH is off.
	Section *sshsection.Section
	// Brokers runs the broker on the nodes; off unless ssh.broker.enabled.
	Brokers *nodebroker.Brokers

	starts *starter
	cancel context.CancelFunc
}

// StatusSource reads node addresses from the Proxmox VE API.
type StatusSource interface {
	ClusterStatus(ctx context.Context) ([]proxmox.ClusterNode, error)
	APIHost() string
}

// Texts are the plugin's words in the manager's messages.
var Texts = sshaccess.Texts{
	ConfigFile: "clusters.yaml",
	Compare:    "the node's console (⋯ > Open shell with > Console (API))",
	Approve:    "Approve it on the node's page: ⋯ > SSH host key.",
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
	brokers := nodebroker.New(&nodebroker.Config{
		SSH: m, Section: section, Source: Source, Log: slog.New(&logHandler{log: brokerLog}),
		Owner: "omniview-proxmox", Cluster: cluster, Texts: brokerTexts, Grants: brokerGrants,
	})
	life, cancel := context.WithCancel(context.Background())
	return &Access{Manager: m, Section: section, Brokers: brokers, starts: newStarter(brokers, life, StartWait, ViewGrace), cancel: cancel}, nil
}

// Close ends the starts that the connection holds, stops its brokers, then its SSH connections.
func (a *Access) Close() {
	a.cancel()
	a.Brokers.Close()
	a.Manager.Close()
}

// AcquireBroker is a lease on node's broker for a page. It starts the broker when none runs and waits at most StartWait
// for it: when the start takes longer, the answer is ErrStarting, and the start goes on for the node while pages
// ask (Status has its phase and bytes), until it ends, Cancel ends it, or ViewGrace passes without a page. After a
// Cancel the answer is ErrCanceled until Retry.
func (a *Access) AcquireBroker(ctx context.Context, node string) (*nodebroker.Lease, error) {
	return a.starts.acquire(ctx, node)
}

// Cancel ends the start of node's broker at once, and nothing starts it again before Retry. Only a person asks it.
func (a *Access) Cancel(node string) { a.starts.cancel(node) }

// Remove runs removal, which deletes the broker from node, with the node stopped. The outcome of a failed one says what
// is known: the removal itself worked and only the check after it failed, or the time ran out. Only a removal that
// worked, or whose outcome is not known, keeps the node stopped, until Retry.
func (a *Access) Remove(node string, removal func() (Outcome, error)) error {
	return a.starts.remove(node, removal)
}

// Checked says that the node answered what it keeps of the broker.
func (a *Access) Checked(node string) { a.starts.checked(node) }

// Keep renews the hold on node's start for a page that asks while its other answers fail.
func (a *Access) Keep(node string) { a.starts.touch(node) }

// Retry forgets a failed, canceled or removed start of node's broker, so that the next page starts it at once.
// During a removal it waits for it.
func (a *Access) Retry(node string) { a.starts.retry(node) }

// Stopped says why a person keeps node's broker stopped ("" when nobody does).
func (a *Access) Stopped(node string) StopReason { return a.starts.stopped(node) }

// UploadSeen is what pages have seen of node's upload; zero when it is not uploading.
func (a *Access) UploadSeen(node string, uploading bool, sent int64) UploadSeen {
	return a.starts.uploadSeen(node, uploading, sent)
}

// KeepBroker reports whether the cluster's ssh section asks the broker to stay on the nodes between starts.
func (a *Access) KeepBroker() bool {
	return a.Section != nil && a.Section.Broker.Enabled && a.Section.Broker.KeepBroker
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
//
// Both addresses are dialled with sshroute.RefuseThisComputer: every address that this computer is about to dial,
// after the name is resolved, must not be this computer, so that its own SSH server never answers as a node. The
// ip of /cluster/status is what the API says, and the host of the API URL is often a tunnel or a proxy on this
// computer; in both cases an address of this computer is not the node. A refused address gets no connection, and
// a node whose every address is refused fails with sshaccess.ClassAddressRefused, in words that name the address.
// An address that the person writes under ssh.nodes is the person's own and is not checked; nor is a node
// behind a jump host, which resolves and dials the address itself.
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
				Detail: "ip of " + n.Name + " in /cluster/status (its cluster network address)",
				Check:  sshroute.RefuseThisComputer}
		case n.Local == 1 && r.api.APIHost() != "":
			dir.Nodes[n.Name] = sshaccess.Address{Host: r.api.APIHost(), Source: "API URL",
				Detail: "host of the API URL, which " + n.Name + " answers. If it leads to this computer, for example a tunnel, the plugin does not connect to it: set ssh.nodes." + n.Name + " with address and port", Check: sshroute.RefuseThisComputer}
		default:
			// The node's name is dialled in its place, and checked as an address is.
			dir.Nodes[n.Name] = sshaccess.Address{Note: "/cluster/status has no ip for " + n.Name + ".", Check: sshroute.RefuseThisComputer}
		}
	}
	return dir, nil
}
