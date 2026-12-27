package nodeaccess

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"syscall"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/omniviewdev/systems-broker/pkg/sshauth"
	"github.com/omniviewdev/systems-broker/pkg/sshconfig"
	"github.com/omniviewdev/systems-broker/pkg/sshroute"
)

// Class is the kind of a failure, stable for logs and tests.
type Class string

const (
	ClassNotConfigured   Class = "ssh_not_configured"
	ClassClosed          Class = "connection_closed"
	ClassInvalidNode     Class = "invalid_node"
	ClassConfig          Class = "ssh_config"
	ClassLocalFile       Class = "local_file"
	ClassNetwork         Class = "network"
	ClassJump            Class = "jump_failed"
	ClassHostKeyUnknown  Class = "host_key_unknown"
	ClassHostKeyChanged  Class = "host_key_changed"
	ClassHostKeyRevoked  Class = "host_key_revoked"
	ClassHostKeyRefused  Class = "host_key_refused"
	ClassAuth            Class = "auth_failed"
	ClassPassphrase      Class = "passphrase_required"
	ClassPassword        Class = "password_required"
	ClassSessionLimit    Class = "session_limit"
	ClassTooManyNodes    Class = "too_many_nodes"
	ClassConnectionLost  Class = "connection_lost"
	ClassNoApproval      Class = "no_pending_key"
	ClassApprovalFailed  Class = "approval_failed"
	ClassUnknownFailure  Class = "ssh_failed"
)

// Error is a failure to reach a node over SSH, worded for the person who
// asked. Title, Message and Suggestion hold no text the SSH server sent;
// local file paths from the configuration may appear.
type Error struct {
	Err        error
	HostKey    *HostKey
	Class      Class
	Node       string
	Title      string
	Message    string
	Suggestion string
	Retryable  bool
}

// Error is the title and message; Unwrap gives the cause.
func (e *Error) Error() string { return e.Title + ": " + e.Message }

func (e *Error) Unwrap() error { return e.Err }

// HostKey is a host key a dial was offered and did not accept.
type HostKey struct {
	// Node is the Proxmox VE node the dial was for.
	Node string `json:"node"`
	// Hop names the host that offered the key: the node or a jump host.
	Hop string `json:"hop"`
	// Jump is true when a jump host offered it.
	Jump bool `json:"jump"`
	// Host is the name the key is or would be recorded under.
	Host string `json:"host"`
	// Address is the network address that offered it.
	Address     string `json:"address"`
	Algorithm   string `json:"algorithm"`
	Fingerprint string `json:"fingerprint"`
	// KnownHostsFile is where an approval is written, or, for a changed or
	// revoked key, the file with the conflicting line.
	KnownHostsFile string `json:"knownHostsFile,omitempty"`
	KnownHostsLine int    `json:"knownHostsLine,omitempty"`
	// Verify is the command that prints the fingerprint on the node itself.
	Verify string `json:"verify"`
}

// verifyCommand prints the fingerprint of the host key of algorithm on the
// host itself.
func verifyCommand(algorithm string) string {
	file := "ssh_host_ed25519_key.pub"
	switch {
	case strings.HasPrefix(algorithm, "ecdsa-"):
		file = "ssh_host_ecdsa_key.pub"
	case algorithm == ssh.KeyAlgoRSA || strings.HasPrefix(algorithm, "rsa-"):
		file = "ssh_host_rsa_key.pub"
	}
	return "ssh-keygen -lf /etc/ssh/" + file
}

func newError(class Class, node, title, message, suggestion string, retryable bool, err error) *Error {
	return &Error{Class: class, Node: node, Title: title, Message: message, Suggestion: suggestion, Retryable: retryable, Err: err}
}

func configError(node, what string, err error) *Error {
	var permission *sshauth.PermissionError
	if errors.As(err, &permission) {
		return localFileError(node, permission)
	}
	var incompatible *sshconfig.IncompatibilityError
	if errors.As(err, &incompatible) {
		return newError(ClassConfig, node, "Unsupported ssh_config", fmt.Sprintf("%s:%d sets %s, which the plugin cannot follow safely: %s.",
			incompatible.Source, incompatible.Line, incompatible.Directive, incompatible.Reason),
			"Remove that setting for this host, or set the node's address in clusters.yaml instead of an alias.", false, err)
	}
	return newError(ClassConfig, node, "SSH configuration error", "Could not use "+what+" for "+node+": "+err.Error()+".",
		"Fix the ssh section of the cluster in clusters.yaml.", false, err)
}

func localFileError(node string, permission *sshauth.PermissionError) *Error {
	return newError(ClassLocalFile, node, "Unsafe SSH file", permission.Path+" "+permission.Problem+".",
		"Fix it with: "+permission.Fix, false, permission)
}

// classify words a failed dial. hop is the hop that failed, as far as the
// observation tells.
func (m *Manager) classify(ctx context.Context, node string, p *plan, seen observation, hop int, err error) error {
	if m.ctx.Err() != nil {
		return closedError(node)
	}
	if ctx.Err() != nil && !errors.Is(err, sshroute.ErrDialTimeout) {
		return ctx.Err()
	}
	label, jump := p.hopLabel(hop)
	t := p.hop(hop)
	key := func() *HostKey {
		if seen.key == nil {
			return nil
		}
		return &HostKey{
			Node: node, Hop: label, Jump: jump, Host: t.Host, Address: t.Address(),
			Algorithm: seen.key.Type(), Fingerprint: ssh.FingerprintSHA256(seen.key), Verify: verifyCommand(seen.key.Type()),
		}
	}
	compare := " Compare it on the node's own console (Shell > Console (API), or a local login) with: "

	var (
		unknown      *sshauth.UnknownHostError
		changed      *knownhosts.KeyError
		revoked      *knownhosts.RevokedError
		permission   *sshauth.PermissionError
		incompatible *sshconfig.IncompatibilityError
		openChannel  *ssh.OpenChannelError
		netErr       net.Error
	)
	switch {
	case errors.As(err, &unknown):
		k := key()
		if k == nil {
			k = &HostKey{Node: node, Hop: label, Jump: jump, Address: unknown.Remote, Algorithm: unknown.Algorithm,
				Fingerprint: unknown.Fingerprint, Verify: verifyCommand(unknown.Algorithm)}
		}
		k.Host, k.KnownHostsFile = unknown.Host, unknown.KnownHostsPath
		e := newError(ClassHostKeyUnknown, node, "Host key not approved",
			fmt.Sprintf("%s offered the %s host key %s, which is not in %s.", label, k.Algorithm, k.Fingerprint, knownHostsHint(t)),
			"Approve it from the node's page: Shell menu > SSH host key."+compare+k.Verify+".", false, err)
		e.HostKey = k
		return e
	case errors.As(err, &changed) && len(changed.Want) > 0:
		k := key()
		message := label + " offered a host key that differs from the one recorded"
		if k != nil {
			k.KnownHostsFile, k.KnownHostsLine = changed.Want[0].Filename, changed.Want[0].Line
			message = fmt.Sprintf("%s offered the %s host key %s, which differs from the key recorded", label, k.Algorithm, k.Fingerprint)
		}
		e := newError(ClassHostKeyChanged, node, "Host key changed",
			fmt.Sprintf("%s in %s line %d. Someone may be intercepting the connection, or the node was reinstalled.",
				message, changed.Want[0].Filename, changed.Want[0].Line),
			"The plugin never accepts a changed key. Check the key on the node's own console; if the change is expected, "+
				"remove the old line from that file yourself, then open the shell again.", false, err)
		e.HostKey = k
		return e
	case errors.As(err, &revoked):
		e := newError(ClassHostKeyRevoked, node, "Host key revoked",
			fmt.Sprintf("%s offered a host key that %s line %d marks @revoked.", label, revoked.Revoked.Filename, revoked.Revoked.Line),
			"The plugin never accepts a revoked key. Give the node a new host key.", false, err)
		e.HostKey = key()
		return e
	case errors.Is(err, sshauth.ErrPinnedHostKeyMismatch):
		e := newError(ClassHostKeyChanged, node, "Host key does not match the pin",
			label+" offered a host key that is not among ssh.host_keys."+node+" in clusters.yaml.",
			"The plugin never accepts another key for a pinned node. Check the key on the node's own console and update the pin "+
				"only if the change is expected.", false, err)
		e.HostKey = key()
		return e
	case seen.rejected && seen.hop == hop:
		e := newError(ClassHostKeyRefused, node, "Host key refused",
			label+" offered a host key the plugin does not accept: an insecure algorithm, or a host certificate that no trusted authority signed.",
			"Check the node's sshd HostKey settings and the @cert-authority lines of "+knownHostsHint(t)+".", false, err)
		e.HostKey = key()
		return e
	case errors.As(err, &permission):
		return localFileError(node, permission)
	case errors.As(err, &incompatible):
		return configError(node, "ssh_config", err)
	case seen.prompt != nil && seen.prompt.Kind == sshauth.Passphrase:
		return newError(ClassPassphrase, node, "SSH key is encrypted",
			seen.prompt.Message+": the key has a passphrase, and the plugin does not ask for one in a terminal, where other windows can read what is typed.",
			"Load the key into your SSH agent (ssh-add) and keep agent on, or list an unencrypted key under identity_files.", false, err)
	case seen.prompt != nil:
		return newError(ClassPassword, node, "Key not accepted",
			label+" accepted none of the offered keys and asked for a password or a code; the plugin signs in with keys only.",
			authSuggestion(t), false, err)
	case strings.Contains(err.Error(), "unable to authenticate"):
		return newError(ClassAuth, node, "SSH login failed", label+" accepted none of the offered keys.", authSuggestion(t), false, err)
	case errors.As(err, &openChannel) && hop < len(p.jumps):
		next, _ := p.hopLabel(hop + 1)
		return newError(ClassJump, node, "Jump host refused to forward",
			label+" refused to open a connection to "+next+".",
			"The jump host's sshd must allow TCP forwarding (AllowTcpForwarding) to that address.", true, err)
	case errors.Is(err, sshroute.ErrDialTimeout) || errors.As(err, &netErr) && netErr.Timeout():
		return m.networkError(node, p, label, jump, "did not answer in time", err)
	case errors.Is(err, syscall.ECONNREFUSED):
		return m.networkError(node, p, label, jump, "refused the connection", err)
	case errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ENETUNREACH):
		return m.networkError(node, p, label, jump, "cannot be reached from this computer", err)
	case isDNS(err):
		return m.networkError(node, p, label, jump, "has a name this computer cannot resolve", err)
	case errors.Is(err, sshroute.ErrConnectionLost) || errors.Is(err, net.ErrClosed) || isEOF(err):
		return m.networkError(node, p, label, jump, "closed the connection during the SSH handshake", err)
	default:
		return newError(ClassUnknownFailure, node, "SSH connection failed", "Connecting to "+label+" failed.",
			"Check that sshd runs there and that this computer can reach it.", true, err)
	}
}

func authSuggestion(t interface{ Label() string }) string {
	return "Make sure the key you use (from your agent or identity_files) is in ~/.ssh/authorized_keys of the account on " +
		t.Label() + ", and that the account name in clusters.yaml is right."
}

func (m *Manager) networkError(node string, p *plan, label string, jump bool, what string, err error) *Error {
	message := label + " " + what + "."
	suggestion := "Check that this computer can reach that address."
	if !jump {
		message = fmt.Sprintf("%s %s. The address came from %s.", label, what, p.endpoint.Detail)
		if p.endpoint.Note != "" {
			message += " " + p.endpoint.Note
		}
		if p.endpoint.Source != SourceConfig && p.endpoint.Source != SourceAlias {
			suggestion = "Set ssh.nodes." + node + ".address (and port, or jump) in clusters.yaml to an address this computer reaches."
		}
	}
	return newError(ClassNetwork, node, "Node not reachable over SSH", message, suggestion, true, err)
}

func isDNS(err error) bool {
	var dns *net.DNSError
	return errors.As(err, &dns)
}

func isEOF(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func closedError(node string) *Error {
	return newError(ClassClosed, node, "Connection stopped", "The Omniview connection to this cluster was stopped.",
		"Connect to the cluster again, then open the shell.", false, nil)
}

// NotConfigured is the failure of SSH on a cluster without an ssh section.
func NotConfigured(node string) *Error {
	return newError(ClassNotConfigured, node, "SSH not configured",
		"This cluster has no ssh section in clusters.yaml, so the plugin opens no SSH connection.",
		"Add an ssh section with at least user to the cluster's entry and restart the plugin.", false, nil)
}
