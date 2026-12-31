package proxmox

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakePVE answers GET requests from answers, keyed by path and the first of
// the query parameters that select (type, typefilter, vmid, path, source): a
// path it has no answer for is a 403, as Proxmox VE answers a token without
// the right. It counts the requests of each key.
type fakePVE struct {
	mu      sync.Mutex
	answers map[string]any
	asked   map[string]int
}

func (f *fakePVE) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.URL.Path, "/api2/json")
	q := r.URL.Query()
	for _, name := range []string{"type", "typefilter", "vmid", "path", "source"} {
		if v := q.Get(name); v != "" {
			key += "?" + name + "=" + v
			break
		}
	}
	f.mu.Lock()
	f.asked[key]++
	answer, ok := f.answers[key]
	if key == "/cluster/resources" {
		// Without a type the list holds every type: the typed lists joined.
		answer, ok = f.resourcesOf("node", "storage", "vm")
	}
	f.mu.Unlock()
	if !ok {
		http.Error(w, "Permission check failed", http.StatusForbidden)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/tasks") {
		answer = taskList(answer, q)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": answer})
}

// taskList answers a node's task list as Proxmox VE does: the tasks that
// began between since and until, newest first, at most limit.
func taskList(answer any, q url.Values) any {
	tasks, ok := answer.([]map[string]any)
	if !ok {
		return answer
	}
	start := func(t map[string]any) int64 {
		switch v := t["starttime"].(type) {
		case int64:
			return v
		case int:
			return int64(v)
		}
		return 0
	}
	out := []map[string]any{}
	for _, t := range tasks {
		if since, err := strconv.ParseInt(q.Get("since"), 10, 64); err == nil && start(t) < since {
			continue
		}
		if until, err := strconv.ParseInt(q.Get("until"), 10, 64); err == nil && start(t) > until {
			continue
		}
		out = append(out, t)
	}
	sort.SliceStable(out, func(i, j int) bool { return start(out[i]) > start(out[j]) })
	if limit, err := strconv.Atoi(q.Get("limit")); err == nil && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// resourcesOf joins the typed /cluster/resources answers into the untyped one; the caller holds the lock.
func (f *fakePVE) resourcesOf(types ...string) (any, bool) {
	all := []map[string]any{}
	found := false
	for _, typ := range types {
		if list, ok := f.answers["/cluster/resources?type="+typ].([]map[string]any); ok {
			found = true
			all = append(all, list...)
		}
	}
	return all, found
}

func (f *fakePVE) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked[key]
}

// clock is a time a test moves.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) get() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

var testStart = time.Date(2026, 12, 28, 20, 0, 0, 0, time.UTC)

// fakeClient is a client of a fake cluster, at a time the test moves.
func fakeClient(t *testing.T, answers map[string]any) (*fakePVE, *Client, *clock) {
	t.Helper()
	f := &fakePVE{answers: answers, asked: map[string]int{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, clientOf(t, srv.URL), &clock{now: testStart}
}

func clientOf(t *testing.T, url string) *Client {
	t.Helper()
	c, err := NewClient(Cluster{ID: "c", URL: url, TokenID: "root@pam!t", TokenSecret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func setClock(c *Client, k *clock) *Client {
	c.SetClock(k.get)
	return c
}

// Proxmox VE gives each privilege of /access/permissions with its propagate
// flag, and leaves out a path where the token holds nothing: Sys.Audit on /
// without propagate does not show the tasks of others on a node.
func TestSeesNodeTasksAsksForTheNodesOwnPath(t *testing.T) {
	cases := []struct {
		name   string
		answer map[string]map[string]int
		want   bool
	}{
		{"auditor on / without propagate", map[string]map[string]int{"/nodes/n1": {}}, false},
		{"auditor on / with propagate", map[string]map[string]int{"/nodes/n1": {"Sys.Audit": 1}}, true},
		{"auditor on the node itself, not below it", map[string]map[string]int{"/nodes/n1": {"Sys.Audit": 0}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, c, _ := fakeClient(t, map[string]any{
				// The answer for the whole tree says Sys.Audit on /: it must not be read for a node.
				"/access/permissions":                map[string]map[string]int{"/": {"Sys.Audit": 0}},
				"/access/permissions?path=/nodes/n1": tc.answer,
			})
			got, err := c.SeesNodeTasks(context.Background(), "n1")
			if err != nil || got != tc.want {
				t.Fatalf("SeesNodeTasks = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

// VM.Audit on /vms that propagates does not show every guest: a NoAccess on a
// guest, or on its pool, is left out of the answer. The ACL tells.
func TestSeesAllGuestsReadsTheACL(t *testing.T) {
	roles := []map[string]string{{"roleid": "PVEAuditor", "privs": "Sys.Audit,VM.Audit"}, {"roleid": "NoAccess", "privs": ""}}
	cases := []struct {
		name  string
		perms map[string]map[string]int
		acl   any
		want  bool
	}{
		{"auditor everywhere", map[string]map[string]int{"/vms": {"VM.Audit": 1}, "/access": {"Sys.Audit": 1}},
			[]map[string]any{{"path": "/", "roleid": "PVEAuditor", "type": "token", "ugid": "root@pam!t"}}, true},
		{"NoAccess of the token on a guest", map[string]map[string]int{"/vms": {"VM.Audit": 1}, "/access": {"Sys.Audit": 1}},
			[]map[string]any{{"path": "/", "roleid": "PVEAuditor", "type": "token", "ugid": "root@pam!t"}, {"path": "/vms/105", "roleid": "NoAccess", "type": "token", "ugid": "root@pam!t"}}, false},
		{"NoAccess of its user on a guest", map[string]map[string]int{"/vms": {"VM.Audit": 1}, "/access": {"Sys.Audit": 1}},
			[]map[string]any{{"path": "/vms/105", "roleid": "NoAccess", "type": "user", "ugid": "root@pam"}}, false},
		{"NoAccess of a group on a pool", map[string]map[string]int{"/vms": {"VM.Audit": 1}, "/access": {"Sys.Audit": 1}},
			[]map[string]any{{"path": "/pool/web", "roleid": "NoAccess", "type": "group", "ugid": "tenants"}}, false},
		// A tenant's role on its pool takes nothing from this token.
		{"a role of another user on a pool", map[string]map[string]int{"/vms": {"VM.Audit": 1}, "/access": {"Sys.Audit": 1}},
			[]map[string]any{{"path": "/pool/web", "roleid": "NoAccess", "type": "user", "ugid": "tenant@pve"}, {"path": "/vms/105", "roleid": "NoAccess", "type": "token", "ugid": "tenant@pve!x"}}, true},
		{"VM.Audit on /vms without propagate", map[string]map[string]int{"/vms": {"VM.Audit": 0}, "/access": {"Sys.Audit": 1}},
			[]map[string]any{}, false},
		{"the ACL cannot be read", map[string]map[string]int{"/vms": {"VM.Audit": 1}}, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			answers := map[string]any{"/access/permissions": tc.perms, "/access/roles": roles}
			if tc.acl != nil {
				answers["/access/acl"] = tc.acl
			}
			_, c, _ := fakeClient(t, answers)
			got, err := c.SeesAllGuests(context.Background())
			if err != nil || got != tc.want {
				t.Fatalf("SeesAllGuests = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

// Proxmox VE's not-backed-up list counts a disabled job: the coverage comes
// from the enabled jobs.
func TestBackedUpCountsOnlyEnabledJobs(t *testing.T) {
	_, c, _ := fakeClient(t, map[string]any{
		"/cluster/backup":                          []map[string]any{{"id": "off", "enabled": 0}, {"id": "on", "enabled": 1}, {"id": "default"}},
		"/cluster/backup/off/included_volumes":     map[string]any{"children": []map[string]any{{"id": 100, "type": "qemu"}}},
		"/cluster/backup/on/included_volumes":      map[string]any{"children": []map[string]any{{"id": 101, "type": "qemu"}}},
		"/cluster/backup/default/included_volumes": map[string]any{"children": []map[string]any{{"id": 200, "type": "lxc"}}},
	})
	got, err := c.BackedUp(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got["qemu/100"] || !got["qemu/101"] || !got["lxc/200"] {
		t.Fatalf("backed up: %v", got)
	}
}

const startallUPID = "UPID:n1:00001234:00000001:65000100:startall::root@pam:"

func startallClient(t *testing.T, status string, log []string) *Client {
	t.Helper()
	lines := make([]map[string]any, len(log))
	for i, l := range log {
		lines[i] = map[string]any{"n": i + 1, "t": l}
	}
	_, c, _ := fakeClient(t, map[string]any{
		"/nodes/n1/tasks?typefilter=startall":      []map[string]any{{"upid": startallUPID, "type": "startall", "status": status, "starttime": 1000, "endtime": 1100}},
		"/nodes/n1/tasks/" + startallUPID + "/log": lines,
	})
	return c
}

// The log lines as pve-manager's startall prints them (PVE/API2/Nodes.pm:
// master with parallel workers, and PVE 8's sequential loop), and a startall
// that lost quorum: check_cfs_quorum() outside the eval ends the task, and the
// guests after it are never started.
func TestBootStartReadsTheStartallLog(t *testing.T) {
	cases := []struct {
		name    string
		status  string
		log     []string
		started []string
		failed  map[string]string
		stopped bool
	}{
		{"sequential with delay", "OK", []string{"Starting VM 100", "Waiting for 30 seconds (startup delay)", "Starting CT 200", "TASK OK"}, []string{"100", "200"}, nil, false},
		{"quorum wait and lock removal before", "OK", []string{"waiting for quorum ...", "got quorum", "removed left over backup lock from '100'!", "Starting VM 100", "TASK OK"}, []string{"100"}, nil, false},
		{"refused before its task", "OK", []string{"Starting VM 101", "VM 101 is locked (backup)", "Starting VM 102", "TASK OK"}, []string{"102"}, map[string]string{"101": "VM 101 is locked (backup)"}, false},
		{"parallel worker fails later", "OK", []string{"Starting VM 101", "Starting VM 102", "Starting VM 101 failed: command 'kvm' failed: exit code 1", "TASK OK"}, []string{"102"}, map[string]string{"101": "command 'kvm' failed: exit code 1"}, false},
		{"container fails", "OK", []string{"Starting CT 200", "Starting CT 200 failed: startup for container '200' failed", "TASK OK"}, nil, map[string]string{"200": "startup for container '200' failed"}, false},
		{"ended with warnings", "WARNINGS: 1", []string{"Starting VM 100", "TASK WARNINGS: 1"}, []string{"100"}, nil, false},
		{"aborted by lost quorum", "cluster not ready - no quorum?", []string{"Starting VM 100", "TASK ERROR: cluster not ready - no quorum?"}, []string{"100"}, nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := startallClient(t, tc.status, tc.log).BootStartOf(context.Background(), "n1", 1000)
			if err != nil || !got.Done {
				t.Fatalf("done=%v err=%v", got.Done, err)
			}
			for _, id := range tc.started {
				if !got.Started[id] {
					t.Errorf("%s not started: %+v", id, got)
				}
			}
			if len(got.Started) != len(tc.started) {
				t.Errorf("started %v, want %v", got.Started, tc.started)
			}
			for id, why := range tc.failed {
				if got.Failed[id] != why {
					t.Errorf("failed[%s]=%q want %q", id, got.Failed[id], why)
				}
			}
			if len(got.Failed) != len(tc.failed) {
				t.Errorf("failed %v, want %v", got.Failed, tc.failed)
			}
			if got.Stopped() != tc.stopped || got.Status != tc.status {
				t.Errorf("stopped=%v status=%q, want %v %q", got.Stopped(), got.Status, tc.stopped, tc.status)
			}
		})
	}
}

// A start that ended with warnings started the guest.
func TestStartedSinceCountsAStartWithWarnings(t *testing.T) {
	_, c, _ := fakeClient(t, map[string]any{
		"/nodes/n1/tasks?typefilter=qmstart": []map[string]any{{"upid": "u", "type": "qmstart", "id": "100", "status": "WARNINGS: 2", "starttime": 1200, "endtime": 1210}},
	})
	started, err := c.StartedSince(context.Background(), "n1", "qemu", "100", 1100)
	if err != nil || !started {
		t.Fatalf("started=%v err=%v", started, err)
	}
}

// A backup run that ended with warnings backed up its guests: it is a run that
// ended well, and a later one of its job supersedes a failed run.
func TestABackupWithWarningsEndedWell(t *testing.T) {
	end := testStart.Add(-time.Hour).Unix()
	failed, warned := vzdumpTask("n1", 1, end-86400, "job errors"), vzdumpTask("n1", 2, end, "WARNINGS: 1")
	job := "INFO: starting new backup job: vzdump --all 1 --storage nas"
	_, c, k := fakeClient(t, map[string]any{
		"/nodes/n1/tasks?typefilter=vzdump":                   []map[string]any{failed, warned},
		"/nodes/n1/tasks/" + failed["upid"].(string) + "/log": logOf(job, "INFO: Starting Backup of VM 100 (qemu)", "ERROR: Backup of VM 100 failed - no space left"),
		"/nodes/n1/tasks/" + warned["upid"].(string) + "/log": logOf(job, "INFO: Starting Backup of VM 100 (qemu)", "WARN: fs-freeze timed out", "INFO: Finished Backup of VM 100 (00:01:00)"),
	})
	setClock(c, k)
	h, err := c.Backups(context.Background(), []string{"n1"})
	if err != nil {
		t.Fatal(err)
	}
	if run := h.Runs[warned["upid"].(string)]; !run.OK || run.Warning != "fs-freeze timed out" {
		t.Fatalf("a run with warnings failed, or its first warning is not there: %+v", run)
	}
	if superseded, known := h.Superseded(h.Runs[failed["upid"].(string)]); !superseded || !known {
		t.Fatalf("superseded=%v known=%v", superseded, known)
	}
}

// The plugin's own time of a node that is offline is exact only when it saw
// the node online before; a node offline at its first sight went offline
// earlier, so its time is only a bound.
func TestOfflineSinceIsABoundAtFirstSight(t *testing.T) {
	_, c, k := fakeClient(t, map[string]any{})
	setClock(c, k)
	if _, exact := c.OfflineSince("n1", false); exact {
		t.Fatal("a node offline at the first sight has an exact time")
	}
	c.OfflineSince("n2", true)
	k.add(time.Minute)
	since, exact := c.OfflineSince("n2", false)
	if !exact || !since.Equal(k.get()) {
		t.Fatalf("since=%v exact=%v", since, exact)
	}
	k.add(time.Minute)
	if again, _ := c.OfflineSince("n2", false); !again.Equal(since) {
		t.Fatalf("the time moved: %v", again)
	}
}

// SMART: every node of a cluster of twelve is read within an hour of the first
// connect, no node more often than every six hours, and a reconnect (a new
// client) reads nothing again.
func TestDiskHealthReadsEveryNodeWithinAnHour(t *testing.T) {
	const nodes = 12
	answers := map[string]any{}
	for i := range nodes {
		answers[fmt.Sprintf("/nodes/n%d/disks/list", i)] = []map[string]any{{"devpath": "/dev/sda", "health": "PASSED"}}
	}
	f, c, k := fakeClient(t, answers)
	setClock(c, k)
	firstRead := map[int]time.Duration{}
	reads := map[int]int{}
	for step := time.Duration(0); step < 13*time.Hour; step += 10 * time.Second {
		if step == 3*time.Hour {
			// A reconnect: a new client of the same cluster.
			c = setClock(clientOf(t, c.base.Scheme+"://"+c.base.Host), k)
		}
		for i := range nodes {
			key := fmt.Sprintf("/nodes/n%d/disks/list", i)
			before := f.count(key)
			_, err := c.DiskHealth(context.Background(), fmt.Sprintf("n%d", i), nodes)
			if f.count(key) > before {
				reads[i]++
				if _, ok := firstRead[i]; !ok {
					firstRead[i] = step
				}
			}
			if err == nil && step < 10*time.Minute {
				t.Fatalf("node %d read in the first ten minutes", i)
			}
		}
		k.add(10 * time.Second)
	}
	for i := range nodes {
		if first, ok := firstRead[i]; !ok || first > time.Hour {
			t.Errorf("node %d first read after %v", i, first)
		}
		// 13 hours: the first read and two more at most.
		if reads[i] > 3 {
			t.Errorf("node %d read %d times in 13 hours", i, reads[i])
		}
	}
}

// vzdumpTask is a task of a node's vzdump list.
func vzdumpTask(node string, n int, end int64, status string) map[string]any {
	return map[string]any{
		"upid": fmt.Sprintf("UPID:%s:%08X:00000000:%08X:vzdump::root@pam:", node, n, end), "type": "vzdump", "id": "",
		"status": status, "starttime": end - 60, "endtime": end,
	}
}

func logOf(lines ...string) []map[string]any {
	out := make([]map[string]any, len(lines))
	for i, l := range lines {
		out[i] = map[string]any{"n": i + 1, "t": l}
	}
	return out
}

// What the backup history says of a guest is its last word only when nothing
// newer can be missing: a task list that was cut, a log that was cut, a log
// not read yet.
func TestBackupsAreNotWholeWhenCut(t *testing.T) {
	end := testStart.Add(-time.Hour).Unix()
	okLog := logOf("INFO: starting new backup job: vzdump --all 1 --storage nas", "INFO: Starting Backup of VM 100 (qemu)", "INFO: Finished Backup of VM 100 (00:01:00)")

	t.Run("a whole history", func(t *testing.T) {
		task := vzdumpTask("n1", 1, end, "OK")
		_, c, k := fakeClient(t, map[string]any{
			"/nodes/n1/tasks?typefilter=vzdump":                 []map[string]any{task},
			"/nodes/n1/tasks/" + task["upid"].(string) + "/log": okLog,
		})
		setClock(c, k)
		h, err := c.Backups(context.Background(), []string{"n1"})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, state := h.LastOf("100", 0); state != BackupFound {
			t.Fatalf("100: %v", state)
		}
		if _, _, state := h.LastOf("101", 0); state != BackupNone {
			t.Fatalf("101: %v", state)
		}
	})

	t.Run("a task list cut at its bound", func(t *testing.T) {
		tasks := make([]map[string]any, maxBackupTasks)
		answers := map[string]any{}
		for i := range tasks {
			tasks[i] = vzdumpTask("n1", i, end-int64(i)*60, "OK")
			answers["/nodes/n1/tasks/"+tasks[i]["upid"].(string)+"/log"] = okLog
		}
		answers["/nodes/n1/tasks?typefilter=vzdump"] = tasks
		_, c, k := fakeClient(t, answers)
		setClock(c, k)
		var h BackupHistory
		for range 60 {
			var err error
			if h, err = c.Backups(context.Background(), []string{"n1"}); err != nil {
				t.Fatal(err)
			}
			k.add(time.Minute)
		}
		// 101 may be in a run older than the list.
		if _, _, state := h.LastOf("101", 0); state != BackupUndecided {
			t.Fatalf("101: %v", state)
		}
		if _, _, state := h.LastOf("100", 0); state != BackupFound {
			t.Fatalf("100: %v", state)
		}
	})

	t.Run("a log cut at its bound", func(t *testing.T) {
		task := vzdumpTask("n1", 1, end, "job errors")
		long := make([]map[string]any, maxBackupLogLines)
		for i := range long {
			long[i] = map[string]any{"n": i + 1, "t": "INFO: status: 1% (1/100)"}
		}
		long[0] = map[string]any{"n": 1, "t": "INFO: Starting Backup of VM 100 (qemu)"}
		long[1] = map[string]any{"n": 2, "t": "INFO: Finished Backup of VM 100 (00:01:00)"}
		_, c, k := fakeClient(t, map[string]any{
			"/nodes/n1/tasks?typefilter=vzdump":                 []map[string]any{task},
			"/nodes/n1/tasks/" + task["upid"].(string) + "/log": long,
		})
		setClock(c, k)
		h, err := c.Backups(context.Background(), []string{"n1"})
		if err != nil {
			t.Fatal(err)
		}
		// 101 may have failed after the cut.
		if _, _, state := h.LastOf("101", 0); state != BackupUndecided {
			t.Fatalf("101: %v", state)
		}
		if !h.Runs[task["upid"].(string)].Cut {
			t.Fatal("the run is not marked cut")
		}
	})
}

// After a connect the logs and snapshots are read at a bounded rate: the
// backup logs of a big cluster take minutes, newest first, and what is read
// is told at once.
func TestBackupLogsAreReadAtABoundedRateNewestFirst(t *testing.T) {
	end := testStart.Add(-time.Hour).Unix()
	const runs = 45
	tasks := make([]map[string]any, runs)
	answers := map[string]any{}
	for i := range tasks {
		tasks[i] = vzdumpTask("n1", i, end-int64(i)*3600, "OK")
		answers["/nodes/n1/tasks/"+tasks[i]["upid"].(string)+"/log"] = logOf(fmt.Sprintf("INFO: Finished Backup of VM %d (00:01:00)", 100+i))
	}
	answers["/nodes/n1/tasks?typefilter=vzdump"] = tasks
	f, c, k := fakeClient(t, answers)
	setClock(c, k)
	logs := func() int {
		n := 0
		for _, task := range tasks {
			n += f.count("/nodes/n1/tasks/" + task["upid"].(string) + "/log")
		}
		return n
	}
	h, err := c.Backups(context.Background(), []string{"n1"})
	if err != nil {
		t.Fatal(err)
	}
	if got := logs(); got != BackupLogReadsPerMinute {
		t.Fatalf("first read: %d logs", got)
	}
	// The newest run is read first, and its guest is told.
	if _, _, state := h.LastOf("100", 0); state != BackupFound {
		t.Fatalf("100: %v", state)
	}
	for range 6 {
		k.add(10 * time.Second)
		if _, err := c.Backups(context.Background(), []string{"n1"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := logs(); got > 2*BackupLogReadsPerMinute {
		t.Fatalf("a minute read %d logs", got)
	}
	for range 30 {
		k.add(10 * time.Second)
		if h, err = c.Backups(context.Background(), []string{"n1"}); err != nil {
			t.Fatal(err)
		}
	}
	if logs() != runs || h.Open != 0 {
		t.Fatalf("after six minutes: %d logs, open %d", logs(), h.Open)
	}
}

func TestSnapshotsAreReadAtABoundedRate(t *testing.T) {
	answers := map[string]any{}
	for i := range 100 {
		answers[fmt.Sprintf("/nodes/n1/qemu/%d/snapshot", i)] = []map[string]any{{"name": "current"}}
	}
	f, c, k := fakeClient(t, answers)
	setClock(c, k)
	read := func() (n int) {
		for i := range 100 {
			if _, ok := c.GuestSnapshotList(context.Background(), GuestRef{ID: fmt.Sprintf("qemu/%d", i), Node: "n1"}, "d"); ok {
				n++
			}
		}
		return n
	}
	asked := func() (n int) {
		for i := range 100 {
			n += f.count(fmt.Sprintf("/nodes/n1/qemu/%d/snapshot", i))
		}
		return n
	}
	known := 0
	for range 6 {
		got := read()
		if got < known {
			t.Fatalf("known fell from %d to %d", known, got)
		}
		known = got
		k.add(10 * time.Second)
	}
	if got := asked(); got > 2*SnapshotReadsPerMinute {
		t.Fatalf("a minute read %d snapshot lists", got)
	}
	if known < SnapshotReadsPerMinute {
		t.Fatalf("a minute knows %d guests", known)
	}
}

// The start at boot is the startall that began as the node booted. A person's
// later Start all runs are newer, and Proxmox VE gives the newest first: they
// must not push the boot's own task out, nor count as the start at boot.
func TestBootStartIsTheTaskOfTheBoot(t *testing.T) {
	const boot = int64(1_000_000)
	task := func(n int, start int64, status string) map[string]any {
		return map[string]any{"upid": fmt.Sprintf("UPID:n1:%08X:00000000:%08X:startall::root@pam:", n, start), "type": "startall",
			"status": status, "starttime": start, "endtime": start + 30}
	}
	bootTask := task(0, boot+40, "OK")
	answers := map[string]any{
		"/nodes/n1/tasks/" + bootTask["upid"].(string) + "/log": logOf("Starting VM 100", "TASK OK"),
	}
	tasks := []map[string]any{bootTask}
	for i := 1; i <= 5; i++ {
		later := task(i, boot+86400+int64(i)*60, "OK")
		tasks = append(tasks, later)
		answers["/nodes/n1/tasks/"+later["upid"].(string)+"/log"] = logOf("Starting VM 291", "Starting VM 291 failed: volume 'local:iso/gone.iso' does not exist", "TASK OK")
	}
	answers["/nodes/n1/tasks?typefilter=startall"] = tasks
	_, c, _ := fakeClient(t, answers)
	got, err := c.BootStartOf(context.Background(), "n1", boot)
	if err != nil || !got.Done || !got.Started["100"] || len(got.Failed) != 0 {
		t.Fatalf("start at boot: %+v, %v", got, err)
	}

	// The boot's task is gone from the node's index (weeks of tasks later):
	// a later Start all is not the start at boot, so it cannot be told.
	answers["/nodes/n1/tasks?typefilter=startall"] = tasks[1:]
	_, c, _ = fakeClient(t, answers)
	got, err = c.BootStartOf(context.Background(), "n1", boot)
	if err != nil || got.Done {
		t.Fatalf("a later Start all is taken for the start at boot: %+v, %v", got, err)
	}
}

// The boot time is on the node's clock, which its task times use, whatever
// the client's clock says; the start at boot may begin up to 30 minutes plus
// the node's startall-onboot-delay after it, and a token that cannot read
// that delay counts the longest one.
func TestBootStartOnTheNodesClockAndDelay(t *testing.T) {
	const uptime = 3 * 3600
	skew := 47 * time.Minute // the node's clock runs ahead of the client's
	nodeNow := testStart.Add(skew).Unix()
	boot := nodeNow - uptime
	task := func(start int64) map[string]any {
		return map[string]any{"upid": fmt.Sprintf("UPID:n1:00000001:00000000:%08X:startall::root@pam:", start), "type": "startall",
			"status": "OK", "starttime": start, "endtime": start + 30}
	}
	cases := []struct {
		name   string
		delay  any // nil: the token cannot read the node's configuration
		start  int64
		within bool
	}{
		{"without delay, late in the window", "0", boot + 1790, true},
		{"without delay, after the window", "0", boot + 1810, false},
		{"with delay", "250", boot + 1800 + 240, true},
		{"after the window of the delay", "250", boot + 1800 + 260, false},
		{"delay not readable: the longest", nil, boot + 1800 + 290, true},
		{"after the longest delay", nil, boot + 1800 + 310, false},
		{"before the boot by the age of the uptime", "0", boot - 60, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bootTask := task(tc.start)
			answers := map[string]any{
				"/nodes/n1/time":                                        map[string]any{"time": nodeNow, "localtime": nodeNow, "timezone": "UTC"},
				"/nodes/n1/tasks?typefilter=startall":                   []map[string]any{bootTask},
				"/nodes/n1/tasks/" + bootTask["upid"].(string) + "/log": logOf("Starting VM 100", "TASK OK"),
			}
			if tc.delay != nil {
				answers["/nodes/n1/config"] = map[string]any{"startall-onboot-delay": tc.delay}
			}
			f, c, k := fakeClient(t, answers)
			setClock(c, k)
			got, err := c.NodeBoot(context.Background(), "n1", uptime)
			if err != nil || got != boot {
				t.Fatalf("boot %d, %v; want %d on the node's clock", got, err, boot)
			}
			start, err := c.BootStartOf(context.Background(), "n1", got)
			if err != nil || start.Done != tc.within || start.Started["100"] != tc.within {
				t.Fatalf("start at boot found=%v (%+v, %v), want %v", start.Done, start, err, tc.within)
			}

			// The same boot a poll later, with a rounded uptime: no new read
			// of the node's clock, the same time.
			k.add(10 * time.Second)
			if again, err := c.NodeBoot(context.Background(), "n1", uptime+11); err != nil || again != boot || f.count("/nodes/n1/time") != 1 {
				t.Fatalf("same boot: %d, %v, %d reads of the time", again, err, f.count("/nodes/n1/time"))
			}
			// A new boot is read on the node's clock again.
			k.add(2 * time.Minute)
			f.mu.Lock()
			f.answers["/nodes/n1/time"] = map[string]any{"time": nodeNow + 130, "localtime": nodeNow + 130, "timezone": "UTC"}
			f.mu.Unlock()
			if again, err := c.NodeBoot(context.Background(), "n1", 30); err != nil || again != nodeNow+100 {
				t.Fatalf("new boot: %d, %v; want %d", again, err, nodeNow+100)
			}
		})
	}
}

// Two sources poll at once and the read of the first fails: the second, which
// waited for that read, has its error; a source that polls later reads again.
func TestASourceThatWaitedOnAFailedSharedReadHasItsError(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			time.Sleep(200 * time.Millisecond)
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer srv.Close()
	c := clientOf(t, srv.URL)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range 2 {
		wg.Go(func() {
			if i == 1 {
				time.Sleep(50 * time.Millisecond)
			}
			_, errs[i] = c.RecentClusterResources(context.Background(), ResourceTypeNode)
		})
	}
	wg.Wait()
	if errs[0] == nil || errs[1] == nil || calls.Load() != 1 {
		t.Fatalf("first %v, second %v, %d reads; want one read and its error for both", errs[0], errs[1], calls.Load())
	}
	if _, err := c.RecentClusterResources(context.Background(), ResourceTypeNode); err != nil || calls.Load() != 2 {
		t.Fatalf("a later source: %v after %d reads; want a new read, not the kept error", err, calls.Load())
	}
}

// A failed shared read of /cluster/resources is not kept: the next source
// that polls reads it again.
func TestASharedReadThatFailedIsNotKept(t *testing.T) {
	f, c, k := fakeClient(t, map[string]any{})
	setClock(c, k)
	if _, err := c.RecentClusterResources(context.Background(), ResourceTypeNode); err == nil {
		t.Fatal("a refused read succeeded")
	}
	f.mu.Lock()
	f.answers["/cluster/resources?type=node"] = []map[string]any{{"id": "node/n1", "type": "node", "node": "n1", "status": "online"}}
	f.mu.Unlock()
	if all, err := c.RecentClusterResources(context.Background(), ResourceTypeNode); err != nil || len(all) != 1 {
		t.Fatalf("the read after a failure: %v, %v", all, err)
	}

}
