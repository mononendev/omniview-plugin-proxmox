package hostview

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// fakeBroker is a broker that selects as the broker does, or, when old,
// ignores the control-group selector as a broker built before it does.
type fakeBroker struct {
	records  map[string][]*v1.Record
	old      bool
	calls    []string
	requests []*v1.Request
}

func (f *fakeBroker) Call(_ context.Context, request *v1.Request) (*v1.Batch, error) {
	f.calls = append(f.calls, "call:"+request.GetProbe())
	f.requests = append(f.requests, request)
	return &v1.Batch{}, nil
}

func (f *fakeBroker) Snapshot(_ context.Context, request *v1.Request, each func(*v1.Record) error) (*v1.Metadata, error) {
	f.calls = append(f.calls, "snapshot:"+request.GetProbe())
	f.requests = append(f.requests, request)
	filter := request.GetFilter()
	for _, r := range f.records[request.GetProbe()] {
		if p := r.GetProcess(); p != nil {
			if filter.GetPid() != 0 && p.GetRef().GetPid() != filter.GetPid() {
				continue
			}
			if subtree := filter.GetCgroupSubtree(); subtree != "" && !f.old {
				if path := groupPath(p.GetCgroup()); path != "/"+subtree && !strings.HasPrefix(path, "/"+subtree+"/") {
					continue
				}
			}
		}
		if s := r.GetSocket(); s != nil && filter.GetState() != "" && s.GetState() != filter.GetState() {
			continue
		}
		if err := each(r); err != nil {
			return nil, err
		}
	}
	return &v1.Metadata{ObservedUnixNano: 1, Limitations: []string{"cpu_cores baseline unavailable: 3"}}, nil
}

// process is a process record; cores < 0 has no CPU rate.
func process(pid uint32, name, cgroup string, cores float64, rss uint64) *v1.Record {
	p := &v1.Process{Ref: &v1.ProcessRef{Pid: pid, StartToken: uint64(pid) * 7}, Name: name, State: "S", UserId: "0",
		RssBytes: new(rss), Threads: new(uint32(1)), CpuUserNs: new(uint64(1)), CpuSystemNs: new(uint64(1)), StartUnixNano: 1, Cgroup: cgroup}
	if cores >= 0 {
		p.CpuCores = new(cores)
	}
	return &v1.Record{Id: strconv.Itoa(int(pid)), Value: &v1.Record_Process{Process: p}}
}

// fits converts a view's answer as the action does, and checks the SDK's
// node and byte limits and the size of the encoded answer.
func fits(t *testing.T, out map[string]any) {
	t.Helper()
	value, err := resourcev2.ValueFromNative(out)
	if err != nil {
		t.Fatalf("the SDK refuses the answer: %v", err)
	}
	encoded, err := json.Marshal(value)
	if err != nil || len(encoded) > resourcev2.MaxDocumentBytes {
		t.Fatalf("encoded answer %d bytes: %v", len(encoded), err)
	}
}

func rowsOf(out map[string]any, key string) []map[string]any {
	var rows []map[string]any
	for _, r := range out[key].([]any) {
		rows = append(rows, r.(map[string]any))
	}
	return rows
}

// A node of 30,000 processes shows the 2,000 that use the most CPU, then
// memory, says how many of how many, and fits the SDK's limits.
func TestThirtyThousandProcessesAreOrderedAndCut(t *testing.T) {
	f := &fakeBroker{records: map[string][]*v1.Record{}}
	for i := range 30000 {
		cores := float64(i%997) / 100
		if i%10 == 0 {
			cores = -1
		}
		f.records["processes"] = append(f.records["processes"], process(uint32(i+1), "worker"+strconv.Itoa(i), "0::/lxc/201/ns/user.slice", cores, uint64(i)<<20))
	}
	out, err := Processes(t.Context(), f, Query{}, false)
	if err != nil {
		t.Fatal(err)
	}
	fits(t, out)
	rows := rowsOf(out, "processes")
	if out["shown"] != int64(MaxRows) || out["matched"] != int64(30000) || len(rows) != MaxRows {
		t.Fatalf("shown %v of %v, %d rows", out["shown"], out["matched"], len(rows))
	}
	if !slices.IsSortedFunc(rows, func(a, b map[string]any) int {
		if a["cpuCores"] != b["cpuCores"] {
			return -compareFloat(a["cpuCores"], b["cpuCores"])
		}
		return -compareFloat(float64(a["rssBytes"].(int64)), float64(b["rssBytes"].(int64)))
	}) || rows[0]["cpuCores"] != 9.96 {
		t.Fatalf("not by CPU, then memory: first %v", rows[0])
	}
	if l, _ := out["limitations"].([]any); len(l) != 1 || l[0] != "CPU could not be measured for 3 processes: they started within the measurement, or another view read them just before." {
		t.Fatalf("the broker's words for processes without a CPU rate: %v", out["limitations"])
	}
	if !slices.Equal(f.calls, []string{"call:processes", "snapshot:processes"}) || f.requests[0].GetLimit() != 1 || !f.requests[0].GetRequireFresh() {
		t.Fatalf("the CPU rate needs a first collection before the read: %v", f.calls)
	}
}

func compareFloat(a, b any) int {
	x, y := a.(float64), b.(float64)
	switch {
	case x < y:
		return -1
	case x > y:
		return 1
	}
	return 0
}

// The longest texts a node can give still fit: the rows stop early, and the
// answer says how many it shows.
func TestRowsOfTheLongestTextsFit(t *testing.T) {
	f := &fakeBroker{records: map[string][]*v1.Record{}}
	long := strings.Repeat("\U0001F600", 5000)
	for i := range 30000 {
		r := process(uint32(i+1), long, "0::/"+strings.Repeat("\U0001F600", 2000), 1, 1)
		r.GetProcess().UserId, r.GetProcess().State = long, long
		r.GetProcess().Arguments = []string{long}
		f.records["processes"] = append(f.records["processes"], r)
	}
	out, err := Processes(t.Context(), f, Query{}, true)
	if err != nil {
		t.Fatal(err)
	}
	fits(t, out)
	if shown := out["shown"].(int64); shown == 0 || shown >= MaxRows || out["matched"] != int64(30000) {
		t.Fatalf("shown %v of %v", out["shown"], out["matched"])
	}
}

// A filter is applied before the cut: the least busy process is found.
func TestAFilterFindsWhatTheCutLeavesOut(t *testing.T) {
	f := &fakeBroker{records: map[string][]*v1.Record{}}
	for i := range 5000 {
		f.records["processes"] = append(f.records["processes"], process(uint32(i+1), "worker", "0::/system.slice/x.service", 1, 1<<20))
	}
	f.records["processes"] = append(f.records["processes"], process(9999, "sshd", "0::/system.slice/ssh.service", 0, 1))
	out, err := Processes(t.Context(), f, Query{Name: "SSH"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if rows := rowsOf(out, "processes"); len(rows) != 1 || rows[0]["pid"] != int64(9999) || out["matched"] != int64(1) {
		t.Fatalf("name filter: %v", rows)
	}
	if q := out["query"].(map[string]any); q["name"] != "SSH" {
		t.Fatalf("the answer does not repeat its query: %v", out["query"])
	}
	// The broker selects a PID and a guest of a known type.
	f.requests = nil
	if _, err := Processes(t.Context(), f, Query{PID: 9999, Guest: Guest{"lxc", 201}}, false); err != nil {
		t.Fatal(err)
	}
	if filter := f.requests[1].GetFilter(); filter.GetPid() != 9999 || filter.GetCgroupSubtree() != "lxc/201" {
		t.Fatalf("the broker was not asked to select: %v", filter)
	}
}

// The Host view of a guest asks the broker only for the guest's control
// group, and a broker that ignores it gives a clear error, never the node's
// processes as the guest's.
func TestTheGuestViewReadsOnlyItsGroup(t *testing.T) {
	f := &fakeBroker{records: map[string][]*v1.Record{"processes": {
		process(1, "systemd", "0::/init.scope", 0, 1),
		process(10, "kvm", "0::/qemu.slice/300.scope", 2, 1<<30),
		process(11, "kvm", "0::/qemu.slice/3000.scope", 1, 1<<30),
		process(12, "vhost-10", "0::/qemu.slice/300.scope", 0.5, 0),
	}}}
	read, err := guestProcesses(t.Context(), f, Guest{"qemu", 300}, Query{}, false)
	if err != nil {
		t.Fatal(err)
	}
	out := read.value(map[string]any{}, answerRoom)
	if rows := rowsOf(out, "processes"); len(rows) != 2 || rows[0]["pid"] != int64(10) || len(read.qemu) != 1 || read.qemu[0].GetRef().GetPid() != 10 {
		t.Fatalf("guest processes %v, qemu %v", rows, read.qemu)
	}
	for _, r := range f.requests {
		if r.GetFilter().GetCgroupSubtree() != "qemu.slice/300.scope" {
			t.Fatalf("a read of more than the guest's group: %v", r)
		}
	}
	// A name filter narrows the table, never the QEMU process the threads need.
	read, err = guestProcesses(t.Context(), f, Guest{"qemu", 300}, Query{Name: "vhost"}, false)
	if err != nil || len(rowsOf(read.value(map[string]any{}, answerRoom), "processes")) != 1 || len(read.qemu) != 1 {
		t.Fatalf("filtered guest view: %v %v", read, err)
	}
	f.old = true
	if _, err := guestProcesses(t.Context(), f, Guest{"qemu", 300}, Query{}, false); !errors.Is(err, ErrNoCgroupSelector) {
		t.Fatalf("an old broker: %v", err)
	}
}

// A node of 100,000 sockets shows the listening ones first, cut, with at
// most maxOwners owners each, and fits the SDK's limits.
func TestHundredThousandSocketsAreOrderedAndCut(t *testing.T) {
	f := &fakeBroker{records: map[string][]*v1.Record{}}
	for i := range 30000 {
		f.records["processes"] = append(f.records["processes"], process(uint32(i+1), "nginx", "0::/lxc/201/ns", -1, 0))
	}
	for i := range 100000 {
		state := "ESTABLISHED"
		if i%997 == 0 {
			state = "LISTEN"
		}
		var owners []*v1.ProcessRef
		for o := range 20 {
			pid := uint32((i+o)%30000 + 1)
			owners = append(owners, &v1.ProcessRef{Pid: pid, StartToken: uint64(pid) * 7})
		}
		f.records["network.sockets"] = append(f.records["network.sockets"], &v1.Record{Id: "s" + strconv.Itoa(i), Value: &v1.Record_Socket{Socket: &v1.Socket{
			Protocol: "tcp", Family: "ipv4", LocalAddress: "10.0.0.1", LocalPort: uint32(i % 65536), RemoteAddress: "10.0.0.2", RemotePort: 443,
			State: state, Owners: owners,
		}}})
	}
	out, err := Sockets(t.Context(), f, Query{})
	if err != nil {
		t.Fatal(err)
	}
	fits(t, out)
	rows := rowsOf(out, "sockets")
	listening := (100000 + 996) / 997
	if out["shown"] != int64(MaxRows) || out["matched"] != int64(100000) || rows[0]["state"] != "LISTEN" || rows[listening-1]["state"] != "LISTEN" || rows[listening]["state"] != "ESTABLISHED" {
		t.Fatalf("shown %v of %v; first %v", out["shown"], out["matched"], rows[0])
	}
	if owners := rows[0]["owners"].([]any); len(owners) != maxOwners || rows[0]["moreOwners"] != int64(20-maxOwners) || owners[0].(map[string]any)["guest"] != "lxc/201" {
		t.Fatalf("owners %v", rows[0])
	}
	// State and PID are the broker's to select; a guest is the owners'.
	if _, err := Sockets(t.Context(), f, Query{State: "LISTEN", Guest: Guest{VMID: 201}}); err != nil {
		t.Fatal(err)
	}
	if filter := f.requests[len(f.requests)-1].GetFilter(); filter.GetState() != "LISTEN" {
		t.Fatalf("the broker was not asked for the state: %v", filter)
	}
	out, err = Sockets(t.Context(), f, Query{Guest: Guest{VMID: 202}})
	if err != nil || out["matched"] != int64(0) {
		t.Fatalf("another guest's sockets: %v %v", out["matched"], err)
	}
}

func TestFailedServicesComeFirst(t *testing.T) {
	f := &fakeBroker{records: map[string][]*v1.Record{}}
	for i, s := range []struct{ name, active string }{{"b.service", "active"}, {"z.service", "failed"}, {"a.service", "inactive"}, {"c.service", "failed"}} {
		f.records["services"] = append(f.records["services"], &v1.Record{Id: strconv.Itoa(i), Value: &v1.Record_Service{Service: &v1.Service{Name: s.name, ActiveState: s.active}}})
	}
	out, err := Services(t.Context(), f, Query{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range rowsOf(out, "services") {
		names = append(names, r["name"].(string))
	}
	if !slices.Equal(names, []string{"c.service", "z.service", "b.service", "a.service"}) {
		t.Fatalf("order %v", names)
	}
	if out, _ := Services(t.Context(), f, Query{State: "FAILED"}); out["matched"] != int64(2) {
		t.Fatalf("state filter matched %v", out["matched"])
	}
}

// A watch's snapshot is taken whole: its start, records of one sequence,
// and its end; anything else is refused.
func TestASnapshotIsOneWholeCollection(t *testing.T) {
	record := &v1.Record{Id: "a"}
	var seen int
	each := func(*v1.Record) error { seen++; return nil }
	var c snapshotCut
	for i, b := range []*v1.Batch{
		{Kind: v1.EventKind_SNAPSHOT_START, Sequence: 4, Metadata: &v1.Metadata{Partial: true}},
		{Kind: v1.EventKind_SNAPSHOT, Sequence: 4, Records: []*v1.Record{record, record}},
		{Kind: v1.EventKind_SNAPSHOT_END, Sequence: 4},
	} {
		done, err := c.accept(b, each)
		if err != nil || done != (i == 2) {
			t.Fatalf("batch %d: %v %v", i, done, err)
		}
	}
	if seen != 2 || !c.meta.GetPartial() {
		t.Fatalf("seen %d, meta %v", seen, c.meta)
	}
	for _, batches := range [][]*v1.Batch{
		{{Kind: v1.EventKind_SNAPSHOT, Sequence: 1}},
		{{Kind: v1.EventKind_SNAPSHOT_START, Sequence: 1, Records: []*v1.Record{record}}},
		{{Kind: v1.EventKind_SNAPSHOT_START, Sequence: 1}, {Kind: v1.EventKind_SNAPSHOT, Sequence: 2}},
		{{Kind: v1.EventKind_SNAPSHOT_START, Sequence: 1}, {Kind: v1.EventKind_UPDATE, Sequence: 1}},
	} {
		var c snapshotCut
		var err error
		for _, b := range batches {
			if _, err = c.accept(b, each); err != nil {
				break
			}
		}
		if !errors.Is(err, errBrokenSnapshot) {
			t.Fatalf("%v accepted", batches)
		}
	}
}
