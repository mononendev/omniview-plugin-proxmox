package exec

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/types"
	sdkexec "github.com/omniviewdev/plugin-sdk/pkg/v1/exec"
	"golang.org/x/crypto/ssh"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodeaccess"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodeaccess/nodeaccesstest"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/sshsection"
)

// sshNode is node pve1 served by an in-process SSH server, and the manager
// of its connection.
type sshNode struct {
	srv *nodeaccesstest.Server
	ssh *sshsection.Section
	m   *nodeaccess.Manager
}

func newSSHNode(t *testing.T, trusted bool) *sshNode {
	t.Helper()
	dir := nodeaccesstest.PrivateDir(t)
	signer, keyPath := nodeaccesstest.Key(t, dir)
	srv := nodeaccesstest.Start(t, signer.PublicKey())
	knownHosts := dir + "/known_hosts"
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
	n := &sshNode{srv: srv, ssh: cfg, m: nodeaccess.NewManager(nodeaccess.Config{Cluster: "c", SSH: cfg, API: noStatus{}})}
	t.Cleanup(n.m.Close)
	return n
}

func (n *sshNode) managers(*types.PluginContext) (*nodeaccess.Manager, bool) { return n.m, true }

type noStatus struct{}

func (noStatus) ClusterStatus(context.Context) ([]proxmox.ClusterNode, error) { return nil, nil }
func (noStatus) APIHost() string                                              { return "" }

func (n *sshNode) handler(t *testing.T, key string) sdkexec.TTYHandlerFunc {
	t.Helper()
	return handlerIn(t, handlers(nil, n.managers), key, sshsection.ShellSSH)
}

var (
	pve1      = body(map[string]any{"id": "node/pve1", "node": "pve1"})
	container = body(map[string]any{"id": "lxc/201", "node": "pve1", "vmid": 201})
)

// readUntil reads the PTY until its output contains want.
func readUntil(t *testing.T, s *session, want string) string {
	t.Helper()
	var out bytes.Buffer
	buf := make([]byte, 4096)
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(out.String(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("output %q never contained %q", out.String(), want)
		}
		_ = s.master.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		n, _ := s.master.Read(buf)
		out.Write(buf[:n])
	}
	return out.String()
}

func TestSSHNodeShellResizesAndReportsTheExitStatus(t *testing.T) {
	n := newSSHNode(t, true)
	s := startSession(t, n.handler(t, keyNode), sdkexec.SessionOptions{ResourceData: pve1})
	// The terminal is sized while connecting: the session starts at that size.
	s.resize <- sdkexec.SessionResizeInput{Rows: 30, Cols: 100}
	readUntil(t, s, "ready")
	if got := n.srv.Sizes(); len(got) == 0 || got[0] != "30x100" {
		t.Fatalf("pty sizes = %v, want 30x100 first", got)
	}
	if commands := n.srv.Commands(); len(commands) != 0 {
		t.Fatalf("a node shell ran commands %v; want the login shell", commands)
	}
	s.resize <- sdkexec.SessionResizeInput{Rows: 40, Cols: 120}
	// The server handles requests apart from data: wait until it has the size.
	deadline := time.Now().Add(5 * time.Second)
	for len(n.srv.Sizes()) < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := s.master.Write([]byte("size\r")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, s, "size: 40x120")
	if got := n.srv.Sizes(); !slices.Equal(got, []string{"30x100", "40x120"}) {
		t.Fatalf("sizes = %v; the first size travels only with the terminal request", got)
	}
	if _, err := s.master.Write([]byte("exit 3\r")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, s, "[process exited with status 3]")
	if err := s.stopped(t); err != nil {
		t.Fatalf("stop = %v; a non-zero exit is not an error", err)
	}
}

func TestSSHShellEndedBySignal(t *testing.T) {
	n := newSSHNode(t, true)
	s := startSession(t, n.handler(t, keyNode), sdkexec.SessionOptions{ResourceData: pve1})
	readUntil(t, s, "ready")
	if _, err := s.master.Write([]byte("signal KILL\r")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, s, "[process ended by signal KILL]")
	if err := s.stopped(t); err != nil {
		t.Fatalf("stop = %v", err)
	}
}

func TestSSHContainerShellRunsPctEnterWithTheVMID(t *testing.T) {
	n := newSSHNode(t, true)
	n.srv.Set(false, 0, func(string) (string, int, bool) { return "entered\r\n", 0, true })
	s := startSession(t, n.handler(t, keyContainer), sdkexec.SessionOptions{ResourceData: container})
	readUntil(t, s, "ready")
	if got := n.srv.Commands(); !slices.Equal(got, []string{`'/usr/sbin/pct' 'enter' '201'`}) {
		t.Fatalf("commands = %q", got)
	}
	if _, err := s.master.Write([]byte("exit 0\r")); err != nil {
		t.Fatal(err)
	}
	if err := s.stopped(t); err != nil {
		t.Fatalf("stop = %v", err)
	}
}

func TestSSHContainerShellFailures(t *testing.T) {
	for _, c := range []struct {
		name, user, output, title string
		status                    int
	}{
		{"missing pct", "root", "sh: /usr/sbin/pct: not found\r\n", "pct not found", 127},
		{"not root", "sbuser", "Unable to load access control list: Transport endpoint is not connected\r\n", "Not allowed to enter the container", 107},
		{"not on node", "root", "Configuration file 'nodes/pve1/lxc/201.conf' does not exist\r\n", "Container not on this node", 2},
		{"stopped", "root", "CT 201 not running\r\n", "Container not running", 255},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := newSSHNode(t, true)
			n.srv.Set(false, 0, func(string) (string, int, bool) { return c.output, c.status, false })
			n.ssh.User = c.user
			s := startSession(t, n.handler(t, keyContainer), sdkexec.SessionOptions{ResourceData: container})
			execErr := stoppedWithExecError(t, s)
			if execErr.Title != c.title {
				t.Fatalf("ExecError = %+v, want %q", execErr, c.title)
			}
			if strings.Contains(execErr.Message+execErr.Suggestion, strings.TrimSpace(c.output)) {
				t.Fatalf("remote output in the error: %+v", execErr)
			}
		})
	}
}

func TestSSHFailuresNameTheAPIConsole(t *testing.T) {
	t.Run("not started", func(t *testing.T) {
		s := startSession(t, handlerIn(t, handlers(nil, noManagers), keyNode, sshsection.ShellSSH), sdkexec.SessionOptions{ResourceData: pve1})
		if execErr := stoppedWithExecError(t, s); execErr.Title != "Connection not started" {
			t.Fatalf("ExecError = %+v", execErr)
		}
	})
	t.Run("not configured", func(t *testing.T) {
		m := nodeaccess.NewManager(nodeaccess.Config{Cluster: "c", API: noStatus{}})
		t.Cleanup(m.Close)
		managers := func(*types.PluginContext) (*nodeaccess.Manager, bool) { return m, true }
		s := startSession(t, handlerIn(t, handlers(nil, managers), keyNode, sshsection.ShellSSH), sdkexec.SessionOptions{ResourceData: pve1})
		execErr := stoppedWithExecError(t, s)
		if execErr.Title != "SSH not configured" || !strings.Contains(execErr.Suggestion, "Console (API)") {
			t.Fatalf("ExecError = %+v", execErr)
		}
	})
	t.Run("host key not approved", func(t *testing.T) {
		n := newSSHNode(t, false)
		s := startSession(t, n.handler(t, keyNode), sdkexec.SessionOptions{ResourceData: pve1})
		execErr := stoppedWithExecError(t, s)
		if execErr.Title != "Host key not approved" || execErr.Retryable ||
			!strings.Contains(execErr.Message, ssh.FingerprintSHA256(n.srv.HostKey.PublicKey())) ||
			!strings.Contains(execErr.Suggestion, "Console (API)") {
			t.Fatalf("ExecError = %+v", execErr)
		}
	})
}

func TestSSHConnectionLostEndsTheShell(t *testing.T) {
	n := newSSHNode(t, true)
	s := startSession(t, n.handler(t, keyNode), sdkexec.SessionOptions{ResourceData: pve1})
	readUntil(t, s, "ready")
	n.srv.Drop()
	execErr := stoppedWithExecError(t, s)
	if execErr.Title != "Connection lost" || !execErr.Retryable {
		t.Fatalf("ExecError = %+v", execErr)
	}
}

func TestStoppingTheConnectionEndsItsShells(t *testing.T) {
	n := newSSHNode(t, true)
	a := startSession(t, n.handler(t, keyNode), sdkexec.SessionOptions{ResourceData: pve1})
	b := startSession(t, n.handler(t, keyContainer), sdkexec.SessionOptions{ResourceData: container})
	readUntil(t, a, "ready")
	readUntil(t, b, "ready")
	n.m.Close()
	for _, s := range []*session{a, b} {
		if execErr := stoppedWithExecError(t, s); execErr.Title != "Connection stopped" || execErr.Retryable {
			t.Fatalf("ExecError = %+v", execErr)
		}
	}
	if n.srv.Accepted() != 1 {
		t.Fatalf("accepted %d connections for two shells, want 1", n.srv.Accepted())
	}
}

func TestClosingOneShellKeepsTheOther(t *testing.T) {
	n := newSSHNode(t, true)
	a := startSession(t, n.handler(t, keyNode), sdkexec.SessionOptions{ResourceData: pve1})
	b := startSession(t, n.handler(t, keyNode), sdkexec.SessionOptions{ResourceData: pve1})
	readUntil(t, a, "ready")
	readUntil(t, b, "ready")
	a.cancel()
	if err := a.stopped(t); err != nil {
		t.Fatalf("stop = %v", err)
	}
	if _, err := b.master.Write([]byte("hello\r")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, b, "echo: hello")
}

func TestSSHSessionRefusedByTheNode(t *testing.T) {
	n := newSSHNode(t, true)
	n.srv.Set(false, 1, nil)
	a := startSession(t, n.handler(t, keyNode), sdkexec.SessionOptions{ResourceData: pve1})
	readUntil(t, a, "ready")
	b := startSession(t, n.handler(t, keyNode), sdkexec.SessionOptions{ResourceData: pve1})
	if execErr := stoppedWithExecError(t, b); execErr.Title != "Node refused another session" || !execErr.Retryable {
		t.Fatalf("ExecError = %+v", execErr)
	}
}

func TestSSHCancelWhileConnecting(t *testing.T) {
	n := newSSHNode(t, true)
	n.srv.Set(true, 0, nil)
	s := startSession(t, n.handler(t, keyNode), sdkexec.SessionOptions{ResourceData: pve1})
	deadline := time.Now().Add(5 * time.Second)
	for n.srv.Accepted() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	s.cancel()
	if err := s.stopped(t); err != nil {
		t.Fatalf("stop = %v, want nil after cancel", err)
	}
}

func TestShellModeIsRequired(t *testing.T) {
	n := newSSHNode(t, true)
	for _, mode := range []string{"", "auto", "serial"} {
		s := startSession(t, handlerIn(t, handlers(nil, n.managers), keyNode, mode), sdkexec.SessionOptions{ResourceData: pve1})
		if execErr := stoppedWithExecError(t, s); execErr.Title != "Unknown shell mode" || !strings.Contains(execErr.Suggestion, "SSH or Console (API)") {
			t.Fatalf("mode %q: ExecError = %+v", mode, execErr)
		}
	}
	if n.srv.Accepted() != 0 {
		t.Fatal("an unknown mode connected over SSH")
	}
}

func TestTermproxyFailureNamesSSHWhenConfigured(t *testing.T) {
	n := newSSHNode(t, true)
	f := &fakePVE{t: t, termproxy: func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "forbidden", http.StatusForbidden)
	}}
	s := startSession(t, handlerIn(t, handlers(f.clients(), n.managers), keyNode, sshsection.ShellTermproxy), sdkexec.SessionOptions{ResourceData: pve1})
	execErr := stoppedWithExecError(t, s)
	if execErr.Title != "Permission denied" || !strings.HasSuffix(execErr.Suggestion, useSSH) {
		t.Fatalf("ExecError = %+v", execErr)
	}
	if n.srv.Accepted() != 0 {
		t.Fatal("termproxy fell back to SSH")
	}
}

// A shell the person ended is never an error, whatever its status and
// output, unless the output is only pct's own failure for this container.
func TestContainerShellThePersonEndedIsNotAnError(t *testing.T) {
	for _, c := range []struct {
		name, motd, exit string
	}{
		{"a command that is not installed, then exit 127", "", "exit 127"},
		{"a motd that says something does not exist, then exit 1", "warning: /etc/foo does not exist\r\n", "exit 1"},
		{"another container's pct message, then exit 2", "CT 999 not running\r\n", "exit 2"},
		{"pct's path in a session, then exit 127", "sh: /usr/sbin/pct: not found\r\n", "exit 127"},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := newSSHNode(t, true)
			n.srv.Set(false, 0, func(string) (string, int, bool) { return c.motd, 0, true })
			s := startSession(t, n.handler(t, keyContainer), sdkexec.SessionOptions{ResourceData: container})
			readUntil(t, s, "ready")
			if _, err := s.master.Write([]byte("htop\r" + c.exit + "\r")); err != nil {
				t.Fatal(err)
			}
			if err := s.stopped(t); err != nil {
				t.Fatalf("a shell the person ended was reported as a failure: %v", err)
			}
		})
	}
}

// Stopping the connection says so, every time: the manager records the stop
// before it closes the connections the shells run on.
func TestStoppingIsNeverReportedAsALostConnection(t *testing.T) {
	for range 40 {
		n := newSSHNode(t, true)
		s := startSession(t, n.handler(t, keyNode), sdkexec.SessionOptions{ResourceData: pve1})
		readUntil(t, s, "ready")
		n.m.Close()
		if execErr := stoppedWithExecError(t, s); execErr.Title != "Connection stopped" {
			t.Fatalf("ExecError = %+v", execErr)
		}
	}
}
