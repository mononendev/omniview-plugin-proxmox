package nodeaccess

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/pkg/sshauth"
	"github.com/omniviewdev/systems-broker/pkg/sshconfig"
	"github.com/omniviewdev/systems-broker/pkg/sshroute"
	"github.com/omniviewdev/systems-broker/pkg/sshtarget"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// Source says where the address of a node came from, in the order the
// plugin tries them.
type Source string

const (
	// SourceAlias is the HostName of the node's ssh_config alias.
	SourceAlias Source = "ssh_config"
	// SourceConfig is ssh.nodes.<node>.address in clusters.yaml.
	SourceConfig Source = "clusters.yaml"
	// SourceClusterStatus is the node's ip in GET /cluster/status: the
	// address of its name on the cluster network.
	SourceClusterStatus Source = "cluster status"
	// SourceAPIURL is the host of the cluster's API URL, for the node that
	// answers the API when the status has no ip for it.
	SourceAPIURL Source = "API URL"
	// SourceNodeName is the node name itself, resolved by this machine. It
	// is not verified to be that node.
	SourceNodeName Source = "node name"
)

// Endpoint is how a node is reached: what the person sees before and after
// connecting.
type Endpoint struct {
	Host   string
	Port   uint16
	User   string
	Source Source
	// Detail explains Source in words.
	Detail string
	// Note tells why an earlier source gave nothing, such as a missing privilege.
	Note string
	// Jumps are the jump hosts, in order.
	Jumps []string
}

// StatusSource reads node addresses from the Proxmox VE API.
type StatusSource interface {
	ClusterStatus(ctx context.Context) ([]proxmox.ClusterNode, error)
	APIHost() string
}

// plan is one way to reach a node.
type plan struct {
	endpoint Endpoint
	target   *sshtarget.Target
	jumps    []*sshtarget.Target
	pins     []ssh.PublicKey
}

// plan resolves how to reach node from the ssh section and the API.
func (m *Manager) plan(ctx context.Context, node string) (*plan, error) {
	s := m.ssh
	override := s.Nodes[node]
	configPath, err := expand(s.SSHConfig)
	if err != nil {
		return nil, configError(node, "ssh_config", err)
	}
	var (
		target   sshtarget.Target
		endpoint Endpoint
		refs     = override.Jump
	)
	if override.Alias != "" {
		target, err = sshconfig.Resolve(ctx, configPath, override.Alias)
		if err != nil {
			return nil, configError(node, "the ssh_config alias "+override.Alias, err)
		}
		refs = target.ProxyJump
		endpoint.Source, endpoint.Detail = SourceAlias, "HostName of the ssh_config Host "+override.Alias
	} else {
		endpoint.Source, endpoint.Detail, endpoint.Note, target.Host, err = m.address(ctx, node, override.Address)
		if err != nil {
			return nil, err
		}
	}
	target.ID, target.Name = node, node
	target.User = s.NodeUser(node)
	if port := s.NodePort(node); port != 0 {
		target.Port = port
	} else if target.Port == 0 {
		target.Port = proxmox.DefaultSSHPort
	}
	if s.IdentityFiles != nil {
		target.IdentityFiles = slices.Clone(s.IdentityFiles)
	}
	if s.KnownHostsFiles != nil {
		target.KnownHostsFiles = slices.Clone(s.KnownHostsFiles)
	}
	if !s.AgentEnabled() {
		target.AgentSocket = "none"
	}
	jumps, err := sshroute.ResolveJumps(ctx, configPath, refs)
	if err != nil {
		return nil, configError(node, "the jump hosts", err)
	}
	pins, err := s.PinnedKeys(node)
	if err != nil {
		return nil, configError(node, "ssh.host_keys", err)
	}
	endpoint.Host, endpoint.Port, endpoint.User = target.Host, target.Port, target.User
	for _, j := range jumps {
		endpoint.Jumps = append(endpoint.Jumps, j.User+"@"+j.Address())
	}
	return &plan{endpoint: endpoint, target: &target, jumps: jumps, pins: pins}, nil
}

// address finds the host of node: the configured address, else the API's
// cluster status, else the API URL for the node answering the API, else the
// node name. note says why the API gave nothing.
func (m *Manager) address(ctx context.Context, node, configured string) (Source, string, string, string, error) {
	if configured != "" {
		return SourceConfig, "ssh.nodes." + node + ".address in clusters.yaml", "", configured, nil
	}
	var note string
	nodes, err := m.api.ClusterStatus(ctx)
	switch {
	case err != nil && ctx.Err() != nil:
		return "", "", "", "", ctx.Err()
	case proxmox.IsForbidden(err):
		note = "The API token cannot read /cluster/status: it needs Sys.Audit on /."
	case err != nil:
		_, class, _ := proxmox.ClassifyError(err)
		note = "Reading /cluster/status failed (" + class + ")."
	default:
		note = "/cluster/status does not list " + node + "."
		for _, n := range nodes {
			if n.Name != node {
				continue
			}
			if n.IP != "" {
				return SourceClusterStatus, "ip of " + node + " in /cluster/status (its cluster network address)", "", n.IP, nil
			}
			if n.Local == 1 && m.api.APIHost() != "" {
				return SourceAPIURL, "host of the API URL, which " + node + " answers", "", m.api.APIHost(), nil
			}
			note = "/cluster/status has no ip for " + node + "."
		}
	}
	return SourceNodeName, "the node name, resolved by this computer; not verified to be " + node, note, node, nil
}

func expand(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	return proxmox.ExpandPath(path)
}

// observer records what one dial saw, to explain its failure: the host keys
// offered and refused, and the prompts it declined.
type observer struct {
	mu   sync.Mutex
	seen observation
}

// observation is what an observer recorded: the last host key checked, at
// which hop, whether the check refused it, and the first prompt declined.
type observation struct {
	key      ssh.PublicKey
	prompt   *sshauth.Prompt
	hop      int
	reached  bool
	rejected bool
}

// verify wraps hop's host-key check to record the offered key; the check
// and its result are unchanged.
func (o *observer) verify(hop int, check ssh.HostKeyCallback) ssh.HostKeyCallback {
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		err := check(hostname, remote, key)
		o.mu.Lock()
		o.seen.hop, o.seen.reached, o.seen.key, o.seen.rejected = hop, true, key, err != nil
		o.mu.Unlock()
		return err
	}
}

// errNoPrompts is how the plugin declines every authentication prompt:
// a terminal tab is not a safe place to type a secret, because other
// windows can read the terminal's events.
var errNoPrompts = errors.New("nodeaccess: authentication prompts are not supported")

// Ask declines and records the first prompt.
func (o *observer) Ask(_ context.Context, prompt sshauth.Prompt) (string, error) {
	o.mu.Lock()
	if o.seen.prompt == nil {
		o.seen.prompt = &prompt
	}
	o.mu.Unlock()
	return "", errNoPrompts
}

func (o *observer) observed() observation {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.seen
}

// dial connects to node through its jump hosts.
func (m *Manager) dial(ctx context.Context, node string) (*sshroute.Conn, *Endpoint, error) {
	p, err := m.plan(ctx, node)
	if err != nil {
		return nil, nil, err
	}
	select {
	case m.dials <- struct{}{}:
		defer func() { <-m.dials }()
	case <-ctx.Done():
		return nil, &p.endpoint, ctx.Err()
	}
	o := &observer{}
	targets := append(slices.Clone(p.jumps), p.target)
	hops := make([]sshroute.Hop, 0, len(targets))
	defer func() {
		for _, h := range hops {
			_ = h.Credentials.Close()
		}
	}()
	for i, t := range targets {
		var options []sshauth.Option
		if i == len(targets)-1 && len(p.pins) > 0 {
			options = append(options, sshauth.WithPinnedHostKeys(p.pins...))
		}
		config, credentials, buildErr := sshauth.Build(ctx, t, o, options...)
		if buildErr != nil {
			return nil, &p.endpoint, m.classify(ctx, node, p, o.observed(), i, buildErr)
		}
		config.HostKeyCallback = o.verify(i, config.HostKeyCallback)
		hops = append(hops, sshroute.Hop{Target: t, Config: config, Credentials: credentials})
	}
	conn, err := sshroute.Dial(ctx, &sshroute.Route{Jumps: hops[:len(hops)-1], Target: hops[len(hops)-1]})
	if err != nil {
		seen := o.observed()
		hop := 0
		if seen.reached {
			hop = seen.hop
		}
		return nil, &p.endpoint, m.classify(ctx, node, p, seen, hop, err)
	}
	return conn, &p.endpoint, nil
}

// hopLabel names hop i of p for messages.
func (p *plan) hopLabel(i int) (string, bool) {
	if i < len(p.jumps) {
		return "jump host " + p.jumps[i].User + "@" + p.jumps[i].Address(), true
	}
	return p.target.Name + " (" + p.target.User + "@" + p.target.Address() + ")", false
}

func (p *plan) hop(i int) *sshtarget.Target {
	if i < len(p.jumps) {
		return p.jumps[i]
	}
	return p.target
}

// knownHostsHint names where trust is read for t, for messages.
func knownHostsHint(t *sshtarget.Target) string {
	if len(t.KnownHostsFiles) == 0 {
		return "~/.ssh/known_hosts"
	}
	return strings.Join(t.KnownHostsFiles, ", ")
}
