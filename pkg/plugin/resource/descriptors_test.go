package resource

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

func TestEveryKindsActionsAreAdmitted(t *testing.T) {
	for _, k := range append(append([]*kind{}, staticKinds...), cephKinds...) {
		if k.writes == nil || k.writes.descriptors == nil {
			continue
		}
		if err := sdkaction.ValidateAuthoredCatalog(k.writes.descriptors()); err != nil {
			t.Errorf("%s: %v", k.typ, err)
		}
	}
}

func TestALateTeardownKeepsTheProbeOfTheNextStart(t *testing.T) {
	state := &cephState{byConnection: map[string]cephProbe{}}
	late, live := &proxmox.Client{}, &proxmox.Client{}
	state.set("c", cephProbe{client: live, ceph: true})
	state.forget("c", late)
	if probe, probed := state.get("c"); !probe.ceph || !probed {
		t.Fatal("the probe of the live client is gone")
	}
	state.forget("c", live)
	if _, probed := state.get("c"); probed {
		t.Fatal("the probe outlives its client")
	}
}

func TestCatalogAndRelationshipsAreAdmitted(t *testing.T) {
	for _, ceph := range []bool{false, true} {
		state := &cephState{byConnection: map[string]cephProbe{}}
		state.set("c", cephProbe{ceph: ceph})
		catalog, err := state.catalog(ctx, resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "c"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := resourcev2.ValidateAuthoredCatalog(catalog); err != nil {
			t.Errorf("ceph=%v: %v", ceph, err)
		}
		descriptors := map[string][]resourcev2.RelationshipDescriptor{}
		for _, k := range append(append([]*kind{}, staticKinds...), cephKinds...) {
			descriptors[k.typ] = k.relationships
		}
		if err := resourcev2.ValidateRelationshipCatalog(descriptors); err != nil {
			t.Errorf("ceph=%v: %v", ceph, err)
		}
	}
}

// holds evaluates the availability conditions of a descriptor over a body the
// way a host does: all must hold, and a missing field holds a notEquals.
func holds(t *testing.T, a *sdkaction.Availability, body string) bool {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	for _, c := range a.When {
		got, present := doc[c.Field[0]]
		var ok bool
		switch c.Op {
		case sdkaction.ConditionPresent:
			ok = present && got != nil
		case sdkaction.ConditionEquals, sdkaction.ConditionNotEquals:
			var equal bool
			switch c.Value.Kind {
			case "string":
				s, isString := got.(string)
				equal = present && isString && s == c.Value.String
			case "int64":
				n, isNumber := got.(float64)
				equal = present && isNumber && c.Value.Int == "1" && n == 1
			default:
				t.Fatalf("scalar kind %q", c.Value.Kind)
			}
			ok = equal == (c.Op == sdkaction.ConditionEquals)
		default:
			t.Fatalf("op %q", c.Op)
		}
		if !ok {
			return false
		}
	}
	return true
}

func TestLifecycleAvailabilityFollowsTheStatus(t *testing.T) {
	descriptors := map[string]sdkaction.Descriptor{}
	for _, d := range vms.actionDescriptors() {
		descriptors[d.ID] = d
	}
	const (
		running  = `{"status":"running"}`
		stopped  = `{"status":"stopped"}`
		paused   = `{"status":"paused"}`
		template = `{"status":"stopped","template":1}`
		noStatus = `{}`
	)
	for _, tc := range []struct {
		action string
		offer  map[string]bool
	}{
		{"start", map[string]bool{running: false, stopped: true, paused: false, template: false, noStatus: false}},
		{"shutdown", map[string]bool{running: true, stopped: false, paused: false, template: false}},
		{"reboot", map[string]bool{running: true, stopped: false, paused: false}},
		{"stop", map[string]bool{running: true, stopped: false, paused: true, noStatus: false}},
		{"suspend", map[string]bool{running: true, stopped: false, paused: false}},
		{"resume", map[string]bool{running: false, stopped: false, paused: true, noStatus: false}},
		{actionGuestExec, map[string]bool{running: true, stopped: false, paused: false}},
	} {
		d, ok := descriptors[tc.action]
		if !ok || d.Availability == nil || d.Availability.Representation != representationID || d.Availability.Reason == "" {
			t.Fatalf("%s: availability = %+v", tc.action, d.Availability)
		}
		for body, want := range tc.offer {
			if got := holds(t, d.Availability, body); got != want {
				t.Errorf("%s offered for %s = %v, want %v", tc.action, body, got, want)
			}
		}
	}
}

func TestLifecycleDescriptorsFollowTheContract(t *testing.T) {
	type row struct {
		label, group, icon string
		order              int32
		effect             sdkaction.Effect
		message            string
	}
	want := map[string]row{
		"start":    {"Start", "power", "play", 10, sdkaction.EffectWrite, "Starts the container."},
		"shutdown": {"Shut down", "power", "power", 20, sdkaction.EffectWrite, "Asks the guest OS to shut the container down."},
		"reboot":   {"Reboot", "power", "rotate-cw", 30, sdkaction.EffectWrite, "Asks the guest OS to restart the container."},
		"stop": {"Stop", "power", "square", 40, sdkaction.EffectDestructive,
			"Stops the container immediately, like pulling the power plug. Unsaved data in the guest is lost."},
	}
	got := map[string]sdkaction.Descriptor{}
	for _, d := range cts.actionDescriptors() {
		got[d.ID] = d
	}
	for id, w := range want {
		d := got[id]
		if d.Label != w.label || d.Group != w.group || d.Icon != w.icon || d.Order != w.order || d.Effect != w.effect || hidden(d) {
			t.Errorf("%s = %+v", id, d)
		}
		if d.Confirmation == nil || d.Confirmation.Title != w.label+" {name}?" || d.Confirmation.Message != w.message {
			t.Errorf("%s confirmation = %+v", id, d.Confirmation)
		}
		if d.ParamsSchema == nil || d.ParamsSchema.AdditionalProperties == nil || *d.ParamsSchema.AdditionalProperties {
			t.Errorf("%s params schema is not closed: %+v", id, d.ParamsSchema)
		}
	}
	if _, ok := got["suspend"]; ok {
		t.Error("containers offer suspend")
	}
	if m := got[actionMigrate]; m.Presentation == nil || m.Presentation.Palette == nil || !*m.Presentation.Palette ||
		m.Group != "manage" || m.Order != 10 || m.ParamsSchema.Properties["restart"].Type != sdkaction.SchemaBoolean {
		t.Errorf("migrate = %+v", m)
	}
	if c := got[actionClone]; *c.ParamsSchema.Properties["newid"].Minimum != "100" {
		t.Errorf("clone newid minimum = %v", *c.ParamsSchema.Properties["newid"].Minimum)
	}
	if r := rollbackAction; r.Effect != sdkaction.EffectDestructive || r.Group != "snapshot" || r.Order != 10 || r.Icon != "history" {
		t.Errorf("rollback = %+v", r)
	}
}

func hidden(d sdkaction.Descriptor) bool { return d.Hidden }

func TestBadRequestFieldsComeFromProxmoxParameterErrors(t *testing.T) {
	long := strings.Repeat("é", 150) // 300 bytes
	err := &proxmox.APIError{
		StatusCode: http.StatusBadRequest, Reason: "Parameter verification failed.\nsecond line",
		Errors: map[string]string{"memory": "value too low", "a/b": "bad;  value", "long": long, "empty": " "},
	}
	opErr := opError(t, vms, err)
	if opErr.Code != "INVALID_INPUT" || opErr.Message != "Proxmox rejected the request (Parameter verification failed)" {
		t.Fatalf("error = %+v", opErr)
	}
	if opErr.Fields["/memory"] != "value too low" || opErr.Fields["/a~1b"] != "bad, value" {
		t.Errorf("fields = %v", opErr.Fields)
	}
	if _, ok := opErr.Fields["/empty"]; ok {
		t.Error("a parameter with no reason became a field")
	}
	if v := opErr.Fields["/long"]; len(v) > 200 || !utf8.ValidString(v) || v == "" {
		t.Errorf("long field = %d bytes, valid %v", len(v), utf8.ValidString(v))
	}

	many := map[string]string{}
	for i := range 40 {
		many["p"+string(rune('a'+i%26))+string(rune('a'+i/26))] = "bad"
	}
	opErr = opError(t, vms, &proxmox.APIError{StatusCode: http.StatusBadRequest, Reason: "x", Errors: many})
	if len(opErr.Fields) != 32 {
		t.Errorf("fields = %d, want the first 32", len(opErr.Fields))
	}
}

func TestInvalidParametersNameTheirField(t *testing.T) {
	_, client := newFakePVE(t)
	_, err := actWith(vms, client, actionClone, "qemu/100", map[string]any{"newid": 5})
	opErr := opError(t, vms, err)
	if opErr.Code != "INVALID_INPUT" || opErr.Fields["/newid"] == "" || strings.Contains(opErr.Message, "\n") {
		t.Errorf("clone = %+v", opErr)
	}
	_, err = actWith(vms, client, actionGuestExec, "qemu/100", map[string]any{"command": []any{"ls"}, "timeoutSeconds": 500})
	if opErr := opError(t, vms, err); opErr.Fields["/timeoutSeconds"] == "" {
		t.Errorf("guest-exec = %+v", opErr)
	}
}
