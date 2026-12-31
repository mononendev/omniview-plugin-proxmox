package resource

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"go.yaml.in/yaml/v3"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// recordedAt is when testdata/pve9/answers.json was recorded from a Proxmox VE
// 9.3 node (cleaned of addresses and identifiers): the time its answers are
// replayed at.
var recordedAt = time.Unix(1798487600, 0).UTC()

// recordedPVE answers from testdata/pve9/answers.json, keyed by path and the
// query parameters that select (type, typefilter, vmid). A path it has no
// answer for is a 403, as Proxmox answers a token without the right; edit
// changes an answer.
type recordedPVE struct {
	mu      sync.Mutex
	answers map[string]json.RawMessage
	asked   []string
}

func newRecordedPVE(t *testing.T, edit func(map[string]json.RawMessage)) (*recordedPVE, *proxmox.Client) {
	t.Helper()
	data, err := os.ReadFile("testdata/pve9/answers.json")
	if err != nil {
		t.Fatal(err)
	}
	r := &recordedPVE{}
	if err := json.Unmarshal(data, &r.answers); err != nil {
		t.Fatal(err)
	}
	// Reads the recording does not hold, answered as that cluster would: root
	// on its one node, no ACL, no backup job (every guest was in
	// not-backed-up), no task running.
	r.answers["/access/permissions?path=/nodes/pve1"] = json.RawMessage(`{"/nodes/pve1":` + string(mustField(t, r.answers["/access/permissions"], "/")) + `}`)
	r.answers["/access/acl"] = json.RawMessage(`[]`)
	r.answers["/access/roles"] = json.RawMessage(`[{"roleid":"PVEAuditor","privs":"Datastore.Audit,Mapping.Audit,Pool.Audit,SDN.Audit,Sys.Audit,VM.Audit","special":1},{"roleid":"NoAccess","privs":"","special":1}]`)
	r.answers["/cluster/backup"] = json.RawMessage(`[]`)
	r.answers["/nodes/pve1/tasks?source=active"] = json.RawMessage(`[]`)
	r.answers["/nodes/pve1/time"] = json.RawMessage(fmt.Sprintf(`{"time":%d,"localtime":%d,"timezone":"UTC"}`, recordedAt.Unix(), recordedAt.Unix()))
	if edit != nil {
		edit(r.answers)
	}
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	client, err := proxmox.NewClient(proxmox.Cluster{ID: "c", URL: srv.URL, TokenID: "root@pam!t", TokenSecret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	client.SetClock(func() time.Time { return recordedAt })
	return r, client
}

func (r *recordedPVE) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	key := strings.TrimPrefix(req.URL.EscapedPath(), "/api2/json")
	key = strings.ReplaceAll(key, "%3A", ":")
	key = strings.ReplaceAll(key, "%21", "!")
	q := req.URL.Query()
	for _, name := range []string{"type", "typefilter", "vmid", "path", "source"} {
		if v := q.Get(name); v != "" {
			key += "?" + name + "=" + v
			break
		}
	}
	r.mu.Lock()
	r.asked = append(r.asked, key)
	answer, ok := r.answers[key]
	if key == "/cluster/resources" {
		// Without a type the list holds every type: the typed lists joined.
		answer, ok = r.resourcesOf("node", "storage", "vm")
	}
	r.mu.Unlock()
	if !ok {
		http.Error(w, "Permission check failed", http.StatusForbidden)
		return
	}
	_, _ = w.Write([]byte(`{"data":` + string(answer) + `}`))
}

// resourcesOf joins the typed /cluster/resources answers into the untyped one; the caller holds the lock.
func (r *recordedPVE) resourcesOf(types ...string) (json.RawMessage, bool) {
	var all []json.RawMessage
	found := false
	for _, typ := range types {
		raw, ok := r.answers["/cluster/resources?type="+typ]
		if !ok {
			continue
		}
		found = true
		var part []json.RawMessage
		if err := json.Unmarshal(raw, &part); err == nil {
			all = append(all, part...)
		}
	}
	out, _ := json.Marshal(all)
	return out, found
}

// mustField is one member of a JSON object.
func mustField(t *testing.T, object json.RawMessage, name string) json.RawMessage {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(object, &fields); err != nil {
		t.Fatal(err)
	}
	return fields[name]
}

// factsOfList lists a kind against the recorded answers and gives the facts of
// each entry, by ID.
func factsOfList(t *testing.T, client *proxmox.Client, k *kind) map[string]map[string]any {
	t.Helper()
	entries, err := k.list(context.Background(), client)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]any{}
	declared := k.resourceType()
	for _, e := range entries {
		if e.Derived == nil {
			out[e.ID] = map[string]any{}
			continue
		}
		if err := resourcev2.ValidateDerivedFacts(declared, *e.Derived); err != nil {
			t.Fatalf("%s: %v", e.ID, err)
		}
		data, err := json.Marshal(e.Derived.Facts)
		if err != nil {
			t.Fatal(err)
		}
		var facts map[string]any
		if err := json.Unmarshal(data, &facts); err != nil {
			t.Fatal(err)
		}
		out[e.ID] = facts
	}
	return out
}

func kindOf(typ string) *kind {
	for _, k := range staticKinds {
		if k.typ == typ {
			return k
		}
	}
	panic(typ)
}

// fixtureSubject reads the facts of a subject of a fixture.
func fixtureSubject(t *testing.T, fixture, id string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(pluginDir, "checks", "fixtures", fixture))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Subjects []struct {
			ID    string         `yaml:"id"`
			Facts map[string]any `yaml:"facts"`
		} `yaml:"subjects"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	for _, s := range doc.Subjects {
		if s.ID == id {
			// Numbers as JSON reads them.
			encoded, _ := json.Marshal(s.Facts)
			var facts map[string]any
			_ = json.Unmarshal(encoded, &facts)
			return facts
		}
	}
	t.Fatalf("%s has no subject %s", fixture, id)
	return nil
}

// The fixtures whose subjects are the recorded cluster hold the facts that
// the plugin derives from its answers.
func TestFixturesAreTheFactsOfTheRecordedCluster(t *testing.T) {
	_, client := newRecordedPVE(t, nil)
	derive := func(typ string) map[string]map[string]any { return factsOfList(t, client, kindOf(typ)) }
	nodes, storage := derive(typeNode), derive(typeStorage)
	// The backup logs are read five a list: the second list has them all.
	_ = derive(typeVM)
	vms, containers, tasks := derive(typeVM), derive(typeContainer), derive(typeTask)
	cases := []struct {
		got              map[string]any
		fixture, subject string
	}{
		{nodes["node/pve1"], "node-offline.clears.yaml", "node/pve1"},
		{storage["storage/pve1/local"], "storage-full.clears.yaml", "storage/pve1/local"},
		{storage["storage/pve1/local-lvm"], "storage-thin.clears.yaml", "storage/pve1/local-lvm"},
		{storage["storage/pve1/pxc-gone"], "storage-inactive.fires.yaml", "storage/pve1/pxc-gone"},
		{vms["qemu/290"], "vm-locked.clears.yaml", "qemu/290"},
		{vms["qemu/290"], "vm-backup.fires.yaml", "qemu/290"},
		{vms["qemu/300"], "vm-io-error.clears.yaml", "qemu/300"},
		{containers["lxc/201"], "container-ha.clears.yaml", "lxc/201"},
		{tasks["UPID:pve1:00193643:00941208:6B32BB31:vzdump:290:root@pam:"], "task-backup.clears.yaml", "UPID:pve1:00193643:00941208:6B32BB31:vzdump:290:root@pam:"},
		{tasks["UPID:pve1:00193698:0094157E:6B32BB3A:vzdump:290:root@pam:"], "task-backup.clears.yaml", "UPID:pve1:00193698:0094157E:6B32BB3A:vzdump:290:root@pam:"},
		{tasks["UPID:pve1:001944BB:009521FF:6B32BDE9:qmsnapshot:290:root@pam:"], "task-backup.clears.yaml", "UPID:pve1:001944BB:009521FF:6B32BDE9:qmsnapshot:290:root@pam:"},
	}
	for _, c := range cases {
		want := fixtureSubject(t, c.fixture, c.subject)
		if !reflect.DeepEqual(c.got, want) {
			gotJSON, _ := json.Marshal(c.got)
			wantJSON, _ := json.Marshal(want)
			t.Errorf("%s %s:\n got %s\nwant %s", c.fixture, c.subject, gotJSON, wantJSON)
		}
	}
}

// A token with few rights sees the guests and nothing of the cluster: what it
// cannot read is left out, so that the checks cannot tell, and nothing that it
// cannot see reads as healthy. VM.Audit on /vms does not show that it sees
// every guest: a NoAccess on a guest is left out of /access/permissions.
func TestATokenWithFewRightsLeavesFactsOut(t *testing.T) {
	_, client := newRecordedPVE(t, func(answers map[string]json.RawMessage) {
		answers["/access/permissions"] = json.RawMessage(`{"/vms":{"VM.Audit":1}}`)
		answers["/access/permissions?path=/nodes/pve1"] = json.RawMessage(`{"/nodes/pve1":{}}`)
		delete(answers, "/access/acl")
		delete(answers, "/cluster/backup")
		for _, path := range []string{"/cluster/status", "/cluster/ha/status/current", "/cluster/backup-info/not-backed-up", "/storage",
			"/cluster/replication", "/nodes/pve1/disks/lvmthin", "/nodes/pve1/disks/zfs", "/nodes/pve1/certificates/info"} {
			delete(answers, path)
		}
		// Proxmox gives a user only its own tasks: an empty list.
		answers["/nodes/pve1/tasks?typefilter=vzdump"] = json.RawMessage(`[]`)
		answers["/nodes/pve1/tasks?vmid=290"] = json.RawMessage(`[]`)
	})
	nodes := factsOfList(t, client, kindOf(typeNode))
	vms := factsOfList(t, client, kindOf(typeVM))
	for _, name := range []string{factQuorum, factCertificates, factZFSPools, factGuestMemory} {
		if _, ok := nodes["node/pve1"][name]; ok {
			t.Errorf("node fact %s is there", name)
		}
	}
	for _, name := range []string{factNotBackedUp, factLastBackup, factLockState, factReplication, factBootStart} {
		if _, ok := vms["qemu/290"][name]; ok {
			t.Errorf("guest fact %s is there: %v", name, vms["qemu/290"][name])
		}
	}
}
