package resource

import (
	"context"
	"net/http"
	"strings"
	"testing"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// identityPVE serves one stopped VM, one stopped container and a snapshot of
// the VM. smbios is the VM's UUID ("" for none), configCode the status of
// config reads; writes collects everything that is not a read.
type identityPVE struct {
	smbios     string
	meta       string // of the container, "" for none
	snaptime   string
	configCode int
	writes     []string
	// refusal, when set, is the status line's code and reason that every write is answered with.
	refusal struct {
		code   int
		reason string
	}
}

func (f *identityPVE) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api2/json")
	answer := func(data string) { _, _ = w.Write([]byte(`{"data":` + data + `}`)) }
	switch {
	case r.Method != http.MethodGet && f.refusal.code != 0:
		f.writes = append(f.writes, r.Method+" "+path)
		answerWithReason(w, f.refusal.code, f.refusal.reason, `{"data":null}`)
	case r.Method != http.MethodGet:
		f.writes = append(f.writes, r.Method+" "+path)
		answer(`"UPID:pve1:1"`)
	case path == "/version":
		answer(`{"version":"8.4.14"}`)
	case path == "/cluster/resources" && r.URL.Query().Get("type") == "":
		answer(`[{"id":"node/pve1","type":"node","node":"pve1","status":"online"},` +
			`{"id":"storage/pve1/local","type":"storage","storage":"local","node":"pve1"},` +
			`{"id":"qemu/100","type":"qemu","vmid":100,"node":"pve1","name":"web","status":"stopped"},` +
			`{"id":"lxc/200","type":"lxc","vmid":200,"node":"pve1","name":"ct","status":"stopped"}]`)
	case path == "/cluster/resources" && r.URL.Query().Get("type") == "node":
		answer(`[{"id":"node/pve1","type":"node","node":"pve1","status":"online"}]`)
	case path == "/cluster/resources" && r.URL.Query().Get("type") == "storage":
		answer(`[{"id":"storage/pve1/local","type":"storage","storage":"local","node":"pve1"}]`)
	case path == "/cluster/resources":
		answer(`[{"id":"qemu/100","type":"qemu","vmid":100,"node":"pve1","name":"web","status":"stopped"},` +
			`{"id":"lxc/200","type":"lxc","vmid":200,"node":"pve1","name":"ct","status":"stopped"}]`)
	case path == "/cluster/tasks":
		answer(`[{"upid":"UPID:pve1:1","node":"pve1"}]`)
	case strings.HasSuffix(path, "/config") && f.configCode != 0:
		w.WriteHeader(f.configCode)
	case path == "/nodes/pve1/qemu/100/config" && f.smbios != "":
		answer(`{"smbios1":"uuid=` + f.smbios + `"}`)
	case path == "/nodes/pve1/lxc/200/config" && f.meta != "":
		answer(`{"meta":"` + f.meta + `"}`)
	case strings.HasSuffix(path, "/config"):
		answer(`{}`)
	case path == "/nodes/pve1/qemu/100/snapshot":
		answer(`[{"name":"pre","snaptime":` + f.snaptime + `},{"name":"current"}]`)
	case strings.HasSuffix(path, "/snapshot"):
		answer(`[{"name":"current"}]`)
	case strings.Contains(path, "/tasks/"):
		answer(`{"status":"stopped","exitstatus":"OK"}`)
	case strings.HasSuffix(path, "/tasks"):
		answer(`[]`)
	case strings.HasSuffix(path, "/status/current"):
		answer(`{"status":"stopped"}`)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func newIdentityPVE() *identityPVE { return &identityPVE{smbios: "aaaa", snaptime: "1700000000"} }

// hostCtx is the context of a host request: it names the catalog revision the
// host accepted for the connection.
func hostCtx(p *provider) context.Context {
	catalog, err := p.Catalog(ctx, resourcev2.CatalogRequest{Route: lab})
	if err != nil {
		panic(err)
	}
	return resourcev2.WithCatalogRevision(ctx, catalog.Revision)
}

// listReferences enumerates a type through the provider, as the host does.
func listReferences(t *testing.T, p *provider, typ string) map[string]resourcev2.ResourceReference {
	t.Helper()
	page, err := p.Enumerate(hostCtx(p), resourcev2.EnumerateRequest{PageSize: 10, Target: resourcev2.ReadTarget{
		Route:    lab,
		Provider: providerID, Authority: "test-authority", Type: typ, Scope: resourcev2.QueryScope{}, Representation: representationID,
	}})
	if err != nil {
		t.Fatalf("enumerate %s: %v", typ, err)
	}
	out := map[string]resourcev2.ResourceReference{}
	for _, rec := range page.Records {
		out[rec.Reference.Address.ID] = rec.Reference
	}
	return out
}

// The host offers actions, delete and a shell only for a reference with an
// incarnation, and hands that reference back in every request.
func TestListedObjectsHaveAnIncarnationThatResolves(t *testing.T) {
	p, err := startedProvider(t, newIdentityPVE().ServeHTTP)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string]string{
		typeNode:      {"node/pve1": "node/pve1"},
		typeStorage:   {"storage/pve1/local": "storage/pve1/local"},
		typeVM:        {"qemu/100": "aaaa"},
		typeContainer: {"lxc/200": "lxc/200"},
		typeTask:      {"UPID:pve1:1": "UPID:pve1:1"},
		typeSnapshot:  {"qemu/100/pre": "1700000000"},
	}
	for typ, objects := range want {
		listed := listReferences(t, p, typ)
		if len(listed) != len(objects) {
			t.Fatalf("%s: listed %v", typ, listed)
		}
		for id, incarnation := range objects {
			ref := listed[id]
			if ref.Incarnation == nil || *ref.Incarnation != incarnation {
				t.Errorf("%s %s: incarnation %v, want %s", typ, id, ref.Incarnation, incarnation)
				continue
			}
			if _, err := p.Get(hostCtx(p), resourcev2.GetRequest{Route: lab, Reference: ref, Representation: representationID}); err != nil {
				t.Errorf("get %s by its listed reference: %v", id, err)
			}
		}
	}
}

func TestVMWithoutUUIDFallsBackToItsID(t *testing.T) {
	f := newIdentityPVE()
	f.smbios = ""
	p, err := startedProvider(t, f.ServeHTTP)
	if err != nil {
		t.Fatal(err)
	}
	if ref := listReferences(t, p, typeVM)["qemu/100"]; ref.Incarnation == nil || *ref.Incarnation != "qemu/100" {
		t.Fatalf("incarnation %v", ref.Incarnation)
	}
}

// Which guest it is stays unknown until its config is read; saying otherwise
// would let a write through that nothing checked.
func TestGuestWithUnreadableConfigHasNoIncarnation(t *testing.T) {
	f := newIdentityPVE()
	f.configCode = http.StatusInternalServerError
	p, err := startedProvider(t, f.ServeHTTP)
	if err != nil {
		t.Fatal(err)
	}
	refs := listReferences(t, p, typeVM)
	if ref, ok := refs["qemu/100"]; !ok || ref.Incarnation != nil {
		t.Fatalf("listed %v", refs)
	}
}

// identityWrites are requests as the host makes them, on listed references.
func identityWrites(p *provider, vm, snapshot resourcev2.ResourceReference) map[string]func() error {
	act := func(ref resourcev2.ResourceReference, action string, params map[string]any) func() error {
		return func() error {
			input, err := resourcev2.ValueFromNative(params)
			if err != nil {
				return err
			}
			_, err = p.Action(hostCtx(p), resourcev2.ActionRequest{Route: lab, Reference: ref, Action: action, Input: input})
			return err
		}
	}
	remove := func(ref resourcev2.ResourceReference) func() error {
		return func() error {
			// The host's own delete sends a null input.
			_, err := p.Mutate(hostCtx(p), resourcev2.MutationRequest{
				Route: lab, Reference: ref, Operation: "delete", Input: resourcev2.Value{Kind: "null"},
			})
			return err
		}
	}
	return map[string]func() error{
		"start":           act(vm, "start", map[string]any{}),
		"stop":            act(vm, "stop", map[string]any{}),
		"migrate":         act(vm, actionMigrate, map[string]any{"target": "pve2"}),
		"clone":           act(vm, actionClone, map[string]any{"newid": 101}),
		"update-config":   act(vm, actionUpdateConfig, map[string]any{"cores": 2}),
		"guest-exec":      act(vm, actionGuestExec, map[string]any{"command": []any{"ls"}, "timeoutSeconds": 1}),
		"delete":          remove(vm),
		"rollback":        act(snapshot, actionRollback, map[string]any{}),
		"delete snapshot": remove(snapshot),
	}
}

func TestWritesReachTheListedGuest(t *testing.T) {
	f := newIdentityPVE()
	p, err := startedProvider(t, f.ServeHTTP)
	if err != nil {
		t.Fatal(err)
	}
	writes := identityWrites(p, listReferences(t, p, typeVM)["qemu/100"], listReferences(t, p, typeSnapshot)["qemu/100/pre"])
	for _, name := range []string{"start", "stop", "delete", "rollback", "delete snapshot"} {
		f.writes = nil
		if err := writes[name](); err != nil || len(f.writes) != 1 {
			t.Errorf("%s: wrote %v, %v", name, f.writes, err)
		}
	}
}

// The host reads from the plugin's answer whether a write was made: one that Proxmox refused was not, and one whose
// answer was lost is not known.
func TestTheHostIsToldThatAWriteProxmoxRefusedWasNotMade(t *testing.T) {
	f := newIdentityPVE()
	p, err := startedProvider(t, f.ServeHTTP)
	if err != nil {
		t.Fatal(err)
	}
	writes := identityWrites(p, listReferences(t, p, typeVM)["qemu/100"], listReferences(t, p, typeSnapshot)["qemu/100/pre"])
	for _, answer := range []struct {
		code    int
		reason  string
		refused bool
	}{{500, "Configuration file 'nodes/pve1/qemu/100.conf' does not exist", true}, {504, "Gateway Timeout", false}} {
		f.refusal.code, f.refusal.reason = answer.code, answer.reason
		for _, name := range []string{"start", "stop", "delete", "rollback", "delete snapshot"} {
			if err := writes[name](); err == nil || resourcev2.IsWriteRefused(err) != answer.refused {
				t.Errorf("%s answered %d: %v, refused %v, want %v", name, answer.code, err, resourcev2.IsWriteRefused(err), answer.refused)
			}
		}
	}
}

func TestWritesRefuseAGuestRecreatedUnderTheSameID(t *testing.T) {
	f := newIdentityPVE()
	p, err := startedProvider(t, f.ServeHTTP)
	if err != nil {
		t.Fatal(err)
	}
	writes := identityWrites(p, listReferences(t, p, typeVM)["qemu/100"], listReferences(t, p, typeSnapshot)["qemu/100/pre"])
	f.smbios, f.snaptime = "bbbb", "1800000000"
	for name, write := range writes {
		if err := write(); resourcev2.ErrorCode(err) != "CONFLICT" {
			t.Errorf("%s: %v, want CONFLICT", name, err)
		}
	}
	if len(f.writes) != 0 {
		t.Fatalf("refused writes reached Proxmox: %v", f.writes)
	}
}

// Proxmox VE 9 gives every guest a uid of its own, the one identity a container has.
func TestDeleteAndActionsRefuseAContainerRecreatedUnderTheSameID(t *testing.T) {
	f := newIdentityPVE()
	f.meta = "ctime=1,rtime=1000,uid=old"
	p, err := startedProvider(t, f.ServeHTTP)
	if err != nil {
		t.Fatal(err)
	}
	ct := listReferences(t, p, typeContainer)["lxc/200"]
	if ct.Incarnation == nil || *ct.Incarnation != "old" {
		t.Fatalf("incarnation %v", ct.Incarnation)
	}
	f.meta = "ctime=2,rtime=2000,uid=new"
	writes := identityWrites(p, ct, ct)
	for _, name := range []string{"start", "stop", "delete"} {
		if err := writes[name](); resourcev2.ErrorCode(err) != "CONFLICT" {
			t.Errorf("%s: %v, want CONFLICT", name, err)
		}
	}
	if len(f.writes) != 0 {
		t.Fatalf("refused writes reached Proxmox: %v", f.writes)
	}
}

// The host deletes only an object whose record has a revision, and a caller
// that names one means the object in that state.
func TestDeleteTakesTheListedRevisionAndNoOther(t *testing.T) {
	f := newIdentityPVE()
	p, err := startedProvider(t, f.ServeHTTP)
	if err != nil {
		t.Fatal(err)
	}
	for _, typ := range []string{typeVM, typeContainer, typeSnapshot} {
		page, err := p.Enumerate(hostCtx(p), resourcev2.EnumerateRequest{PageSize: 10, Target: resourcev2.ReadTarget{
			Route: lab, Provider: providerID, Authority: "test-authority", Type: typ, Scope: resourcev2.QueryScope{}, Representation: representationID,
		}})
		if err != nil || len(page.Records) != 1 || page.Records[0].SourceRevision == nil {
			t.Fatalf("%s: %+v, %v", typ, page.Records, err)
		}
		rec, other := page.Records[0], "another"
		for revision, code := range map[*string]string{&other: "CONFLICT", rec.SourceRevision: ""} {
			f.writes = nil
			_, err := p.Mutate(hostCtx(p), resourcev2.MutationRequest{
				Route: lab, Reference: rec.Reference, Operation: "delete", Input: resourcev2.Value{Kind: "null"}, ExpectedRevision: revision,
			})
			if resourcev2.ErrorCode(err) != code || (len(f.writes) == 0) != (code != "") {
				t.Errorf("%s at %s: %v, wrote %v", typ, *revision, err, f.writes)
			}
		}
	}
}

// A VMID can be used again at once: what was cached of the deleted guest must
// not become the new one's identity, or its first action would be refused.
func TestCreatedGuestHasItsOwnIncarnation(t *testing.T) {
	f := newIdentityPVE()
	p, err := startedProvider(t, f.ServeHTTP)
	if err != nil {
		t.Fatal(err)
	}
	old := listReferences(t, p, typeVM)["qemu/100"]
	f.smbios = "bbbb"
	input, err := resourcev2.ValueFromNative(map[string]any{"node": "pve1"})
	if err != nil {
		t.Fatal(err)
	}
	rec, err := p.Mutate(hostCtx(p), resourcev2.MutationRequest{
		Route: lab, Reference: resourcev2.ResourceReference{Address: old.Address}, Operation: "create", Input: input,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := rec.Reference.Incarnation; got == nil || *got != "bbbb" {
		t.Fatalf("created with incarnation %v", got)
	}

	// A clone onto the ID, from another guest, is seen by the next list.
	f.smbios = "cccc"
	clone := listReferences(t, p, typeContainer)["lxc/200"]
	clone.Address.Type, clone.Address.ID, clone.Incarnation = typeVM, "qemu/100", nil
	params, err := resourcev2.ValueFromNative(map[string]any{"newid": 100})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Action(hostCtx(p), resourcev2.ActionRequest{Route: lab, Reference: clone, Action: actionClone, Input: params}); err != nil {
		t.Fatal(err)
	}
	if ref := listReferences(t, p, typeVM)["qemu/100"]; ref.Incarnation == nil || *ref.Incarnation != "cccc" {
		t.Fatalf("cloned guest listed with incarnation %v", ref.Incarnation)
	}
}

// A recreated guest can have the very same body: only its incarnation tells.
func TestPollSourceSendsAGuestWhoseIncarnationChanged(t *testing.T) {
	incarnation := ""
	k := &kind{guestType: "qemu", list: func(context.Context, *proxmox.Client) ([]proxmox.Entry, error) {
		return []proxmox.Entry{{ID: "qemu/100", Raw: []byte(`{"status":"stopped"}`), Incarnation: incarnation}}, nil
	}}
	sink := &recordingSource{}
	p := pollSource{
		kind: k, target: resourcev2.ReadTarget{Provider: providerID, Authority: "a", Type: typeVM},
		binding: nativeRepresentation(), emit: sink, maxBatchItems: 2,
	}
	if err := p.poll(ctx, true); err != nil {
		t.Fatal(err)
	}
	for _, next := range []string{"aaaa", "bbbb"} {
		incarnation, sink.changes = next, nil
		if err := p.poll(ctx, false); err != nil {
			t.Fatal(err)
		}
		if len(sink.changes) != 1 || len(sink.changes[0]) != 1 {
			t.Fatalf("changes to %s: %+v", next, sink.changes)
		}
		change := sink.changes[0][0]
		if change.Kind != resourcev2.SourceChangeUpsert || *change.Observation.Record.Reference.Incarnation != next {
			t.Fatalf("change to %s: %+v", next, change)
		}
	}
}
