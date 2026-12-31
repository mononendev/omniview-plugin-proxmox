package proxmox

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The reads behind the plugin's checks. Each is cached for as long as what it
// reads can be old without a check saying something false, and a failed read
// is cached for a minute at most, so that a token without the right asks once
// a minute and not at every poll. A read that failed gives no value: the facts
// that depend on it are left out, and a check that reads them cannot tell.

// errorTTL bounds how long a failed read is remembered.
const errorTTL = time.Minute

// healthCache holds the reads of one client.
type healthCache struct {
	mu      sync.Mutex
	entries map[string]*cacheEntry
	// seen holds the nodes the client has seen, online or not.
	seen map[string]bool
	// offline is when the plugin first saw each node not online, and whether
	// it saw it online before.
	offline map[string]offlineSight
	// boots is the boot time of each node, kept while uptime agrees with it.
	boots      map[string]nodeBoot
	snapshots  map[string]snapshotRead
	backupRuns map[string]BackupRun
	// buckets bound the reads that a new client makes of everything once.
	buckets map[string]*bucket
	// locks is when the client first saw the lock of each guest.
	locks map[string]lockSight
	now   func() time.Time
}

type lockSight struct {
	lock string
	at   time.Time
}

// LockSeen is when the client first saw the guest hold lock, as it is now:
// a read of its tasks from before that cannot have seen the task that took it.
// The zero time for a guest without a lock.
func (c *Client) LockSeen(id, lock string) time.Time {
	now := c.health.clock()
	c.health.mu.Lock()
	defer c.health.mu.Unlock()
	if lock == "" {
		delete(c.health.locks, id)
		return time.Time{}
	}
	if c.health.locks == nil {
		c.health.locks = map[string]lockSight{}
	}
	sight, ok := c.health.locks[id]
	if !ok || sight.lock != lock {
		sight = lockSight{lock: lock, at: now}
		c.health.locks[id] = sight
	}
	return sight.at
}

type offlineSight struct {
	at    time.Time
	after bool
}

// Reads a minute, at most, of what a new client reads of everything once.
// A bucket starts full: the first minute reads that many at once.
const (
	SnapshotReadsPerMinute  = 20
	BackupLogReadsPerMinute = 10
)

type bucket struct {
	tokens float64
	at     time.Time
}

// take spends one read of the kind when one is left. A kind gets perMinute
// reads a minute, spread over the minute.
func (h *healthCache) take(kind string, perMinute int) bool {
	now := h.clock()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.buckets == nil {
		h.buckets = map[string]*bucket{}
	}
	b, ok := h.buckets[kind]
	if !ok {
		b = &bucket{tokens: float64(perMinute), at: now}
		h.buckets[kind] = b
	}
	if elapsed := now.Sub(b.at); elapsed > 0 {
		b.tokens = min(float64(perMinute), b.tokens+elapsed.Minutes()*float64(perMinute))
		b.at = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

type cacheEntry struct {
	// lock is held by the one read of the key; a caller whose context ends
	// stops waiting for it.
	lock  chan struct{}
	at    time.Time
	ttl   time.Duration
	value any
	err   error
}

// Now is the time of the client's checks: the clock that SetClock gave, or the
// system's.
func (c *Client) Now() time.Time {
	if c == nil {
		return time.Now()
	}
	return c.health.clock()
}

// SetClock makes the reads of the checks see the time that now gives: a test
// replays recorded answers at the time they were recorded.
func (c *Client) SetClock(now func() time.Time) {
	c.health.mu.Lock()
	defer c.health.mu.Unlock()
	c.health.now = now
}

func (h *healthCache) clock() time.Time {
	h.mu.Lock()
	now := h.now
	h.mu.Unlock()
	if now != nil {
		return now()
	}
	return time.Now()
}

func (h *healthCache) entry(key string) *cacheEntry {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.entries == nil {
		h.entries = map[string]*cacheEntry{}
	}
	e, ok := h.entries[key]
	if !ok {
		e = &cacheEntry{lock: make(chan struct{}, 1)}
		h.entries[key] = e
	}
	return e
}

// acquire takes the entry's lock, or gives up when ctx ends.
func (e *cacheEntry) acquire(ctx context.Context) error {
	select {
	case e.lock <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *cacheEntry) release() { <-e.lock }

// cached returns the value of key, reading it when it is older than ttl. One
// read of a key runs at a time: sources that poll at once share it.
func cached[T any](ctx context.Context, c *Client, key string, ttl time.Duration, read func(context.Context) (T, error)) (T, error) {
	return cachedAfter(ctx, c, key, ttl, time.Time{}, read)
}

// cachedAfter is cached, and reads again a value that was read before after:
// a read that cannot have seen what began then.
func cachedAfter[T any](ctx context.Context, c *Client, key string, ttl time.Duration, after time.Time, read func(context.Context) (T, error)) (T, error) {
	return cacheRead(ctx, c, key, ttl, after, true, read)
}

// cacheRead is cachedAfter; a failed read is kept for errorTTL at most when
// keepErr, else not at all: the next caller, also one that waited for the
// read, reads itself.
func cacheRead[T any](ctx context.Context, c *Client, key string, ttl time.Duration, after time.Time, keepErr bool, read func(context.Context) (T, error)) (T, error) {
	e := c.health.entry(key)
	if err := e.acquire(ctx); err != nil {
		var zero T
		return zero, err
	}
	defer e.release()
	now := c.health.clock()
	if !e.at.IsZero() && now.Sub(e.at) < e.ttl && !e.at.Before(after) {
		if e.err != nil {
			var zero T
			return zero, e.err
		}
		return e.value.(T), nil
	}
	value, err := read(ctx)
	if err != nil && (ctx.Err() != nil || !keepErr) {
		// A read that was called off says nothing of the cluster; a failure
		// that is not kept leaves the entry as it was.
		return value, err
	}
	e.at, e.value, e.err, e.ttl = now, value, err, ttl
	if err != nil {
		e.ttl = min(ttl, errorTTL)
	}
	return value, err
}

// RecentClusterResources is ClusterResources of one type from the one read of
// the whole list that the readers of a moment share: a poll round (WithRound)
// shares what began no earlier than shareWindow before the round, any other
// caller what is running or began no earlier than shareWindow before it. One
// request serves the nodes, storages and guests that the sources of a round
// list. A write drops the read, and a read that began before it is not used
// after it. A failed read is not kept: only those that waited for it share
// its error.
func (c *Client) RecentClusterResources(ctx context.Context, typ ResourceType) ([]ClusterResource, error) {
	now := c.health.clock()
	ref, ok := roundStart(ctx)
	if !ok {
		ref = now
	}
	all, err := c.shared.resources.do(ctx, "all", now, ref, func(ctx context.Context) ([]ClusterResource, error) {
		return c.fetchResources(ctx, "")
	})
	if err != nil {
		return nil, err
	}
	return resourcesOfType(all, typ), nil
}

// resourcesOfType keeps the entries that GET /cluster/resources?type=typ lists.
func resourcesOfType(all []ClusterResource, typ ResourceType) []ClusterResource {
	out := make([]ClusterResource, 0, len(all))
	for _, e := range all {
		if typ == ResourceTypeVM && (e.Type == "qemu" || e.Type == "lxc") || string(typ) == e.Type {
			out = append(out, e)
		}
	}
	return out
}

// Permissions are the privileges of the token by ACL path, as
// GET /access/permissions gives them: each privilege with its propagate flag,
// 1 when it holds on the paths below as well. Proxmox VE computes a fixed set
// of paths (/, /access, /nodes, /storage, /vms and a few more) and the paths of
// its ACLs, and leaves out a path where the token holds nothing. A path that is
// not listed therefore says nothing: it may inherit, or a NoAccess may hold it.
type Permissions map[string]map[string]int

// holds says whether the answer gives priv on path itself.
func (p Permissions) holds(path, priv string) bool {
	_, ok := p[path][priv]
	return ok
}

// propagates says whether the answer gives priv on path and on every path
// below it that no ACL of its own changes.
func (p Permissions) propagates(path, priv string) bool {
	flag, ok := p[path][priv]
	return ok && flag == 1
}

// SeesNodeTasks says whether the token sees every task of a node, not only its
// own: Sys.Audit on the node's own path, which it asks Proxmox VE for
// (GET /access/permissions?path=/nodes/{node}).
func (c *Client) SeesNodeTasks(ctx context.Context, node string) (bool, error) {
	path := "/nodes/" + node
	return cached(ctx, c, "permissions"+path, 10*time.Minute, func(ctx context.Context) (bool, error) {
		var p Permissions
		if err := c.get(ctx, "/access/permissions", url.Values{"path": {path}}, &p); err != nil {
			return false, err
		}
		return p.holds(path, "Sys.Audit"), nil
	})
}

// SeesAllGuests says whether the token sees every guest, so that a list that
// Proxmox VE filters by VM.Audit is whole. The answer of /access/permissions
// cannot show a guest path that takes the right away (it leaves such a path
// out), so the token must also read the whole ACL (Sys.Audit on /access) and
// no ACL of a guest path or a pool (whose ACL holds for its guests) may give
// the token, its user or a group a role without VM.Audit: then VM.Audit that
// propagates from /vms holds on every guest.
func (c *Client) SeesAllGuests(ctx context.Context) (bool, error) {
	return cached(ctx, c, "all-guests", 10*time.Minute, func(ctx context.Context) (bool, error) {
		var p Permissions
		if err := c.get(ctx, "/access/permissions", nil, &p); err != nil {
			return false, err
		}
		if !p.propagates("/vms", "VM.Audit") || !p.holds("/access", "Sys.Audit") {
			return false, nil
		}
		var acl []struct {
			Path   string `json:"path"`
			RoleID string `json:"roleid"`
			Type   string `json:"type"`
			UGID   string `json:"ugid"`
		}
		if err := c.get(ctx, "/access/acl", nil, &acl); err != nil {
			return false, err
		}
		var roles []struct {
			RoleID string `json:"roleid"`
			Privs  string `json:"privs"`
		}
		if err := c.get(ctx, "/access/roles", nil, &roles); err != nil {
			return false, err
		}
		audits := map[string]bool{}
		for _, r := range roles {
			audits[r.RoleID] = slices.Contains(strings.Split(r.Privs, ","), "VM.Audit")
		}
		user, _, _ := strings.Cut(c.tokenID, "!")
		for _, a := range acl {
			// Only an ACL of the token, of its user or of a group (any may be
			// one of the user's) can take the right away.
			applies := a.Type == "group" || a.Type == "token" && a.UGID == c.tokenID || a.Type == "user" && a.UGID == user
			if applies && (strings.HasPrefix(a.Path, "/vms/") || strings.HasPrefix(a.Path, "/pool/")) && !audits[a.RoleID] {
				return false, nil
			}
		}
		return true, nil
	})
}

// Quorum is what GET /cluster/status says of the cluster as a whole.
type Quorum struct {
	// ClusterID is Proxmox VE's random identifier of the cluster, or of a
	// standalone node; empty before Proxmox VE 9.
	ClusterID string
	// Quorate is false when the node that answered has no quorum. A
	// standalone node always has it.
	Quorate bool
	// Local is the node that answered the request.
	Local string
}

// ClusterQuorum reads /cluster/status, which needs Sys.Audit on /.
func (c *Client) ClusterQuorum(ctx context.Context) (Quorum, error) {
	return cached(ctx, c, "quorum", 30*time.Second, func(ctx context.Context) (Quorum, error) {
		var raw []struct {
			Type      string `json:"type"`
			Name      string `json:"name"`
			Local     int    `json:"local"`
			Quorate   *int   `json:"quorate"`
			ClusterID string `json:"cluster-id"`
		}
		if err := c.get(ctx, "/cluster/status", nil, &raw); err != nil {
			return Quorum{}, err
		}
		q := Quorum{Quorate: true}
		for _, e := range raw {
			switch e.Type {
			case "cluster":
				q.Quorate = e.Quorate != nil && *e.Quorate == 1
				if e.ClusterID != "" {
					q.ClusterID = e.ClusterID
				}
			case "node":
				if e.Local == 1 {
					q.Local = e.Name
				}
				if q.ClusterID == "" && e.ClusterID != "" {
					q.ClusterID = e.ClusterID
				}
			}
		}
		return q, nil
	})
}

// LRMReports is the time of the last report of the HA local resource manager
// of each node (GET /cluster/ha/status/current, Sys.Audit on /). The LRM
// writes one every few seconds, also when HA manages nothing.
func (c *Client) LRMReports(ctx context.Context) (map[string]int64, error) {
	return cached(ctx, c, "lrm", 30*time.Second, func(ctx context.Context) (map[string]int64, error) {
		var raw []struct {
			Type      string `json:"type"`
			Node      string `json:"node"`
			Timestamp int64  `json:"timestamp"`
		}
		if err := c.get(ctx, "/cluster/ha/status/current", nil, &raw); err != nil {
			return nil, err
		}
		out := map[string]int64{}
		for _, e := range raw {
			if e.Type == "lrm" && e.Node != "" && e.Timestamp > 0 {
				out[e.Node] = e.Timestamp
			}
		}
		return out, nil
	})
}

// BackedUp is the set of guests (qemu/100, lxc/200) that an enabled backup job
// includes: GET /cluster/backup, and GET /cluster/backup/{id}/included_volumes
// of each enabled job (Sys.Audit on /). Proxmox VE's own not-backed-up list
// counts a disabled job too.
func (c *Client) BackedUp(ctx context.Context) (map[string]bool, error) {
	return cached(ctx, c, "backed-up", 10*time.Minute, func(ctx context.Context) (map[string]bool, error) {
		var jobs []struct {
			ID      string          `json:"id"`
			Enabled json.RawMessage `json:"enabled"`
		}
		if err := c.get(ctx, "/cluster/backup", nil, &jobs); err != nil {
			return nil, err
		}
		out := map[string]bool{}
		for _, job := range jobs {
			// Left out, a job is enabled.
			if enabled := strings.Trim(string(job.Enabled), `"`); enabled == "0" || enabled == "false" {
				continue
			}
			var included struct {
				Children []struct {
					ID   json.Number `json:"id"`
					Type string      `json:"type"`
				} `json:"children"`
			}
			if err := c.get(ctx, "/cluster/backup/"+url.PathEscape(job.ID)+"/included_volumes", nil, &included); err != nil {
				return nil, err
			}
			for _, g := range included.Children {
				out[g.Type+"/"+g.ID.String()] = true
			}
		}
		return out, nil
	})
}

// StorageDefinition is one entry of the cluster's storage configuration.
type StorageDefinition struct {
	Storage  string `json:"storage"`
	Type     string `json:"type"`
	VGName   string `json:"vgname"`
	ThinPool string `json:"thinpool"`
	// Pool is the Ceph pool of an rbd storage, "" for the default (rbd).
	Pool string `json:"pool"`
	// MonHost names the monitors of an external Ceph cluster; "" for the
	// cluster's own Ceph.
	MonHost string `json:"monhost"`
}

// StorageDefinitions reads GET /storage, filtered by Datastore.Audit.
func (c *Client) StorageDefinitions(ctx context.Context) (map[string]StorageDefinition, error) {
	return cached(ctx, c, "storage-config", 10*time.Minute, func(ctx context.Context) (map[string]StorageDefinition, error) {
		var raw []StorageDefinition
		if err := c.get(ctx, "/storage", nil, &raw); err != nil {
			return nil, err
		}
		out := make(map[string]StorageDefinition, len(raw))
		for _, d := range raw {
			out[d.Storage] = d
		}
		return out, nil
	})
}

// ThinPool is one LVM thin pool of a node.
type ThinPool struct {
	LV           string `json:"lv"`
	VG           string `json:"vg"`
	MetadataSize int64  `json:"metadata_size"`
	MetadataUsed int64  `json:"metadata_used"`
}

// ThinPools reads GET /nodes/{node}/disks/lvmthin (Sys.Audit on the node).
func (c *Client) ThinPools(ctx context.Context, node string) ([]ThinPool, error) {
	return cached(ctx, c, "lvmthin/"+node, 5*time.Minute, func(ctx context.Context) ([]ThinPool, error) {
		var raw []ThinPool
		err := c.get(ctx, "/nodes/"+url.PathEscape(node)+"/disks/lvmthin", nil, &raw)
		return raw, err
	})
}

// ZFSPool is one ZFS pool of a node and its health (ONLINE, DEGRADED…).
type ZFSPool struct {
	Name   string `json:"name"`
	Health string `json:"health"`
}

// ZFSPools reads GET /nodes/{node}/disks/zfs (Sys.Audit on the node). It runs
// `zpool list` on the node.
func (c *Client) ZFSPools(ctx context.Context, node string) ([]ZFSPool, error) {
	return cached(ctx, c, "zfs/"+node, 5*time.Minute, func(ctx context.Context) ([]ZFSPool, error) {
		var raw []ZFSPool
		err := c.get(ctx, "/nodes/"+url.PathEscape(node)+"/disks/zfs", nil, &raw)
		return raw, err
	})
}

// Certificate is one certificate file of a node and when it ends.
type Certificate struct {
	File     string `json:"filename"`
	NotAfter int64  `json:"notafter"`
}

// Certificates reads GET /nodes/{node}/certificates/info (Sys.Audit on the node).
func (c *Client) Certificates(ctx context.Context, node string) ([]Certificate, error) {
	return cached(ctx, c, "certificates/"+node, time.Hour, func(ctx context.Context) ([]Certificate, error) {
		var raw []Certificate
		err := c.get(ctx, "/nodes/"+url.PathEscape(node)+"/certificates/info", nil, &raw)
		return raw, err
	})
}

// Disk is one disk of a node and its SMART health: PASSED or OK when SMART
// says it is good, FAILED when it says it is failing, UNKNOWN when the disk
// has none (a virtual disk) or smartctl could not tell.
type Disk struct {
	Path   string `json:"devpath"`
	Health string `json:"health"`
}

// Bounds of the SMART reads: GET /nodes/{node}/disks/list runs smartctl on
// every disk of the node, which can wake a disk that sleeps. A node is read at
// most every diskReadEvery. The first diskReadWait of a cluster reads nothing,
// and then the nodes are read one at a time, spaced so that every node is read
// within diskRound: some 60 minutes after the plugin first connects.
const (
	diskReadEvery   = 6 * time.Hour
	diskReadWait    = 10 * time.Minute
	diskRound       = 50 * time.Minute
	diskSpacingMin  = 30 * time.Second
	diskSpacingMost = 10 * time.Minute
)

// errNotRead is the answer for a read the schedule has not made yet.
var errNotRead = errors.New("not read yet")

// diskReads are the SMART reads of the process, by cluster: a reconnect makes
// a new client and must not read again what was read.
var diskReads = struct {
	mu       sync.Mutex
	clusters map[string]*clusterDisks
}{clusters: map[string]*clusterDisks{}}

type clusterDisks struct {
	mu      sync.Mutex
	first   time.Time
	lastAny time.Time
	nodes   map[string]diskRead
}

type diskRead struct {
	at    time.Time
	disks []Disk
	err   error
}

func (c *Client) clusterDisks() *clusterDisks {
	key := c.ClusterID + " " + c.base.String()
	diskReads.mu.Lock()
	defer diskReads.mu.Unlock()
	d, ok := diskReads.clusters[key]
	if !ok {
		d = &clusterDisks{nodes: map[string]diskRead{}}
		diskReads.clusters[key] = d
	}
	return d
}

// diskSpacing is the time between two SMART reads in a cluster of nodes nodes.
func diskSpacing(nodes int) time.Duration {
	return min(max(diskRound/time.Duration(max(nodes, 1)), diskSpacingMin), diskSpacingMost)
}

// DiskHealth gives the SMART health of the disks of a node from the last read,
// on the schedule above for a cluster of nodes online nodes. A failed read is
// tried again after errorTTL, in its turn. Until a node was read it fails with
// an error.
func (c *Client) DiskHealth(ctx context.Context, node string, nodes int) ([]Disk, error) {
	d := c.clusterDisks()
	d.mu.Lock()
	defer d.mu.Unlock()
	now := c.health.clock()
	if d.first.IsZero() {
		d.first = now
	}
	read, known := d.nodes[node]
	every := diskReadEvery
	if known && read.err != nil {
		every = errorTTL
	}
	due := (!known || now.Sub(read.at) >= every) &&
		now.Sub(d.first) >= diskReadWait && (d.lastAny.IsZero() || now.Sub(d.lastAny) >= diskSpacing(nodes))
	if !due {
		if !known {
			return nil, errNotRead
		}
		// What was read stays until the next read: SMART changes slowly.
		return read.disks, read.err
	}
	var raw []Disk
	err := c.get(ctx, "/nodes/"+url.PathEscape(node)+"/disks/list", nil, &raw)
	if err != nil && ctx.Err() != nil {
		return nil, err
	}
	d.lastAny = now
	d.nodes[node] = diskRead{at: now, disks: raw, err: err}
	return raw, err
}

// ReplicationState is the state of one replication job.
type ReplicationState struct {
	ID        string `json:"id"`
	Guest     string `json:"guest"`
	FailCount int64  `json:"fail_count"`
	Error     string `json:"error"`
	LastSync  int64  `json:"last_sync"`
	LastTry   int64  `json:"last_try"`
}

// Replication gives the state of the replication jobs by guest VMID. It reads
// GET /cluster/replication, and only when jobs exist the state of each of the
// nodes (GET /nodes/{node}/replication, Sys.Audit on the node).
func (c *Client) Replication(ctx context.Context, nodes []string) (map[string][]ReplicationState, error) {
	jobs, err := cached(ctx, c, "replication-jobs", 5*time.Minute, func(ctx context.Context) ([]json.RawMessage, error) {
		var raw []json.RawMessage
		err := c.get(ctx, "/cluster/replication", nil, &raw)
		return raw, err
	})
	if err != nil {
		return nil, err
	}
	out := map[string][]ReplicationState{}
	if len(jobs) == 0 {
		return out, nil
	}
	for _, node := range nodes {
		states, err := cached(ctx, c, "replication/"+node, 5*time.Minute, func(ctx context.Context) ([]ReplicationState, error) {
			var raw []ReplicationState
			err := c.get(ctx, "/nodes/"+url.PathEscape(node)+"/replication", nil, &raw)
			return raw, err
		})
		if err != nil {
			return nil, err
		}
		for _, s := range states {
			out[s.Guest] = append(out[s.Guest], s)
		}
	}
	return out, nil
}

// nodeTask is one task of a node's task list.
type nodeTask struct {
	UPID      string `json:"upid"`
	Type      string `json:"type"`
	ID        string `json:"id"`
	Status    string `json:"status"`
	StartTime int64  `json:"starttime"`
	EndTime   int64  `json:"endtime"`
}

func (c *Client) nodeTasks(ctx context.Context, node string, query url.Values) ([]nodeTask, error) {
	var raw []nodeTask
	err := c.get(ctx, "/nodes/"+url.PathEscape(node)+"/tasks", query, &raw)
	return raw, err
}

// BootStart is what the start of the guests at a node's boot did: the
// startall task that pve-guests runs at every boot.
type BootStart struct {
	// Done is false while no startall task of this boot has ended.
	Done bool
	// End is when the startall task ended.
	End int64
	// Failed holds the reason of each guest whose start failed, by VMID.
	Failed map[string]string
	// Started holds the guests that were started, by VMID.
	Started map[string]bool
	// Status is how the startall task ended: OK, or the error that stopped it
	// before it reached the guests after the last one it logged.
	Status string
}

// Stopped says whether the startall task ended before it went through its
// list: a guest it names neither started nor failed was never asked.
func (b BootStart) Stopped() bool { return !TaskSucceeded(b.Status) }

// TaskSucceeded says whether a task's status says it did what it was asked:
// OK, or WARNINGS: n for one that did it and warned.
func TaskSucceeded(status string) bool {
	return status == "OK" || strings.HasPrefix(status, "WARNINGS")
}

var (
	startLine       = regexp.MustCompile(`^Starting (?:VM|CT) (\d+)$`)
	startFailedLine = regexp.MustCompile(`^Starting (?:VM|CT) (\d+) failed: (.*)$`)
)

// maxBootLogLines bounds the read of a startall log: two lines per guest.
const maxBootLogLines = 5000

// BootStartOf reads the startall task of the boot of node at boot (a Unix
// time) and its log. It needs Sys.Audit on the node to see the task.
func (c *Client) BootStartOf(ctx context.Context, node string, boot int64) (BootStart, error) {
	key := "startall/" + node + "/" + strconv.FormatInt(boot, 10)
	e := c.health.entry(key)
	if err := e.acquire(ctx); err != nil {
		return BootStart{}, err
	}
	defer e.release()
	now := c.health.clock()
	if !e.at.IsZero() && now.Sub(e.at) < e.ttl {
		if e.err != nil {
			return BootStart{}, e.err
		}
		return e.value.(BootStart), nil
	}
	value, err := c.readBootStart(ctx, node, boot)
	if err != nil && ctx.Err() != nil {
		return value, err
	}
	e.at, e.value, e.err = now, value, err
	switch {
	case err != nil:
		e.ttl = errorTTL
	case value.Done:
		// A task that ended does not change.
		e.ttl = 24 * time.Hour
	default:
		e.ttl = 2 * time.Minute
	}
	return value, err
}

// The start at boot is a startall task that began between bootStartBefore
// seconds before the boot time (the uptime is rounded and up to a poll old)
// and bootStartWithin seconds plus the node's startall-onboot-delay after it:
// pve-guests runs it once the node's services are up, and sleeps that delay
// before it (pve-startall-delay, its ExecStartPre).
const (
	bootStartBefore = 120
	bootStartWithin = 1800
	// maxOnbootDelay is the longest startall-onboot-delay that Proxmox VE
	// takes: the delay of a node whose configuration the token cannot read.
	maxOnbootDelay = 300
)

// onbootDelay is the startall-onboot-delay of the node, in seconds
// (GET /nodes/{node}/config, Sys.Audit on /). A token without the right
// gets the longest possible delay.
func (c *Client) onbootDelay(ctx context.Context, node string) (int64, error) {
	delay, err := cached(ctx, c, "onboot-delay/"+node, 10*time.Minute, func(ctx context.Context) (int64, error) {
		// Proxmox VE gives the delay as a string ("7"), and leaves it out
		// when it is not set.
		var config struct {
			Delay json.Number `json:"startall-onboot-delay"`
		}
		if err := c.get(ctx, "/nodes/"+url.PathEscape(node)+"/config", url.Values{"property": {"startall-onboot-delay"}}, &config); err != nil {
			return 0, err
		}
		if config.Delay == "" {
			return 0, nil
		}
		return config.Delay.Int64()
	})
	if IsForbidden(err) {
		return maxOnbootDelay, nil
	}
	return delay, err
}

func (c *Client) readBootStart(ctx context.Context, node string, boot int64) (BootStart, error) {
	delay, err := c.onbootDelay(ctx, node)
	if err != nil {
		return BootStart{}, err
	}
	until := boot + bootStartWithin + delay
	// Proxmox VE gives the newest tasks first: the list is bounded to the
	// minutes after the boot, so that a person's later Start all does not
	// push the boot's own task out of it.
	tasks, err := c.nodeTasks(ctx, node, url.Values{
		"typefilter": {"startall"}, "since": {strconv.FormatInt(boot-bootStartBefore, 10)},
		"until": {strconv.FormatInt(until, 10)}, "limit": {"50"}, "source": {"all"},
	})
	if err != nil {
		return BootStart{}, err
	}
	// The startall that pve-guests runs as the node boots: the first one that
	// began within minutes of the boot. One that a person ran later is not the
	// start at boot.
	var task *nodeTask
	for i := range tasks {
		t := &tasks[i]
		if t.StartTime < boot-bootStartBefore || t.StartTime > until {
			continue
		}
		if task == nil || t.StartTime < task.StartTime {
			task = t
		}
	}
	if task == nil || task.running() {
		return BootStart{}, nil
	}
	lines, err := c.TaskLog(ctx, node, task.UPID, 0, maxBootLogLines)
	if err != nil {
		return BootStart{}, err
	}
	out := BootStart{Done: true, End: task.EndTime, Failed: map[string]string{}, Started: map[string]bool{}, Status: task.Status}
	starting := ""
	for _, line := range lines {
		text := strings.TrimSpace(line.T)
		if m := startFailedLine.FindStringSubmatch(text); m != nil {
			out.Failed[m[1]] = m[2]
			delete(out.Started, m[1])
			starting = ""
			continue
		}
		if m := startLine.FindStringSubmatch(text); m != nil {
			starting = m[1]
			out.Started[starting] = true
			continue
		}
		if starting != "" && text != "" && !strings.HasPrefix(text, "Waiting for ") && !strings.HasPrefix(text, "TASK ") {
			// The start was refused before its task began: the line is why.
			out.Failed[starting] = text
			delete(out.Started, starting)
			starting = ""
		}
	}
	return out, nil
}

// StartedSince says whether the guest was started successfully on node after
// the Unix time after, by a task of its own (qmstart, vzstart).
func (c *Client) StartedSince(ctx context.Context, node, guestType, vmid string, after int64) (bool, error) {
	key := "started/" + node + "/" + vmid + "/" + strconv.FormatInt(after, 10)
	return cached(ctx, c, key, 5*time.Minute, func(ctx context.Context) (bool, error) {
		typ := map[string]string{"qemu": "qmstart", "lxc": "vzstart"}[guestType]
		tasks, err := c.nodeTasks(ctx, node, url.Values{
			"vmid": {vmid}, "typefilter": {typ}, "since": {strconv.FormatInt(after+1, 10)}, "limit": {"20"}, "source": {"archive"},
		})
		if err != nil {
			return false, err
		}
		return slices.ContainsFunc(tasks, func(t nodeTask) bool { return TaskSucceeded(t.Status) }), nil
	})
}

// ActiveTask is a task that runs on a node.
type ActiveTask struct {
	Type string
	// ID is what the task works on: mostly a VMID; empty for a backup job of
	// several guests.
	ID string
}

// running says whether a task of a node's list has not ended.
func (t nodeTask) running() bool { return t.EndTime == 0 || t.Status == "" || t.Status == "RUNNING" }

// NodeActiveTasks reads the tasks that run on a node (GET /nodes/{node}/tasks with
// source=active; Sys.Audit on the node to see those of others). It is read
// again after a minute, or when it was read before after: the time a lock was
// first seen, so that the task that took the lock is seen with it.
func (c *Client) NodeActiveTasks(ctx context.Context, node string, after time.Time) ([]ActiveTask, error) {
	return cachedAfter(ctx, c, "active/"+node, time.Minute, after, func(ctx context.Context) ([]ActiveTask, error) {
		tasks, err := c.nodeTasks(ctx, node, url.Values{"source": {"active"}, "limit": {"1000"}})
		if err != nil {
			return nil, err
		}
		out := []ActiveTask{}
		for _, t := range tasks {
			// The active list holds a task that ended until the node archives it.
			if t.EndTime == 0 && (t.Status == "" || t.Status == "RUNNING") {
				out = append(out, ActiveTask{Type: t.Type, ID: t.ID})
			}
		}
		return out, nil
	})
}

// LastTask is the newest task of a guest on a node.
type LastTask struct {
	// None is true when the node lists no task of the guest.
	None bool
	// Running is true while the newest task runs.
	Running bool
	// End is when the newest task ended.
	End int64
}

// GuestLastTask reads the newest task of a guest on its node (Sys.Audit on the
// node to see the tasks of others), again after two minutes or when it was read
// before after.
func (c *Client) GuestLastTask(ctx context.Context, node, vmid string, after time.Time) (LastTask, error) {
	return cachedAfter(ctx, c, "last-task/"+node+"/"+vmid, 2*time.Minute, after, func(ctx context.Context) (LastTask, error) {
		tasks, err := c.nodeTasks(ctx, node, url.Values{"vmid": {vmid}, "limit": {"1"}, "source": {"all"}})
		if err != nil {
			return LastTask{}, err
		}
		if len(tasks) == 0 {
			return LastTask{None: true}, nil
		}
		t := tasks[0]
		if t.running() {
			return LastTask{Running: true}, nil
		}
		return LastTask{End: t.EndTime}, nil
	})
}

// nodeBoot is a node's boot time on its own clock, and the same boot on the
// client's clock, by which a later uptime is told to be of that boot.
type nodeBoot struct {
	local, boot int64
}

// NodeBoot is the boot time of a node on its own clock, which its task times
// use: the node's time (GET /nodes/{node}/time, Sys.Audit on the node) less
// its uptime. It is read once a boot: a later uptime that agrees with the
// boot on the client's clock within two minutes keeps it, so that the time
// does not move with the rounding of the uptime.
func (c *Client) NodeBoot(ctx context.Context, node string, uptime int64) (int64, error) {
	local := c.health.clock().Unix() - uptime
	c.health.mu.Lock()
	kept, ok := c.health.boots[node]
	c.health.mu.Unlock()
	if ok && kept.local-local < 120 && local-kept.local < 120 {
		return kept.boot, nil
	}
	// The node's clock less the client's: sources that see a new boot at
	// once share the read.
	skew, err := cached(ctx, c, "clock-skew/"+node, time.Minute, func(ctx context.Context) (int64, error) {
		t, err := c.NodeTime(ctx, node)
		if err != nil {
			return 0, err
		}
		return t.Now.Unix() - c.health.clock().Unix(), nil
	})
	if err != nil {
		return 0, err
	}
	boot := local + skew
	c.health.mu.Lock()
	defer c.health.mu.Unlock()
	if c.health.boots == nil {
		c.health.boots = map[string]nodeBoot{}
	}
	c.health.boots[node] = nodeBoot{local: local, boot: boot}
	return boot, nil
}

// OfflineSince is when the client first saw the node not online, the zero time
// for a node that is online. exact is true when the client saw the node online
// before, so that the node went offline then (within a poll). A node that was
// not online when the client first saw it went offline before: the time is
// only a bound. The time is the client's own: a reconnect or a start of the
// plugin starts again.
func (c *Client) OfflineSince(node string, online bool) (since time.Time, exact bool) {
	now := c.health.clock()
	c.health.mu.Lock()
	defer c.health.mu.Unlock()
	if c.health.offline == nil {
		c.health.offline, c.health.seen = map[string]offlineSight{}, map[string]bool{}
	}
	seen := c.health.seen[node]
	c.health.seen[node] = true
	if online {
		delete(c.health.offline, node)
		return time.Time{}, false
	}
	sight, ok := c.health.offline[node]
	if !ok {
		sight = offlineSight{at: now, after: seen}
		c.health.offline[node] = sight
	}
	return sight.at, sight.after
}

// Snapshot is one snapshot of a guest and when it was taken.
type Snapshot struct {
	Name string
	Time int64
}

// snapshotRead is the last read of a guest's snapshots.
type snapshotRead struct {
	digest string
	at     time.Time
	raws   []json.RawMessage
}

// snapshotReadEvery is how often the snapshots of a guest whose configuration
// did not change are read again. A snapshot changes the configuration file,
// whose digest the guest's configuration read gives.
const snapshotReadEvery = 6 * time.Hour

// knownSnapshots is the last read of a guest's snapshots: same says that it
// was made at the configuration of digest, fresh that it was less than
// snapshotReadEvery ago as well.
func (c *Client) knownSnapshots(id, digest string) (raws []json.RawMessage, same, fresh bool) {
	c.health.mu.Lock()
	read, known := c.health.snapshots[id]
	c.health.mu.Unlock()
	same = known && digest != "" && read.digest == digest
	return read.raws, same, same && c.health.clock().Sub(read.at) < snapshotReadEvery
}

// readSnapshots reads a guest's snapshots and keeps them for its digest.
func (c *Client) readSnapshots(ctx context.Context, g GuestRef, digest string) ([]json.RawMessage, error) {
	now := c.health.clock()
	raws, err := c.GuestSnapshots(ctx, g)
	if err != nil || digest == "" {
		return raws, err
	}
	c.health.mu.Lock()
	if c.health.snapshots == nil {
		c.health.snapshots = map[string]snapshotRead{}
	}
	c.health.snapshots[g.ID] = snapshotRead{digest: digest, at: now, raws: raws}
	c.health.mu.Unlock()
	return raws, nil
}

// SnapshotsAt gives the snapshots of a guest (GET .../snapshot) as Proxmox VE
// answers them, read again only when the digest of its configuration changed
// or six hours later. With no digest it reads them.
func (c *Client) SnapshotsAt(ctx context.Context, g GuestRef, digest string) ([]json.RawMessage, error) {
	if raws, _, fresh := c.knownSnapshots(g.ID, digest); fresh {
		return raws, nil
	}
	return c.readSnapshots(ctx, g, digest)
}

// GuestSnapshotList gives the snapshots of a guest as SnapshotsAt does, while
// the client has reads left (SnapshotReadsPerMinute). ok is false when they
// were not read at that digest.
func (c *Client) GuestSnapshotList(ctx context.Context, g GuestRef, digest string) ([]Snapshot, bool) {
	raws, same, fresh := c.knownSnapshots(g.ID, digest)
	if !fresh && c.health.take("snapshots", SnapshotReadsPerMinute) {
		if read, err := c.readSnapshots(ctx, g, digest); err == nil {
			raws, same = read, true
		}
	}
	if !same {
		return nil, false
	}
	list := make([]Snapshot, 0, len(raws))
	for _, raw := range raws {
		var head struct {
			Name     string `json:"name"`
			SnapTime int64  `json:"snaptime"`
		}
		if json.Unmarshal(raw, &head) != nil || head.Name == "" || head.Name == "current" {
			continue
		}
		list = append(list, Snapshot{Name: head.Name, Time: head.SnapTime})
	}
	return list, true
}

// ForgetGuests drops what is kept of guests that are no longer listed.
func (c *Client) ForgetGuests(listed map[string]bool, guestType string) {
	c.health.mu.Lock()
	defer c.health.mu.Unlock()
	for id := range c.health.snapshots {
		if strings.HasPrefix(id, guestType+"/") && !listed[id] {
			delete(c.health.snapshots, id)
		}
	}
}
