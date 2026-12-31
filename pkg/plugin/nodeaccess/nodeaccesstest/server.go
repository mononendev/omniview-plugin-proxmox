// Package nodeaccesstest runs an in-process SSH server for tests of node
// access and shells. Its shell is a tiny line interpreter, not a real one.
package nodeaccesstest

import (
	"bufio"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// errUnauthorized refuses a user key the server does not know.
var errUnauthorized = errors.New("key not authorized")

// Server is an SSH server on 127.0.0.1. Every session gets a terminal and
// runs the interpreter (see Shell). Exec requests record their command line.
type Server struct {
	t        *testing.T
	listener net.Listener
	config   *ssh.ServerConfig
	HostKey  ssh.Signer
	Port     uint16

	mu sync.Mutex
	behaviour
	stall    bool
	conns    []net.Conn
	accepted int
	open     int
	commands []string
	sizes    []string
	closed   bool
	fate     func(command string) Fate
	wg       sync.WaitGroup
}

// Fate is what a command that runs on the node comes to.
type Fate int

const (
	// FateRun runs the command with /bin/sh.
	FateRun Fate = iota
	// FateFail answers with exit status 1 and no output, without running it.
	FateFail
	// FateHang never answers, until the connection ends.
	FateHang
)

// OnCommand decides, for each later exec request of a connection that RunCommands made, whether it runs, fails or
// hangs. It is read at each request, so a test can arm it after the connection is open.
func (s *Server) OnCommand(fate func(command string) Fate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fate = fate
}

func (s *Server) fateOf(command string) Fate {
	s.mu.Lock()
	fate := s.fate
	s.mu.Unlock()
	if fate == nil {
		return FateRun
	}
	return fate(command)
}

// Start runs a server with a fresh ed25519 host key that accepts the public
// keys in authorized.
func Start(t *testing.T, authorized ...ssh.PublicKey) *Server {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostKey, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{t: t, HostKey: hostKey}
	s.config = &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			for _, a := range authorized {
				if string(a.Marshal()) == string(key.Marshal()) {
					return &ssh.Permissions{}, nil
				}
			}
			return nil, errUnauthorized
		},
	}
	s.config.AddHostKey(hostKey)
	s.listener, err = net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.Port = uint16(s.listener.Addr().(*net.TCPAddr).Port)
	s.wg.Go(s.accept)
	t.Cleanup(s.Close)
	return s
}

// SetHostKey replaces the host key for later connections.
func (s *Server) SetHostKey(t *testing.T) ssh.Signer {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	config := &ssh.ServerConfig{PublicKeyCallback: s.config.PublicKeyCallback}
	config.AddHostKey(key)
	s.config, s.HostKey = config, key
	return key
}

// KnownHostsLine is the known_hosts line for this server's current key.
func (s *Server) KnownHostsLine() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return knownhosts.Line([]string{knownhosts.Normalize(s.Address())}, s.HostKey.PublicKey())
}

// Address is 127.0.0.1:port.
func (s *Server) Address() string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(int(s.Port))) }

// Accepted is how many TCP connections the server accepted.
func (s *Server) Accepted() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.accepted
}

// Open is how many connections are open now.
func (s *Server) Open() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.open
}

// Commands are the exec command lines received, in order.
func (s *Server) Commands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.commands...)
}

// Sizes are the terminal sizes received, as "ROWSxCOLS", in order.
func (s *Server) Sizes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.sizes...)
}

// Drop closes every open connection abruptly, as a network failure would.
func (s *Server) Drop() {
	s.mu.Lock()
	conns := s.conns
	s.conns = nil
	s.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

// Close stops the server and waits for its goroutines.
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	_ = s.listener.Close()
	s.Drop()
	s.wg.Wait()
}

func (s *Server) accept() {
	for {
		raw, err := s.listener.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = raw.Close()
			return
		}
		s.accepted++
		s.open++
		s.conns = append(s.conns, raw)
		stall, config, behaviour := s.stall, s.config, s.behaviour
		s.mu.Unlock()
		s.wg.Go(func() {
			defer func() {
				s.mu.Lock()
				s.open--
				s.mu.Unlock()
			}()
			if stall {
				for {
					if _, err := raw.Read(make([]byte, 256)); err != nil {
						return
					}
				}
			}
			s.serve(raw, config, behaviour)
		})
	}
}

// behaviour is what a connection does, read when it arrived.
type behaviour struct {
	// maxSessions refuses session channels beyond this many; zero allows any.
	maxSessions int
	// exec answers an exec request with output and an exit status, or runs
	// the interpreter after the output when shell is true. Nil interprets.
	exec func(command string) (output string, status int, shell bool)
	// run runs exec requests with /bin/sh on this machine, as a node would.
	run bool
}

// RunCommands makes later connections run their exec requests with /bin/sh
// on this machine as the test's user, with the session's stdio: a local
// node that bootstrap can deploy the broker to. The command ends when its
// stdin closes, or with the server.
func (s *Server) RunCommands() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.behaviour = behaviour{run: true}
}

// Set changes how later connections behave. stall accepts TCP and never
// answers; maxSessions and exec are as in behaviour.
func (s *Server) Set(stall bool, maxSessions int, exec func(command string) (output string, status int, shell bool)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stall, s.behaviour = stall, behaviour{maxSessions: maxSessions, exec: exec}
}

func (s *Server) serve(raw net.Conn, config *ssh.ServerConfig, b behaviour) {
	conn, channels, requests, err := ssh.NewServerConn(raw, config)
	if err != nil {
		_ = raw.Close()
		return
	}
	defer func() { _ = conn.Close() }()
	s.wg.Go(func() {
		for r := range requests {
			if r.WantReply {
				_ = r.Reply(r.Type == "keepalive@openssh.com", nil)
			}
		}
	})
	sessions := 0
	for nc := range channels {
		if nc.ChannelType() != "session" {
			_ = nc.Reject(ssh.UnknownChannelType, "only sessions")
			continue
		}
		sessions++
		if b.maxSessions > 0 && sessions > b.maxSessions {
			_ = nc.Reject(ssh.Prohibited, "too many sessions")
			continue
		}
		channel, reqs, err := nc.Accept()
		if err != nil {
			continue
		}
		if b.run {
			s.wg.Go(func() { s.runSession(conn, channel, reqs) })
			continue
		}
		s.wg.Go(func() { s.session(channel, reqs, b.exec) })
	}
}

// session serves one session channel.
func (s *Server) session(channel ssh.Channel, requests <-chan *ssh.Request, execFn func(string) (string, int, bool)) {
	defer func() { _ = channel.Close() }()
	started := make(chan string, 1)
	go func() {
		for r := range requests {
			ok, start, command := true, false, ""
			switch r.Type {
			case "pty-req":
				s.record(&s.sizes, ptySize(r.Payload))
			case "window-change":
				s.record(&s.sizes, windowSize(r.Payload))
			case "shell":
				start = true
			case "exec":
				var payload struct{ Command string }
				_ = ssh.Unmarshal(r.Payload, &payload)
				s.record(&s.commands, payload.Command)
				start, command = true, payload.Command
			case "env":
			default:
				ok = false
			}
			// Like sshd, answer a start before the program runs.
			if r.WantReply {
				_ = r.Reply(ok, nil)
			}
			if start {
				started <- command
			}
		}
	}()
	var command string
	select {
	case command = <-started:
	case <-time.After(10 * time.Second):
		return
	}
	if command != "" && execFn != nil {
		output, status, shell := execFn(command)
		_, _ = channel.Write([]byte(output))
		if !shell {
			exit(channel, status)
			return
		}
	}
	interpret(channel, func() string {
		sizes := s.Sizes()
		return sizes[len(sizes)-1]
	})
}

// runSession runs one exec request with /bin/sh. Closing the SSH connection
// kills it.
func (s *Server) runSession(conn ssh.Conn, channel ssh.Channel, requests <-chan *ssh.Request) {
	defer func() { _ = channel.Close() }()
	started := make(chan string, 1)
	go func() {
		for r := range requests {
			ok := r.Type == "exec" || r.Type == "env" || r.Type == "signal"
			if r.Type == "exec" {
				var payload struct{ Command string }
				_ = ssh.Unmarshal(r.Payload, &payload)
				s.record(&s.commands, payload.Command)
				started <- payload.Command
			}
			if r.WantReply {
				_ = r.Reply(ok, nil)
			}
		}
	}()
	var command string
	select {
	case command = <-started:
	case <-time.After(10 * time.Second):
		return
	}
	switch s.fateOf(command) {
	case FateFail:
		exit(channel, 1)
		return
	case FateHang:
		<-waitConn(conn)
		return
	case FateRun:
	}
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = channel, channel, channel.Stderr()
	cmd.WaitDelay = 5 * time.Second
	// Its own process group, so that a dropped connection ends what it started.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		exit(channel, 127)
		return
	}
	ended := make(chan struct{})
	go func() {
		select {
		case <-ended:
		case <-waitConn(conn):
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
	}()
	err := cmd.Wait()
	close(ended)
	status := 0
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		status = exitErr.ExitCode()
	} else if err != nil {
		status = 255
	}
	_ = channel.CloseWrite()
	exit(channel, status)
}

func waitConn(conn ssh.Conn) <-chan struct{} {
	done := make(chan struct{})
	go func() { _ = conn.Wait(); close(done) }()
	return done
}

func (s *Server) record(list *[]string, value string) {
	s.mu.Lock()
	*list = append(*list, value)
	s.mu.Unlock()
}

// interpret reads lines and answers them. "exit N" ends with status N,
// "signal NAME" ends with that signal, "size" prints the last terminal size
// the server received and anything else is echoed back as "echo: <line>".
func interpret(channel ssh.Channel, size func() string) {
	_, _ = channel.Write([]byte("ready\r\n"))
	lines := bufio.NewScanner(channel)
	lines.Split(scanLines)
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		switch {
		case strings.HasPrefix(line, "exit "):
			status, _ := strconv.Atoi(strings.TrimPrefix(line, "exit "))
			exit(channel, status)
			return
		case strings.HasPrefix(line, "signal "):
			_, _ = channel.SendRequest("exit-signal", false, ssh.Marshal(struct {
				Signal     string
				CoreDumped bool
				Message    string
				Lang       string
			}{Signal: strings.TrimPrefix(line, "signal ")}))
			return
		case line == "size":
			_, _ = channel.Write([]byte("size: " + size() + "\r\n"))
		default:
			_, _ = channel.Write([]byte("echo: " + line + "\r\n"))
		}
	}
}

func scanLines(data []byte, atEOF bool) (int, []byte, error) {
	for i, b := range data {
		if b == '\r' || b == '\n' {
			return i + 1, data[:i], nil
		}
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func exit(channel ssh.Channel, status int) {
	_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(status)}))
}

func ptySize(payload []byte) string {
	var p struct {
		Term          string
		Columns, Rows uint32
		Width, Height uint32
		Modes         string
	}
	_ = ssh.Unmarshal(payload, &p)
	return fmt.Sprintf("%dx%d", p.Rows, p.Columns)
}

func windowSize(payload []byte) string {
	if len(payload) < 8 {
		return ""
	}
	return fmt.Sprintf("%dx%d", binary.BigEndian.Uint32(payload[4:]), binary.BigEndian.Uint32(payload))
}

// PrivateDir is a temporary directory only the user can use, as SSH key and
// known_hosts files need.
func PrivateDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Key is a user key: its signer and an unencrypted OpenSSH private key file
// with mode 0600 in dir.
func Key(t *testing.T, dir string) (ssh.Signer, string) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(private, "")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "id_ed25519")
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	return signer, path
}

// EncryptedKey writes a passphrase-protected key file to dir.
func EncryptedKey(t *testing.T, dir string) (ssh.Signer, string) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKeyWithPassphrase(private, "", []byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "id_encrypted")
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	return signer, path
}
