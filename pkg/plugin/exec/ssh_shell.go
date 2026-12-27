package exec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	sdkexec "github.com/omniviewdev/plugin-sdk/pkg/v1/exec"
	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/pkg/sshaccess"
	"github.com/omniviewdev/systems-broker/pkg/sshshell"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodeaccess"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// pctPath is the Proxmox VE container tool. The full path keeps an account's
// own PATH from choosing another program.
const pctPath = "/usr/sbin/pct"

const (
	// useTermproxy and useSSH name the other mode in error suggestions: a
	// failed shell never switches modes by itself.
	useTermproxy = "Or open the shell with Console (API) from the Shell menu."
	useSSH       = "Or open the shell with SSH from the Shell menu."
)

// managerFunc returns the SSH connections of a session's started
// connection. It never creates them: a connection that is not started, or
// was stopped, has none.
type managerFunc func(ctx *types.PluginContext) (*nodeaccess.Access, bool)

func connectionManager(ctx *types.PluginContext) (*nodeaccess.Access, bool) {
	if ctx == nil || ctx.Connection == nil {
		return nil, false
	}
	return nodeaccess.Lookup(ctx.Connection.ID)
}

// sshHandler opens a node's login shell, or `pct enter <vmid>` for a
// container, on a session channel of the node's shared SSH connection. Like
// shellHandler it returns at once and reports every failure on stopCh.
func sshHandler(managers managerFunc, clients clientFunc, resolve targetFunc) sdkexec.TTYHandlerFunc {
	return func(
		ctx *types.PluginContext,
		opts sdkexec.SessionOptions,
		tty *os.File,
		stopCh chan error,
		resize <-chan sdkexec.SessionResizeInput,
	) error {
		if ctx == nil || ctx.Context == nil {
			return errors.New("no session context")
		}
		s := &sshSession{tty: tty, stopCh: stopCh, logger: ctx.Logger, ctx: ctx.Context, done: make(chan struct{})}
		go s.watch(ctx.Context, resize)
		go s.run(ctx, opts, managers, clients, resolve)
		return nil
	}
}

// sshSession bridges a PTY and one SSH terminal session.
type sshSession struct {
	tty    *os.File
	stopCh chan error
	logger logging.Logger
	ctx    context.Context

	// mu guards shell (nil until started), size (the latest resize before
	// that) and the closing of done.
	mu    sync.Mutex
	shell *sshshell.Session
	size  *sdkexec.SessionResizeInput

	once sync.Once
	done chan struct{}
}

func (s *sshSession) log() logging.Logger {
	if s.logger != nil {
		return s.logger
	}
	return logging.Default().Named("proxmox.exec")
}

// run resolves the node, leases its connection, starts the shell and reports
// how it ended.
func (s *sshSession) run(ctx *types.PluginContext, opts sdkexec.SessionOptions, managers managerFunc, clients clientFunc, resolve targetFunc) {
	target, err := resolve(opts)
	if err != nil {
		s.log().Warnw(s.ctx, "shell target invalid", "mode", "ssh", "stage", "resolve", "outcome", "failure", "error_class", "invalid_resource")
		s.finish(shellError(err, "Invalid resource", err.Error(), "Open the shell from a Proxmox node or container.", false))
		return
	}
	m, ok := managers(ctx)
	if !ok {
		s.log().Warnw(s.ctx, "ssh shell without a started connection", "mode", "ssh", "outcome", "failure", "error_class", "not_started")
		s.finish(shellError(errors.New("connection not started"), "Connection not started",
			"The cluster's connection is not started, or it was stopped.", "Connect to the cluster, then open the shell again.", true))
		return
	}
	if !m.Configured() {
		s.finish(sshError(nodeaccess.NotConfigured(target.Node)))
		return
	}
	var command []string
	if target.GuestType != "" {
		command = []string{pctPath, "enter", strconv.Itoa(target.VMID)}
	}
	if target.Node == "" {
		// A referenced container: find the node it runs on now, refusing
		// another container that has its ID by now.
		client, cerr := clients(ctx)
		if cerr != nil {
			s.finish(shellError(classedError{cerr}, "Connection unavailable", classedError{cerr}.Error(),
				"Check the cluster entry in the connection's config file.", true))
			return
		}
		locateCtx, cancel := context.WithTimeout(s.ctx, setupTimeout)
		target.Node, err = locateGuest(locateCtx, client, opts.Reference)
		cancel()
		if err != nil {
			if s.ctx.Err() != nil {
				s.finish(nil)
				return
			}
			s.log().Warnw(s.ctx, "shell guest lookup failed", append([]any{"mode", "ssh", "stage", "locate"}, errFields(err)...)...)
			s.finish(classifyLocateError(err))
			return
		}
	}

	lease, err := m.Acquire(s.ctx, target.Node)
	if err != nil {
		if s.ctx.Err() != nil {
			s.finish(nil)
			return
		}
		s.log().Warnw(s.ctx, "ssh shell connect failed", "mode", "ssh", "stage", "connect", "outcome", "failure", "error_class", errorClass(err))
		s.finish(sshError(nodeaccessError(err)))
		return
	}
	defer lease.Release()

	rows, cols := uint16(sdkexec.InitialRows), uint16(sdkexec.InitialCols)
	s.mu.Lock()
	if s.size != nil {
		// The terminal starts at this size; attach sends only a later one.
		rows, cols, s.size = dimension(s.size.Rows), dimension(s.size.Cols), nil
	}
	s.mu.Unlock()
	out := &headWriter{w: s.tty}
	started := time.Now()
	shell, err := sshshell.Start(s.ctx, lease.Client(), &sshshell.Options{Stdin: s.tty, Output: out, Command: command, Rows: rows, Columns: cols})
	if err != nil {
		if s.ctx.Err() != nil {
			s.finish(nil)
			return
		}
		s.log().Warnw(s.ctx, "ssh shell start failed", "mode", "ssh", "stage", "start", "outcome", "failure", "error_class", startClass(err))
		s.finish(startError(err, lease, target.Node))
		return
	}
	if !s.attach(shell) {
		_ = shell.Close()
		return
	}
	s.log().Infow(s.ctx, "shell session started", "mode", "ssh", "kind", target.GuestType, "node", target.Node)
	exit, err := shell.Wait()
	s.finish(s.ended(exit, err, out, lease, target, m.User(target.Node), time.Since(started)))
}

// attach publishes shell and applies a resize that arrived while
// connecting. It reports false once the session has finished.
func (s *sshSession) attach(shell *sshshell.Session) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.done:
		return false
	default:
	}
	s.shell = shell
	if s.size != nil {
		s.resize(shell, *s.size)
	}
	return true
}

func (s *sshSession) resize(shell *sshshell.Session, r sdkexec.SessionResizeInput) {
	if err := shell.Resize(dimension(r.Rows), dimension(r.Cols)); err != nil {
		s.log().Debugw(s.ctx, "resize ssh terminal", "outcome", "failure")
	}
}

// dimension clamps a terminal size to what SSH carries.
func dimension(v int32) uint16 {
	return uint16(min(max(v, 1), math.MaxUint16))
}

// watch forwards resizes, remembering the latest until the shell starts, and
// ends the session when it is canceled.
func (s *sshSession) watch(ctx context.Context, resize <-chan sdkexec.SessionResizeInput) {
	for {
		select {
		case <-ctx.Done():
			s.finish(nil)
			return
		case <-s.done:
			return
		case r, ok := <-resize:
			if !ok {
				resize = nil
				continue
			}
			s.mu.Lock()
			shell := s.shell
			if shell == nil {
				s.size = &r
			}
			s.mu.Unlock()
			if shell != nil {
				s.resize(shell, r)
			}
		}
	}
}

// finish ends the session once: it closes the SSH session channel, never the
// node's connection, and reports err.
func (s *sshSession) finish(err error) {
	s.once.Do(func() {
		s.mu.Lock()
		close(s.done)
		shell := s.shell
		s.mu.Unlock()
		if shell != nil {
			_ = shell.Close()
		}
		s.stopCh <- err
	})
}

// ended explains how the shell ended. A normal exit is not an error: a
// non-zero status or a signal is printed into the terminal. A container
// whose `pct enter` failed at once gets the reason as an error.
func (s *sshSession) ended(exit sshshell.Exit, err error, out *headWriter, lease *sshaccess.Lease, target proxmox.TermTarget, user string, ran time.Duration) error {
	switch {
	case err == nil && exit.Signaled():
		s.note(fmt.Sprintf("[process ended by signal %s]", exit.Signal))
		return nil
	case err == nil && exit.Status == 0:
		return nil
	case err == nil:
		if target.GuestType != "" && ran < pctWindow {
			if failure := pctFailure(exit.Status, out.head(), target, user); failure != nil {
				return failure
			}
		}
		s.note(fmt.Sprintf("[process exited with status %d]", exit.Status))
		return nil
	case errors.Is(err, sshshell.ErrConnectionLost):
		return lostError(lease, target.Node)
	case errors.Is(err, sshshell.ErrNoExitStatus):
		s.note("[session ended without an exit status]")
		return nil
	default:
		// Closed by the session's end, its cancellation, or a failed write
		// to the PTY that the host closed.
		return nil
	}
}

// note writes one line into the terminal after the remote output.
func (s *sshSession) note(line string) {
	if _, err := s.tty.Write([]byte("\r\n" + line + "\r\n")); err != nil {
		s.log().Debugw(s.ctx, "pty write failed", "direction", "output", "error_class", "pty_closed")
	}
}

// pctWindow is how soon after the start `pct enter` must fail for its
// output to be read as pct's own failure. A shell that runs longer was used.
const pctWindow = 5 * time.Second

// The lines `pct enter` prints when it fails before the container's shell
// starts. A failure is classified only when every line of the output is one
// of these, for this container, so what a person ran in the container is
// never read as pct's failure.
var (
	pctMissing     = regexp.MustCompile(`(?i)^(?:.*` + regexp.QuoteMeta(pctPath) + `: (?:command )?not found|.*` + regexp.QuoteMeta(pctPath) + `: no such file or directory|.*no such file or directory: ` + regexp.QuoteMeta(pctPath) + `)$`)
	pctNotRunning  = regexp.MustCompile(`^CT (\d+) not running$`)
	pctNoConfig    = regexp.MustCompile(`^Configuration file 'nodes/[A-Za-z0-9-]+/lxc/(\d+)\.conf' does not exist$`)
	pctNoACL       = regexp.MustCompile(`^(?:ipcc_send_rec\[\d+\] failed: .+|Unable to load access control list: .+)$`)
	pctOutputLines = 8
)

// pctFailure explains a `pct enter` that failed before the container's
// shell started, from its exit status and its output, which is matched
// locally and never shown in the error. Anything else, a shell the person
// ended included, is not an error.
func pctFailure(status int, head []byte, target proxmox.TermTarget, user string) error {
	var lines []string
	for line := range strings.SplitSeq(string(head), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 || len(lines) > pctOutputLines {
		return nil
	}
	vmid := strconv.Itoa(target.VMID)
	every := func(match func(string) bool) bool {
		return !slices.ContainsFunc(lines, func(l string) bool { return !match(l) })
	}
	ofThisContainer := func(re *regexp.Regexp) func(string) bool {
		return func(l string) bool {
			m := re.FindStringSubmatch(l)
			return m != nil && m[1] == vmid
		}
	}
	cause := fmt.Errorf("pct enter exited with status %d", status)
	switch {
	case status == 127 && every(pctMissing.MatchString):
		return shellError(cause, "pct not found",
			"The node has no "+pctPath+", so it cannot enter the container. It is not a Proxmox VE node, or the account cannot run the program.",
			useTermproxy, false)
	case user != "root" && every(pctNoACL.MatchString):
		return shellError(cause, "Not allowed to enter the container",
			fmt.Sprintf("pct enter needs root on the node; the SSH account is %s.", user),
			"Set user: root for this node in the ssh section of clusters.yaml. "+useTermproxy, false)
	case every(ofThisContainer(pctNotRunning)):
		return shellError(cause, "Container not running", fmt.Sprintf("Container %d is not running.", target.VMID),
			"Start the container, then open the shell again.", true)
	case every(ofThisContainer(pctNoConfig)):
		return shellError(cause, "Container not on this node", fmt.Sprintf("Container %d is not on %s.", target.VMID, target.Node),
			"It may have moved. Refresh the list, then open the shell again.", true)
	}
	return nil
}

// lostWait bounds how long a shell whose connection went waits for the
// manager to say why: stopped, or lost.
const lostWait = 2 * time.Second

// lostError explains a session whose connection ended under it. The manager
// records why before it closes a connection it stops, and right after it
// sees one lost, so the session waits for that record.
func lostError(lease *sshaccess.Lease, node string) error {
	select {
	case <-lease.Ended():
	case <-time.After(lostWait):
	}
	cause := lease.Err()
	if errors.Is(cause, sshaccess.ErrClosed) {
		return shellError(cause, "Connection stopped", "The Omniview connection to this cluster was stopped, which ended the shell.",
			"Connect to the cluster again, then open the shell.", false)
	}
	var failure *sshaccess.Error
	if errors.As(cause, &failure) {
		return sshError(failure)
	}
	return shellError(sshshell.ErrConnectionLost, "Connection lost", "The SSH connection to "+node+" was lost.",
		"Open the shell again. "+useTermproxy, true)
}

// startError explains a session channel that did not start. A start on a
// connection that ended reads why it ended, whatever error the start saw:
// a closed connection makes the start fail with EOF or any other error.
func startError(err error, lease *sshaccess.Lease, node string) error {
	select {
	case <-lease.Ended():
		return lostError(lease, node)
	default:
	}
	var refused *ssh.OpenChannelError
	switch {
	case errors.As(err, &refused):
		return shellError(err, "Node refused another session",
			node+" refused to open another session on the SSH connection. Its sshd allows a limited number (MaxSessions, 10 by default).",
			"Close another shell on "+node+", then try again. "+useTermproxy, true)
	case errors.Is(err, sshshell.ErrOutcomeUnknown):
		return shellError(err, "Shell start interrupted",
			"The SSH connection was lost while the shell was starting; it may have started on "+node+".",
			"Open the shell again. "+useTermproxy, true)
	case errors.Is(err, sshshell.ErrConnectionLost) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		return lostError(lease, node)
	default:
		return shellError(err, "Terminal refused", node+" did not open a terminal for the session.",
			"Check that its sshd allows terminals (PermitTTY). "+useTermproxy, false)
	}
}

func startClass(err error) string {
	var refused *ssh.OpenChannelError
	switch {
	case errors.As(err, &refused):
		return "session_refused"
	case errors.Is(err, sshshell.ErrOutcomeUnknown):
		return "outcome_unknown"
	case errors.Is(err, sshshell.ErrConnectionLost):
		return "connection_lost"
	default:
		return "start_failed"
	}
}

// nodeaccessError is Acquire's error as an *sshaccess.Error, which every
// failure but a cancellation already is.
func nodeaccessError(err error) *sshaccess.Error {
	var failure *sshaccess.Error
	if errors.As(err, &failure) {
		return failure
	}
	return &sshaccess.Error{Class: sshaccess.ClassUnknownFailure, Title: "SSH connection failed", Message: "Connecting failed.", Retryable: true, Err: err}
}

// sshError is the ExecError of a node access failure, naming the API
// console as the alternative unless the connection itself stopped.
func sshError(e *sshaccess.Error) error {
	suggestion := e.Suggestion
	if e.Class != sshaccess.ClassClosed {
		suggestion = strings.TrimSpace(suggestion + " " + useTermproxy)
	}
	return shellError(e, e.Title, e.Message, suggestion, e.Retryable)
}

func errorClass(err error) string {
	var failure *sshaccess.Error
	if errors.As(err, &failure) {
		return string(failure.Class)
	}
	return "other"
}

// headWriter passes output on and keeps its first headBytes.
type headWriter struct {
	w     *os.File
	mu    sync.Mutex
	first []byte
}

func (h *headWriter) Write(p []byte) (int, error) {
	h.mu.Lock()
	if len(h.first) < headBytes {
		h.first = append(h.first, p[:min(len(p), headBytes-len(h.first))]...)
	}
	h.mu.Unlock()
	return h.w.Write(p)
}

func (h *headWriter) head() []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.first
}
