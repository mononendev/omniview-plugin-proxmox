// Package sshsection is the `ssh` section of a cluster in clusters.yaml: its
// types, its meaning and its strict parser. The Proxmox VE plugin and the
// Ceph plugin read the same file and reach the same nodes, so both use this
// section with the same keys and the same meaning. The package depends only
// on the standard library, yaml.v3 and x/crypto/ssh, so that another plugin
// can copy it unchanged, with testdata/valid.yaml and testdata/invalid.yaml,
// which both repositories keep.
//
// A section decodes strictly wherever it appears: an unknown key, or a value
// that Validate refuses, fails the decode of the file that holds it.
package sshsection

import (
	"errors"
	"fmt"
	"maps"
	"net"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/crypto/ssh"
	"gopkg.in/yaml.v3"
)

// Shell modes. ShellSSH opens a login shell (or `pct enter` for a container)
// over SSH; ShellTermproxy opens the Proxmox VE API console. A section
// chooses which one the Shell button opens; the other stays on the Shell
// menu. Nothing switches from one to the other by itself.
const (
	ShellSSH       = "ssh"
	ShellTermproxy = "termproxy"
)

// DefaultPort is the SSH port of a node that sets none.
const DefaultPort = 22

const (
	// maxJumps is the most jump hosts of one route.
	maxJumps = 4
	// maxHostKeys is the most pinned keys of one host.
	maxHostKeys = 32
	// maxHostName is the longest DNS name.
	maxHostName = 253
)

var (
	// nodeName is a Proxmox VE node name: a DNS label.
	nodeName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	// hostName is a host name or a literal ssh_config Host name.
	hostName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?$`)
)

// ValidNodeName reports whether name can be a Proxmox VE node name.
func ValidNodeName(name string) bool { return nodeName.MatchString(name) }

// Section is the `ssh` section of a cluster. Without it a plugin opens no SSH
// connection to the cluster. Its account, keys, trust files and pins apply to
// every SSH connection of the cluster: to its nodes and to the jump hosts on
// the way to them.
type Section struct {
	// User is the SSH account on every node, unless a node sets its own.
	// It is required: there is no default account. A jump host's account
	// comes from its jump reference or ssh_config.
	User string `yaml:"user"`
	// Port is the SSH port of every node; zero means 22.
	Port uint16 `yaml:"port"`
	// Agent offers the keys of the SSH agent at SSH_AUTH_SOCK, to nodes and
	// jump hosts. Default true.
	Agent *bool `yaml:"agent"`
	// IdentityFiles are the private key files for nodes and jump hosts.
	// Absent means OpenSSH's defaults (~/.ssh/id_ed25519 and the others), or
	// what ssh_config sets for an alias or jump host; an empty list means
	// none. An encrypted key must be loaded into the agent: no passphrase is
	// asked for.
	IdentityFiles []string `yaml:"identity_files"`
	// SSHConfig is the OpenSSH client configuration that node aliases and
	// jump hosts are resolved in. Empty reads ~/.ssh/config and the system
	// ssh_config, as ssh does; a path is read alone, as with `ssh -F`.
	SSHConfig string `yaml:"ssh_config"`
	// KnownHostsFiles are the host-key databases for nodes and jump hosts.
	// Absent means OpenSSH's defaults, or what ssh_config sets for an alias
	// or jump host. An approved key is appended to the first one, which must
	// be in a directory only you can write (mode 0700) and have mode 0600.
	KnownHostsFiles []string `yaml:"known_hosts_files"`
	// HostKeys pins host keys: a node name, or a jump host as its jump
	// reference names it (the host, without user and port), and its public
	// keys, each as in /etc/ssh/ssh_host_*_key.pub. A pinned host accepts
	// only these keys and is never asked about.
	HostKeys map[string][]string `yaml:"host_keys"`
	// Shell is the mode the Shell button opens on nodes and containers:
	// ssh (default) or termproxy.
	Shell string `yaml:"shell"`
	// Nodes overrides how single nodes are reached, by node name.
	Nodes map[string]Node `yaml:"nodes"`
}

// Node says how one node is reached. Alias takes the node from the
// ssh_config file and excludes Address and Jump, which that file sets.
type Node struct {
	// Address is the host name or IP address to connect to. It wins over the
	// address the Proxmox API reports.
	Address string `yaml:"address"`
	// Port overrides the SSH port.
	Port uint16 `yaml:"port"`
	// User overrides the SSH account.
	User string `yaml:"user"`
	// Alias is a Host of the ssh_config file: its HostName, Port,
	// IdentityFile, IdentityAgent, UserKnownHostsFile and ProxyJump apply.
	// What the section sets wins, as options given to ssh do: the account
	// is always User, else the section's user; port, identity_files,
	// known_hosts_files and `agent: false` replace the file's values when set.
	Alias string `yaml:"alias"`
	// Jump lists jump hosts in order, in ProxyJump form ([user@]host[:port]
	// or an ssh_config Host), at most four.
	Jump []string `yaml:"jump"`
}

// Parse decodes and validates one section given as a YAML document.
func Parse(data []byte) (*Section, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("ssh: %w", err)
	}
	if len(doc.Content) == 0 {
		return nil, errors.New("ssh: the section is empty; it needs at least user")
	}
	var s Section
	if err := doc.Content[0].Decode(&s); err != nil {
		return nil, err
	}
	return &s, nil
}

// UnmarshalYAML decodes the section strictly, whatever the decoder of the
// file that holds it allows: a key that is not a key of the section or of a
// node, and a value that Validate refuses, fail the decode. Errors name the
// line in the file.
func (s *Section) UnmarshalYAML(node *yaml.Node) error {
	if err := checkKeys(node, "ssh", sectionKeys); err != nil {
		return err
	}
	if nodes := mappingValue(node, "nodes"); nodes != nil && nodes.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(nodes.Content); i += 2 {
			if err := checkKeys(nodes.Content[i+1], "ssh.nodes."+nodes.Content[i].Value, nodeKeys); err != nil {
				return err
			}
		}
	}
	// plain has the fields of Section and not this method.
	type plain Section
	var p plain
	if err := node.Decode(&p); err != nil {
		return fmt.Errorf("ssh: %w", err)
	}
	parsed := Section(p)
	if err := parsed.Validate(); err != nil {
		return fmt.Errorf("line %d: %w", node.Line, err)
	}
	*s = parsed
	return nil
}

// The keys of a section and of a node, from their yaml tags.
var (
	sectionKeys = yamlKeys(reflect.TypeFor[Section]())
	nodeKeys    = yamlKeys(reflect.TypeFor[Node]())
)

func yamlKeys(t reflect.Type) map[string]bool {
	keys := make(map[string]bool, t.NumField())
	for field := range t.Fields() {
		keys[field.Tag.Get("yaml")] = true
	}
	return keys
}

// checkKeys refuses a key of the mapping node that is not in keys. A node of
// another kind is left to the decoder, which refuses it.
func checkKeys(node *yaml.Node, path string, keys map[string]bool) error {
	if node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if key := node.Content[i]; !keys[key.Value] {
			return fmt.Errorf("line %d: %s.%s is not a key of the ssh section", key.Line, path, key.Value)
		}
	}
	return nil
}

func mappingValue(node *yaml.Node, key string) *yaml.Node {
	if node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

// AgentEnabled reports whether the SSH agent is used.
func (s *Section) AgentEnabled() bool { return s.Agent == nil || *s.Agent }

// DefaultShell is the mode the Shell button opens.
func (s *Section) DefaultShell() string {
	if s.Shell == "" {
		return ShellSSH
	}
	return s.Shell
}

// NodeUser is the SSH account on node.
func (s *Section) NodeUser(node string) string {
	if n, ok := s.Nodes[node]; ok && n.User != "" {
		return n.User
	}
	return s.User
}

// NodePort is the SSH port set for node: its own, else the section's, else
// zero, which means ssh_config's for an alias node and DefaultPort for the
// others.
func (s *Section) NodePort(node string) uint16 {
	if n, ok := s.Nodes[node]; ok && n.Port != 0 {
		return n.Port
	}
	return s.Port
}

// PinnedKeys returns the pinned host keys of a node or jump host, or nil
// when it has none. Validate has parsed every one, so an error here cannot
// happen for a parsed section.
func (s *Section) PinnedKeys(name string) ([]ssh.PublicKey, error) {
	lines := s.HostKeys[name]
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

// Validate checks every value of the section. Its errors name the key.
func (s *Section) Validate() error {
	if err := validUser("ssh.user", s.User, true); err != nil {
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
	for _, host := range slices.Sorted(maps.Keys(s.HostKeys)) {
		if !validHost(host) {
			return fmt.Errorf("ssh.host_keys: %q is not a node name or a jump host name", host)
		}
		lines := s.HostKeys[host]
		if len(lines) == 0 || len(lines) > maxHostKeys {
			return fmt.Errorf("ssh.host_keys.%s needs 1 to %d keys", host, maxHostKeys)
		}
		for i, line := range lines {
			if _, err := parseHostKey(line); err != nil {
				return fmt.Errorf("ssh.host_keys.%s[%d] %w", host, i, err)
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

func (n Node) validate() error {
	if err := validUser("user", n.User, false); err != nil {
		return err
	}
	if n.Alias != "" {
		if n.Address != "" || len(n.Jump) != 0 {
			return errors.New("alias takes the address and jump hosts from ssh_config; remove address and jump")
		}
		if !hostName.MatchString(n.Alias) || len(n.Alias) > maxHostName {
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
		return fmt.Errorf("%s is required: there is no default SSH account", key)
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

// validHost accepts an IP address, or a host or ssh_config Host name of at
// most 253 bytes.
func validHost(h string) bool {
	return net.ParseIP(h) != nil || len(h) <= maxHostName && hostName.MatchString(strings.TrimSuffix(h, "."))
}

// validAddress accepts an IP address or a DNS name.
func validAddress(a string) bool {
	if net.ParseIP(a) != nil {
		return true
	}
	if len(a) > maxHostName {
		return false
	}
	for label := range strings.SplitSeq(strings.TrimSuffix(a, "."), ".") {
		if !nodeName.MatchString(label) {
			return false
		}
	}
	return true
}
