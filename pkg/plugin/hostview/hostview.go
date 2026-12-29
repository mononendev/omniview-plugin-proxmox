// Package hostview reads what runs on a node, through its broker, for views a
// person opens: processes with the guest that owns them, services, sockets,
// and disks and drives with their shelf and slot. It also maps what the node
// sees to Proxmox VE guests: a control group to a vmid, a tap or veth
// interface to a guest and its network device, a volume to a vmid.
//
// Every row comes from one broker read, and a process is named by its PID
// together with its start token: a guest is read from that same record's
// control group, so a reused PID never shows another process's guest.
//
// A view shows at most MaxRows rows, those that matter first, and says how
// many of how many it shows. Its Query is applied before the cut, in the
// broker's request where the broker can select, so a filter finds a row that
// the cut leaves out.
package hostview

import (
	"cmp"
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodetext"
)

// Guest is a Proxmox VE guest on the node: qemu or lxc, and its vmid.
type Guest struct {
	Type string
	VMID int
}

// Value is the guest as a view shows it.
func (g Guest) Value() map[string]any {
	return map[string]any{"type": g.Type, "vmid": int64(g.VMID), "id": g.Type + "/" + strconv.Itoa(g.VMID)}
}

// Subtree is the guest's control group relative to the cgroup2 root, as the
// broker selects processes by it: QEMU's scope, or the container's group.
func (g Guest) Subtree() string {
	if g.Type == "qemu" {
		return "qemu.slice/" + strconv.Itoa(g.VMID) + ".scope"
	}
	return "lxc/" + strconv.Itoa(g.VMID)
}

var (
	// qemuGroup is a VM's scope: QEMU and its helpers.
	qemuGroup = regexp.MustCompile(`^/qemu\.slice/([1-9][0-9]{2,8})\.scope(/|$)`)
	// lxcGroup is a container's group: its limits and all its tasks.
	lxcGroup = regexp.MustCompile(`^/lxc/([1-9][0-9]{2,8})(/|$)`)
	// tap and veth interfaces carry the guest and its network device.
	tapInterface  = regexp.MustCompile(`^tap([1-9][0-9]{2,8})i([0-9]+)$`)
	vethInterface = regexp.MustCompile(`^veth([1-9][0-9]{2,8})i([0-9]+)$`)
	// volumes of a guest, as LVM and ZFS name them.
	lvmVolume = regexp.MustCompile(`^[^-].*-(?:vm|base)--([1-9][0-9]{2,8})--(?:disk|cloudinit|state)`)
	zfsVolume = regexp.MustCompile(`(?:^|/)(?:vm|subvol|base)-([1-9][0-9]{2,8})-(?:disk|cloudinit|state)`)
)

// groupPath is the cgroup v2 path of a process's cgroup file: its "0::"
// line, or the text itself when it is one path. Cgroup v1 lines are no path.
func groupPath(cgroup string) string {
	for line := range strings.SplitSeq(cgroup, "\n") {
		if path, ok := strings.CutPrefix(line, "0::"); ok {
			return path
		}
	}
	return cgroup
}

// GuestOfGroup is the guest whose control group holds a process, from its
// cgroup file as /proc/<pid>/cgroup gives it ("0::/qemu.slice/300.scope")
// or the path alone. The host-side lxc monitor and pve-container@ units are
// not the guest's.
func GuestOfGroup(cgroup string) (Guest, bool) {
	path := groupPath(cgroup)
	if m := qemuGroup.FindStringSubmatch(path); m != nil {
		vmid, _ := strconv.Atoi(m[1])
		return Guest{Type: "qemu", VMID: vmid}, true
	}
	if m := lxcGroup.FindStringSubmatch(path); m != nil {
		vmid, _ := strconv.Atoi(m[1])
		return Guest{Type: "lxc", VMID: vmid}, true
	}
	return Guest{}, false
}

// GuestOfInterface is the guest and network device (net<n>) of a tap or
// veth interface. Firewall helpers (fwbr, fwln, fwpr) are not a guest's.
func GuestOfInterface(name string) (Guest, int, bool) {
	for _, c := range []struct {
		re  *regexp.Regexp
		typ string
	}{{tapInterface, "qemu"}, {vethInterface, "lxc"}} {
		if m := c.re.FindStringSubmatch(name); m != nil {
			vmid, _ := strconv.Atoi(m[1])
			device, _ := strconv.Atoi(m[2])
			return Guest{Type: c.typ, VMID: vmid}, device, true
		}
	}
	return Guest{}, 0, false
}

// VMIDOfVolume is the vmid a block device's LVM or ZFS name belongs to.
// The name says the vmid, not whether it is a VM or a container.
func VMIDOfVolume(dm, zvol string) (int, bool) {
	for _, c := range []struct {
		re   *regexp.Regexp
		name string
	}{{lvmVolume, dm}, {zfsVolume, zvol}} {
		if m := c.re.FindStringSubmatch(c.name); m != nil {
			vmid, _ := strconv.Atoi(m[1])
			return vmid, true
		}
	}
	return 0, false
}

// Bounds of one view, and of the node's text in it.
const (
	// MaxRows is the most rows a view shows: as many as a person can use.
	MaxRows = 2000
	// maxOwners is the most owners a socket row names.
	maxOwners = 4
	// maxAnswerText and maxAnswerValues bound a view's answer below what the
	// host carries: its text, keys included, and its values. The host's
	// tagged form of an answer counts three of its 262,144 nodes for each
	// value. Rows stop before a bound, and the answer says how many it shows.
	maxAnswerText   = 8 << 20
	maxAnswerValues = 75000
	maxName         = 256
	maxText         = 1024
	maxCommandLine  = 4096
	// cpuPrime is how long a view waits after its first collection, so
	// that the broker has a sample of each process to measure from. The
	// broker measures over the time since its newest sample of a process
	// that is at least 250 ms old, which another view's read can make
	// shorter than cpuPrime; the answer does not say how long.
	cpuPrime = time.Second
)

// name and text are the node's words, cleaned and bounded.
func name(s string) string { return nodetext.Clean(s, maxName) }
func text(s string) string { return nodetext.Clean(s, maxText) }

// ErrNoCgroupSelector is a broker that returned a process outside the
// control group it was asked for: a broker that cannot select by it.
var ErrNoCgroupSelector = errors.New("hostview: the broker does not select processes by control group")

// errBrokenSnapshot is a watch that did not stream one whole collection.
var errBrokenSnapshot = errors.New("hostview: the broker's snapshot is not one whole collection")

// Source is the broker as the views read it.
type Source interface {
	// Snapshot gives every record of one fresh collection of a probe to
	// each, and returns the collection's metadata.
	Snapshot(ctx context.Context, request *v1.Request, each func(*v1.Record) error) (*v1.Metadata, error)
	// Call runs one request.
	Call(ctx context.Context, request *v1.Request) (*v1.Batch, error)
}

// Of is a broker client as a Source.
func Of(c *client.Client) Source { return clientSource{c} }

type clientSource struct{ c *client.Client }

func (s clientSource) Call(ctx context.Context, request *v1.Request) (*v1.Batch, error) {
	return s.c.Call(ctx, request)
}

// Snapshot reads the first snapshot of a watch: the broker streams it from
// one collection, however many records it holds, where pages of a list may
// each start a collection of their own. The watch ends with the snapshot.
func (s clientSource) Snapshot(ctx context.Context, request *v1.Request, each func(*v1.Record) error) (*v1.Metadata, error) {
	watch, err := s.c.Watch(ctx, &v1.Request{
		Probe: request.GetProbe(), Operation: v1.Operation_WATCH, Fields: request.GetFields(),
		Filter: request.GetFilter(), RequireFresh: true,
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = watch.Close() }()
	var cut snapshotCut
	for {
		batches, err := watch.RecvBatch(ctx)
		if err != nil {
			return nil, err
		}
		for _, b := range batches {
			if done, err := cut.accept(b, each); err != nil || done {
				return cut.meta, err
			}
		}
	}
}

// snapshotCut follows one snapshot of a watch: its start, its records and
// its end, all of one sequence.
type snapshotCut struct {
	started  bool
	sequence uint64
	meta     *v1.Metadata
}

func (c *snapshotCut) accept(b *v1.Batch, each func(*v1.Record) error) (bool, error) {
	if !c.started {
		if b.GetKind() != v1.EventKind_SNAPSHOT_START || len(b.GetRecords()) != 0 {
			return false, errBrokenSnapshot
		}
		c.started, c.sequence, c.meta = true, b.GetSequence(), b.GetMetadata()
		return false, nil
	}
	if b.GetSequence() != c.sequence {
		return false, errBrokenSnapshot
	}
	switch b.GetKind() {
	case v1.EventKind_SNAPSHOT:
		for _, r := range b.GetRecords() {
			if err := each(r); err != nil {
				return false, err
			}
		}
		return false, nil
	case v1.EventKind_SNAPSHOT_END:
		if len(b.GetRecords()) != 0 {
			return false, errBrokenSnapshot
		}
		return true, nil
	default:
		return false, errBrokenSnapshot
	}
}

// Query narrows a view before its rows are ordered and cut. A zero field
// selects every row.
type Query struct {
	// Name is text that a row's name holds, in any case.
	Name string
	// PID is a process: the process, the sockets it owns, or the service
	// whose main process it is.
	PID uint32
	// Guest is the guest that rows belong to. Without a Type it is the
	// guest of that vmid, whichever type it is.
	Guest Guest
	// State is a process's state, a socket's state, or a service's active
	// or sub state.
	State string
}

// Value is the query as the answer repeats it.
func (q Query) Value() map[string]any {
	out := map[string]any{}
	if q.Name != "" {
		out["name"] = q.Name
	}
	if q.PID != 0 {
		out["pid"] = int64(q.PID)
	}
	if q.Guest.VMID != 0 {
		out["guest"] = strings.TrimPrefix(q.Guest.Type+"/"+strconv.Itoa(q.Guest.VMID), "/")
	}
	if q.State != "" {
		out["state"] = q.State
	}
	return out
}

// names reports whether one of a row's names holds q.Name.
func (q Query) names(names ...string) bool {
	if q.Name == "" {
		return true
	}
	want := strings.ToLower(q.Name)
	return slices.ContainsFunc(names, func(n string) bool { return strings.Contains(strings.ToLower(n), want) })
}

// guest reports whether a row of guest g (ok false: of no guest) is q's.
func (q Query) guest(g Guest, ok bool) bool {
	return q.Guest.VMID == 0 || ok && g.VMID == q.Guest.VMID && (q.Guest.Type == "" || g.Type == q.Guest.Type)
}

// best keeps the first MaxRows rows of an order while rows stream by, and
// counts every row it was given: it holds at most twice MaxRows at once.
type best[T any] struct {
	order   func(a, b T) int
	rows    []T
	matched int
}

func (b *best[T]) add(row T) {
	b.matched++
	b.rows = append(b.rows, row)
	if len(b.rows) == 2*MaxRows {
		b.trim()
	}
}

func (b *best[T]) trim() {
	slices.SortStableFunc(b.rows, b.order)
	if len(b.rows) > MaxRows {
		clear(b.rows[MaxRows:])
		b.rows = b.rows[:MaxRows]
	}
}

// room is what is left of an answer's bounds.
type room struct{ text, values int }

// answerRoom is the room of a whole answer.
var answerRoom = room{text: maxAnswerText, values: maxAnswerValues}

// less is the room left after value, and whether value fits.
func (r room) less(value any) (room, bool) {
	text, values := size(value)
	r.text, r.values = r.text-text, r.values-values
	return r, r.text >= 0 && r.values >= 0
}

// size is the text, keys included, and the number of values of a value.
func size(value any) (text, values int) {
	switch v := value.(type) {
	case string:
		return len(v), 1
	case map[string]any:
		values = 1
		for key, item := range v {
			t, n := size(item)
			text, values = text+len(key)+t, values+n
		}
		return text, values
	case []any:
		values = 1
		for _, item := range v {
			t, n := size(item)
			text, values = text+t, values+n
		}
		return text, values
	default:
		return 8, 1
	}
}

// value is the kept rows under key, with how many it shows of how many
// matched. Rows stop before they pass what left has room for.
func (b *best[T]) value(key string, left room, row func(T) map[string]any) map[string]any {
	b.trim()
	rows := make([]any, 0, len(b.rows))
	for _, r := range b.rows {
		value := row(r)
		next, ok := left.less(value)
		if !ok {
			break
		}
		left = next
		rows = append(rows, value)
	}
	return map[string]any{key: rows, "shown": int64(len(rows)), "matched": int64(b.matched)}
}

// descending orders present values from the highest; absent ones last.
func descending[T cmp.Ordered](a, b *T) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return 1
	case b == nil:
		return -1
	default:
		return cmp.Compare(*b, *a)
	}
}

// processFields are the process fields a view reads; arguments only when
// the person's connection lets them see command lines.
func processFields(commandLines bool) []string {
	fields := []string{"ref", "parent_pid", "name", "state", "user_id", "cpu_user_ns", "cpu_system_ns",
		"cpu_cores", "rss_bytes", "threads", "start_unix_nano", "cgroup"}
	if commandLines {
		fields = append(fields, "executable", "arguments")
	}
	return fields
}

// processKey is a process's identity: its PID and its start token.
func processKey(ref *v1.ProcessRef) string {
	return strconv.FormatUint(uint64(ref.GetPid()), 10) + ":" + strconv.FormatUint(ref.GetStartToken(), 10)
}

func processRow(p *v1.Process, commandLines bool) map[string]any {
	row := map[string]any{
		"id": processKey(p.GetRef()), "pid": int64(p.GetRef().GetPid()), "startToken": strconv.FormatUint(p.GetRef().GetStartToken(), 10),
		"parentPid": int64(p.GetParentPid()), "name": name(p.GetName()), "state": name(p.GetState()), "user": name(p.GetUserId()),
	}
	if p.RssBytes != nil {
		row["rssBytes"] = int64(p.GetRssBytes())
	}
	if p.Threads != nil {
		row["threads"] = int64(p.GetThreads())
	}
	if p.CpuUserNs != nil && p.CpuSystemNs != nil {
		row["cpuSeconds"] = float64(p.GetCpuUserNs()+p.GetCpuSystemNs()) / 1e9
	}
	if p.CpuCores != nil {
		row["cpuCores"] = p.GetCpuCores()
	}
	if p.GetStartUnixNano() > 0 {
		row["started"] = time.Unix(0, p.GetStartUnixNano()).UTC().Format(time.RFC3339)
	}
	if group := groupPath(p.GetCgroup()); strings.HasPrefix(group, "/") {
		row["group"] = text(group)
	}
	if guest, ok := GuestOfGroup(p.GetCgroup()); ok {
		row["guest"] = guest.Value()
	}
	if commandLines && len(p.GetArguments()) != 0 {
		row["commandLine"] = nodetext.Clean(strings.Join(p.GetArguments(), " "), maxCommandLine)
	}
	return row
}

// processOrder puts the processes using the most CPU first, then those
// using the most memory; PID and start token keep the order stable.
func processOrder(a, b *v1.Process) int {
	return cmp.Or(descending(a.CpuCores, b.CpuCores), descending(a.RssBytes, b.RssBytes),
		cmp.Compare(a.GetRef().GetPid(), b.GetRef().GetPid()), cmp.Compare(a.GetRef().GetStartToken(), b.GetRef().GetStartToken()))
}

// readProcesses streams the processes q selects into the first MaxRows by
// processOrder. A PID and a guest of a known type are selected by the
// broker; the broker's choice of a guest is checked on every record, so a
// broker that cannot select by control group is ErrNoCgroupSelector, never
// another guest's processes. each, when set, sees every process of the
// selected guest before the other filters.
//
// The CPU column is a rate: the broker measures it between two of its
// collections, so a first collection starts cpuPrime before the read.
func readProcesses(ctx context.Context, src Source, q Query, commandLines bool, each func(*v1.Process)) (*best[*v1.Process], *v1.Metadata, error) {
	request := &v1.Request{Probe: "processes", Fields: processFields(commandLines)}
	if q.PID != 0 || q.Guest.Type != "" {
		request.Filter = &v1.Filter{Pid: q.PID}
		if q.Guest.Type != "" {
			request.Filter.CgroupSubtree = q.Guest.Subtree()
		}
	}
	if _, err := src.Call(ctx, &v1.Request{Probe: request.GetProbe(), Fields: request.GetFields(), Filter: request.GetFilter(), Limit: 1, RequireFresh: true}); err != nil {
		return nil, nil, err
	}
	window := time.NewTimer(cpuPrime)
	defer window.Stop()
	select {
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	case <-window.C:
	}
	top := &best[*v1.Process]{order: processOrder}
	meta, err := src.Snapshot(ctx, request, func(r *v1.Record) error {
		p := r.GetProcess()
		if p == nil {
			return nil
		}
		owner, owned := GuestOfGroup(p.GetCgroup())
		if q.Guest.Type != "" && (!owned || owner != q.Guest) {
			return ErrNoCgroupSelector
		}
		if each != nil {
			each(p)
		}
		if q.guest(owner, owned) && q.names(p.GetName()) && (q.State == "" || strings.EqualFold(q.State, p.GetState())) {
			top.add(p)
		}
		return nil
	})
	return top, meta, err
}

// Processes are the node's processes that q selects, each with the guest
// that owns it: the MaxRows using the most CPU, as the broker measured it
// over its last interval, then the most memory.
func Processes(ctx context.Context, src Source, q Query, commandLines bool) (map[string]any, error) {
	top, meta, err := readProcesses(ctx, src, q, commandLines, nil)
	if err != nil {
		return nil, err
	}
	out := top.value("processes", answerRoom, func(p *v1.Process) map[string]any { return processRow(p, commandLines) })
	out["commandLines"] = commandLines
	return answer(meta, q, out), nil
}

// serviceRank puts failed services first, then those that run or change.
func serviceRank(active string) int {
	switch active {
	case "failed":
		return 0
	case "active", "reloading", "activating", "deactivating", "refreshing":
		return 1
	default:
		return 2
	}
}

// Services are the node's systemd services that q selects: failed ones
// first, then running ones, each by name.
func Services(ctx context.Context, src Source, q Query) (map[string]any, error) {
	top := &best[*v1.Service]{order: func(a, b *v1.Service) int {
		return cmp.Or(cmp.Compare(serviceRank(a.GetActiveState()), serviceRank(b.GetActiveState())), strings.Compare(a.GetName(), b.GetName()))
	}}
	meta, err := src.Snapshot(ctx, &v1.Request{Probe: "services"}, func(r *v1.Record) error {
		s := r.GetService()
		if s != nil && q.names(s.GetName(), s.GetDescription()) && (q.PID == 0 || s.GetMainPid() == q.PID) &&
			(q.State == "" || strings.EqualFold(q.State, s.GetActiveState()) || strings.EqualFold(q.State, s.GetSubState())) {
			top.add(s)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return answer(meta, q, top.value("services", answerRoom, func(s *v1.Service) map[string]any {
		row := map[string]any{
			"name": name(s.GetName()), "description": text(s.GetDescription()), "load": name(s.GetLoadState()),
			"active": name(s.GetActiveState()), "sub": name(s.GetSubState()),
		}
		if s.GetMainPid() != 0 {
			row["mainPid"] = int64(s.GetMainPid())
		}
		if s.LastExitStatus != nil {
			row["lastExitStatus"] = int64(s.GetLastExitStatus())
		}
		return row
	})), nil
}

// SocketStates are the states a socket view selects by, as the broker names them.
var SocketStates = []string{"LISTEN", "UNCONN", "ESTABLISHED", "SYN_SENT", "SYN_RECV", "FIN_WAIT1", "FIN_WAIT2",
	"TIME_WAIT", "CLOSE", "CLOSE_WAIT", "LAST_ACK", "CLOSING", "NEW_SYN_RECV", "BOUND_INACTIVE"}

// socketRank puts sockets that wait for peers first: listening TCP, then
// unconnected UDP.
func socketRank(state string) int {
	switch state {
	case "LISTEN":
		return 0
	case "UNCONN":
		return 1
	default:
		return 2
	}
}

// owner is a socket's owning process as the process read names it.
type owner struct {
	name  string
	guest Guest
	owned bool
}

// Sockets are the node's sockets in its own network namespace that q
// selects, each with the processes that own it, named and given their guest
// from one process read: listening ones first, then by local address. The
// PID and state are selected by the broker.
func Sockets(ctx context.Context, src Source, q Query) (map[string]any, error) {
	owners := map[string]owner{}
	if _, err := src.Snapshot(ctx, &v1.Request{Probe: "processes", Fields: []string{"ref", "name", "cgroup"}}, func(r *v1.Record) error {
		if p := r.GetProcess(); p != nil {
			guest, owned := GuestOfGroup(p.GetCgroup())
			owners[processKey(p.GetRef())] = owner{name: p.GetName(), guest: guest, owned: owned}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	request := &v1.Request{Probe: "network.sockets"}
	if q.PID != 0 || q.State != "" {
		request.Filter = &v1.Filter{Pid: q.PID, State: q.State}
	}
	top := &best[*v1.Record]{order: func(a, b *v1.Record) int {
		x, y := a.GetSocket(), b.GetSocket()
		return cmp.Or(cmp.Compare(socketRank(x.GetState()), socketRank(y.GetState())),
			strings.Compare(endpoint(x.GetLocalAddress(), x.GetLocalPort()), endpoint(y.GetLocalAddress(), y.GetLocalPort())),
			strings.Compare(endpoint(x.GetRemoteAddress(), x.GetRemotePort()), endpoint(y.GetRemoteAddress(), y.GetRemotePort())),
			strings.Compare(a.GetId(), b.GetId()))
	}}
	meta, err := src.Snapshot(ctx, request, func(r *v1.Record) error {
		s := r.GetSocket()
		if s == nil {
			return nil
		}
		names := []string{endpoint(s.GetLocalAddress(), s.GetLocalPort()), endpoint(s.GetRemoteAddress(), s.GetRemotePort())}
		guest := q.Guest.VMID == 0
		for _, ref := range s.GetOwners() {
			o := owners[processKey(ref)]
			names = append(names, o.name)
			guest = guest || q.guest(o.guest, o.owned)
		}
		if guest && q.names(names...) {
			top.add(r)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return answer(meta, q, top.value("sockets", answerRoom, func(r *v1.Record) map[string]any {
		s := r.GetSocket()
		rows := []any{}
		for _, ref := range s.GetOwners()[:min(len(s.GetOwners()), maxOwners)] {
			row := map[string]any{"pid": int64(ref.GetPid())}
			// The owner is named only when the process read has the same lifetime.
			if o, ok := owners[processKey(ref)]; ok {
				row["name"] = name(o.name)
				if o.owned {
					row["guest"] = o.guest.Value()["id"]
				}
			}
			rows = append(rows, row)
		}
		out := map[string]any{
			"id": text(r.GetId()), "protocol": name(s.GetProtocol()), "family": name(s.GetFamily()),
			"local": endpoint(s.GetLocalAddress(), s.GetLocalPort()), "remote": endpoint(s.GetRemoteAddress(), s.GetRemotePort()),
			"state": name(s.GetState()), "owners": rows, "ownershipComplete": s.GetOwnershipComplete(),
		}
		if more := len(s.GetOwners()) - maxOwners; more > 0 {
			out["moreOwners"] = int64(more)
		}
		return out
	})), nil
}

func endpoint(address string, port uint32) string {
	if strings.Contains(address, ":") {
		address = "[" + address + "]"
	}
	return name(address) + ":" + strconv.FormatUint(uint64(port), 10)
}

// Drives are the node's block devices that q selects, by name, with their
// drive, its shelf and slot when an enclosure tells them, and the guest a
// volume belongs to.
func Drives(ctx context.Context, c *client.Client, q Query) (map[string]any, error) {
	topology, err := c.DriveTopology(ctx)
	if err != nil {
		return nil, err
	}
	return drives(topology, q), nil
}

func drives(topology *client.DriveTopology, q Query) map[string]any {
	enclosures := map[string]*v1.Enclosure{}
	for _, r := range topology.Batch.GetRecords() {
		if e := r.GetEnclosure(); e != nil {
			enclosures[r.GetId()] = e
		}
	}
	slots := map[string]*v1.DriveSlot{}
	for _, s := range topology.Slots {
		if s.GetDriveKey() != "" {
			slots[s.GetDriveKey()] = s
		}
	}
	top := &best[*v1.DiskDetails]{order: func(a, b *v1.DiskDetails) int { return strings.Compare(a.GetName(), b.GetName()) }}
	for _, d := range topology.Disks {
		vmid, ok := VMIDOfVolume(d.GetDeviceMapperName(), d.GetZvolName())
		drive := d.GetDrive()
		if (q.Guest.VMID == 0 || ok && vmid == q.Guest.VMID) &&
			q.names(d.GetName(), d.GetDeviceMapperName(), d.GetZvolName(), drive.GetModel(), drive.GetSerial()) {
			top.add(d)
		}
	}
	out := top.value("disks", answerRoom, func(d *v1.DiskDetails) map[string]any {
		row := map[string]any{"name": name(d.GetName()), "virtual": d.GetVirtualDevice(), "removable": d.GetRemovable()}
		if d.SizeBytes != nil {
			row["sizeBytes"] = int64(d.GetSizeBytes())
		}
		if d.ByPath != nil {
			row["path"] = text(d.GetByPath())
		}
		if d.DeviceMapperName != nil {
			row["volume"] = text(d.GetDeviceMapperName())
		}
		if d.ZvolName != nil {
			row["volume"] = text(d.GetZvolName())
		}
		if len(d.GetHolders()) != 0 {
			row["holders"] = text(strings.Join(d.GetHolders(), ", "))
		}
		if vmid, ok := VMIDOfVolume(d.GetDeviceMapperName(), d.GetZvolName()); ok {
			row["vmid"] = int64(vmid)
		}
		if drive := d.GetDrive(); drive.GetKey() != "" {
			row["drive"] = driveValue(drive)
			if slot, ok := slots[drive.GetKey()]; ok {
				row["slot"] = slotValue(slot, enclosures[slot.GetEnclosureId()])
			}
		}
		return row
	})
	out["enclosures"], out["partial"] = int64(len(enclosures)), topology.Partial()
	return answer(topology.Batch.GetMetadata(), q, out)
}

func driveValue(d *v1.DriveRef) map[string]any {
	out := map[string]any{"key": name(d.GetKey()), "transport": enumWord(d.GetTransport().String(), "DRIVE_TRANSPORT_")}
	for key, value := range map[string]*string{"serial": d.Serial, "model": d.Model, "vendor": d.Vendor, "wwn": d.Wwn} {
		if value != nil {
			out[key] = name(*value)
		}
	}
	return out
}

// slotValue is a drive's place: its shelf (enclosure) and slot, and how sure
// the broker is of the join.
func slotValue(s *v1.DriveSlot, e *v1.Enclosure) map[string]any {
	out := map[string]any{"evidence": string(client.DriveSlotEvidence(s))}
	if s.SlotNumber != nil {
		out["slot"] = int64(s.GetSlotNumber())
	}
	if s.Label != nil {
		out["label"] = name(s.GetLabel())
	}
	if e != nil {
		shelf := strings.TrimSpace(e.GetVendor() + " " + e.GetProduct())
		if e.LogicalIdentifier != nil {
			shelf = strings.TrimSpace(shelf + " " + strconv.FormatUint(e.GetLogicalIdentifier(), 16))
		}
		out["shelf"] = name(shelf)
	}
	if s.GetPredictedFailure() || s.GetFaultSensed() {
		out["fault"] = true
	}
	return out
}

// guestInterfaces are guest's network interfaces on the node, each with its
// network device and bridge.
func guestInterfaces(ctx context.Context, src Source, guest Guest) ([]any, error) {
	var all []*v1.Interface
	if _, err := src.Snapshot(ctx, &v1.Request{Probe: "network.interfaces"}, func(r *v1.Record) error {
		if i := r.GetInterface(); i != nil {
			all = append(all, i)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	names := map[uint32]string{}
	for _, i := range all {
		names[i.GetIndex()] = i.GetName()
	}
	rows := []any{}
	for _, i := range all {
		g, device, ok := GuestOfInterface(i.GetName())
		if !ok || g != guest {
			continue
		}
		row := map[string]any{"name": name(i.GetName()), "up": i.GetUp(), "rxBytes": int64(i.GetRxBytes()), "txBytes": int64(i.GetTxBytes()),
			"guest": g.Value(), "device": "net" + strconv.Itoa(device)}
		if bridge := names[i.GetMasterIndex()]; i.GetMasterIndex() != 0 && bridge != "" {
			row["bridge"] = name(bridge)
		}
		if i.GetHardwareAddress() != "" {
			row["mac"] = name(i.GetHardwareAddress())
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// answer adds the read's time, limits and query to a view's rows. The
// broker's note that a process has no CPU rate yet is not a limit: such a
// process started within the window, and its CPU stays empty.
func answer(meta *v1.Metadata, q Query, out map[string]any) map[string]any {
	if meta.GetObservedUnixNano() > 0 {
		out["time"] = time.Unix(0, meta.GetObservedUnixNano()).UTC().Format(time.RFC3339Nano)
	}
	limitations := []any{}
	for _, l := range meta.GetLimitations() {
		if n, ok := strings.CutPrefix(l, "cpu_cores baseline unavailable: "); ok {
			// The broker measures a rate between two of its own samples of a
			// process at least 250 ms apart.
			if count, err := strconv.ParseUint(n, 10, 32); err == nil {
				l = "CPU could not be measured for " + strconv.FormatUint(count, 10) +
					" processes: they started within the measurement, or another view read them just before."
			}
		}
		limitations = append(limitations, text(l))
	}
	if len(limitations) != 0 {
		out["limitations"] = limitations
	}
	if meta.GetPartial() {
		out["partial"] = true
	}
	if query := q.Value(); len(query) != 0 {
		out["query"] = query
	}
	return out
}

func enumWord(name, prefix string) string { return strings.ToLower(strings.TrimPrefix(name, prefix)) }
