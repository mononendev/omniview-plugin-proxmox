package nodeaccess

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/pkg/sshshell"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodeaccess/nodeaccesstest"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/sshsection"
)

type fakeAPI struct {
	nodes []proxmox.ClusterNode
	err   error
	host  string
	calls atomic.Int32
}

func (f *fakeAPI) ClusterStatus(context.Context) ([]proxmox.ClusterNode, error) {
	f.calls.Add(1)
	return f.nodes, f.err
}

func (f *fakeAPI) APIHost() string { return f.host }

// env is one node, pve1, served by an in-process SSH server.
type env struct {
	srv        *nodeaccesstest.Server
	knownHosts string
	ssh        *sshsection.Section
	m          *Manager
}

func newEnv(t *testing.T, trusted bool) *env {
	t.Helper()
	dir := nodeaccesstest.PrivateDir(t)
	signer, keyPath := nodeaccesstest.Key(t, dir)
	srv := nodeaccesstest.Start(t, signer.PublicKey())
	knownHosts := filepath.Join(dir, "known_hosts")
	content := ""
	if trusted {
		content = srv.KnownHostsLine() + "\n"
	}
	if err := os.WriteFile(knownHosts, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &sshsection.Section{
		User: "root", Agent: new(false), IdentityFiles: []string{keyPath}, KnownHostsFiles: []string{knownHosts},
		Nodes: map[string]sshsection.Node{"pve1": {Address: "127.0.0.1", Port: srv.Port}},
	}
	e := &env{srv: srv, knownHosts: knownHosts, ssh: cfg}
	e.m = NewManager(Config{Cluster: "c", SSH: cfg, API: &fakeAPI{}})
	t.Cleanup(e.m.Close)
	return e
}

func acquire(t *testing.T, m *Manager, node string) *Lease {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	lease, err := m.Acquire(ctx, node)
	if err != nil {
		t.Fatalf("Acquire(%s): %v", node, err)
	}
	return lease
}

func class(err error) Class {
	var e *Error
	if errors.As(err, &e) {
		return e.Class
	}
	return ""
}

// shell is a terminal session on a lease, with its output as lines.
type shell struct {
	session *sshshell.Session
	in      *io.PipeWriter
	lines   chan string
}

func openShell(t *testing.T, lease *Lease) *shell {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	s, err := sshshell.Start(context.Background(), lease.Client(), &sshshell.Options{Stdin: inR, Output: outW, Rows: 24, Columns: 80})
	if err != nil {
		t.Fatalf("start shell: %v", err)
	}
	sh := &shell{session: s, in: inW, lines: make(chan string, 64)}
	go func() {
		scanner := bufio.NewScanner(outR)
		for scanner.Scan() {
			sh.lines <- strings.TrimRight(scanner.Text(), "\r")
		}
	}()
	t.Cleanup(func() { _ = s.Close(); _ = inW.Close(); _ = outW.Close() })
	sh.expect(t, "ready")
	return sh
}

func (sh *shell) expect(t *testing.T, want string) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case line := <-sh.lines:
			if line == want {
				return
			}
		case <-timeout:
			t.Fatalf("no line %q", want)
		}
	}
}

func (sh *shell) say(t *testing.T, line string) {
	t.Helper()
	if _, err := sh.in.Write([]byte(line + "\r")); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func TestConcurrentAcquiresShareOneDialAndOneConnection(t *testing.T) {
	e := newEnv(t, true)
	const n = 6
	leases := make([]*Lease, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { leases[i] = acquire(t, e.m, "pve1") })
	}
	wg.Wait()
	if got := e.srv.Accepted(); got != 1 {
		t.Fatalf("server accepted %d connections, want 1", got)
	}
	for _, l := range leases[1:] {
		if l.Client() != leases[0].Client() {
			t.Fatal("leases on different clients")
		}
	}
	state, err := e.m.State(context.Background(), "pve1")
	if err != nil || state.State != StateConnected || state.Sessions != n {
		t.Fatalf("state = %+v, %v", state, err)
	}
	for _, l := range leases {
		l.Release()
		l.Release() // twice is harmless
	}
	if state, _ := e.m.State(context.Background(), "pve1"); state.Sessions != 0 {
		t.Fatalf("sessions after release = %d", state.Sessions)
	}
}

func TestTwoShellsShareTheConnectionAndOneCanEnd(t *testing.T) {
	e := newEnv(t, true)
	first, second := acquire(t, e.m, "pve1"), acquire(t, e.m, "pve1")
	a, b := openShell(t, first), openShell(t, second)
	a.say(t, "exit 3")
	exit, err := a.session.Wait()
	if err != nil || exit.Status != 3 {
		t.Fatalf("first shell ended with %+v, %v", exit, err)
	}
	first.Release()
	b.say(t, "still here")
	b.expect(t, "echo: still here")
	if got := e.srv.Accepted(); got != 1 {
		t.Fatalf("accepted %d connections, want 1", got)
	}
	second.Release()
}

func TestIdleConnectionClosesAndTheNextAcquireReconnects(t *testing.T) {
	e := newEnv(t, true)
	e.m.idleTimeout = 50 * time.Millisecond
	lease := acquire(t, e.m, "pve1")
	lease.Release()
	select {
	case <-lease.Ended():
	case <-time.After(5 * time.Second):
		t.Fatal("idle connection not closed")
	}
	waitFor(t, func() bool { return e.srv.Open() == 0 })
	if state, _ := e.m.State(context.Background(), "pve1"); state.State != StateIdle {
		t.Fatalf("state = %s, want idle", state.State)
	}
	again := acquire(t, e.m, "pve1")
	defer again.Release()
	if got := e.srv.Accepted(); got != 2 {
		t.Fatalf("accepted %d, want 2", got)
	}
}

func TestLeaseKeepsTheConnectionOpenPastTheIdleTimeout(t *testing.T) {
	e := newEnv(t, true)
	e.m.idleTimeout = 20 * time.Millisecond
	lease := acquire(t, e.m, "pve1")
	defer lease.Release()
	time.Sleep(100 * time.Millisecond)
	if lease.Err() != nil {
		t.Fatalf("leased connection ended: %v", lease.Err())
	}
}

func TestLostConnectionEndsTheLeaseAndReconnects(t *testing.T) {
	e := newEnv(t, true)
	lease := acquire(t, e.m, "pve1")
	sh := openShell(t, lease)
	e.srv.Drop()
	select {
	case <-lease.Ended():
	case <-time.After(5 * time.Second):
		t.Fatal("lease not ended after the connection dropped")
	}
	if class(lease.Err()) != ClassConnectionLost {
		t.Fatalf("lease error = %v", lease.Err())
	}
	if _, err := sh.session.Wait(); !errors.Is(err, sshshell.ErrConnectionLost) {
		t.Fatalf("shell error = %v, want connection lost", err)
	}
	state, _ := e.m.State(context.Background(), "pve1")
	if state.State != StateLost || state.Failure == nil {
		t.Fatalf("state = %+v", state)
	}
	lease.Release()
	again := acquire(t, e.m, "pve1")
	defer again.Release()
	if again.Err() != nil {
		t.Fatal("new lease already ended")
	}
}

func TestCloseDuringDialReturnsAtOnce(t *testing.T) {
	e := newEnv(t, true)
	e.srv.Set(true, 0, nil)
	result := make(chan error, 1)
	go func() {
		_, err := e.m.Acquire(context.Background(), "pve1")
		result <- err
	}()
	waitFor(t, func() bool { return e.srv.Accepted() == 1 })
	start := time.Now()
	e.m.Close()
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("Close took %v", d)
	}
	select {
	case err := <-result:
		if class(err) != ClassClosed {
			t.Fatalf("Acquire error = %v, want closed", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Acquire still waiting after Close")
	}
	if _, err := e.m.Acquire(context.Background(), "pve1"); class(err) != ClassClosed {
		t.Fatalf("Acquire after Close = %v", err)
	}
	waitFor(t, func() bool { return e.srv.Open() == 0 })
}

func TestDialStopsWhenEveryWaiterLeaves(t *testing.T) {
	e := newEnv(t, true)
	e.srv.Set(true, 0, nil)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := e.m.Acquire(ctx, "pve1")
		result <- err
	}()
	waitFor(t, func() bool { return e.srv.Accepted() == 1 })
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("Acquire = %v, want canceled", err)
	}
	// The dial gave up: its TCP connection closes long before the 30 s limit.
	waitFor(t, func() bool { return e.srv.Open() == 0 })
	e.srv.Set(false, 0, nil)
	lease := acquire(t, e.m, "pve1")
	lease.Release()
}

func TestCloseEndsShellsAndConnections(t *testing.T) {
	e := newEnv(t, true)
	lease := acquire(t, e.m, "pve1")
	sh := openShell(t, lease)
	e.m.Close()
	if !errors.Is(lease.Err(), ErrClosed) {
		t.Fatalf("lease error = %v, want ErrClosed", lease.Err())
	}
	if _, err := sh.session.Wait(); err == nil {
		t.Fatal("shell survived Close")
	}
	waitFor(t, func() bool { return e.srv.Open() == 0 })
	lease.Release()
}

func TestSessionLimit(t *testing.T) {
	e := newEnv(t, true)
	e.m.maxSessions = 2
	a, b := acquire(t, e.m, "pve1"), acquire(t, e.m, "pve1")
	if _, err := e.m.Acquire(context.Background(), "pve1"); class(err) != ClassSessionLimit {
		t.Fatalf("third Acquire = %v, want session limit", err)
	}
	a.Release()
	c := acquire(t, e.m, "pve1")
	b.Release()
	c.Release()
}

func TestOpenNodeLimitEvictsAnIdleNode(t *testing.T) {
	e := newEnv(t, true)
	other := nodeaccesstest.Start(t, keyOf(t, e.ssh))
	appendLine(t, e.knownHosts, other.KnownHostsLine())
	e.ssh.Nodes["pve2"] = sshsection.Node{Address: "127.0.0.1", Port: other.Port}
	e.m.maxOpen = 1
	first := acquire(t, e.m, "pve1")
	if _, err := e.m.Acquire(context.Background(), "pve2"); class(err) != ClassTooManyNodes {
		t.Fatalf("Acquire pve2 = %v, want too many nodes", err)
	}
	first.Release()
	second := acquire(t, e.m, "pve2")
	defer second.Release()
	select {
	case <-first.Ended():
	case <-time.After(5 * time.Second):
		t.Fatal("idle pve1 not closed to make room")
	}
}

func TestUnknownHostKeyNeedsApprovalOfThatFingerprint(t *testing.T) {
	e := newEnv(t, false)
	_, err := e.m.Acquire(context.Background(), "pve1")
	var failure *Error
	if !errors.As(err, &failure) || failure.Class != ClassHostKeyUnknown || failure.HostKey == nil {
		t.Fatalf("Acquire = %v, want unknown host key", err)
	}
	want := ssh.FingerprintSHA256(e.srv.HostKey.PublicKey())
	if failure.HostKey.Fingerprint != want || failure.HostKey.Algorithm != ssh.KeyAlgoED25519 ||
		failure.HostKey.KnownHostsFile != e.knownHosts || failure.HostKey.Verify != "ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub" {
		t.Fatalf("host key = %+v", failure.HostKey)
	}
	state, _ := e.m.State(context.Background(), "pve1")
	if state.State != StateHostKeyUnknown || state.HostKey == nil || state.HostKey.Fingerprint != want {
		t.Fatalf("state = %+v", state)
	}
	if _, err := e.m.Trust(context.Background(), "pve1", "SHA256:someone-else"); class(err) != ClassNoApproval {
		t.Fatalf("Trust of another fingerprint = %v", err)
	}
	if data, _ := os.ReadFile(e.knownHosts); len(data) != 0 {
		t.Fatalf("known_hosts written before approval: %q", data)
	}
	if _, err := e.m.Trust(context.Background(), "pve1", want); err != nil {
		t.Fatalf("Trust: %v", err)
	}
	if data, _ := os.ReadFile(e.knownHosts); !strings.Contains(string(data), strings.Fields(e.srv.KnownHostsLine())[2]) {
		t.Fatalf("known_hosts = %q", data)
	}
	if _, err := e.m.Trust(context.Background(), "pve1", want); class(err) != ClassNoApproval {
		t.Fatalf("second Trust = %v, want nothing to approve", err)
	}
	lease := acquire(t, e.m, "pve1")
	lease.Release()
}

func TestApprovalExpires(t *testing.T) {
	e := newEnv(t, false)
	now := time.Now()
	e.m.now = func() time.Time { return now }
	_, err := e.m.Acquire(context.Background(), "pve1")
	var failure *Error
	if !errors.As(err, &failure) || failure.HostKey == nil {
		t.Fatalf("Acquire = %v", err)
	}
	now = now.Add(PendingKeyTTL + time.Second)
	if _, err := e.m.Trust(context.Background(), "pve1", failure.HostKey.Fingerprint); class(err) != ClassNoApproval {
		t.Fatalf("Trust of an expired offer = %v", err)
	}
}

func TestChangedHostKeyIsRefusedWithoutApproval(t *testing.T) {
	e := newEnv(t, true)
	e.srv.SetHostKey(t)
	_, err := e.m.Acquire(context.Background(), "pve1")
	var failure *Error
	if !errors.As(err, &failure) || failure.Class != ClassHostKeyChanged {
		t.Fatalf("Acquire = %v, want changed key", err)
	}
	if failure.HostKey == nil || failure.HostKey.Fingerprint != ssh.FingerprintSHA256(e.srv.HostKey.PublicKey()) ||
		failure.HostKey.KnownHostsFile != e.knownHosts || failure.HostKey.KnownHostsLine != 1 {
		t.Fatalf("host key = %+v", failure.HostKey)
	}
	state, _ := e.m.State(context.Background(), "pve1")
	if state.HostKey != nil || state.State != StateFailed {
		t.Fatalf("state = %+v: a changed key must not wait for approval", state)
	}
	if _, err := e.m.Trust(context.Background(), "pve1", failure.HostKey.Fingerprint); class(err) != ClassNoApproval {
		t.Fatalf("Trust of a changed key = %v", err)
	}
}

func TestRevokedHostKeyIsRefused(t *testing.T) {
	e := newEnv(t, true)
	line := e.srv.KnownHostsLine()
	fields := strings.Fields(line)
	if err := os.WriteFile(e.knownHosts, []byte("@revoked * "+fields[1]+" "+fields[2]+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Acquire(context.Background(), "pve1"); class(err) != ClassHostKeyRevoked {
		t.Fatalf("Acquire = %v, want revoked", err)
	}
}

func TestPinnedHostKeys(t *testing.T) {
	e := newEnv(t, false)
	e.ssh.HostKeys = map[string][]string{"pve1": {string(ssh.MarshalAuthorizedKey(e.srv.HostKey.PublicKey()))}}
	lease := acquire(t, e.m, "pve1")
	lease.Release()

	other := newEnv(t, false)
	other.ssh.HostKeys = map[string][]string{"pve1": {string(ssh.MarshalAuthorizedKey(e.srv.HostKey.PublicKey()))}}
	_, err := other.m.Acquire(context.Background(), "pve1")
	if class(err) != ClassHostKeyChanged {
		t.Fatalf("Acquire with another pin = %v, want refused", err)
	}
	if state, _ := other.m.State(context.Background(), "pve1"); state.HostKey != nil {
		t.Fatal("a pinned node offered a key for approval")
	}
}

func TestRejectedKeyIsALoginFailure(t *testing.T) {
	e := newEnv(t, true)
	_, otherKey := nodeaccesstest.Key(t, nodeaccesstest.PrivateDir(t))
	e.ssh.IdentityFiles = []string{otherKey}
	_, err := e.m.Acquire(context.Background(), "pve1")
	var failure *Error
	if !errors.As(err, &failure) || failure.Class != ClassAuth || !strings.Contains(failure.Suggestion, "authorized_keys") {
		t.Fatalf("Acquire = %v, want auth failure", err)
	}
}

func TestEncryptedKeyWithoutAgentIsRefusedWithoutPrompt(t *testing.T) {
	e := newEnv(t, true)
	_, encrypted := nodeaccesstest.EncryptedKey(t, nodeaccesstest.PrivateDir(t))
	e.ssh.IdentityFiles = []string{encrypted}
	_, err := e.m.Acquire(context.Background(), "pve1")
	var failure *Error
	if !errors.As(err, &failure) || failure.Class != ClassPassphrase || !strings.Contains(failure.Message, encrypted) {
		t.Fatalf("Acquire = %v, want passphrase required", err)
	}
	if e.srv.Accepted() != 0 {
		t.Fatal("dialed although the key could not be used")
	}
}

func TestUnreachableNodeNamesTheAddressSource(t *testing.T) {
	e := newEnv(t, true)
	e.srv.Close()
	_, err := e.m.Acquire(context.Background(), "pve1")
	var failure *Error
	if !errors.As(err, &failure) || failure.Class != ClassNetwork || !failure.Retryable ||
		!strings.Contains(failure.Message, "ssh.nodes.pve1.address") {
		t.Fatalf("Acquire = %v, want network failure naming the source", err)
	}
}

func TestNotConfiguredAndInvalidNodes(t *testing.T) {
	m := NewManager(Config{Cluster: "c", API: &fakeAPI{}})
	defer m.Close()
	if _, err := m.Acquire(context.Background(), "pve1"); class(err) != ClassNotConfigured {
		t.Fatalf("Acquire without ssh = %v", err)
	}
	e := newEnv(t, true)
	for _, name := range []string{"", "-x", "a b", "pve1;id", strings.Repeat("a", 64)} {
		if _, err := e.m.Acquire(context.Background(), name); class(err) != ClassInvalidNode {
			t.Errorf("Acquire(%q) = %v", name, err)
		}
	}
}

func TestAddressOrder(t *testing.T) {
	forbidden := &proxmox.APIError{StatusCode: 403}
	cases := []struct {
		name       string
		configured string
		api        *fakeAPI
		host       string
		source     Source
		note       string
	}{
		{"configured wins", "10.9.9.9", &fakeAPI{nodes: []proxmox.ClusterNode{{Name: "pve1", IP: "10.0.0.1"}}}, "10.9.9.9", SourceConfig, ""},
		{"cluster status", "", &fakeAPI{nodes: []proxmox.ClusterNode{{Name: "pve1", IP: "10.0.0.1"}}}, "10.0.0.1", SourceClusterStatus, ""},
		{"api url for the local node", "", &fakeAPI{nodes: []proxmox.ClusterNode{{Name: "pve1", Local: 1}}, host: "pve.example"}, "pve.example", SourceAPIURL, ""},
		{"missing privilege", "", &fakeAPI{err: forbidden}, "pve1", SourceNodeName, "Sys.Audit on /"},
		{"listed without ip", "", &fakeAPI{nodes: []proxmox.ClusterNode{{Name: "pve1"}}}, "pve1", SourceNodeName, "no ip for pve1"},
	}
	for _, c := range cases {
		m := NewManager(Config{Cluster: "c", SSH: &sshsection.Section{User: "root"}, API: c.api})
		source, _, note, host, err := m.address(context.Background(), "pve1", c.configured)
		m.Close()
		if err != nil || host != c.host || source != c.source || !strings.Contains(note, c.note) {
			t.Errorf("%s: %s from %s (%q), %v", c.name, host, source, note, err)
		}
		if c.configured != "" && c.api.calls.Load() != 0 {
			t.Errorf("%s: read the API although the address is configured", c.name)
		}
	}
}

// A node that the cluster's status does not list is refused, never looked
// up by its name: a hostile reference cannot make the plugin dial a name.
func TestUnlistedNodeIsRefused(t *testing.T) {
	m := NewManager(Config{Cluster: "c", SSH: &sshsection.Section{User: "root"},
		API: &fakeAPI{nodes: []proxmox.ClusterNode{{Name: "pve2", IP: "10.0.0.2"}}}})
	defer m.Close()
	if _, err := m.Acquire(context.Background(), "pve1"); class(err) != ClassUnknownNode {
		t.Fatalf("Acquire = %v, want unknown node", err)
	}
}

func TestStateResolvesTheEndpointWithoutDialing(t *testing.T) {
	e := newEnv(t, true)
	state, err := e.m.State(context.Background(), "pve1")
	if err != nil || state.Endpoint == nil || state.Endpoint.Host != "127.0.0.1" || state.Endpoint.Port != e.srv.Port ||
		state.Endpoint.User != "root" || state.Endpoint.Source != SourceConfig {
		t.Fatalf("state = %+v, %v", state, err)
	}
	if e.srv.Accepted() != 0 {
		t.Fatal("State dialed the node")
	}
}

func TestRegistry(t *testing.T) {
	a := NewManager(Config{Cluster: "c", API: &fakeAPI{}})
	b := NewManager(Config{Cluster: "c", API: &fakeAPI{}})
	Register("reg", a)
	Register("reg", b) // a restart: the older manager closes
	if !a.isClosed() {
		t.Fatal("replaced manager still open")
	}
	Unregister("reg", a) // the old generation's stop leaves the new one
	if got, ok := Lookup("reg"); !ok || got != b {
		t.Fatal("old stop removed the new manager")
	}
	Unregister("reg", b)
	if _, ok := Lookup("reg"); ok || !b.isClosed() {
		t.Fatal("stop left the manager")
	}
	c := NewManager(Config{Cluster: "c", API: &fakeAPI{}})
	Register("reg2", c)
	CloseAll()
	if _, ok := Lookup("reg2"); ok || !c.isClosed() {
		t.Fatal("CloseAll left a manager")
	}
}

func (m *Manager) isClosed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed
}

func keyOf(t *testing.T, cfg *sshsection.Section) ssh.PublicKey {
	t.Helper()
	data, err := os.ReadFile(cfg.IdentityFiles[0])
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(data)
	if err != nil {
		t.Fatal(err)
	}
	return signer.PublicKey()
}

func appendLine(t *testing.T, path, line string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The section's agent, identity, known-hosts and pin settings govern every
// hop, jump hosts too, over what ssh_config says for them.
func TestSectionSettingsApplyToJumpHosts(t *testing.T) {
	dir := nodeaccesstest.PrivateDir(t)
	config := filepath.Join(dir, "config")
	if err := os.WriteFile(config, []byte("Host bastion\n  HostName 192.0.2.1\n  IdentityFile /elsewhere/id\n  UserKnownHostsFile /elsewhere/known_hosts\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pin := publicKeyLine(t)
	section := &sshsection.Section{
		User: "root", Agent: new(false), IdentityFiles: []string{"/k/id"}, KnownHostsFiles: []string{filepath.Join(dir, "known_hosts")}, SSHConfig: config,
		HostKeys: map[string][]string{"bastion": {pin}},
		Nodes:    map[string]sshsection.Node{"pve1": {Address: "192.0.2.11", Jump: []string{"admin@bastion:2222"}}},
	}
	m := NewManager(Config{Cluster: "c", SSH: section, API: &fakeAPI{}})
	defer m.Close()
	p, err := m.plan(context.Background(), "pve1")
	if err != nil {
		t.Fatal(err)
	}
	for i, hop := range append(slices.Clone(p.jumps), p.target) {
		if hop.AgentSocket != "none" || !slices.Equal(hop.IdentityFiles, section.IdentityFiles) || !slices.Equal(hop.KnownHostsFiles, section.KnownHostsFiles) {
			t.Errorf("hop %d %s: agent %q, identities %q, known hosts %q", i, hop.Name, hop.AgentSocket, hop.IdentityFiles, hop.KnownHostsFiles)
		}
	}
	if j := p.jumps[0]; j.User != "admin" || j.Port != 2222 || j.Host != "192.0.2.1" || len(p.pins[0]) != 1 || p.pins[1] != nil {
		t.Fatalf("jump %+v, pins %v", j, p.pins)
	}
}

// publicKeyLine is a public key line, as host_keys holds one.
func publicKeyLine(t *testing.T) string {
	t.Helper()
	signer, _ := nodeaccesstest.Key(t, nodeaccesstest.PrivateDir(t))
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
}

// cancelingAPI cancels the caller, as a person closing the tab while the API
// answers, and then answers.
type cancelingAPI struct {
	cancel context.CancelFunc
	nodes  []proxmox.ClusterNode
}

func (a *cancelingAPI) ClusterStatus(context.Context) ([]proxmox.ClusterNode, error) {
	a.cancel()
	return a.nodes, nil
}

func (*cancelingAPI) APIHost() string { return "" }

func TestCancelDuringTheAddressLookupIsNotAConfigurationFailure(t *testing.T) {
	dir := nodeaccesstest.PrivateDir(t)
	config := filepath.Join(dir, "config")
	if err := os.WriteFile(config, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	section := &sshsection.Section{User: "root", Agent: new(false), SSHConfig: config,
		Nodes: map[string]sshsection.Node{"pve1": {Jump: []string{"root@127.0.0.1:1"}}}}
	m := NewManager(Config{Cluster: "c", SSH: section, API: &cancelingAPI{cancel: cancel, nodes: []proxmox.ClusterNode{{Name: "pve1", IP: "127.0.0.1"}}}})
	defer m.Close()
	if _, err := m.Acquire(ctx, "pve1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Acquire = %v, want canceled", err)
	}
	waitFor(t, func() bool {
		state, _ := m.State(context.Background(), "pve1")
		return state.State == StateIdle
	})
	if state, _ := m.State(context.Background(), "pve1"); state.Failure != nil {
		t.Fatalf("a canceled shell left the failure %v", state.Failure)
	}
}

// A caller that comes after every waiter of a dial left does not join that
// canceled dial: it starts its own, and gets a connection.
func TestACallerAfterACanceledDialStartsANewOne(t *testing.T) {
	e := newEnv(t, true)
	e.srv.Set(true, 0, nil)
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() {
		_, err := e.m.Acquire(ctx, "pve1")
		first <- err
	}()
	waitFor(t, func() bool { return e.srv.Accepted() == 1 })
	e.srv.Set(false, 0, nil)
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("first Acquire = %v", err)
	}
	lease := acquire(t, e.m, "pve1")
	defer lease.Release()
	if lease.Err() != nil {
		t.Fatal("the new lease is already over")
	}
	if state, _ := e.m.State(context.Background(), "pve1"); state.State != StateConnected {
		t.Fatalf("state = %s after the canceled dial ended", state.State)
	}
}
