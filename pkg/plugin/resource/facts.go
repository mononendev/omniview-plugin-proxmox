package resource

import (
	"cmp"
	"context"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// The facts the plugin derives for its checks (checks/*.yaml). Each is what
// Proxmox VE says, read once and judged by the checks: a rule that is written
// here is not written again in a check. A fact whose read failed, or whose read
// the token's rights make partial, is left out, so that a check that reads it
// cannot tell, and never takes the gap for health.

// Names of the facts.
const (
	factNodeState       = "nodeState"
	factQuorum          = "quorum"
	factMemoryTotal     = "memoryTotal"
	factGuestMemory     = "guestMemory"
	factCertificates    = "certificates"
	factCertificateEnds = "certificateEnds"
	factZFSPools        = "zfsPools"
	factZFSHealth       = "zfsHealth"
	factSMARTDisks      = "smartDisks"
	factSMARTHealth     = "smartHealth"

	factStorageState = "storageState"
	factUsedPercent  = "usedPercent"
	factThinPool     = "thinPool"

	factGuestState    = "guestState"
	factOnBoot        = "onBoot"
	factBootStart     = "bootStart"
	factLockState     = "lockState"
	factNotBackedUp   = "notBackedUp"
	factLastBackup    = "lastBackup"
	factReplication   = "replication"
	factSnapshots     = "snapshots"
	factSnapshotTimes = "snapshotTimes"

	factTaskType  = "taskType"
	factBackupRun = "backupRun"
)

// Bounds of the reads of one list.
const (
	snapshotReadsPerList  = 10
	backupLogReadsPerList = 5
	maxFactText           = 200
)

func field(name string, kind resourcev2.FactKind, description string) resourcev2.FactField {
	return resourcev2.FactField{Name: name, Kind: kind, Description: description, Track: resourcev2.FactTrackNone}
}

var (
	nodeFacts = []resourcev2.FactField{
		field(factNodeState, resourcev2.FactKindStringMap, "status (online, offline, unknown), maintenance (true when HA maintenance mode is on), and for a node that is not online since and sinceSource (lrm: the last report of its HA local resource manager; plugin: when the plugin first saw it not online)."),
		field(factQuorum, resourcev2.FactKindStringMap, "local (true for the node that answers the API) and quorate (false when that node has no quorum)."),
		field(factMemoryTotal, resourcev2.FactKindNumber, "The node's memory in bytes."),
		field(factGuestMemory, resourcev2.FactKindNumber, "The memory in bytes of the guests that run on the node."),
		field(factCertificates, resourcev2.FactKindStrings, "The node's certificate files."),
		field(factCertificateEnds, resourcev2.FactKindStringMap, "When each certificate file ends (RFC 3339)."),
		field(factZFSPools, resourcev2.FactKindStrings, "The node's ZFS pools."),
		field(factZFSHealth, resourcev2.FactKindStringMap, "The health of each ZFS pool (ONLINE, DEGRADED, FAULTED…)."),
		field(factSMARTDisks, resourcev2.FactKindStrings, "The node's disks whose SMART health is known."),
		field(factSMARTHealth, resourcev2.FactKindStringMap, "The SMART health of each disk (PASSED, OK, FAILED)."),
	}
	storageFacts = []resourcev2.FactField{
		field(factStorageState, resourcev2.FactKindStringMap, "status (active, inactive), type, shared, and reports: whether this node's entry speaks for a shared storage."),
		field(factUsedPercent, resourcev2.FactKindNumber, "The share of the storage that is used, in percent."),
		field(factThinPool, resourcev2.FactKindStringMap, "Of an LVM thin pool storage: metadataPercent, the share of the pool's metadata that is used. Empty for another type of storage."),
	}
	guestFacts = []resourcev2.FactField{
		field(factGuestState, resourcev2.FactKindStringMap, "status, lock, ha (the HA manager's state, empty when HA does not manage it) and template."),
		field(factOnBoot, resourcev2.FactKindBool, "The guest's onboot option."),
		field(factBootStart, resourcev2.FactKindStringMap, "What the start of the guests at its node's last boot did of it: result (failed, started, none, started-later; not-asked for a guest that is not stopped, not set to start at boot, a template or HA's), reason and since."),
		field(factLockState, resourcev2.FactKindStringMap, "locked (false for a guest without a lock); of a locked guest running (a task of it runs), and lastEnd, when its last task ended, or noTask."),
		field(factNotBackedUp, resourcev2.FactKindBool, "No backup job covers the guest."),
		field(factLastBackup, resourcev2.FactKindStringMap, "The guest's last backup of the last eight days: result (ok, failed, none), end, reason, storage and task."),
		field(factReplication, resourcev2.FactKindStringMap, "failing (a replication job of the guest failed twice or more), job, failCount, error and since (its last good sync)."),
		field(factSnapshots, resourcev2.FactKindStrings, "The guest's snapshots, at most the 64 oldest."),
		field(factSnapshotTimes, resourcev2.FactKindStringMap, "When each snapshot was taken (RFC 3339)."),
	}
	taskFacts = []resourcev2.FactField{
		field(factTaskType, resourcev2.FactKindString, "The type of the task, such as vzdump for a backup."),
		field(factBackupRun, resourcev2.FactKindStringMap, "Of a backup task (empty for another task): state (running, ok, failed, old: ended before the eight days that are read), attributed (its log names the guests that failed), superseded (a later run of the same job ended well), end, reason and storage."),
	}
)

// factsOf declares the facts of a type.
func factsOf(typ string) []resourcev2.FactField {
	switch typ {
	case typeNode:
		return nodeFacts
	case typeStorage:
		return storageFacts
	case typeVM, typeContainer:
		return guestFacts
	case typeTask:
		return taskFacts
	}
	return nil
}

// derived collects the facts of one entry.
type derived map[string]resourcev2.FactValue

func (d derived) text(name string, values map[string]string) {
	for k, v := range values {
		values[k] = cutUTF8(strings.ToValidUTF8(v, ""), maxFactText)
	}
	d[name] = resourcev2.StringMapFact(values)
}

func (d derived) set(e *proxmox.Entry) {
	if len(d) == 0 {
		e.Derived = nil
		return
	}
	e.Derived = &resourcev2.DerivedFacts{Facts: d}
}

func boolText(b bool) string { return strconv.FormatBool(b) }

func unixText(t int64) string { return time.Unix(t, 0).UTC().Format(time.RFC3339) }

// cluster is what one list reads of the whole cluster, once.
type cluster struct {
	client *proxmox.Client
	perms  proxmox.Permissions
	// permsRead is false when the token's rights could not be read: no
	// partial list is then trusted.
	permsRead bool
	nodes     []nodeHead
}

type nodeHead struct {
	Node    string `json:"node"`
	Status  string `json:"status"`
	HAState string `json:"hastate"`
	Uptime  int64  `json:"uptime"`
	MaxMem  int64  `json:"maxmem"`
}

func (n nodeHead) online() bool { return n.Status == "online" }

func readCluster(ctx context.Context, client *proxmox.Client, nodes []nodeHead) cluster {
	c := cluster{client: client, nodes: nodes}
	perms, err := client.TokenPermissions(ctx)
	c.perms, c.permsRead = perms, err == nil
	return c
}

func (c cluster) nodeTasks(node string) bool { return c.permsRead && c.perms.NodeTasks(node) }

func (c cluster) node(name string) (nodeHead, bool) {
	i := slices.IndexFunc(c.nodes, func(n nodeHead) bool { return n.Node == name })
	if i < 0 {
		return nodeHead{}, false
	}
	return c.nodes[i], true
}

func (c cluster) onlineNodes() []string {
	var out []string
	for _, n := range c.nodes {
		if n.online() {
			out = append(out, n.Node)
		}
	}
	return out
}

// listNodes reads the node entries of /cluster/resources, for the facts of
// other kinds.
func listNodes(ctx context.Context, client *proxmox.Client) ([]nodeHead, error) {
	all, err := client.RecentClusterResources(ctx, proxmox.ResourceTypeNode)
	if err != nil {
		return nil, err
	}
	out := make([]nodeHead, 0, len(all))
	for _, e := range all {
		var n nodeHead
		if err := json.Unmarshal(e.Raw, &n); err != nil {
			return nil, err
		}
		if e.Type == "node" && n.Node != "" {
			out = append(out, n)
		}
	}
	slices.SortFunc(out, func(a, b nodeHead) int { return strings.Compare(a.Node, b.Node) })
	return out, nil
}

// deriveNodes sets the facts of node entries.
func deriveNodes(ctx context.Context, client *proxmox.Client, entries []proxmox.Entry) error {
	heads := make([]nodeHead, len(entries))
	for i := range entries {
		if err := json.Unmarshal(entries[i].Raw, &heads[i]); err != nil {
			return err
		}
	}
	c := readCluster(ctx, client, heads)
	quorum, quorumErr := client.ClusterQuorum(ctx)
	var lrm map[string]int64
	if slices.ContainsFunc(heads, func(n nodeHead) bool { return !n.online() }) {
		lrm, _ = client.LRMReports(ctx)
	}
	memory, memoryOK := guestMemoryByNode(ctx, c)
	for i := range entries {
		n := heads[i]
		d := derived{}
		state := map[string]string{
			"status": n.Status, "maintenance": boolText(n.HAState == "maintenance"),
		}
		since := client.OfflineSince(n.Node, n.online())
		if !n.online() {
			if t, ok := lrm[n.Node]; ok {
				state["since"], state["sinceSource"] = unixText(t), "lrm"
			} else {
				state["since"], state["sinceSource"] = since.UTC().Format(time.RFC3339), "plugin"
			}
		}
		d.text(factNodeState, state)
		if quorumErr == nil {
			d.text(factQuorum, map[string]string{"local": boolText(n.Node == quorum.Local), "quorate": boolText(quorum.Quorate)})
		}
		if n.MaxMem > 0 {
			d[factMemoryTotal] = resourcev2.NumberFact(float64(n.MaxMem))
		}
		if memoryOK {
			d[factGuestMemory] = resourcev2.NumberFact(float64(memory[n.Node]))
		}
		if n.online() {
			deriveNodeParts(ctx, client, n.Node, d)
		}
		d.set(&entries[i])
	}
	return nil
}

// guestMemoryByNode sums the memory of the running guests of each node. A
// token that does not see every guest has no sum.
func guestMemoryByNode(ctx context.Context, c cluster) (map[string]int64, bool) {
	if !c.permsRead || !c.perms.AllGuests() {
		return nil, false
	}
	guests, err := c.client.RecentClusterResources(ctx, proxmox.ResourceTypeVM)
	if err != nil {
		return nil, false
	}
	out := map[string]int64{}
	for _, g := range guests {
		var head struct {
			Node     string `json:"node"`
			Status   string `json:"status"`
			MaxMem   int64  `json:"maxmem"`
			Template int    `json:"template"`
		}
		if json.Unmarshal(g.Raw, &head) != nil {
			return nil, false
		}
		if head.Status != "stopped" && head.Template != 1 {
			out[head.Node] += head.MaxMem
		}
	}
	return out, true
}

// deriveNodeParts reads the certificates, ZFS pools and disks of an online node.
func deriveNodeParts(ctx context.Context, client *proxmox.Client, node string, d derived) {
	if certs, err := client.Certificates(ctx, node); err == nil {
		names, ends := []string{}, map[string]string{}
		for _, cert := range certs {
			if cert.File != "" && cert.NotAfter > 0 && len(names) < resourcev2.MaxFactListItems {
				names = append(names, cert.File)
				ends[cert.File] = unixText(cert.NotAfter)
			}
		}
		d[factCertificates] = resourcev2.StringsFact(names)
		d.text(factCertificateEnds, ends)
	}
	if pools, err := client.ZFSPools(ctx, node); err == nil {
		names, health := []string{}, map[string]string{}
		for _, pool := range pools {
			if pool.Name != "" && len(names) < resourcev2.MaxFactListItems {
				names = append(names, pool.Name)
				health[pool.Name] = pool.Health
			}
		}
		d[factZFSPools] = resourcev2.StringsFact(names)
		d.text(factZFSHealth, health)
	}
	if disks, err := client.DiskHealth(ctx, node); err == nil {
		names, health := []string{}, map[string]string{}
		for _, disk := range disks {
			h := strings.ToUpper(disk.Health)
			// A disk without SMART (UNKNOWN) has nothing to say.
			if (h == "PASSED" || h == "OK" || h == "FAILED") && disk.Path != "" && len(names) < resourcev2.MaxFactListItems {
				names = append(names, disk.Path)
				health[disk.Path] = h
			}
		}
		d[factSMARTDisks] = resourcev2.StringsFact(names)
		d.text(factSMARTHealth, health)
	}
}

type storageHead struct {
	Storage    string `json:"storage"`
	Node       string `json:"node"`
	Status     string `json:"status"`
	PluginType string `json:"plugintype"`
	Shared     int    `json:"shared"`
	Disk       int64  `json:"disk"`
	MaxDisk    int64  `json:"maxdisk"`
}

// deriveStorage sets the facts of storage entries.
func deriveStorage(ctx context.Context, client *proxmox.Client, entries []proxmox.Entry) error {
	heads := make([]storageHead, len(entries))
	for i := range entries {
		if err := json.Unmarshal(entries[i].Raw, &heads[i]); err != nil {
			return err
		}
	}
	// A shared storage is one storage: the first node where it is active
	// speaks for it, or the first node when it is active on none.
	speaker := map[string]string{}
	for _, h := range heads {
		if h.Shared != 1 {
			continue
		}
		current, ok := speaker[h.Storage]
		currentActive := ok && slices.ContainsFunc(heads, func(o storageHead) bool {
			return o.Storage == h.Storage && o.Node == current && o.Status == "available"
		})
		switch {
		case !ok, h.Status == "available" && !currentActive, h.Status == "available" == currentActive && h.Node < current:
			speaker[h.Storage] = h.Node
		}
	}
	var definitions map[string]proxmox.StorageDefinition
	var definitionsErr error
	thin := map[string][]proxmox.ThinPool{}
	thinErr := map[string]error{}
	for i := range entries {
		h := heads[i]
		d := derived{}
		active := h.Status == "available"
		d.text(factStorageState, map[string]string{
			"status": map[bool]string{true: "active", false: "inactive"}[active], "type": h.PluginType,
			"shared": boolText(h.Shared == 1), "reports": boolText(h.Shared != 1 || speaker[h.Storage] == h.Node),
		})
		if active && h.MaxDisk > 0 {
			d[factUsedPercent] = resourcev2.NumberFact(percent(h.Disk, h.MaxDisk))
		}
		if h.PluginType != "lvmthin" {
			d.text(factThinPool, map[string]string{})
		}
		if active && h.PluginType == "lvmthin" {
			if definitions == nil && definitionsErr == nil {
				definitions, definitionsErr = client.StorageDefinitions(ctx)
			}
			if _, read := thin[h.Node]; !read && thinErr[h.Node] == nil {
				thin[h.Node], thinErr[h.Node] = client.ThinPools(ctx, h.Node)
			}
			def, ok := definitions[h.Storage]
			if ok && thinErr[h.Node] == nil {
				for _, pool := range thin[h.Node] {
					if pool.VG == def.VGName && pool.LV == def.ThinPool && pool.MetadataSize > 0 {
						d.text(factThinPool, map[string]string{
							"metadataPercent": strconv.FormatFloat(percent(pool.MetadataUsed, pool.MetadataSize), 'f', -1, 64),
						})
					}
				}
			}
		}
		d.set(&entries[i])
	}
	return nil
}

// percent is part of whole in percent, to a tenth.
func percent(part, whole int64) float64 {
	return math.Round(float64(part)/float64(whole)*1000) / 10
}

type guestHead struct {
	Node     string `json:"node"`
	Status   string `json:"status"`
	Lock     string `json:"lock"`
	HAState  string `json:"hastate"`
	Template int    `json:"template"`
	VMID     int64  `json:"vmid"`
}

// guestFacts are the reads of one list of guests that the facts of each guest share.
type guestReads struct {
	c            cluster
	notBackedUp  map[string]bool
	notBackedErr error
	backups      proxmox.BackupHistory
	backupsOK    bool
	replication  map[string][]proxmox.ReplicationState
	replErr      error
	snapshots    proxmox.SnapshotReads
}

// deriveGuests sets the facts of guest entries of one type, and the storage
// their last backup was written to in their references.
func deriveGuests(ctx context.Context, client *proxmox.Client, guestType string, entries []proxmox.Entry, details map[string]proxmox.GuestDetail) error {
	// Without the nodes, nothing that needs a node online is read.
	nodes, _ := listNodes(ctx, client)
	r := guestReads{c: readCluster(ctx, client, nodes), snapshots: proxmox.SnapshotReads{Left: snapshotReadsPerList}}
	r.notBackedUp, r.notBackedErr = client.NotBackedUp(ctx)
	online := r.c.onlineNodes()
	if history, ok := readBackups(ctx, client); ok && history.Whole {
		r.backups, r.backupsOK = history, true
	}
	r.replication, r.replErr = client.Replication(ctx, online)
	listed := map[string]bool{}
	for i := range entries {
		var h guestHead
		if err := json.Unmarshal(entries[i].Raw, &h); err != nil {
			return err
		}
		listed[entries[i].ID] = true
		detail, hasDetail := details[entries[i].ID]
		backupStorage := r.derive(ctx, guestType, &entries[i], h, detail, hasDetail)
		if backupStorage != "" {
			raw, err := withBackupRef(entries[i].Raw, backupStorage)
			if err != nil {
				return err
			}
			entries[i].Raw = raw
		}
	}
	client.ForgetGuests(listed, guestType)
	return nil
}

// derive sets the facts of one guest and returns the ID of the storage of its
// last backup, when it failed there.
func (r *guestReads) derive(ctx context.Context, guestType string, e *proxmox.Entry, h guestHead, detail proxmox.GuestDetail, hasDetail bool) string {
	client := r.c.client
	vmid := strconv.FormatInt(h.VMID, 10)
	d := derived{}
	d.text(factGuestState, map[string]string{
		"status": h.Status, "lock": h.Lock, "ha": h.HAState, "template": boolText(h.Template == 1),
	})
	node, nodeKnown := r.c.node(h.Node)
	nodeOnline := nodeKnown && node.online()
	if h.Template == 1 {
		// Proxmox VE takes no snapshot of a template.
		d[factSnapshots] = resourcev2.StringsFact(nil)
		d.text(factSnapshotTimes, map[string]string{})
	}
	if hasDetail {
		d[factOnBoot] = resourcev2.BoolFact(detail.OnBoot)
		if h.Template != 1 && nodeOnline {
			g := proxmox.GuestRef{ID: e.ID, Node: h.Node}
			if list, ok := client.GuestSnapshotList(ctx, g, detail.Digest, &r.snapshots); ok {
				slices.SortFunc(list, func(a, b proxmox.Snapshot) int { return cmp.Compare(a.Time, b.Time) })
				names, times := []string{}, map[string]string{}
				for _, s := range list[:min(len(list), resourcev2.MaxFactListItems)] {
					names = append(names, s.Name)
					times[s.Name] = unixText(s.Time)
				}
				d[factSnapshots] = resourcev2.StringsFact(names)
				d.text(factSnapshotTimes, times)
			}
		}
	}
	switch {
	case h.Status != "stopped" || h.HAState != "" || h.Template == 1 || hasDetail && !detail.OnBoot:
		d.text(factBootStart, map[string]string{"result": "not-asked"})
	case hasDetail && nodeOnline && r.c.nodeTasks(h.Node):
		if start, ok := r.bootStart(ctx, guestType, node, vmid); ok {
			d.text(factBootStart, start)
		}
	}
	if h.Lock == "" {
		d.text(factLockState, map[string]string{"locked": "false"})
	} else if nodeOnline && r.c.nodeTasks(h.Node) {
		if last, err := client.GuestLastTask(ctx, h.Node, vmid); err == nil {
			state := map[string]string{"locked": "true", "running": boolText(last.Running)}
			switch {
			case last.None:
				state["noTask"] = "true"
			case !last.Running:
				state["lastEnd"] = unixText(last.End)
			}
			d.text(factLockState, state)
		}
	}
	if r.notBackedErr == nil {
		d[factNotBackedUp] = resourcev2.BoolFact(r.notBackedUp[e.ID])
	}
	backupStorage := ""
	if r.backupsOK {
		run, result, found := r.backups.LastOf(vmid)
		switch {
		case !found:
			d.text(factLastBackup, map[string]string{"result": "none"})
		default:
			outcome := map[bool]string{true: "ok", false: "failed"}[result.OK]
			d.text(factLastBackup, map[string]string{
				"result": outcome, "end": unixText(run.End), "reason": result.Reason, "storage": run.Storage, "task": run.UPID,
			})
			if !result.OK && run.Storage != "" {
				backupStorage = "storage/" + run.Node + "/" + run.Storage
			}
		}
	}
	if r.replErr == nil {
		d.text(factReplication, replicationState(r.replication[vmid]))
	}
	d.set(e)
	return backupStorage
}

// bootStart is what the start at the last boot of the node did of the guest.
func (r *guestReads) bootStart(ctx context.Context, guestType string, node nodeHead, vmid string) (map[string]string, bool) {
	client := r.c.client
	boot := client.NodeBoot(node.Node, node.Uptime)
	start, err := client.BootStartOf(ctx, node.Node, boot)
	if err != nil || !start.Done {
		return nil, false
	}
	since := unixText(start.End)
	reason, failed := start.Failed[vmid]
	switch {
	case failed:
		later, err := client.StartedSince(ctx, node.Node, guestType, vmid, start.End)
		if err != nil {
			return nil, false
		}
		if later {
			return map[string]string{"result": "started-later", "since": since}, true
		}
		return map[string]string{"result": "failed", "reason": reason, "since": since}, true
	case start.Started[vmid]:
		return map[string]string{"result": "started", "since": since}, true
	}
	return map[string]string{"result": "none", "since": since}, true
}

// replicationState is the worst replication job of a guest: one that failed
// twice or more.
func replicationState(jobs []proxmox.ReplicationState) map[string]string {
	for _, job := range jobs {
		if job.FailCount >= 2 {
			out := map[string]string{
				"failing": "true", "job": job.ID, "failCount": strconv.FormatInt(job.FailCount, 10), "error": job.Error,
			}
			if job.LastSync > 0 {
				out["since"] = unixText(job.LastSync)
			}
			return out
		}
	}
	return map[string]string{"failing": "false"}
}

// withBackupRef adds the storage of the guest's last, failed backup to its references.
func withBackupRef(raw json.RawMessage, storage string) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	var ref refs
	if existing, ok := fields[refsField]; ok {
		if err := json.Unmarshal(existing, &ref); err != nil {
			return nil, err
		}
	}
	ref.Backup = storage
	return withField(raw, refsField, ref)
}

// deriveTasks sets the type of each task, and the facts of backup tasks and
// the storage they wrote to.
func deriveTasks(ctx context.Context, client *proxmox.Client, entries []proxmox.Entry) error {
	heads := make([]taskHead, len(entries))
	for i := range entries {
		if err := json.Unmarshal(entries[i].Raw, &heads[i]); err != nil {
			return err
		}
		d := derived{factTaskType: resourcev2.StringFact(heads[i].Type)}
		if heads[i].Type != "vzdump" {
			// Not a backup: nothing of a backup run to read.
			d.text(factBackupRun, map[string]string{})
		}
		d.set(&entries[i])
	}
	if !slices.ContainsFunc(heads, func(h taskHead) bool { return h.Type == "vzdump" }) {
		return nil
	}
	history, ok := readBackups(ctx, client)
	window := client.Now().Add(-proxmox.BackupWindow).Unix()
	for i := range entries {
		h := heads[i]
		if h.Type != "vzdump" {
			continue
		}
		d := derived{factTaskType: resourcev2.StringFact(h.Type)}
		run, read := history.Runs[entries[i].ID]
		switch {
		case h.EndTime == 0:
			d.text(factBackupRun, map[string]string{"state": "running"})
		case h.EndTime < window:
			d.text(factBackupRun, map[string]string{"state": "old", "end": unixText(h.EndTime)})
		case ok && history.Whole && read:
			failedGuests := slices.ContainsFunc(sortedKeys(run.Guests), func(id string) bool { return !run.Guests[id].OK })
			d.text(factBackupRun, map[string]string{
				"state": map[bool]string{true: "ok", false: "failed"}[run.OK], "attributed": boolText(failedGuests),
				"superseded": boolText(history.Superseded(run)), "end": unixText(run.End), "reason": run.Status, "storage": run.Storage,
			})
			if run.Storage != "" {
				raw, err := withTaskStorage(entries[i].Raw, "storage/"+run.Node+"/"+run.Storage)
				if err != nil {
					return err
				}
				entries[i].Raw = raw
			}
		}
		d.set(&entries[i])
	}
	return nil
}

type taskHead struct {
	Type    string `json:"type"`
	EndTime int64  `json:"endtime"`
}

// readBackups reads the backup history of the online nodes, false when it
// cannot be read whole: the token does not see every task of a node, or a
// read failed.
func readBackups(ctx context.Context, client *proxmox.Client) (proxmox.BackupHistory, bool) {
	nodes, err := listNodes(ctx, client)
	if err != nil {
		return proxmox.BackupHistory{}, false
	}
	c := readCluster(ctx, client, nodes)
	online := c.onlineNodes()
	if !c.permsRead || slices.ContainsFunc(online, func(n string) bool { return !c.nodeTasks(n) }) {
		return proxmox.BackupHistory{}, false
	}
	reads := proxmox.BackupLogReads{Left: backupLogReadsPerList}
	history, err := client.Backups(ctx, online, &reads)
	return history, err == nil
}

// deriveFacts sets the facts of the entries of one /cluster/resources type.
func deriveFacts(ctx context.Context, client *proxmox.Client, entryType string, entries []proxmox.Entry, details map[string]proxmox.GuestDetail) error {
	switch entryType {
	case "node":
		return deriveNodes(ctx, client, entries)
	case "storage":
		return deriveStorage(ctx, client, entries)
	case "qemu", "lxc":
		return deriveGuests(ctx, client, entryType, entries, details)
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// withTaskStorage adds the storage a backup task wrote to to its references.
func withTaskStorage(raw json.RawMessage, storage string) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	var ref refs
	if existing, ok := fields[refsField]; ok {
		if err := json.Unmarshal(existing, &ref); err != nil {
			return nil, err
		}
	}
	ref.Storage = &[]string{storage}
	return withField(raw, refsField, ref)
}
