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
	"github.com/mononendev/omniview-plugin-proxmox/pkg/sshsection"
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

// plan is one way to reach a node: the jump hosts in order, then the node.
type plan struct {
	endpoint Endpoint
	target   *sshtarget.Target
	jumps    []*sshtarget.Target
	// pins holds the pinned keys of each hop, jumps first; nil for a hop
	// without pins.
	pins [][]ssh.PublicKey
}

// plan resolves how to reach node from the ssh section and the API. A
// canceled ctx is returned as such, never as a configuration failure.
func (m *Manager) plan(ctx context.Context, node string) (*plan, error) {
	s := m.ssh
	override := s.Nodes[node]
	failed := func(what string, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return configError(node, what, err)
	}
	configPath, err := expand(s.SSHConfig)
	if err != nil {
		return nil, failed("ssh_config", err)
	}
	var (
		target   sshtarget.Target
		endpoint Endpoint
		refs     = override.Jump
	)
	if override.Alias != "" {
		target, err = sshconfig.Resolve(ctx, configPath, override.Alias)
		if err != nil {
			return nil, failed("the ssh_config alias "+override.Alias, err)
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
		target.Port = sshsection.DefaultPort
	}
	jumps, err := sshroute.ResolveJumps(ctx, configPath, refs)
	if err != nil {
		return nil, failed("the jump hosts", err)
	}
	hops := append(slices.Clone(jumps), &target)
	pins := make([][]ssh.PublicKey, len(hops))
	for i, hop := range hops {
		// The section's keys, trust files and pins govern every hop of the
		// route, as they govern the node.
		m.applySection(hop)
		if pins[i], err = s.PinnedKeys(hop.Name); err != nil {
			return nil, failed("ssh.host_keys", err)
		}
	}
	endpoint.Host, endpoint.Port, endpoint.User = target.Host, target.Port, target.User
	for _, j := range jumps {
		endpoint.Jumps = append(endpoint.Jumps, j.User+"@"+j.Address())
	}
	return &plan{endpoint: endpoint, target: &target, jumps: jumps, pins: pins}, nil
}

// applySection makes the section's agent, identity and known-hosts settings
// win over what ssh_config set for hop, where the section sets them.
func (m *Manager) applySection(hop *sshtarget.Target) {
	s := m.ssh
	if s.IdentityFiles != nil {
		hop.IdentityFiles = slices.Clone(s.IdentityFiles)
	}
	if s.KnownHostsFiles != nil {
		hop.KnownHostsFiles = slices.Clone(s.KnownHostsFiles)
	}
	if !s.AgentEnabled() {
		hop.AgentSocket = "none"
	}
}

// address finds the host of node: the configured address, else the API's
// cluster status, else the API URL for the node answering the API, else,
// when the status cannot be read, the node name. A node that the status
// does not list is refused. note says why the API gave no address.
func (m *Manager) address(ctx context.Context, node, configured string) (Source, string, string, string, error) {
	if configured != "" {
		return SourceConfig, "ssh.nodes." + node + ".address in clusters.yaml", "", configured, nil
	}
	var note string
	nodes, err := m.api.ClusterStatus(ctx)
	switch {
	case ctx.Err() != nil:
		return "", "", "", "", ctx.Err()
	case proxmox.IsForbidden(err):
		note = "The API token cannot read /cluster/status: it needs Sys.Audit on /."
	case err != nil:
		_, class, _ := proxmox.ClassifyError(err)
		note = "Reading /cluster/status failed (" + class + ")."
	default:
		i := slices.IndexFunc(nodes, func(n proxmox.ClusterNode) bool { return n.Name == node })
		switch {
		case i < 0:
			return "", "", "", "", newError(ClassUnknownNode, node, "Node not in the cluster",
				"/cluster/status does not list "+node+", so the plugin does not connect to it.",
				"Open the shell from a node of this cluster, or set ssh.nodes."+node+".address in clusters.yaml.", false, nil)
		case nodes[i].IP != "":
			return SourceClusterStatus, "ip of " + node + " in /cluster/status (its cluster network address)", "", nodes[i].IP, nil
		case nodes[i].Local == 1 && m.api.APIHost() != "":
			return SourceAPIURL, "host of the API URL, which " + node + " answers", "", m.api.APIHost(), nil
		}
		note = "/cluster/status has no ip for " + node + "."
	}
	return SourceNodeName, "the node name, resolved by this computer; not verified to be " + node, note, node, nil
}

func expand(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	return proxmox.ExpandPath(path)
}

// hostKeyRefusal is a hop's refusal of the host key it was offered. The
// refusal and the key travel together, in the error of the one callback
// that refused, so what the person is shown is the key that was refused at
// that hop, whatever another hop does meanwhile, rekeys included.
type hostKeyRefusal struct {
	err error
	key ssh.PublicKey
	hop int
}

func (e *hostKeyRefusal) Error() string { return e.err.Error() }
func (e *hostKeyRefusal) Unwrap() error { return e.err }

// progress records how far one dial got and the first prompt it declined.
// reached only grows: a rekey of an earlier hop cannot move it back.
type progress struct {
	prompt  *sshauth.Prompt
	mu      sync.Mutex
	reached int
}

// verify wraps hop's host-key check: it records that the dial reached hop,
// and wraps a refusal with the hop and the key it refused.
func (p *progress) verify(hop int, check ssh.HostKeyCallback) ssh.HostKeyCallback {
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		p.mu.Lock()
		p.reached = max(p.reached, hop)
		p.mu.Unlock()
		if err := check(hostname, remote, key); err != nil {
			return &hostKeyRefusal{hop: hop, key: key, err: err}
		}
		return nil
	}
}

// errNoPrompts is how the plugin declines every authentication prompt:
// a terminal tab is not a safe place to type a secret, because other
// windows can read the terminal's events.
var errNoPrompts = errors.New("nodeaccess: authentication prompts are not supported")

// Ask declines and records the first prompt.
func (p *progress) Ask(_ context.Context, prompt sshauth.Prompt) (string, error) {
	p.mu.Lock()
	if p.prompt == nil {
		p.prompt = &prompt
	}
	p.mu.Unlock()
	return "", errNoPrompts
}

func (p *progress) state() (int, *sshauth.Prompt) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.reached, p.prompt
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
	progress := &progress{}
	targets := append(slices.Clone(p.jumps), p.target)
	hops := make([]sshroute.Hop, 0, len(targets))
	defer func() {
		for _, h := range hops {
			_ = h.Credentials.Close()
		}
	}()
	for i, t := range targets {
		var options []sshauth.Option
		if len(p.pins[i]) > 0 {
			options = append(options, sshauth.WithPinnedHostKeys(p.pins[i]...))
		}
		config, credentials, buildErr := sshauth.Build(ctx, t, progress, options...)
		if buildErr != nil {
			_, prompt := progress.state()
			return nil, &p.endpoint, m.classify(ctx, node, p, i, prompt, buildErr)
		}
		config.HostKeyCallback = progress.verify(i, config.HostKeyCallback)
		hops = append(hops, sshroute.Hop{Target: t, Config: config, Credentials: credentials})
	}
	conn, err := sshroute.Dial(ctx, &sshroute.Route{Jumps: hops[:len(hops)-1], Target: hops[len(hops)-1]})
	if err != nil {
		reached, prompt := progress.state()
		return nil, &p.endpoint, m.classify(ctx, node, p, reached, prompt, err)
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
