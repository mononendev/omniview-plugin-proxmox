package proxmox

import (
	"context"
	"net/url"
	"regexp"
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
	Job     string
	End     int64
	OK      bool
	Status  string
	Storage string
	// Guests holds, by VMID, the guests the log names, and their result.
	Guests map[string]GuestBackup
	// Cut is true when the log was longer than was read.
	Cut bool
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
	// Runs are the backup tasks that ended, by UPID.
	Runs map[string]BackupRun
	// Whole is false while a log of a run is not read yet: what the runs say of
	// a guest may then be old.
	Whole bool
}

// LastOf is the newest run that names the guest, and its result there.
func (h BackupHistory) LastOf(vmid string) (BackupRun, GuestBackup, bool) {
	var last BackupRun
	var result GuestBackup
	found := false
	for _, run := range h.Runs {
		if r, ok := run.Guests[vmid]; ok && (!found || run.End > last.End) {
			last, result, found = run, r, true
		}
	}
	return last, result, found
}

// Superseded says whether a later run of the same job on the same node ended well.
func (h BackupHistory) Superseded(run BackupRun) bool {
	for _, other := range h.Runs {
		if other.Node == run.Node && other.Job == run.Job && other.End > run.End && other.OK {
			return true
		}
	}
	return false
}

// BackupLogReads bounds the backup logs read in one list.
type BackupLogReads struct{ Left int }

// Backups reads the backup tasks of the nodes of the last BackupWindow
// (GET /nodes/{node}/tasks, Sys.Audit on the node) and the log of each that
// ended. A log is read once: a task that ended does not change.
func (c *Client) Backups(ctx context.Context, nodes []string, reads *BackupLogReads) (BackupHistory, error) {
	out := BackupHistory{Runs: map[string]BackupRun{}, Whole: true}
	since := c.health.clock().Add(-BackupWindow).Unix()
	for _, node := range nodes {
		tasks, err := cached(ctx, c, "vzdump/"+node, 5*time.Minute, func(ctx context.Context) ([]nodeTask, error) {
			return c.nodeTasks(ctx, node, url.Values{
				"typefilter": {"vzdump"}, "since": {strconv.FormatInt(since, 10)}, "limit": {"500"}, "source": {"archive"},
			})
		})
		if err != nil {
			return BackupHistory{}, err
		}
		for _, t := range tasks {
			if t.EndTime == 0 {
				continue
			}
			c.health.mu.Lock()
			run, read := c.health.backupRuns[t.UPID]
			c.health.mu.Unlock()
			if !read {
				if reads.Left <= 0 {
					out.Whole = false
					continue
				}
				reads.Left--
				lines, err := c.TaskLog(ctx, node, t.UPID, 0, maxBackupLogLines)
				if err != nil {
					return BackupHistory{}, err
				}
				run = BackupRun{UPID: t.UPID, Node: node, ID: t.ID, End: t.EndTime, OK: t.Status == "OK", Status: t.Status,
					Cut: len(lines) >= maxBackupLogLines}
				parseBackupLog(&run, lines)
				c.health.mu.Lock()
				if c.health.backupRuns == nil {
					c.health.backupRuns = map[string]BackupRun{}
				}
				c.health.backupRuns[t.UPID] = run
				c.health.mu.Unlock()
			}
			out.Runs[t.UPID] = run
		}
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
