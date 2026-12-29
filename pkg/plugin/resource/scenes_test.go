package resource

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/eval"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// The checks are judged here as the host judges them: on the facts that the
// plugin's source stream carries, after the wire, with the evaluator of the
// host. A scene is a cluster at a moment of normal work, or of a fault.

var sceneNow = time.Date(2026, 12, 28, 20, 0, 0, 0, time.UTC)

type sceneNode struct {
	name    string
	status  string // online, offline, unknown
	uptime  time.Duration
	hastate string
	// lrm is the age of the last report of its HA LRM; 0: a few seconds.
	lrm time.Duration
}

type sceneGuest struct {
	typ, node, status, lock, hastate string
	vmid                             int
	onboot                           bool
	// created is how long ago the guest was made; 0: a year.
	created time.Duration
}

func (g sceneGuest) id() string    { return fmt.Sprintf("%s/%d", g.typ, g.vmid) }
func (g sceneGuest) vmidS() string { return fmt.Sprint(g.vmid) }

type sceneStorage struct {
	node, name, status string
	shared             bool
}

// scene is a cluster: its answers, keyed as recordedPVE keys them.
type scene struct {
	served *recordedPVE
	// at is the time of the scene's client; sceneNow when zero.
	at      time.Time
	answers map[string]any
	nodes   []sceneNode
	guests  []sceneGuest
}

func unix(d time.Duration) int64 { return sceneNow.Add(-d).Unix() }

// newScene answers for a cluster whose token is root-like and sees
// everything, that has one enabled backup job of every guest, no task
// running, and whose nodes started every guest set to start at boot.
func newScene(nodes []sceneNode, storages []sceneStorage, guests []sceneGuest) *scene {
	s := &scene{answers: map[string]any{}, nodes: nodes, guests: guests}
	a := s.answers
	var nodeEntries, statusEntries, lrm []map[string]any
	local, quorate := "", 0
	online := 0
	for _, n := range nodes {
		e := map[string]any{"id": "node/" + n.name, "type": "node", "node": n.name, "status": n.status, "maxmem": 64 << 30}
		if n.status == "online" {
			e["uptime"] = int64(n.uptime.Seconds())
			online++
			if local == "" {
				local = n.name
			}
		}
		if n.hastate != "" {
			e["hastate"] = n.hastate
		}
		nodeEntries = append(nodeEntries, e)
		lrm = append(lrm, map[string]any{"type": "lrm", "node": n.name, "timestamp": unix(max(n.lrm, 5*time.Second))})
		a["/access/permissions?path=/nodes/"+n.name] = map[string]any{"/nodes/" + n.name: map[string]int{"Sys.Audit": 1}}
		a["/nodes/"+n.name+"/tasks?typefilter=vzdump"] = []any{}
		a["/nodes/"+n.name+"/tasks?source=active"] = []any{}
		a["/nodes/"+n.name+"/tasks?typefilter=qmstart"] = []any{}
		a["/nodes/"+n.name+"/tasks?typefilter=vzstart"] = []any{}
		a["/nodes/"+n.name+"/certificates/info"] = []any{}
		a["/nodes/"+n.name+"/disks/zfs"] = []any{}
		a["/nodes/"+n.name+"/time"] = map[string]any{"time": sceneNow.Unix(), "localtime": sceneNow.Unix(), "timezone": "UTC"}
	}
	if online*2 > len(nodes) {
		quorate = 1
	}
	statusEntries = append(statusEntries, map[string]any{"type": "cluster", "quorate": quorate, "cluster-id": "abcdefghijklmnopqrst"})
	for _, n := range nodes {
		statusEntries = append(statusEntries, map[string]any{"type": "node", "name": n.name, "local": map[bool]int{true: 1}[n.name == local]})
	}
	a["/cluster/resources?type=node"] = nodeEntries
	a["/cluster/status"] = statusEntries
	a["/cluster/ha/status/current"] = lrm
	var storageEntries []map[string]any
	for _, st := range storages {
		e := map[string]any{"id": "storage/" + st.node + "/" + st.name, "type": "storage", "node": st.node, "storage": st.name,
			"plugintype": "dir", "status": st.status, "shared": map[bool]int{true: 1}[st.shared]}
		if st.status == "available" {
			e["disk"], e["maxdisk"] = 10, 100
		}
		storageEntries = append(storageEntries, e)
	}
	a["/cluster/resources?type=storage"] = storageEntries
	var guestEntries, included []map[string]any
	for _, g := range guests {
		e := map[string]any{"id": g.id(), "type": g.typ, "vmid": g.vmid, "node": g.node, "status": g.status, "maxmem": 1 << 30, "template": 0}
		if g.lock != "" {
			e["lock"] = g.lock
		}
		if g.hastate != "" {
			e["hastate"] = g.hastate
		}
		guestEntries = append(guestEntries, e)
		included = append(included, map[string]any{"id": g.vmid, "type": g.typ})
		created := g.created
		if created == 0 {
			created = 365 * 24 * time.Hour
		}
		a["/nodes/"+g.node+"/"+g.typ+"/"+g.vmidS()+"/config"] = map[string]any{
			"onboot": map[bool]int{true: 1}[g.onboot], "digest": "d" + g.vmidS(), "meta": fmt.Sprintf("creation-qemu=9.0.0,ctime=%d", unix(created)),
		}
		a["/nodes/"+g.node+"/"+g.typ+"/"+g.vmidS()+"/snapshot"] = []map[string]any{{"name": "current"}}
		a["/nodes/"+g.node+"/tasks?vmid="+g.vmidS()] = []any{}
	}
	a["/cluster/resources?type=vm"] = guestEntries
	a["/access/permissions"] = map[string]any{"/": map[string]int{"Sys.Audit": 1, "VM.Audit": 1}, "/vms": map[string]int{"VM.Audit": 1}, "/access": map[string]int{"Sys.Audit": 1}}
	a["/access/acl"] = []any{}
	a["/access/roles"] = []any{}
	a["/cluster/backup"] = []map[string]any{{"id": "nightly", "enabled": 1}}
	a["/cluster/backup/nightly/included_volumes"] = map[string]any{"children": included}
	a["/cluster/replication"] = []any{}
	a["/storage"] = []any{}
	a["/cluster/tasks"] = []any{}
	for _, n := range nodes {
		if n.status == "online" {
			s.booted(n.name, "OK")
		}
	}
	return s
}

// booted gives the node a startall task that ended a minute after its boot
// with status, and a log that starts its guests set to start at boot.
func (s *scene) booted(node, status string, log ...string) {
	var n sceneNode
	for _, candidate := range s.nodes {
		if candidate.name == node {
			n = candidate
		}
	}
	boot := sceneNow.Add(-n.uptime)
	upid := fmt.Sprintf("UPID:%s:00000EAC:0000144C:%08X:startall::root@pam:", node, boot.Unix())
	task := map[string]any{"upid": upid, "type": "startall", "id": "", "status": status, "starttime": boot.Unix() + 30, "endtime": boot.Unix() + 60}
	if status == "" {
		delete(task, "status")
		delete(task, "endtime")
	}
	if log == nil {
		for _, g := range s.guests {
			if g.node == node && g.onboot && g.hastate == "" {
				log = append(log, map[string]string{"qemu": "Starting VM ", "lxc": "Starting CT "}[g.typ]+g.vmidS())
			}
		}
		log = append(log, "TASK OK")
	}
	s.answers["/nodes/"+node+"/tasks?typefilter=startall"] = []any{task}
	s.answers["/nodes/"+node+"/tasks/"+upid+"/log"] = logLines(log...)
}

func logLines(lines ...string) []map[string]any {
	out := make([]map[string]any, len(lines))
	for i, l := range lines {
		out[i] = map[string]any{"n": i + 1, "t": l}
	}
	return out
}

// active makes tasks run on a node: type and id, which may be empty.
func (s *scene) active(node string, tasks ...[2]string) {
	var list []map[string]any
	for i, t := range tasks {
		list = append(list, map[string]any{
			"upid": fmt.Sprintf("UPID:%s:%08X:00000000:%08X:%s:%s:root@pam:", node, i, unix(time.Hour), t[0], t[1]),
			"type": t[0], "id": t[1], "status": "RUNNING", "starttime": unix(time.Hour),
		})
	}
	s.answers["/nodes/"+node+"/tasks?source=active"] = list
}

// client serves the scene to a plugin client whose time is sceneNow.
func (s *scene) client(t *testing.T) *proxmox.Client {
	t.Helper()
	r := &recordedPVE{answers: map[string]json.RawMessage{}}
	for k, v := range s.answers {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		r.answers[k] = data
	}
	s.served = r
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	client, err := proxmox.NewClient(proxmox.Cluster{ID: "c", URL: srv.URL, TokenID: "root@pam!t", TokenSecret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	client.SetClock(func() time.Time {
		s.served.mu.Lock()
		defer s.served.mu.Unlock()
		if s.at.IsZero() {
			return sceneNow
		}
		return s.at
	})
	return client
}

// set changes an answer of a scene whose client is made.
func (s *scene) set(key string, value any) {
	data, _ := json.Marshal(value)
	s.served.mu.Lock()
	s.served.answers[key] = data
	s.served.mu.Unlock()
}

// advance moves the time of the scene's client.
func (s *scene) advance(d time.Duration) {
	s.served.mu.Lock()
	if s.at.IsZero() {
		s.at = sceneNow
	}
	s.at = s.at.Add(d)
	s.served.mu.Unlock()
}

// reads counts the requests of the scene's client whose key has prefix.
func (s *scene) reads(prefix string) int {
	s.served.mu.Lock()
	defer s.served.mu.Unlock()
	n := 0
	for _, key := range s.served.asked {
		if strings.HasPrefix(key, prefix) {
			n++
		}
	}
	return n
}

// streamed is the facts of each object of a kind as the host gets them: the
// first snapshot of the kind's source, through the wire, admitted against the
// kind's declared facts as the SDK and the host admit them.
func streamed(t *testing.T, client *proxmox.Client, k *kind) map[string]map[string]resourcev2.FactValue {
	t.Helper()
	sink := &recordingSource{}
	p := pollSource{kind: k, client: client, target: resourcev2.ReadTarget{Provider: providerID, Authority: "a", Type: k.typ},
		binding: nativeRepresentation(), emit: sink, maxBatchItems: 100}
	if err := p.poll(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	return observedFacts(t, k, sink.observations)
}

func observedFacts(t *testing.T, k *kind, observations []resourcev2.SourceObservation) map[string]map[string]resourcev2.FactValue {
	t.Helper()
	out := map[string]map[string]resourcev2.FactValue{}
	for _, o := range observations {
		wire, err := resourcev2.ToProtoSourceObservation(o)
		if err != nil {
			t.Fatal(err)
		}
		got, err := resourcev2.FromProtoSourceObservation(wire)
		if err != nil {
			t.Fatal(err)
		}
		id := got.Record.Reference.Address.ID
		out[id] = map[string]resourcev2.FactValue{}
		if got.Derived == nil {
			continue
		}
		if err := resourcev2.ValidateDerivedFactsOf(got.Record.Reference.Address, k.resourceType(), *got.Derived); err != nil {
			t.Fatalf("%s: the host drops its facts: %v", id, err)
		}
		out[id] = got.Derived.Facts
	}
	return out
}

type factReader map[string]resourcev2.FactValue

func (f factReader) Lookup(name string) (resourcev2.FactValue, bool) {
	v, ok := f[name]
	return v, ok
}

type keepEvidence struct{}

func (keepEvidence) Redact(_ context.Context, _ *eval.Subject, _ string, value json.RawMessage) (json.RawMessage, error) {
	return value, nil
}

// judged is what each check said of each object, by object ID and check ID.
type judged map[string]map[string][]check.Result

// judge evaluates every check of the plugin on facts of a kind, at sceneNow.
func judge(t *testing.T, k *kind, facts map[string]map[string]resourcev2.FactValue, out judged) {
	t.Helper()
	lib, issues := eval.Compile(providerID, manifestPacks(t)...)
	if len(issues) > 0 {
		t.Fatalf("packs: %v", issues)
	}
	declared, err := eval.NewFacts(k.resourceType())
	if err != nil {
		t.Fatal(err)
	}
	for id, f := range facts {
		if out[id] == nil {
			out[id] = map[string][]check.Result{}
		}
		for _, c := range lib.Checks() {
			if !c.Matches(providerID, k.typ) {
				continue
			}
			program, issues := c.Program(eval.Env{Facts: declared})
			if program == nil {
				t.Fatalf("%s: %v", c.Data().ID, issues)
			}
			ev := eval.NewEvaluator(keepEvidence{})
			ev.Reset(eval.Subject{Source: id, Facts: factReader(f)})
			evaluations, _, err := ev.Evaluate(context.Background(), program, eval.Request{Now: sceneNow}, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range evaluations {
				out[id][c.Data().ID] = append(out[id][c.Data().ID], e.Result)
			}
		}
	}
}

// judgeScene judges every object of the scene's cluster.
func judgeScene(t *testing.T, s *scene) judged {
	t.Helper()
	client := s.client(t)
	out := judged{}
	for _, typ := range []string{typeNode, typeStorage, typeVM, typeContainer, typeTask} {
		k := kindOf(typ)
		judge(t, k, streamed(t, client, k), out)
	}
	return out
}

// quiet fails for every finding.
func (j judged) quiet(t *testing.T) {
	t.Helper()
	for _, id := range slices.Sorted(maps.Keys(j)) {
		for _, c := range slices.Sorted(maps.Keys(j[id])) {
			for _, r := range j[id][c] {
				if r.Outcome == check.OutcomeFire {
					t.Errorf("%s: %s fires: %s", id, c, r.Message)
				}
			}
		}
	}
}

// is fails unless check c says outcome of object id; a message, when given,
// is contained in the finding's.
func (j judged) is(t *testing.T, id, c string, outcome check.Outcome, message string) {
	t.Helper()
	results := j[id][c]
	if len(results) == 0 {
		t.Errorf("%s: %s did not judge it", id, c)
		return
	}
	for _, r := range results {
		if r.Outcome != outcome || !strings.Contains(r.Message, message) {
			t.Errorf("%s: %s is %s (%s %s %q), want %s %q", id, c, r.Outcome, r.Reason, r.Detail, r.Message, outcome, message)
		}
	}
}

func onlineNode(name string) sceneNode {
	return sceneNode{name: name, status: "online", uptime: 10 * 24 * time.Hour}
}

func vm(vmid int, node, status string) sceneGuest {
	return sceneGuest{typ: "qemu", vmid: vmid, node: node, status: status, onboot: true}
}

func ct(vmid int, node, status string) sceneGuest {
	return sceneGuest{typ: "lxc", vmid: vmid, node: node, status: status, onboot: true}
}

// A scheduled backup of 50 guests runs for hours as one vzdump task with no
// VMID: the guest it backs up now is locked, and no task of its own runs.
func TestNoiseScheduledBackupOfFiftyGuests(t *testing.T) {
	var guests []sceneGuest
	var finished []string
	for i := range 50 {
		guests = append(guests, vm(100+i, "pve1", "running"))
		finished = append(finished, fmt.Sprintf("INFO: Starting Backup of VM %d (qemu)", 100+i), fmt.Sprintf("INFO: Finished Backup of VM %d (00:04:00)", 100+i))
	}
	guests[17].lock = "backup"
	build := func() *scene {
		s := newScene([]sceneNode{onlineNode("pve1")}, []sceneStorage{{node: "pve1", name: "nas", status: "available", shared: true}}, guests)
		last := map[string]any{"upid": "UPID:pve1:00000001:00000000:6B300000:vzdump::root@pam:", "type": "vzdump", "id": "", "status": "OK",
			"starttime": unix(28 * time.Hour), "endtime": unix(22 * time.Hour)}
		s.answers["/nodes/pve1/tasks?typefilter=vzdump"] = []any{last}
		s.answers["/nodes/pve1/tasks/"+last["upid"].(string)+"/log"] = logLines(append([]string{"INFO: starting new backup job: vzdump --all 1 --storage nas --mode snapshot"}, finished...)...)
		return s
	}

	s := build()
	s.active("pve1", [2]string{"vzdump", ""})
	s.answers["/cluster/tasks"] = []map[string]any{{"upid": "UPID:pve1:00000002:00000000:6B310000:vzdump::root@pam:", "type": "vzdump", "id": "", "node": "pve1", "starttime": unix(3 * time.Hour)}}
	j := judgeScene(t, s)
	j.quiet(t)
	j.is(t, "qemu/117", "proxmox/vm.locked", check.OutcomeClear, "")
	j.is(t, "qemu/117", "proxmox/vm.backup-failed", check.OutcomeClear, "")

	// The lock stays after the job: it fires.
	j = judgeScene(t, build())
	j.is(t, "qemu/117", "proxmox/vm.locked", check.OutcomeFire, "locked (backup)")
}

// A clone locks the new guest (clone for a VM, create for a container) while
// the task runs with the VMID of the source, on the source's node.
func TestNoiseClone(t *testing.T) {
	build := func() *scene {
		target := vm(200, "pve1", "stopped")
		target.lock, target.created = "clone", 10*time.Minute
		ctTarget := ct(301, "pve2", "stopped")
		ctTarget.lock, ctTarget.created = "create", 10*time.Minute
		return newScene([]sceneNode{onlineNode("pve1"), onlineNode("pve2")}, nil,
			[]sceneGuest{vm(100, "pve2", "running"), target, ct(300, "pve1", "running"), ctTarget})
	}
	s := build()
	s.active("pve2", [2]string{"qmclone", "100"})
	s.active("pve1", [2]string{"vzclone", "300"})
	j := judgeScene(t, s)
	j.quiet(t)
	j.is(t, "qemu/200", "proxmox/vm.locked", check.OutcomeClear, "")
	j.is(t, "lxc/301", "proxmox/container.locked", check.OutcomeClear, "")

	j = judgeScene(t, build())
	j.is(t, "qemu/200", "proxmox/vm.locked", check.OutcomeFire, "Its last task ended: never")
	j.is(t, "lxc/301", "proxmox/container.locked", check.OutcomeFire, "locked (create)")
}

// A migration moves the guest's configuration to the target before its task
// ends on the source node.
func TestNoiseMigration(t *testing.T) {
	moved := vm(101, "pve2", "running")
	moved.lock = "migrate"
	s := newScene([]sceneNode{onlineNode("pve1"), onlineNode("pve2")}, nil, []sceneGuest{moved})
	s.active("pve1", [2]string{"qmigrate", "101"})
	j := judgeScene(t, s)
	j.quiet(t)
	j.is(t, "qemu/101", "proxmox/vm.locked", check.OutcomeClear, "")
}

// A node in HA maintenance mode reboots: it is offline, its storages and its
// guests are unknown to Proxmox VE. Nothing fires, and what is on the node
// cannot be told (an open finding stays open).
func TestNoiseNodeMaintenance(t *testing.T) {
	build := func(n sceneNode) *scene {
		left := vm(120, "pve2", "unknown")
		left.lock = "backup"
		return newScene([]sceneNode{onlineNode("pve1"), n, onlineNode("pve3")},
			[]sceneStorage{
				{node: "pve1", name: "local", status: "available"}, {node: "pve2", name: "local", status: "unknown"},
				{node: "pve1", name: "nas", status: "available", shared: true}, {node: "pve2", name: "nas", status: "unknown", shared: true},
			},
			[]sceneGuest{vm(110, "pve1", "running"), left})
	}
	j := judgeScene(t, build(sceneNode{name: "pve2", status: "offline", hastate: "maintenance", lrm: 2 * time.Minute}))
	j.quiet(t)
	j.is(t, "node/pve2", "proxmox/node.offline", check.OutcomeClear, "")
	j.is(t, "storage/pve2/local", "proxmox/storage.not-active", check.OutcomeUnknown, "")
	for _, c := range []string{"proxmox/vm.locked", "proxmox/vm.io-error", "proxmox/vm.not-started-at-boot"} {
		j.is(t, "qemu/120", c, check.OutcomeUnknown, "")
	}

	// Not in maintenance and away for 30 minutes: the node is told, and what
	// is on it still cannot be.
	j = judgeScene(t, build(sceneNode{name: "pve2", status: "offline", lrm: 30 * time.Minute}))
	j.is(t, "node/pve2", "proxmox/node.offline", check.OutcomeFire, "counted from its last HA report")
	j.is(t, "storage/pve2/local", "proxmox/storage.not-active", check.OutcomeUnknown, "")
	j.is(t, "qemu/120", "proxmox/vm.locked", check.OutcomeUnknown, "")

	// A storage that is not active on a node that has been up for long is told.
	s := build(sceneNode{name: "pve2", status: "online", uptime: time.Hour})
	s.answers["/cluster/resources?type=storage"].([]map[string]any)[1]["status"] = "unknown"
	j = judgeScene(t, s)
	j.is(t, "storage/pve2/local", "proxmox/storage.not-active", check.OutcomeFire, "")
}

// The whole cluster was shut down for the night and boots: the node that
// answers first is up a minute and alone, without quorum, the others' last HA
// reports are hours old, its storages are not reported yet and its start of
// the guests runs.
func TestNoiseClusterShutdownAndBoot(t *testing.T) {
	storages := []sceneStorage{{node: "pve1", name: "nas", status: "unknown", shared: true}, {node: "pve3", name: "nas", status: "unknown", shared: true}}
	guests := []sceneGuest{vm(100, "pve1", "stopped"), ct(200, "pve1", "stopped"), vm(300, "pve3", "unknown")}
	night := 8 * time.Hour
	s := newScene([]sceneNode{
		{name: "pve1", status: "online", uptime: time.Minute},
		{name: "pve2", status: "offline", lrm: night}, {name: "pve3", status: "offline", lrm: night},
	}, storages, guests)
	s.booted("pve1", "")
	j := judgeScene(t, s)
	j.quiet(t)
	j.is(t, "node/pve1", "proxmox/node.no-quorum", check.OutcomeUnknown, "")
	j.is(t, "node/pve2", "proxmox/node.offline", check.OutcomeClear, "")
	j.is(t, "storage/pve1/nas", "proxmox/storage.not-active", check.OutcomeUnknown, "")
	j.is(t, "qemu/100", "proxmox/vm.not-started-at-boot", check.OutcomeUnknown, "")

	// Ten minutes later: two nodes are up, quorate, the guests started; pve3
	// has not come back since the cluster did.
	guests[0].status, guests[1].status = "running", "running"
	s = newScene([]sceneNode{
		{name: "pve1", status: "online", uptime: 11 * time.Minute}, {name: "pve2", status: "online", uptime: 10 * time.Minute},
		{name: "pve3", status: "offline", lrm: night},
	}, []sceneStorage{{node: "pve1", name: "nas", status: "available", shared: true}, {node: "pve3", name: "nas", status: "unknown", shared: true}}, guests)
	j = judgeScene(t, s)
	j.is(t, "node/pve3", "proxmox/node.offline", check.OutcomeFire, "counted from when the cluster came back up")
	j.is(t, "node/pve1", "proxmox/node.no-quorum", check.OutcomeClear, "")
	for _, id := range []string{"node/pve1", "node/pve2", "storage/pve1/nas", "qemu/100", "lxc/200"} {
		for c, results := range j[id] {
			for _, r := range results {
				if r.Outcome == check.OutcomeFire {
					t.Errorf("%s: %s fires: %s", id, c, r.Message)
				}
			}
		}
	}
}

// A guest that a person stopped after the boot started it, and one that is
// not set to start at boot, are no problem.
func TestNoiseGuestStoppedOnPurpose(t *testing.T) {
	off := vm(131, "pve1", "stopped")
	off.onboot = false
	s := newScene([]sceneNode{onlineNode("pve1")}, nil, []sceneGuest{vm(130, "pve1", "stopped"), off})
	s.answers["/nodes/pve1/tasks?vmid=130"] = []map[string]any{{"upid": "u", "type": "qmshutdown", "id": "130", "status": "OK", "starttime": unix(time.Hour), "endtime": unix(time.Hour)}}
	j := judgeScene(t, s)
	j.quiet(t)
	j.is(t, "qemu/130", "proxmox/vm.not-started-at-boot", check.OutcomeClear, "")
	j.is(t, "qemu/131", "proxmox/vm.not-started-at-boot", check.OutcomeClear, "")
}

// A start at boot that failed and a start later that warned: started.
func TestAStartWithWarningsAfterABootIsAStart(t *testing.T) {
	s := newScene([]sceneNode{onlineNode("pve1")}, nil, []sceneGuest{vm(140, "pve1", "stopped")})
	s.booted("pve1", "OK", "Starting VM 140", "Starting VM 140 failed: storage 'nas' is not online", "TASK OK")
	s.answers["/nodes/pve1/tasks?typefilter=qmstart"] = []map[string]any{{"upid": "u", "type": "qmstart", "id": "140", "status": "WARNINGS: 1", "starttime": unix(time.Hour), "endtime": unix(time.Hour)}}
	j := judgeScene(t, s)
	j.is(t, "qemu/140", "proxmox/vm.not-started-at-boot", check.OutcomeClear, "")
}

// A startall that lost quorum ends before it reaches the guests after the last
// one it logged: those are not started, with the task's error. A guest made
// after it was never asked.
func TestAStartallThatStoppedFailsTheGuestsItDidNotReach(t *testing.T) {
	later := vm(102, "pve1", "stopped")
	later.created = time.Hour
	s := newScene([]sceneNode{onlineNode("pve1")}, nil, []sceneGuest{vm(100, "pve1", "running"), vm(101, "pve1", "stopped"), later})
	s.booted("pve1", "cluster not ready - no quorum?", "Starting VM 100", "TASK ERROR: cluster not ready - no quorum?")
	j := judgeScene(t, s)
	j.is(t, "qemu/101", "proxmox/vm.not-started-at-boot", check.OutcomeFire, "cluster not ready - no quorum?")
	j.is(t, "qemu/102", "proxmox/vm.not-started-at-boot", check.OutcomeClear, "")
}

// A guest that only a disabled job includes is not backed up; Proxmox VE's own
// not-backed-up list counts the disabled job.
func TestADisabledJobBacksNothingUp(t *testing.T) {
	s := newScene([]sceneNode{onlineNode("pve1")}, nil, []sceneGuest{vm(100, "pve1", "running"), vm(101, "pve1", "running")})
	s.answers["/cluster/backup-info/not-backed-up"] = []any{}
	s.answers["/cluster/backup"] = []map[string]any{{"id": "off", "enabled": 0}, {"id": "on", "enabled": 1}}
	s.answers["/cluster/backup/off/included_volumes"] = map[string]any{"children": []map[string]any{{"id": 100, "type": "qemu"}}}
	s.answers["/cluster/backup/on/included_volumes"] = map[string]any{"children": []map[string]any{{"id": 101, "type": "qemu"}}}
	j := judgeScene(t, s)
	j.is(t, "qemu/100", "proxmox/vm.not-backed-up", check.OutcomeFire, "")
	j.is(t, "qemu/101", "proxmox/vm.not-backed-up", check.OutcomeClear, "")
}

// PVEAuditor on / without propagate: /access/permissions lists Sys.Audit on
// /, and the token sees only its own tasks on a node. What the tasks of
// others would tell cannot be told.
func TestARightThatDoesNotPropagateSeesNoTaskOfOthers(t *testing.T) {
	locked := vm(100, "pve1", "running")
	locked.lock = "backup"
	s := newScene([]sceneNode{onlineNode("pve1")}, nil, []sceneGuest{locked, vm(101, "pve1", "stopped")})
	s.answers["/access/permissions"] = map[string]any{"/": map[string]int{"Sys.Audit": 0, "VM.Audit": 0}}
	s.answers["/access/permissions?path=/nodes/pve1"] = map[string]any{"/nodes/pve1": map[string]int{}}
	s.answers["/nodes/pve1/tasks?typefilter=startall"] = []any{}
	j := judgeScene(t, s)
	j.is(t, "qemu/100", "proxmox/vm.locked", check.OutcomeUnknown, "")
	j.is(t, "qemu/100", "proxmox/vm.backup-failed", check.OutcomeUnknown, "")
	j.is(t, "qemu/101", "proxmox/vm.not-started-at-boot", check.OutcomeUnknown, "")
}

// The backup history misses an offline node: a guest's last backup may be
// there, so it cannot be told.
func TestBackupHistoryWithAnOfflineNodeIsNotWhole(t *testing.T) {
	s := newScene([]sceneNode{onlineNode("pve1"), {name: "pve2", status: "offline", lrm: time.Minute}}, nil,
		[]sceneGuest{vm(100, "pve1", "running"), vm(102, "pve1", "running")})
	run := map[string]any{"upid": "UPID:pve1:00000001:00000000:6B300000:vzdump:100:root@pam:", "type": "vzdump", "id": "100", "status": "OK",
		"starttime": unix(3 * time.Hour), "endtime": unix(2 * time.Hour)}
	s.answers["/nodes/pve1/tasks?typefilter=vzdump"] = []any{run}
	s.answers["/nodes/pve1/tasks/"+run["upid"].(string)+"/log"] = logLines("INFO: Starting Backup of VM 100 (qemu)", "INFO: Finished Backup of VM 100 (00:01:00)")
	j := judgeScene(t, s)
	j.is(t, "qemu/102", "proxmox/vm.backup-failed", check.OutcomeUnknown, "")
}

// After a connect the guests' snapshots are read at a bounded rate, and the
// facts of the guests read so far come in the source's next changes.
func TestFactsComeStepByStepAfterAConnect(t *testing.T) {
	var guests []sceneGuest
	for i := range 60 {
		guests = append(guests, vm(100+i, "pve1", "running"))
	}
	now := sceneNow
	s := newScene([]sceneNode{onlineNode("pve1")}, nil, guests)
	client := s.client(t)
	client.SetClock(func() time.Time { return now })
	snapshotReads := func() int {
		s.served.mu.Lock()
		defer s.served.mu.Unlock()
		n := 0
		for _, key := range s.served.asked {
			if strings.HasSuffix(key, "/snapshot") {
				n++
			}
		}
		return n
	}
	sink := &recordingSource{}
	k := kindOf(typeVM)
	p := pollSource{kind: k, client: client, target: resourcev2.ReadTarget{Provider: providerID, Authority: "a", Type: k.typ},
		binding: nativeRepresentation(), emit: sink, maxBatchItems: 100}
	if err := p.poll(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	withSnapshots := func(facts map[string]map[string]resourcev2.FactValue) int {
		n := 0
		for _, f := range facts {
			if _, ok := f[factSnapshots]; ok {
				n++
			}
		}
		return n
	}
	if first := withSnapshots(observedFacts(t, k, sink.observations)); first == 0 {
		t.Fatal("the first list tells no guest's snapshots")
	}
	// The source polls every ten seconds.
	for range 6 {
		now = now.Add(10 * time.Second)
		if err := p.poll(context.Background(), false); err != nil {
			t.Fatal(err)
		}
	}
	if got := snapshotReads(); got > 2*proxmox.SnapshotReadsPerMinute {
		t.Fatalf("the first minute read %d snapshot lists", got)
	}
	var upserts []resourcev2.SourceObservation
	for _, batch := range sink.changes {
		for _, c := range batch {
			if c.Observation != nil {
				upserts = append(upserts, *c.Observation)
			}
		}
	}
	if got := withSnapshots(observedFacts(t, k, upserts)); got == 0 {
		t.Fatal("the changes carry no guest's new snapshots")
	}
}

// The host reads the facts of the checks from the source stream, from Get and
// from Enumerate, through the SDK's controller: each of them carries them for
// every kind that a check reads, and the checks judge the recorded cluster
// from them.
func TestTheHostGetsTheFactsFromTheStream(t *testing.T) {
	r, _ := newRecordedPVE(t, nil)
	handler := func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.URL.Path == "/api2/json/version":
			_, _ = w.Write([]byte(`{"data":{"version":"9.1","release":"9.1","repoid":"x"}}`))
		case strings.Contains(req.URL.Path, "/ceph"):
			http.Error(w, "binary not installed: /usr/bin/ceph-mon", http.StatusInternalServerError)
		case strings.HasSuffix(req.URL.Path, "/status") && strings.Contains(req.URL.Path, "/tasks/"):
			// A task read alone, from the cluster's list, as GET .../status answers.
			upid := strings.TrimSuffix(req.URL.Path[strings.Index(req.URL.Path, "/tasks/")+len("/tasks/"):], "/status")
			var tasks []map[string]any
			_ = json.Unmarshal(r.answers["/cluster/tasks"], &tasks)
			for _, task := range tasks {
				if task["upid"] == upid {
					task["exitstatus"], task["status"] = task["status"], "stopped"
					delete(task, "endtime")
					_ = json.NewEncoder(w).Encode(map[string]any{"data": task})
					return
				}
			}
			http.NotFound(w, req)
		default:
			r.ServeHTTP(w, req)
		}
	}
	p, err := startedProvider(t, handler)
	if err != nil {
		t.Fatal(err)
	}
	catalog, _ := catalogTypes(t, p)
	pinned := resourcev2.WithCatalogRevisionForRoute(ctx, providerID, lab, catalog.Revision)
	out := judged{}
	for _, typ := range []string{typeNode, typeStorage, typeVM, typeContainer, typeTask} {
		k := kindOf(typ)
		target := resourcev2.ReadTarget{Route: lab, Provider: providerID, Authority: "test-authority", Type: typ,
			Scope: resourcev2.QueryScope{}, Representation: representationID}
		streamCtx, cancel := context.WithCancel(pinned)
		sink := &endingSource{cancel: cancel}
		err := p.OpenSource(streamCtx, resourcev2.SourceOpenRequest{
			SessionID: "s1", Generation: "g1", Target: target, Mode: resourcev2.SourceModeSnapshotAndUpdates,
			Acquisition: resourcev2.SourceAcquisition{Kind: resourcev2.SourceAcquisitionEnumerate},
			Limits:      resourcev2.SourceLimits{MaxFrameBytes: resourcev2.MaxSourceFrameBytes, MaxBatchItems: 100},
			Binding:     resourcev2.RepresentationBinding{Representation: nativeRepresentation()},
		}, sink)
		cancel()
		if len(sink.observations) == 0 {
			t.Fatalf("%s: no snapshot: %v", typ, err)
		}
		facts := observedFacts(t, k, sink.observations)
		for id, f := range facts {
			if len(f) == 0 {
				t.Errorf("%s %s: the stream carries no fact", typ, id)
			}
		}
		page, err := p.Enumerate(pinned, resourcev2.EnumerateRequest{Target: target, PageSize: 100})
		if err != nil {
			t.Fatal(err)
		}
		for _, rec := range page.Records {
			if rec.Derived == nil || len(rec.Derived.Facts) == 0 {
				t.Errorf("%s %s: Enumerate carries no fact", typ, rec.Reference.Address.ID)
			}
		}
		id := page.Records[0].Reference.Address.ID
		if typ == typeTask {
			// The failed backup of 290: a task read alone is judged as in the list.
			id = "UPID:pve1:00193698:0094157E:6B32BB3A:vzdump:290:root@pam:"
		}
		rec, err := p.Get(pinned, resourcev2.GetRequest{Route: lab, Reference: reference(providerID, "test-authority", typ, id), Representation: representationID})
		if err != nil || rec.Derived == nil || len(rec.Derived.Facts) == 0 {
			t.Errorf("%s %s: Get carries no fact (%v)", typ, id, err)
		} else if typ == typeTask {
			if state := rec.Derived.Facts[factBackupRun].StringMap["state"]; state == "running" {
				t.Errorf("a backup task that ended reads %q through Get", state)
			}
		}
		judge(t, k, facts, out)
	}
	// What the recorded cluster says is judged, not missing.
	for _, c := range [][2]string{
		{"node/pve1", "proxmox/node.offline"}, {"node/pve1", "proxmox/node.no-quorum"}, {"node/pve1", "proxmox/zfs.pool-unhealthy"},
		{"storage/pve1/local", "proxmox/storage.nearly-full"}, {"storage/pve1/pxc-gone", "proxmox/storage.not-active"},
		{"qemu/300", "proxmox/vm.io-error"}, {"qemu/290", "proxmox/vm.locked"}, {"qemu/300", "proxmox/vm.not-backed-up"},
		{"lxc/201", "proxmox/container.ha-error"}, {"lxc/201", "proxmox/container.replication-failed"},
	} {
		for _, r := range out[c[0]][c[1]] {
			if r.Outcome == check.OutcomeUnknown {
				t.Errorf("%s: %s cannot tell: %s %s", c[0], c[1], r.Reason, r.Detail)
			}
		}
		if len(out[c[0]][c[1]]) == 0 {
			t.Errorf("%s: %s did not judge it", c[0], c[1])
		}
	}
}

// endingSource records the first snapshot and ends the stream after it.
type endingSource struct {
	recordingSource
	cancel func()
}

func (s *endingSource) Snapshot(ctx context.Context, observations []resourcev2.SourceObservation) error {
	s.observations = append(s.observations, slices.Clone(observations)...)
	return nil
}

func (s *endingSource) EndSnapshot(ctx context.Context, coverage resourcev2.SourceCoverage, continuity string) error {
	s.cancel()
	return s.recordingSource.EndSnapshot(ctx, coverage, continuity)
}

// pollAll polls the source of each kind once, as the sources do at the same
// moment, and gives the facts of the guests of type typ.
func pollAll(t *testing.T, client *proxmox.Client, kinds ...string) map[string]map[string]resourcev2.FactValue {
	t.Helper()
	out := map[string]map[string]resourcev2.FactValue{}
	for _, typ := range kinds {
		for id, f := range streamed(t, client, kindOf(typ)) {
			out[id] = f
		}
	}
	return out
}

// The sources of every kind poll at the same moments, and share one read of
// each /cluster/resources type: what the facts of one kind read of another
// is that same read.
func TestPolledSourcesShareOneReadOfEachType(t *testing.T) {
	s := newScene([]sceneNode{onlineNode("pve1"), onlineNode("pve2")},
		[]sceneStorage{{node: "pve1", name: "local", status: "available"}},
		[]sceneGuest{vm(100, "pve1", "running"), ct(200, "pve2", "running")})
	client := s.client(t)
	pollAll(t, client, typeNode, typeStorage, typeVM, typeContainer)
	for _, typ := range []string{"node", "storage", "vm"} {
		if got := s.reads("/cluster/resources?type=" + typ); got != 1 {
			t.Errorf("/cluster/resources?type=%s read %d times", typ, got)
		}
	}
	// The polls of every kind fall on the same moments.
	a, b := time.Date(2026, 12, 28, 20, 0, 1, 0, time.UTC), time.Date(2026, 12, 28, 20, 0, 9, 500e6, time.UTC)
	if !a.Add(nextPoll(a)).Equal(b.Add(nextPoll(b))) || nextPoll(a) <= 0 || nextPoll(a) > pollInterval {
		t.Errorf("polls at %v and %v", a.Add(nextPoll(a)), b.Add(nextPoll(b)))
	}
}

// The Snapshot type reads a guest's snapshot list again only when the guest's
// configuration changed (its digest), as the checks do.
func TestTheSnapshotTypeReadsAListOnlyWhenTheConfigChanged(t *testing.T) {
	s := newScene([]sceneNode{onlineNode("pve1")}, nil, []sceneGuest{vm(100, "pve1", "running"), vm(101, "pve1", "running"), ct(200, "pve1", "running")})
	client := s.client(t)
	for range 2 {
		if _, err := snapshotKind().list(context.Background(), client); err != nil {
			t.Fatal(err)
		}
		s.advance(2 * time.Minute)
	}
	if got := s.reads("/nodes/pve1/qemu/100/snapshot") + s.reads("/nodes/pve1/qemu/101/snapshot") + s.reads("/nodes/pve1/lxc/200/snapshot"); got != 3 {
		t.Fatalf("two lists read %d snapshot lists", got)
	}
	s.set("/nodes/pve1/qemu/101/config", map[string]any{"onboot": 1, "digest": "changed"})
	// Its configuration is read again (each minute, or after a write).
	client.ExpireGuest("qemu/101")
	if _, err := snapshotKind().list(context.Background(), client); err != nil {
		t.Fatal(err)
	}
	if got := s.reads("/nodes/pve1/qemu/101/snapshot"); got != 2 {
		t.Fatalf("a changed configuration read its snapshots %d times", got)
	}
}

// A migration holds the lock of its own guest only: another guest's
// migration does not hide a migrate lock that stays.
func TestAMigrateLockIsHeldOnlyByItsOwnMigration(t *testing.T) {
	stuck := vm(101, "pve2", "running")
	stuck.lock = "migrate"
	s := newScene([]sceneNode{onlineNode("pve1"), onlineNode("pve2")}, nil, []sceneGuest{stuck, vm(102, "pve1", "running")})
	s.active("pve1", [2]string{"qmigrate", "102"})
	judgeScene(t, s).is(t, "qemu/101", "proxmox/vm.locked", check.OutcomeFire, "locked (migrate)")
}

// The running tasks of a node are read once a minute while a guest is locked,
// and again at once when a lock appears that the last read cannot have seen:
// a clone that begins, or a snapshot of a guest whose last task was read
// before it.
func TestALockIsJudgedOnAReadOfTheTasksAfterIt(t *testing.T) {
	target := vm(200, "pve1", "stopped")
	target.lock = "clone"
	other := vm(202, "pve1", "stopped")
	other.lock = "backup"
	s := newScene([]sceneNode{onlineNode("pve1"), onlineNode("pve2")}, nil, []sceneGuest{vm(100, "pve2", "running"), target, other})
	s.active("pve2", [2]string{"qmclone", "100"})
	s.answers["/nodes/pve1/tasks?vmid=202"] = []map[string]any{{"upid": "u", "type": "qmstart", "id": "202", "status": "OK", "starttime": unix(48 * time.Hour), "endtime": unix(48 * time.Hour)}}
	client := s.client(t)
	lock := func(id string) map[string]string {
		facts := pollAll(t, client, typeVM)
		return facts[id][factLockState].StringMap
	}
	if got := lock("qemu/200"); got["running"] != "true" {
		t.Fatalf("clone: %v", got)
	}
	if got := lock("qemu/202"); got["running"] != "false" {
		t.Fatalf("stuck backup lock: %v", got)
	}
	for range 5 {
		s.advance(10 * time.Second)
		lock("qemu/200")
	}
	if got := s.reads("/nodes/pve1/tasks?source=active") + s.reads("/nodes/pve2/tasks?source=active"); got > 2 {
		t.Fatalf("a minute with a lock read %d running task lists", got)
	}

	// A new clone begins: its target is locked, and the list of a minute ago
	// does not have its task.
	s.set("/nodes/pve1/tasks?source=active", []map[string]any{{"upid": "c", "type": "qmclone", "id": "300", "status": "RUNNING", "starttime": unix(0)}})
	s.set("/nodes/pve1/tasks?vmid=202", []map[string]any{{"upid": "s", "type": "qmsnapshot", "id": "202", "status": "RUNNING", "starttime": unix(0)}})
	guests := s.answers["/cluster/resources?type=vm"].([]map[string]any)
	newTarget := map[string]any{"id": "qemu/301", "type": "qemu", "vmid": 301, "node": "pve1", "status": "stopped", "lock": "clone", "maxmem": 1 << 30, "template": 0}
	guests[2]["lock"] = "snapshot"
	s.set("/cluster/resources?type=vm", append(guests, newTarget))
	s.set("/nodes/pve1/qemu/301/config", map[string]any{"digest": "d301"})
	s.set("/nodes/pve1/tasks?vmid=301", []any{})
	s.advance(10 * time.Second)
	if got := lock("qemu/301"); got["running"] != "true" {
		t.Fatalf("a clone that began after the last read: %v", got)
	}
	if got := lock("qemu/202"); got["running"] != "true" {
		t.Fatalf("a snapshot that began after the last read of the guest's tasks: %v", got)
	}
}

// A backup failure is explained by its storage only when its error is of the
// storage: a backup that a person stopped is not, even if the storage is
// full now.
func TestABackupIsExplainedByItsStorageOnlyWhenItsErrorSaysSo(t *testing.T) {
	s := newScene([]sceneNode{onlineNode("pve1")}, []sceneStorage{{node: "pve1", name: "nas", status: "available"}},
		[]sceneGuest{vm(100, "pve1", "running"), vm(101, "pve1", "running")})
	s.answers["/cluster/resources?type=storage"].([]map[string]any)[0]["disk"] = 95
	run := func(vmid, status, why string, end time.Duration) map[string]any {
		task := map[string]any{"upid": fmt.Sprintf("UPID:pve1:%08X:00000000:6B300000:vzdump:%s:root@pam:", end/time.Second, vmid), "type": "vzdump",
			"id": vmid, "node": "pve1", "status": status, "starttime": unix(end + time.Minute), "endtime": unix(end)}
		s.answers["/nodes/pve1/tasks/"+task["upid"].(string)+"/log"] = logLines("INFO: starting new backup job: vzdump "+vmid+" --storage nas",
			"INFO: Starting Backup of VM "+vmid+" (qemu)", "ERROR: Backup of VM "+vmid+" failed - "+why)
		return task
	}
	stopped := run("100", "interrupted by signal", "interrupted by signal", time.Hour)
	full := run("101", "job errors", "vma_queue_write: write error - No space left on device", 2*time.Hour)
	s.answers["/nodes/pve1/tasks?typefilter=vzdump"] = []any{stopped, full}
	s.answers["/cluster/tasks"] = []any{stopped, full}
	client := s.client(t)
	refsOf := func(typ string) map[string]refs {
		entries, err := kindOf(typ).list(context.Background(), client)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]refs{}
		for _, e := range entries {
			var fields map[string]json.RawMessage
			_ = json.Unmarshal(e.Raw, &fields)
			var r refs
			_ = json.Unmarshal(fields[refsField], &r)
			out[e.ID] = r
		}
		return out
	}
	guests := refsOf(typeVM)
	if guests["qemu/100"].Backup != "" || guests["qemu/101"].Backup != "storage/pve1/nas" {
		t.Fatalf("backup storages: 100 %q, 101 %q", guests["qemu/100"].Backup, guests["qemu/101"].Backup)
	}
	if r := refsOf(typeTask)[stopped["upid"].(string)]; r.Storage != nil {
		t.Fatalf("the stopped backup's task uses %v", *r.Storage)
	}
}

// The previews say what holds now: a resume of a guest whose storage is still
// full says so, and a start says that the boot's reason is of the boot.
func TestThePreviewsSayWhatHoldsNow(t *testing.T) {
	paused := vm(294, "pve1", "running")
	failed := vm(291, "pve1", "stopped")
	s := newScene([]sceneNode{onlineNode("pve1")}, []sceneStorage{{node: "pve1", name: "thin", status: "available"}}, []sceneGuest{paused, failed})
	s.answers["/cluster/resources?type=storage"].([]map[string]any)[0]["disk"] = 100
	s.answers["/nodes/pve1/qemu/294/config"] = map[string]any{"digest": "d", "scsi0": "thin:vm-294-disk-0,size=1G"}
	s.answers["/nodes/pve1/qemu/294/status/current"] = map[string]any{"status": "running", "qmpstatus": "io-error"}
	s.answers["/nodes/pve1/qemu/291/status/current"] = map[string]any{"status": "stopped"}
	s.booted("pve1", "OK", "Starting VM 291", "Starting VM 291 failed: volume 'local:iso/gone.iso' does not exist", "TASK OK")
	client := s.client(t)
	k := kindOf(typeVM)
	preview := func(id, action string) string {
		incarnation := id
		ref := reference(providerID, "a", typeVM, id)
		ref.Incarnation = &incarnation
		p, err := k.previewAction(context.Background(), client, resourcev2.ActionRequest{Reference: ref, Action: action})
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(p.Warnings, " | ")
	}
	if got := preview("qemu/294", "resume"); !strings.Contains(got, "The storage thin of its disks is still 100 percent full") {
		t.Errorf("resume: %s", got)
	}
	if got := preview("qemu/291", "start"); !strings.Contains(got, "At the node's last boot its start failed: volume 'local:iso/gone.iso' does not exist. Unless that has been repaired since") {
		t.Errorf("start: %s", got)
	}
}

// A token that may not read Ceph connects: its Ceph kinds say that they
// cannot be read.
func TestATokenThatMayNotReadCephConnects(t *testing.T) {
	p, err := startedProvider(t, noCephPVE(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/ceph/") {
			http.Error(w, "Permission check failed (/, Sys.Audit)", http.StatusForbidden)
			return
		}
		http.NotFound(w, r)
	}))
	if err != nil {
		t.Fatalf("the connection does not start: %v", err)
	}
	catalog, types := catalogTypes(t, p)
	if !types[typeCephCluster] {
		t.Fatal("the Ceph kinds are not offered")
	}
	pinned := resourcev2.WithCatalogRevisionForRoute(ctx, providerID, lab, catalog.Revision)
	_, err = p.Enumerate(pinned, resourcev2.EnumerateRequest{Target: resourcev2.ReadTarget{
		Route: lab, Provider: providerID, Authority: "a", Type: typeCephCluster, Scope: resourcev2.QueryScope{}, Representation: representationID,
	}, PageSize: 10})
	if resourcev2.ErrorCode(err) != "FORBIDDEN" {
		t.Fatalf("listing Ceph: %v", err)
	}
}

// Only Ceph that is not installed or not set up is no Ceph: a Ceph whose
// monitors do not answer at connect is lost, and its kinds say so.
func TestALostCephIsNotNoCeph(t *testing.T) {
	for _, c := range []struct {
		said string
		ceph bool
	}{
		{"binary not installed: /usr/bin/ceph-mon", false},
		{"pveceph configuration not initialized", false},
		{"pveceph configuration not enabled", false},
		{"Supplied ceph config doesn't exist, /etc/ceph/ceph.conf", false},
		{"got timeout", true},
		{"rados_connect failed - Connection timed out", true},
		{"error parsing file /etc/ceph/ceph.conf: parse error", true},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/ceph/") {
				proxmoxError(w, http.StatusInternalServerError, c.said)
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"node/pve1","type":"node","node":"pve1","status":"online"}]}`))
		}))
		client, err := proxmox.NewClient(proxmox.Cluster{ID: "c", URL: srv.URL, TokenID: "root@pam!t", TokenSecret: "s"})
		if err != nil {
			t.Fatal(err)
		}
		got, err := probeCeph(context.Background(), client)
		srv.Close()
		if err != nil || got != c.ceph {
			t.Errorf("%q: ceph=%v err=%v, want %v", c.said, got, err, c.ceph)
		}
	}
}

// At connect only Proxmox VE's own answers decide: a node that could not be
// asked (pveproxy's 595, a timeout, a lost connection) says nothing of Ceph.
// With no answer of Proxmox VE at all the Ceph types are offered, and their
// reads say what is there.
func TestANodeThatCouldNotBeAskedDecidesNothingOfCeph(t *testing.T) {
	unreachable := func(w http.ResponseWriter) {
		proxmoxError(w, 595, "Errors during connection establishment, proxy handshake: No route to host")
	}
	timedOut := func(w http.ResponseWriter) { proxmoxError(w, 596, "Connection timed out") }
	dropped := func(w http.ResponseWriter) {
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
	}
	absent := func(w http.ResponseWriter) {
		proxmoxError(w, http.StatusInternalServerError, "binary not installed: /usr/bin/ceph-mon")
	}
	for _, c := range []struct {
		name     string
		pve1     func(http.ResponseWriter)
		pve2     func(http.ResponseWriter)
		wantCeph bool
	}{
		{"no Ceph, the other node unreachable", absent, unreachable, false},
		{"no Ceph, the other node timed out", absent, timedOut, false},
		{"no Ceph, the other node's answer lost", absent, dropped, false},
		{"no node could be asked", unreachable, timedOut, true},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasPrefix(r.URL.Path, "/api2/json/nodes/pve1/ceph/"):
				c.pve1(w)
			case strings.HasPrefix(r.URL.Path, "/api2/json/nodes/pve2/ceph/"):
				c.pve2(w)
			default:
				_, _ = w.Write([]byte(`{"data":[{"id":"node/pve1","type":"node","node":"pve1","status":"online"},{"id":"node/pve2","type":"node","node":"pve2","status":"online"}]}`))
			}
		}))
		client, err := proxmox.NewClient(proxmox.Cluster{ID: "c", URL: srv.URL, TokenID: "root@pam!t", TokenSecret: "s"})
		if err != nil {
			t.Fatal(err)
		}
		got, err := probeCeph(context.Background(), client)
		srv.Close()
		if err != nil || got != c.wantCeph {
			t.Errorf("%s: ceph=%v err=%v, want %v", c.name, got, err, c.wantCeph)
		}
	}
}

// A backup job that backed up its guests and warned is a note with its first
// warning, until a later run of the job ends well; its guests' backups are good.
func TestABackupJobWithWarningsIsANote(t *testing.T) {
	const upid = "UPID:pve1:00000001:00000000:6B300000:vzdump::root@pam:"
	build := func(status string, log ...string) judged {
		s := newScene([]sceneNode{onlineNode("pve1")}, nil, []sceneGuest{vm(100, "pve1", "running")})
		run := map[string]any{"upid": upid, "type": "vzdump", "id": "", "node": "pve1", "status": status,
			"starttime": unix(3 * time.Hour), "endtime": unix(2 * time.Hour)}
		s.answers["/nodes/pve1/tasks?typefilter=vzdump"] = []any{run}
		s.answers["/nodes/pve1/tasks/"+upid+"/log"] = logLines(log...)
		s.answers["/cluster/tasks"] = []any{run}
		return judgeScene(t, s)
	}
	job, start, finish := "INFO: starting new backup job: vzdump --all 1 --storage nas", "INFO: Starting Backup of VM 100 (qemu)", "INFO: Finished Backup of VM 100 (00:01:00)"
	j := build("WARNINGS: 1", job, start, "WARN: fs-freeze failed - guest agent not running", finish)
	j.is(t, upid, "proxmox/task.backup-warnings", check.OutcomeFire, "for example: fs-freeze failed - guest agent not running")
	j.is(t, upid, "proxmox/task.backup-failed", check.OutcomeClear, "")
	j.is(t, "qemu/100", "proxmox/vm.backup-failed", check.OutcomeClear, "")

	j = build("OK", job, start, finish)
	j.is(t, upid, "proxmox/task.backup-warnings", check.OutcomeClear, "")
}

// The cluster's boot is on the nodes' clock, as their HA reports are: a node
// whose clock is behind the plugin's went offline after the cluster came back,
// and counts from its last HA report.
func TestAnOfflineNodeCountsOnTheNodesClock(t *testing.T) {
	s := newScene([]sceneNode{{name: "pve1", status: "online", uptime: 30 * time.Minute}, {name: "pve2", status: "offline", lrm: 80 * time.Minute}}, nil, nil)
	behind := sceneNow.Add(-time.Hour).Unix()
	s.answers["/nodes/pve1/time"] = map[string]any{"time": behind, "localtime": behind, "timezone": "UTC"}
	facts := factsOfList(t, s.client(t), kindOf(typeNode))
	state, _ := facts["node/pve2"][factNodeState].(map[string]any)
	if state["sinceSource"] != "lrm" {
		t.Fatalf("pve2 counts from %v, want its last HA report", state)
	}
}

// A VMID is reused: a guest made half an hour ago is not judged on what the
// tasks of an earlier guest with its VMID say: a backup that failed, a last
// task, a start at boot that failed, a replication job that failed.
func TestANewGuestIsNotJudgedOnAnEarlierGuestWithItsVMID(t *testing.T) {
	guest := func(vmid int, status, lock string) sceneGuest {
		g := vm(vmid, "pve1", status)
		g.lock, g.created = lock, 30*time.Minute
		return g
	}
	s := newScene([]sceneNode{onlineNode("pve1")}, nil,
		[]sceneGuest{guest(120, "running", ""), guest(121, "running", "snapshot"), guest(122, "stopped", ""), guest(123, "running", "")})
	failed := map[string]any{"upid": "UPID:pve1:00000001:00000000:6B300000:vzdump:120:root@pam:", "type": "vzdump", "id": "120", "status": "job errors",
		"starttime": unix(3 * time.Hour), "endtime": unix(2 * time.Hour)}
	s.answers["/nodes/pve1/tasks?typefilter=vzdump"] = []any{failed}
	s.answers["/nodes/pve1/tasks/"+failed["upid"].(string)+"/log"] = logLines("INFO: starting new backup job: vzdump 120 --storage nas",
		"INFO: Starting Backup of VM 120 (qemu)", "ERROR: Backup of VM 120 failed - command 'qm start' failed")
	s.answers["/nodes/pve1/tasks?vmid=121"] = []map[string]any{{"upid": "s", "type": "qmsnapshot", "id": "121", "status": "OK", "starttime": unix(2 * time.Hour), "endtime": unix(2 * time.Hour)}}
	s.booted("pve1", "OK", "Starting VM 122", "Starting VM 122 failed: storage 'nas' is not online", "TASK OK")
	s.answers["/cluster/replication"] = []map[string]any{{"id": "123-0", "guest": 123, "target": "pve2"}}
	s.answers["/nodes/pve1/replication"] = []map[string]any{{"id": "123-0", "guest": "123", "fail_count": 3, "error": "no route to host",
		"last_sync": unix(5 * time.Hour), "last_try": unix(time.Hour)}}
	j := judgeScene(t, s)
	j.is(t, "qemu/120", "proxmox/vm.backup-failed", check.OutcomeClear, "")
	j.is(t, "qemu/121", "proxmox/vm.locked", check.OutcomeFire, "Its last task ended: never.")
	j.is(t, "qemu/122", "proxmox/vm.not-started-at-boot", check.OutcomeClear, "")
	j.is(t, "qemu/123", "proxmox/vm.replication-failed", check.OutcomeClear, "")
}

// A replication job that fails since the guest was made fails, and says that
// it never synced for this guest.
func TestAReplicationThatFailsForANewGuestSaysItNeverSynced(t *testing.T) {
	g := vm(123, "pve1", "running")
	g.created = 30 * time.Minute
	s := newScene([]sceneNode{onlineNode("pve1")}, nil, []sceneGuest{g})
	s.answers["/cluster/replication"] = []map[string]any{{"id": "123-0", "guest": 123, "target": "pve2"}}
	s.answers["/nodes/pve1/replication"] = []map[string]any{{"id": "123-0", "guest": "123", "fail_count": 3, "error": "no route to host",
		"last_sync": unix(5 * time.Hour), "last_try": unix(time.Minute)}}
	facts := factsOfList(t, s.client(t), kindOf(typeVM))
	state, _ := facts["qemu/123"][factReplication].(map[string]any)
	if state["failing"] != "true" || state["since"] != nil {
		t.Fatalf("replication of a new guest: %v", state)
	}
}
