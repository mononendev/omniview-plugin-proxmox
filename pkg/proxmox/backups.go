package proxmox

import (
	"cmp"
	"context"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// BackupWindow is how far back the backup tasks of the nodes are read.
const BackupWindow = 8 * 24 * time.Hour

// maxBackupLogLines bounds the read of one backup log: a job of 500 guests
// writes some 20,000 lines.
const maxBackupLogLines = 50000

// BackupRun is one backup task (vzdump) and what its log says of each guest.
type BackupRun struct {
	UPID string
	Node string
	// ID is the task's ID: the VMID when the task backs up one guest, else
	// what Proxmox gives (often empty).
	ID string
	// Job tells the runs of one job from those of others: the command of the
	// job, or the task's ID when the log names none.
	Job string
	// Start and End are when the task began and ended, on its node's clock.
	Start   int64
	End     int64
	OK      bool
	Status  string
	Storage string
	// Guests holds, by VMID, the guests the log names, and their result.
	Guests map[string]GuestBackup
	// Cut is true when the log was longer than was read.
	Cut bool
	// Warning is the first warning the log gives (its WARN: lines), "" for none.
	Warning string
}

// GuestBackup is the result of one guest in a backup run.
type GuestBackup struct {
	OK     bool
	Reason string
}

var (
	backupJobLine     = regexp.MustCompile(`^INFO: starting new backup job: vzdump(.*)$`)
	backupStartLine   = regexp.MustCompile(`^INFO: Starting Backup of VM (\d+) `)
	backupFinishLine  = regexp.MustCompile(`^INFO: Finished Backup of VM (\d+) `)
	backupFailedLine  = regexp.MustCompile(`^ERROR: Backup of VM (\d+) failed - (.*)$`)
	backupWarnLine    = regexp.MustCompile(`^WARN: (.+)$`)
	backupStorageArg  = regexp.MustCompile(`(?:^|\s)--storage[ =](\S+)`)
	backupStorageText = regexp.MustCompile(`storage '([^']+)'`)
	singleVMID        = regexp.MustCompile(`^\d+$`)
)

// parseBackupLog reads a vzdump log into run.
func parseBackupLog(run *BackupRun, lines []TaskLogLine) {
	run.Guests = map[string]GuestBackup{}
	for _, line := range lines {
		text := strings.TrimSpace(line.T)
		switch {
		case backupJobLine.MatchString(text):
			args := strings.TrimSpace(backupJobLine.FindStringSubmatch(text)[1])
			run.Job = "vzdump " + strings.Join(strings.Fields(args), " ")
			if m := backupStorageArg.FindStringSubmatch(args); m != nil {
				run.Storage = m[1]
			}
		case backupStartLine.MatchString(text):
			id := backupStartLine.FindStringSubmatch(text)[1]
			if _, seen := run.Guests[id]; !seen {
				// Started and not finished: the job ended in it.
				run.Guests[id] = GuestBackup{Reason: "the backup did not finish"}
			}
		case backupFinishLine.MatchString(text):
			run.Guests[backupFinishLine.FindStringSubmatch(text)[1]] = GuestBackup{OK: true}
		case backupFailedLine.MatchString(text):
			m := backupFailedLine.FindStringSubmatch(text)
			run.Guests[m[1]] = GuestBackup{Reason: m[2]}
		case run.Warning == "" && backupWarnLine.MatchString(text):
			run.Warning = backupWarnLine.FindStringSubmatch(text)[1]
		}
	}
	if run.Job == "" {
		run.Job = "task " + run.ID
	}
	if run.Storage == "" {
		if m := backupStorageText.FindStringSubmatch(run.Status); m != nil {
			run.Storage = m[1]
		}
	}
	// A job that failed before it began names no guest: a task of one guest
	// still says which.
	if !run.OK && len(run.Guests) == 0 && singleVMID.MatchString(run.ID) {
		run.Guests[run.ID] = GuestBackup{Reason: run.Status}
	}
}

// BackupHistory is what the backup tasks of the last BackupWindow say.
type BackupHistory struct {
	// Runs are the backup tasks that ended and whose log was read, by UPID.
	Runs map[string]BackupRun
	// Open is the newest end of what is not known of the guests: a run whose
	// log is not read yet or was read in part, the edge of a node's list that
	// was cut, or every time (math.MaxInt64) when a node was not read. What a
	// run that ended after Open says of a guest is its last word.
	Open int64
	// unread is, by node, the newest end of a run whose log is not read yet
	// or was read in part.
	unread map[string]int64
}

// GuestBackupState is what the history can say of the last backup of a guest.
type GuestBackupState int

const (
	// BackupUndecided: a run that is not known may be the guest's last.
	BackupUndecided GuestBackupState = iota
	// BackupNone: no run of the window names the guest.
	BackupNone
	// BackupFound: the run is the guest's last.
	BackupFound
)

// LastOf is the newest run that names the guest, and its result there, when
// no run that is not known can be newer.
//
// A guest made at created (0: not known) is in no run that began before: a
// VMID is reused, and such a run backed up an earlier guest with it. What is
// not known of the runs that ended before then says nothing of the guest.
func (h BackupHistory) LastOf(vmid string, created int64) (BackupRun, GuestBackup, GuestBackupState) {
	var last BackupRun
	var result GuestBackup
	found := false
	for _, run := range h.Runs {
		if r, ok := run.Guests[vmid]; ok && run.Start >= created && (!found || run.End > last.End) {
			last, result, found = run, r, true
		}
	}
	switch {
	case found && last.End > h.Open:
		return last, result, BackupFound
	case !found && h.Open < max(created, 1):
		return last, result, BackupNone
	}
	return BackupRun{}, GuestBackup{}, BackupUndecided
}

// Superseded says whether a later run of the same job on the same node ended
// well; known is false while a later run of that node is not read.
func (h BackupHistory) Superseded(run BackupRun) (superseded, known bool) {
	for _, other := range h.Runs {
		if other.Node == run.Node && other.Job == run.Job && other.End > run.End && other.OK {
			return true, true
		}
	}
	return false, h.unread[run.Node] <= run.End
}

// leaveOpen marks the history as not known up to end.
func (h *BackupHistory) leaveOpen(node string, end int64) {
	h.Open = max(h.Open, end)
	h.unread[node] = max(h.unread[node], end)
}

// maxBackupTasks bounds the list of the backup tasks of one node.
const maxBackupTasks = 500

// Backups reads the backup tasks of the nodes of the last BackupWindow
// (GET /nodes/{node}/tasks, Sys.Audit on the node) and the log of each that
// ended, newest first, as many as the client has reads left
// (BackupLogReadsPerMinute). A log is read once: a task that ended does not
// change. What is not read yet leaves the history open (Open).
func (c *Client) Backups(ctx context.Context, nodes []string) (BackupHistory, error) {
	out := BackupHistory{Runs: map[string]BackupRun{}, unread: map[string]int64{}}
	since := c.health.clock().Add(-BackupWindow).Unix()
	type listed struct {
		node string
		task nodeTask
	}
	var ended []listed
	for _, node := range nodes {
		tasks, err := cached(ctx, c, "vzdump/"+node, 5*time.Minute, func(ctx context.Context) ([]nodeTask, error) {
			return c.nodeTasks(ctx, node, url.Values{
				"typefilter": {"vzdump"}, "since": {strconv.FormatInt(since, 10)},
				"limit": {strconv.Itoa(maxBackupTasks)}, "source": {"archive"},
			})
		})
		if err != nil {
			return BackupHistory{}, err
		}
		if len(tasks) >= maxBackupTasks {
			// The list is cut: what ended before its oldest task is not known.
			edge := int64(math.MaxInt64)
			for _, t := range tasks {
				if t.EndTime > 0 {
					edge = min(edge, t.EndTime)
				}
			}
			out.Open = max(out.Open, edge)
		}
		for _, t := range tasks {
			if t.EndTime > 0 {
				ended = append(ended, listed{node: node, task: t})
			}
		}
	}
	slices.SortFunc(ended, func(a, b listed) int { return cmp.Compare(b.task.EndTime, a.task.EndTime) })
	for _, e := range ended {
		t := e.task
		c.health.mu.Lock()
		run, read := c.health.backupRuns[t.UPID]
		c.health.mu.Unlock()
		if !read {
			if !c.health.take("backup-logs", BackupLogReadsPerMinute) {
				out.leaveOpen(e.node, t.EndTime)
				continue
			}
			lines, err := c.TaskLog(ctx, e.node, t.UPID, 0, maxBackupLogLines)
			if err != nil {
				return BackupHistory{}, err
			}
			run = BackupRun{UPID: t.UPID, Node: e.node, ID: t.ID, Start: t.StartTime, End: t.EndTime, OK: TaskSucceeded(t.Status), Status: t.Status,
				Cut: len(lines) >= maxBackupLogLines}
			parseBackupLog(&run, lines)
			c.health.mu.Lock()
			if c.health.backupRuns == nil {
				c.health.backupRuns = map[string]BackupRun{}
			}
			c.health.backupRuns[t.UPID] = run
			c.health.mu.Unlock()
		}
		if run.Cut {
			// The guests after the cut are not known.
			out.leaveOpen(e.node, t.EndTime)
		}
		out.Runs[t.UPID] = run
	}
	c.health.mu.Lock()
	for upid, run := range c.health.backupRuns {
		if run.End < since {
			delete(c.health.backupRuns, upid)
		}
	}
	c.health.mu.Unlock()
	return out, nil
}

// LeaveAllOpen marks a history that misses a node: any run may be newer.
func (h *BackupHistory) LeaveAllOpen() { h.Open = math.MaxInt64 }
