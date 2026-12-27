package nodeaccess

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/sshauth"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/sshsection"
)

// NodeState is what the person sees about a node's SSH connection.
type NodeState struct {
	Node  string `json:"node"`
	State State  `json:"state"`
	// Since is when the state began.
	Since time.Time `json:"since"`
	// Endpoint is how the node is reached; nil when it could not be resolved.
	Endpoint *Endpoint `json:"endpoint,omitempty"`
	// Sessions is the number of leases (shells) on the connection.
	Sessions int `json:"sessions"`
	// Failure is the last failure, for the failed, lost and host_key_unknown states.
	Failure *Error `json:"-"`
	// HostKey is the offered key that waits for approval.
	HostKey *HostKey `json:"hostKey,omitempty"`
}

// State describes node. When it was never dialed it resolves the address,
// which may read the API's cluster status, but it never connects over SSH.
func (m *Manager) State(ctx context.Context, name string) (NodeState, error) {
	if m.ssh == nil {
		return NodeState{}, NotConfigured(name)
	}
	if !sshsection.ValidNodeName(name) {
		return NodeState{}, newError(ClassInvalidNode, name, "Invalid node", "The node name is not valid.", "", false, nil)
	}
	m.mu.Lock()
	state, resolved := m.snapshot(name)
	m.mu.Unlock()
	if resolved {
		return state, nil
	}
	p, err := m.plan(ctx, name)
	if err != nil {
		var failure *Error
		if !errors.As(err, &failure) {
			return NodeState{}, err
		}
		state.Failure = failure
		return state, nil
	}
	state.Endpoint = &p.endpoint
	return state, nil
}

// snapshot copies the state of node. The caller holds m.mu.
func (m *Manager) snapshot(name string) (NodeState, bool) {
	n := m.nodes[name]
	if n == nil {
		return NodeState{Node: name, State: StateIdle, Since: m.now()}, false
	}
	s := NodeState{Node: name, State: n.state, Since: n.since, Failure: n.failure}
	if n.endpoint != nil {
		e := *n.endpoint
		e.Jumps = slices.Clone(e.Jumps)
		s.Endpoint = &e
	}
	if n.current != nil {
		s.Sessions = n.current.leases
	}
	if p := m.livePending(n); p != nil {
		k := p.key
		s.HostKey = &k
	}
	return s, n.endpoint != nil
}

// livePending is n's offered key while it can still be approved. The
// caller holds m.mu.
func (m *Manager) livePending(n *node) *pendingKey {
	if n.pending == nil || m.now().Sub(n.pending.at) > m.pendingTTL {
		return nil
	}
	return n.pending
}

// Check dials node, if it has no connection, to learn whether its host key
// is trusted, and leaves the connection idle. The person asked for it: the
// plugin never dials on its own.
func (m *Manager) Check(ctx context.Context, name string) (NodeState, error) {
	lease, err := m.Acquire(ctx, name)
	if err == nil {
		lease.Release()
	} else if ctx.Err() != nil {
		return NodeState{}, err
	}
	return m.State(ctx, name)
}

// Trust appends the host key that node offered, and that the person
// approved by its fingerprint, to the first known-hosts file. It refuses a
// fingerprint that is not the one offered, an offer older than
// PendingKeyTTL, and every changed, revoked or pinned key, which never
// becomes an offer. The next dial verifies the key again from the file.
func (m *Manager) Trust(ctx context.Context, name, fingerprint string) (HostKey, error) {
	if m.ssh == nil {
		return HostKey{}, NotConfigured(name)
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return HostKey{}, closedError(name)
	}
	var p *pendingKey
	if n := m.nodes[name]; n != nil {
		p = m.livePending(n)
	}
	m.mu.Unlock()
	switch {
	case p == nil:
		return HostKey{}, newError(ClassNoApproval, name, "No host key to approve",
			"No host key of "+name+" waits for approval, or the offer is older than ten minutes.",
			"Check the host key again, compare it, then approve it.", false, nil)
	case p.key.Fingerprint != fingerprint:
		return HostKey{}, newError(ClassNoApproval, name, "Different host key",
			"The key you approved is not the one "+p.key.Hop+" offered last.",
			"Check the host key again and compare the fingerprint it shows.", false, nil)
	}
	if err := sshauth.TrustHost(ctx, p.unknown); err != nil {
		var permission *sshauth.PermissionError
		if errors.As(err, &permission) {
			return HostKey{}, localFileError(name, permission)
		}
		if ctx.Err() != nil {
			return HostKey{}, ctx.Err()
		}
		return HostKey{}, newError(ClassApprovalFailed, name, "Approval not saved",
			"Could not add the key to "+p.key.KnownHostsFile+": "+err.Error()+".",
			"The known-hosts file must be in a directory only you can write (mode 0700) and have mode 0600. "+
				"If the file changed since the key was checked, check it again.", false, err)
	}
	m.mu.Lock()
	if n := m.nodes[name]; n != nil && n.pending == p {
		n.pending, n.failure, n.state, n.since = nil, nil, StateIdle, m.now()
	}
	m.mu.Unlock()
	m.log.Infow(m.ctx, "ssh host key approved", "node", name, "jump", p.key.Jump)
	return p.key, nil
}
