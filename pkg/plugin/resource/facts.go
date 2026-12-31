package resource

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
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

const (
	maxFactText = 200
	// bootSettle is how long a node is up before what a boot changes for a
	// while is told: pvestatd reports the storages of a node that boots a
	// little after the node is online, and a node that boots waits for the
	// others of its cluster to have quorum.
	bootSettle = 5 * time.Minute
)

func field(name string, kind resourcev2.FactKind, description string) resourcev2.FactField {
	return resourcev2.FactField{Name: name, Kind: kind, Description: description, Track: resourcev2.FactTrackNone}
}

var (
	nodeFacts = []resourcev2.FactField{
		field(factNodeState, resourcev2.FactKindStringMap, "status (online, offline, unknown), maintenance (true when HA maintenance mode is on), and for a node that is not online sinceSource and the time: since (lrm: the last report of its HA local resource manager; cluster-boot: when the first node that is online now booted, where that is later; plugin: when the plugin saw it go offline), or atLeastSince (plugin-start: it was not online when the plugin first saw it, and went offline before that)."),
		field(factQuorum, resourcev2.FactKindStringMap, "local (true for the node that answers the API) and quorate (false when that node has no quorum). Left out while the node that answers has been up less than five minutes: it waits for the others."),
		field(factMemoryTotal, resourcev2.FactKindNumber, "The node's memory in bytes."),
		field(factGuestMemory, resourcev2.FactKindNumber, "The memory in bytes of the guests that run on the node. Left out when the token may not see every guest, unless those it sees already have more than the node's memory."),
		field(factCertificates, resourcev2.FactKindStrings, "The node's certificate files."),
		field(factCertificateEnds, resourcev2.FactKindStringMap, "When each certificate file ends (RFC 3339)."),
		field(factZFSPools, resourcev2.FactKindStrings, "The node's ZFS pools."),
		field(factZFSHealth, resourcev2.FactKindStringMap, "The health of each ZFS pool (ONLINE, DEGRADED, FAULTED…)."),
		field(factSMARTDisks, resourcev2.FactKindStrings, "The node's disks whose SMART health is known."),
		field(factSMARTHealth, resourcev2.FactKindStringMap, "The SMART health of each disk (PASSED, OK, FAILED)."),
	}
	storageFacts = []resourcev2.FactField{
		field(factStorageState, resourcev2.FactKindStringMap, "status (active, inactive; left out on a node that is not online or was up less than five minutes), type, shared, and reports: whether this node's entry speaks for a shared storage."),
		field(factUsedPercent, resourcev2.FactKindNumber, "The share of the storage that is used, in percent."),
		field(factThinPool, resourcev2.FactKindStringMap, "Of an LVM thin pool storage: metadataPercent, the share of the pool's metadata that is used. Empty for another type of storage."),
	}
	guestFacts = []resourcev2.FactField{
		field(factGuestState, resourcev2.FactKindStringMap, "status and lock (left out on a node that is not online), ha (the HA manager's state, empty when HA does not manage it) and template."),
		field(factBootStart, resourcev2.FactKindStringMap, "What the start of the guests at its node's last boot did of it: result (failed, started, none, started-later; not-asked for a guest that is not stopped, not set to start at boot, a template or HA's), reason and since. A start at boot that stopped early failed for the guests it did not reach."),
		field(factLockState, resourcev2.FactKindStringMap, "locked (false for a guest without a lock); of a locked guest running (a task that holds a lock of its kind runs), and lastEnd, when its last task ended, or noTask."),
		field(factNotBackedUp, resourcev2.FactKindBool, "No enabled backup job includes the guest."),
		field(factLastBackup, resourcev2.FactKindStringMap, "The guest's last backup of the last eight days: result (ok, failed, none), end, reason, storage and task. Left out while a backup task that may be newer is not read."),
		field(factReplication, resourcev2.FactKindStringMap, "failing (a replication job of the guest failed twice or more), job, failCount, error and since (its last good sync)."),
		field(factSnapshots, resourcev2.FactKindStrings, "The guest's snapshots, at most the 64 oldest."),
		field(factSnapshotTimes, resourcev2.FactKindStringMap, "When each snapshot was taken (RFC 3339)."),
	}
	taskFacts = []resourcev2.FactField{
		field(factTaskType, resourcev2.FactKindString, "The type of the task, such as vzdump for a backup."),
		field(factBackupRun, resourcev2.FactKindStringMap, "Of a backup task (empty for another task): state (running, ok, failed, old: ended before the eight days that are read), attributed (its log names the guests that failed), superseded (a later run of the same job ended well), end, reason and storage; of a task that ended with warnings, warnings (how many) and warning (the first of its log)."),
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
	nodes  []nodeHead
}

type nodeHead struct {
	Node    string `json:"node"`
	Status  string `json:"status"`
	HAState string `json:"hastate"`
	Uptime  int64  `json:"uptime"`
	MaxMem  int64  `json:"maxmem"`
}

func (n nodeHead) online() bool { return n.Status == "online" }

// nodeTasks says whether the token sees every task of the node; false when
// its rights could not be read, so that no partial list is trusted.
func (c cluster) nodeTasks(ctx context.Context, node string) bool {
	sees, err := c.client.SeesNodeTasks(ctx, node)
	return err == nil && sees
}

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
	c := cluster{client: client, nodes: heads}
	online := len(c.onlineNodes())
	// The reads of each node's parts wait for nothing else: they run beside the cluster's own reads, a few at a
	// time: the rest of the background slots stay for the other reads.
	parts := make([]derived, len(heads))
	var reading sync.WaitGroup
	slots := make(chan struct{}, proxmox.NodePartReads)
	for i, n := range heads {
		if !n.online() {
			continue
		}
		parts[i] = derived{}
		reading.Add(1)
		slots <- struct{}{}
		go func() {
			defer reading.Done()
			defer func() { <-slots }()
			deriveNodeParts(ctx, client, n.Node, online, parts[i])
		}()
	}
	quorum, quorumErr := client.ClusterQuorum(ctx)
	var lrm map[string]int64
	if slices.ContainsFunc(heads, func(n nodeHead) bool { return !n.online() }) {
		lrm, _ = client.LRMReports(ctx)
	}
	memory, allGuests, memoryOK := guestMemoryByNode(ctx, c)
	reading.Wait()
	// A node that is not back cannot be told before the cluster is: after a
	// shutdown of the whole cluster, the last report of an LRM is hours old.
	// The boot is on the node's clock, as the LRM's reports are; where the
	// node's clock cannot be read, on the plugin's.
	var clusterUp int64
	now := client.Now().Unix()
	for _, n := range heads {
		if len(lrm) == 0 || !n.online() || n.Uptime <= 0 {
			continue
		}
		boot, err := client.NodeBoot(ctx, n.Node, n.Uptime)
		if err != nil {
			boot = now - n.Uptime
		}
		if clusterUp == 0 || boot < clusterUp {
			clusterUp = boot
		}
	}
	answering, found := c.node(quorum.Local)
	quorumSettled := quorumErr == nil && (!found || time.Duration(answering.Uptime)*time.Second >= bootSettle)
	for i := range entries {
		n := heads[i]
		d := derived{}
		state := map[string]string{
			"status": n.Status, "maintenance": boolText(n.HAState == "maintenance"),
		}
		since, exact := client.OfflineSince(n.Node, n.online())
		if !n.online() {
			t, ok := lrm[n.Node]
			switch {
			case ok && clusterUp > t:
				state["since"], state["sinceSource"] = unixText(clusterUp), "cluster-boot"
			case ok:
				state["since"], state["sinceSource"] = unixText(t), "lrm"
			case exact:
				state["since"], state["sinceSource"] = unixText(since.Unix()), "plugin"
			default:
				state["atLeastSince"], state["sinceSource"] = unixText(since.Unix()), "plugin-start"
			}
		}
		d.text(factNodeState, state)
		if quorumSettled {
			d.text(factQuorum, map[string]string{"local": boolText(n.Node == quorum.Local), "quorate": boolText(quorum.Quorate)})
		}
		if n.MaxMem > 0 {
			d[factMemoryTotal] = resourcev2.NumberFact(float64(n.MaxMem))
		}
		// The guests that the token sees are a part of those that run: their
		// sum says something only when it is all, or already too much.
		if memoryOK && (allGuests || n.MaxMem > 0 && memory[n.Node] > n.MaxMem) {
			d[factGuestMemory] = resourcev2.NumberFact(float64(memory[n.Node]))
		}
		maps.Copy(d, parts[i])
		d.set(&entries[i])
	}
	return nil
}

// guestMemoryByNode sums the memory of the running guests that the token sees
// on each node; all says whether it sees every guest.
func guestMemoryByNode(ctx context.Context, c cluster) (sums map[string]int64, all, ok bool) {
	all, err := c.client.SeesAllGuests(ctx)
	if err != nil {
		all = false
	}
	guests, err := c.client.RecentClusterResources(ctx, proxmox.ResourceTypeVM)
	if err != nil {
		return nil, false, false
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
			return nil, false, false
		}
		if head.Status != "stopped" && head.Template != 1 {
			out[head.Node] += head.MaxMem
		}
	}
	return out, all, true
}

// deriveNodeParts reads the certificates, ZFS pools and disks of an online
// node of a cluster of online online nodes.
func deriveNodeParts(ctx context.Context, client *proxmox.Client, node string, online int, d derived) {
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
	if disks, err := client.DiskHealth(ctx, node, online); err == nil {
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
	// Proxmox VE says unknown of a storage that is not active, and of every
	// storage of a node it has no fresh report of: a node that is not online,
	// or one that has only just booted.
	nodes, _ := listNodes(ctx, client)
	c := cluster{client: client, nodes: nodes}
	settled := func(name string) bool {
		n, ok := c.node(name)
		return ok && n.online() && time.Duration(n.Uptime)*time.Second >= bootSettle
	}
	var definitions map[string]proxmox.StorageDefinition
	var definitionsErr error
	thin := map[string][]proxmox.ThinPool{}
	thinErr := map[string]error{}
	for i := range entries {
		h := heads[i]
		d := derived{}
		active := h.Status == "available"
		state := map[string]string{
			"type": h.PluginType, "shared": boolText(h.Shared == 1), "reports": boolText(h.Shared != 1 || speaker[h.Storage] == h.Node),
		}
		switch {
		case active:
			state["status"] = "active"
		case settled(h.Node):
			state["status"] = "inactive"
		}
		d.text(factStorageState, state)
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

// guestReads are the reads of one list of guests that the facts of each guest share.
type guestReads struct {
	c           cluster
	backedUp    map[string]bool
	backedUpErr error
	backups     proxmox.BackupHistory
	backupsOK   bool
	replication map[string][]proxmox.ReplicationState
	replErr     error
}

// deriveGuests sets the facts of guest entries of one type, and the storage
// their last backup was written to in their references.
func deriveGuests(ctx context.Context, client *proxmox.Client, guestType string, entries []proxmox.Entry, details map[string]proxmox.GuestDetail) error {
	// Without the nodes, nothing that needs a node online is read.
	nodes, _ := listNodes(ctx, client)
	r := guestReads{c: cluster{client: client, nodes: nodes}}
	r.backedUp, r.backedUpErr = client.BackedUp(ctx)
	online := r.c.onlineNodes()
	r.backups, r.backupsOK = readBackups(ctx, client)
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
			raw, err := withRefs(entries[i].Raw, func(ref *refs) { ref.Backup = backupStorage })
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
	// A VMID is reused: the tasks, backups and replication runs of a guest
	// that had it before this one was made are not this guest's.
	var created int64
	if hasDetail {
		created = detail.Created
	}
	d := derived{}
	node, nodeKnown := r.c.node(h.Node)
	// Of a guest of a node that is not online, Proxmox VE knows no state and
	// no lock: what depends on them cannot be told.
	nodeOnline := nodeKnown && node.online() && h.Status != "unknown"
	state := map[string]string{"ha": h.HAState, "template": boolText(h.Template == 1)}
	if nodeOnline {
		state["status"], state["lock"] = h.Status, h.Lock
	}
	d.text(factGuestState, state)
	if h.Template == 1 {
		// Proxmox VE takes no snapshot of a template.
		d[factSnapshots] = resourcev2.StringsFact(nil)
		d.text(factSnapshotTimes, map[string]string{})
	}
	if hasDetail && h.Template != 1 && nodeOnline {
		g := proxmox.GuestRef{ID: e.ID, Node: h.Node}
		if list, ok := client.GuestSnapshotList(ctx, g, detail.Digest); ok {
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
	switch {
	case h.HAState != "" || h.Template == 1 || hasDetail && !detail.OnBoot:
		d.text(factBootStart, map[string]string{"result": "not-asked"})
	case !nodeOnline:
	case h.Status != "stopped":
		d.text(factBootStart, map[string]string{"result": "not-asked"})
	case hasDetail && r.c.nodeTasks(ctx, h.Node):
		if start, ok := r.bootStart(ctx, guestType, node, vmid, created); ok {
			d.text(factBootStart, start)
		}
	}
	switch {
	case !nodeOnline:
	case h.Lock == "":
		client.LockSeen(e.ID, "")
		d.text(factLockState, map[string]string{"locked": "false"})
	default:
		if state, ok := r.lockState(ctx, h, vmid, created, client.LockSeen(e.ID, h.Lock)); ok {
			d.text(factLockState, state)
		}
	}
	if r.backedUpErr == nil {
		d[factNotBackedUp] = resourcev2.BoolFact(!r.backedUp[e.ID])
	}
	backupStorage := ""
	if r.backupsOK {
		run, result, state := r.backups.LastOf(vmid, created)
		switch state {
		case proxmox.BackupUndecided:
		case proxmox.BackupNone:
			d.text(factLastBackup, map[string]string{"result": "none"})
		default:
			outcome := map[bool]string{true: "ok", false: "failed"}[result.OK]
			d.text(factLastBackup, map[string]string{
				"result": outcome, "end": unixText(run.End), "reason": result.Reason, "storage": run.Storage, "task": run.UPID,
			})
			if !result.OK && run.Storage != "" && blamesStorage(result.Reason) {
				backupStorage = "storage/" + run.Node + "/" + run.Storage
			}
		}
	}
	if r.replErr == nil {
		d.text(factReplication, replicationState(r.replication[vmid], created))
	}
	d.set(e)
	return backupStorage
}

// lockWork is the work that holds a lock of a kind while it runs, where the
// guest's own task list does not show it: the types of the tasks, on which
// nodes they run and with which VMID. A task of the guest's own VMID on its
// node holds any lock.
type lockWork struct {
	types []string
	// anyNode: the task can run on another node than the guest's: a clone runs
	// on the node of the guest it copies, and a migration moves the guest's
	// configuration to the target before its task ends on the source.
	anyNode bool
	// ids: own, the guest's VMID; ownOrNone, also none (a backup job of several
	// guests is one task without a VMID); any, another guest's (a clone carries
	// the VMID of the guest it copies, not of the new one).
	ids string
}

// lockWorks is the work behind each kind of lock that the guest's own task
// list does not show.
var lockWorks = map[string]lockWork{
	"backup":  {types: []string{"vzdump"}, ids: "ownOrNone"},
	"clone":   {types: []string{"qmclone", "vzclone"}, anyNode: true, ids: "any"},
	"create":  {types: []string{"qmcreate", "vzcreate", "qmrestore", "vzrestore", "qmclone", "vzclone"}, anyNode: true, ids: "any"},
	"migrate": {types: []string{"qmigrate", "vzmigrate"}, anyNode: true, ids: "own"},
}

// holds says whether a running task is work of this kind for the guest vmid.
func (w lockWork) holds(t proxmox.ActiveTask, vmid string) bool {
	if !slices.Contains(w.types, t.Type) {
		return false
	}
	switch w.ids {
	case "own":
		return t.ID == vmid
	case "ownOrNone":
		return t.ID == vmid || t.ID == ""
	}
	return true
}

// lockState is what holds the lock of a guest of an online node, made at
// created (0: not known), which the client first saw at seen: running when a
// task that holds such a lock runs, else when the guest's last task ended. A
// task that ended before the guest was made is of an earlier guest with its
// VMID: the guest has no task then. ok is false when a task list that could
// hold it cannot be read whole. A list read before seen is read again.
func (r *guestReads) lockState(ctx context.Context, h guestHead, vmid string, created int64, seen time.Time) (map[string]string, bool) {
	client := r.c.client
	if !r.c.nodeTasks(ctx, h.Node) {
		return nil, false
	}
	last, err := client.GuestLastTask(ctx, h.Node, vmid, seen)
	if err != nil {
		return nil, false
	}
	running := last.Running
	if work, ok := lockWorks[h.Lock]; ok && !running {
		nodes := []string{h.Node}
		if work.anyNode {
			nodes = r.c.onlineNodes()
		}
		for _, node := range nodes {
			if !r.c.nodeTasks(ctx, node) {
				return nil, false
			}
			active, err := client.NodeActiveTasks(ctx, node, seen)
			if err != nil {
				return nil, false
			}
			running = running || slices.ContainsFunc(active, func(t proxmox.ActiveTask) bool { return work.holds(t, vmid) })
		}
	}
	state := map[string]string{"locked": "true", "running": boolText(running)}
	switch {
	case running:
	case last.None, last.End < created:
		state["noTask"] = "true"
	default:
		state["lastEnd"] = unixText(last.End)
	}
	return state, true
}

// bootStart is what the start at the last boot of the node did of the guest,
// made at created (0: not known).
func (r *guestReads) bootStart(ctx context.Context, guestType string, node nodeHead, vmid string, created int64) (map[string]string, bool) {
	client := r.c.client
	boot, err := client.NodeBoot(ctx, node.Node, node.Uptime)
	if err != nil {
		return nil, false
	}
	start, err := client.BootStartOf(ctx, node.Node, boot)
	if err != nil || !start.Done {
		return nil, false
	}
	if created != 0 && created >= start.End {
		// Made after the start at boot ended: never asked to start then. What
		// that start says of the VMID is of an earlier guest.
		return map[string]string{"result": "not-asked"}, true
	}
	since := unixText(start.End)
	reason, failed := start.Failed[vmid]
	if !failed && !start.Started[vmid] && start.Stopped() {
		// The start at boot stopped before it reached the guest, which was
		// there (or may have been) when it ran.
		reason, failed = "the start at boot stopped before it: "+start.Status, true
	}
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

// replicationState is the worst replication job of a guest made at created
// (0: not known): one that failed twice or more. A job whose last try was
// before the guest was made failed for an earlier guest with its VMID, and a
// sync before then is not of this guest.
func replicationState(jobs []proxmox.ReplicationState, created int64) map[string]string {
	for _, job := range jobs {
		if job.FailCount >= 2 && (job.LastTry == 0 || job.LastTry >= created) {
			out := map[string]string{
				"failing": "true", "job": job.ID, "failCount": strconv.FormatInt(job.FailCount, 10), "error": job.Error,
			}
			if job.LastSync > 0 && job.LastSync >= created {
				out["since"] = unixText(job.LastSync)
			}
			return out
		}
	}
	return map[string]string{"failing": "false"}
}

// storageFailure is how Proxmox VE and the tools it runs say that a backup
// failed for its storage: full, not active, not writable.
var storageFailure = regexp.MustCompile(`(?i)no space left|not enough space|disk quota|quota exceeded|ENOSPC|storage '[^']*'|is not online|read-only file system|input/output error|write error`)

// blamesStorage says whether a backup's error is of its storage. Only then is
// the storage a cause of the failure: a backup that a person stopped, or one
// that the guest failed, is not explained by a storage that is full now.
func blamesStorage(reason string) bool { return storageFailure.MatchString(reason) }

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
		superseded, supersededKnown := history.Superseded(run)
		// The cluster's list gives the end of a task that ended; a task read
		// alone (GET .../status) says only that it stopped.
		end := h.EndTime
		if end == 0 && read {
			end = run.End
		}
		switch {
		case h.EndTime == 0 && h.Status != "stopped":
			d.text(factBackupRun, map[string]string{"state": "running"})
		case end > 0 && end < window:
			d.text(factBackupRun, map[string]string{"state": "old", "end": unixText(end)})
		case ok && read && !run.Cut && supersededKnown:
			failedGuests := false
			for _, g := range run.Guests {
				failedGuests = failedGuests || !g.OK
			}
			state := map[string]string{
				"state": map[bool]string{true: "ok", false: "failed"}[run.OK], "attributed": boolText(failedGuests),
				"superseded": boolText(superseded), "end": unixText(run.End), "reason": run.Status, "storage": run.Storage,
			}
			if n, ok := strings.CutPrefix(run.Status, "WARNINGS: "); ok {
				state["warnings"] = n
				if run.Warning != "" {
					state["warning"] = run.Warning
				}
			}
			d.text(factBackupRun, state)
			if run.Storage != "" && (run.OK || blamesStorage(run.Status)) {
				raw, err := withRefs(entries[i].Raw, func(ref *refs) { ref.Storage = &[]string{"storage/" + run.Node + "/" + run.Storage} })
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
	// Status is running or stopped in the answer of GET .../status, the
	// task's result in the cluster's list.
	Status string `json:"status"`
}

// readBackups reads the backup history of the online nodes whose every task
// the token sees, false when a read failed. A node that is not read (offline,
// or the token sees only its own tasks there) leaves the history open: any
// guest's last backup may be there.
func readBackups(ctx context.Context, client *proxmox.Client) (proxmox.BackupHistory, bool) {
	nodes, err := listNodes(ctx, client)
	if err != nil {
		return proxmox.BackupHistory{}, false
	}
	c := cluster{client: client, nodes: nodes}
	var read []string
	whole := true
	for _, n := range nodes {
		if n.online() && c.nodeTasks(ctx, n.Node) {
			read = append(read, n.Node)
		} else {
			whole = false
		}
	}
	history, err := client.Backups(ctx, read)
	if err != nil {
		return proxmox.BackupHistory{}, false
	}
	if !whole {
		history.LeaveAllOpen()
	}
	return history, true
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

// withRefs changes the references of an entry: a guest's storage of its last,
// failed backup, or the storage a backup task wrote to.
func withRefs(raw json.RawMessage, change func(*refs)) (json.RawMessage, error) {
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
	change(&ref)
	return withField(raw, refsField, ref)
}
