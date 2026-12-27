package proxmox

import (
	"errors"
	"fmt"
	"maps"
	"net"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/crypto/ssh"
)

// Shell modes. ShellSSH opens a login shell (or `pct enter` for a container)
// over SSH; ShellTermproxy opens the Proxmox VE API console. A cluster's ssh
// section chooses which one the Shell button opens; the other stays on the
// Shell menu. Nothing switches from one to the other by itself.
const (
	ShellSSH       = "ssh"
	ShellTermproxy = "termproxy"
)

const (
	// maxJumps is sshroute.MaxHops: a route has at most four jump hosts.
	maxJumps = 4
	// maxHostKeys is the most pinned keys sshauth accepts for one host.
	maxHostKeys = 32
)

// nodeName is a Proxmox VE node name: a DNS label.
var nodeName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

// ValidNodeName reports whether name can be a Proxmox VE node name.
func ValidNodeName(name string) bool { return nodeName.MatchString(name) }

// SSH is the optional `ssh` section of a cluster. Without it the plugin opens
// no SSH connection. It is self-contained: every SSH setting of a cluster
// lives here, so a reader of the same file that does not know it can skip
// the one key.
type SSH struct {
	// User is the SSH account on every node, unless a node sets its own.
	// It is required: there is no default account.
	User string `yaml:"user"`
	// Port is the SSH port of every node; zero means 22.
	Port uint16 `yaml:"port"`
	// Agent offers the keys of the SSH agent at SSH_AUTH_SOCK. Default true.
	Agent *bool `yaml:"agent"`
	// IdentityFiles are private key files. Absent means OpenSSH's defaults
	// (~/.ssh/id_ed25519 and the others); an empty list means none. An
	// encrypted key must be loaded into the agent: the plugin never asks for
	// a passphrase.
	IdentityFiles []string `yaml:"identity_files"`
	// SSHConfig is the OpenSSH client configuration that node aliases and
	// jump hosts are resolved in. Empty reads ~/.ssh/config and the system
	// ssh_config, as ssh does; a path is read alone, as with `ssh -F`.
	SSHConfig string `yaml:"ssh_config"`
	// KnownHostsFiles are the host-key databases. Absent means OpenSSH's
	// defaults. An approved key is appended to the first one, which must be
	// in a directory only you can write (mode 0700) and have mode 0600.
	KnownHostsFiles []string `yaml:"known_hosts_files"`
	// HostKeys pins the host keys of nodes: a node name and its public keys,
	// each as in /etc/ssh/ssh_host_*_key.pub. A pinned node accepts only
	// these keys and is never asked about.
	HostKeys map[string][]string `yaml:"host_keys"`
	// Shell is the mode the Shell button opens on nodes and containers:
	// ssh (default) or termproxy.
	Shell string `yaml:"shell"`
	// Nodes overrides how single nodes are reached, by node name.
	Nodes map[string]SSHNode `yaml:"nodes"`
}

// SSHNode says how one node is reached. Alias takes the node from the
// ssh_config file and excludes Address and Jump, which that file sets.
type SSHNode struct {
	// Address is the host name or IP address to connect to. It wins over the
	// address the Proxmox API reports.
	Address string `yaml:"address"`
	// Port overrides the SSH port.
	Port uint16 `yaml:"port"`
	// User overrides the SSH account.
	User string `yaml:"user"`
	// Alias is a Host of the ssh_config file: its HostName, Port,
	// IdentityFile, IdentityAgent, UserKnownHostsFile and ProxyJump apply.
	// What this section sets wins, as options given to ssh do: the account
	// is always User, else the section's user; port, identity_files,
	// known_hosts_files and `agent: false` replace the file's values when set.
	Alias string `yaml:"alias"`
	// Jump lists jump hosts in order, in ProxyJump form ([user@]host[:port]
	// or an ssh_config Host), at most four.
	Jump []string `yaml:"jump"`
}

// AgentEnabled reports whether the SSH agent is used.
func (s *SSH) AgentEnabled() bool { return s.Agent == nil || *s.Agent }

// DefaultShell is the mode the Shell button opens.
func (s *SSH) DefaultShell() string {
	if s.Shell == "" {
		return ShellSSH
	}
	return s.Shell
}

// NodeUser is the SSH account on node.
func (s *SSH) NodeUser(node string) string {
	if n, ok := s.Nodes[node]; ok && n.User != "" {
		return n.User
	}
	return s.User
}

// NodePort is the SSH port set for node: its own, else the section's, else
// zero, which means ssh_config's for an alias node and 22 for the others.
func (s *SSH) NodePort(node string) uint16 {
	if n, ok := s.Nodes[node]; ok && n.Port != 0 {
		return n.Port
	}
	return s.Port
}

// DefaultSSHPort is the port of a node that sets none.
const DefaultSSHPort = 22

// PinnedKeys returns the pinned host keys of node, or nil when it has none.
// validate has parsed every one, so an error here cannot happen for a
// loaded cluster.
func (s *SSH) PinnedKeys(node string) ([]ssh.PublicKey, error) {
	lines := s.HostKeys[node]
	if len(lines) == 0 {
		return nil, nil
	}
	keys := make([]ssh.PublicKey, 0, len(lines))
	for _, line := range lines {
		key, err := parseHostKey(line)
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, nil
}

func parseHostKey(line string) (ssh.PublicKey, error) {
	key, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil || len(options) != 0 || len(strings.TrimSpace(string(rest))) != 0 {
		return nil, errors.New("is not a public key line such as the content of /etc/ssh/ssh_host_ed25519_key.pub")
	}
	if _, cert := key.(*ssh.Certificate); cert {
		return nil, errors.New("is a certificate; pin the plain host key")
	}
	return key, nil
}

func (s *SSH) validate() error {
	if err := validUser("user", s.User, true); err != nil {
		return err
	}
	switch s.Shell {
	case "", ShellSSH, ShellTermproxy:
	default:
		return fmt.Errorf("ssh.shell %q must be %s or %s", s.Shell, ShellSSH, ShellTermproxy)
	}
	for _, list := range []struct {
		key   string
		paths []string
	}{{"identity_files", s.IdentityFiles}, {"known_hosts_files", s.KnownHostsFiles}} {
		for i, p := range list.paths {
			if err := validPath(p); err != nil {
				return fmt.Errorf("ssh.%s[%d] %w", list.key, i, err)
			}
		}
	}
	if s.KnownHostsFiles != nil && len(s.KnownHostsFiles) == 0 {
		return errors.New("ssh.known_hosts_files is empty: host keys must be checked against at least one file")
	}
	if s.SSHConfig != "" {
		if err := validPath(s.SSHConfig); err != nil {
			return fmt.Errorf("ssh.ssh_config %w", err)
		}
	}
	for _, node := range slices.Sorted(maps.Keys(s.HostKeys)) {
		if !nodeName.MatchString(node) {
			return fmt.Errorf("ssh.host_keys: %q is not a Proxmox VE node name", node)
		}
		lines := s.HostKeys[node]
		if len(lines) == 0 || len(lines) > maxHostKeys {
			return fmt.Errorf("ssh.host_keys.%s needs 1 to %d keys", node, maxHostKeys)
		}
		for i, line := range lines {
			if _, err := parseHostKey(line); err != nil {
				return fmt.Errorf("ssh.host_keys.%s[%d] %w", node, i, err)
			}
		}
	}
	for _, node := range slices.Sorted(maps.Keys(s.Nodes)) {
		if !nodeName.MatchString(node) {
			return fmt.Errorf("ssh.nodes: %q is not a Proxmox VE node name", node)
		}
		if err := s.Nodes[node].validate(); err != nil {
			return fmt.Errorf("ssh.nodes.%s: %w", node, err)
		}
	}
	return nil
}

func (n SSHNode) validate() error {
	if err := validUser("user", n.User, false); err != nil {
		return err
	}
	if n.Alias != "" {
		if n.Address != "" || len(n.Jump) != 0 {
			return errors.New("alias takes the address and jump hosts from ssh_config; remove address and jump")
		}
		if strings.ContainsAny(n.Alias, " \t*?!,\x00\r\n") {
			return fmt.Errorf("alias %q must be one literal ssh_config Host name", n.Alias)
		}
	}
	if n.Address != "" && !validAddress(n.Address) {
		return fmt.Errorf("address %q must be a host name or an IP address", n.Address)
	}
	if len(n.Jump) > maxJumps {
		return fmt.Errorf("jump lists %d hosts; at most %d are supported", len(n.Jump), maxJumps)
	}
	for i, j := range n.Jump {
		if j == "" || strings.ContainsAny(j, " \t,\x00\r\n") {
			return fmt.Errorf("jump[%d] %q must be one [user@]host[:port] or ssh_config Host", i, j)
		}
	}
	return nil
}

func validUser(key, user string, required bool) error {
	switch {
	case user == "" && required:
		return fmt.Errorf("ssh.%s is required: the plugin has no default SSH account", key)
	case strings.ContainsFunc(user, func(r rune) bool { return r <= ' ' || r == 0x7f || r == '@' }):
		return fmt.Errorf("%s %q must be one account name without spaces or @", key, user)
	}
	return nil
}

func validPath(p string) error {
	if p == "" || strings.ContainsAny(p, "\x00\r\n") {
		return errors.New("must be a file path")
	}
	return nil
}

// validAddress accepts an IP address or a DNS name.
func validAddress(a string) bool {
	if net.ParseIP(a) != nil {
		return true
	}
	if len(a) > 253 {
		return false
	}
	for label := range strings.SplitSeq(strings.TrimSuffix(a, "."), ".") {
		if !nodeName.MatchString(label) {
			return false
		}
	}
	return true
}
