package resource

import (
	"context"
	"net/http"
	"testing"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

func pinnedRequest(action, incarnation string, input map[string]any) resourcev2.ActionRequest {
	ref := reference(providerID, "a", typeContainer, "lxc/200")
	ref.Incarnation = &incarnation
	value, _ := resourcev2.ValueFromNative(input)
	return resourcev2.ActionRequest{Reference: ref, Action: action, Input: value}
}

func previewOf(t *testing.T, k *kind, client *proxmox.Client, request resourcev2.ActionRequest) string {
	t.Helper()
	preview, err := k.previewAction(context.Background(), client, request)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Blockers) != 0 || preview.Revision == "" || len(preview.Changes) != 1 {
		t.Fatalf("preview: %+v", preview)
	}
	return preview.Revision
}

// A start that a fix previewed runs on the guest that was previewed, in the
// state it was previewed in, and on no other: a guest that changed or was
// replaced is refused before anything is written, and the refusal says so.
func TestAPinnedStartRunsOnlyOnWhatWasPreviewed(t *testing.T) {
	k := kindOf(typeContainer)
	cases := []struct {
		name        string
		incarnation string
		change      func(*fakePVE)
		writes      int
	}{
		{"unchanged", "lxc/200", func(*fakePVE) {}, 1},
		{"locked since", "lxc/200", func(f *fakePVE) { f.current = map[string]string{"lxc/200": `{"status":"stopped","lock":"backup"}`} }, 0},
		{"started since", "lxc/200", func(f *fakePVE) { f.current = map[string]string{"lxc/200": `{"status":"running"}`} }, 0},
		{"replaced", "an-earlier-guest", func(*fakePVE) {}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, client := newFakePVE(t)
			revision := previewOf(t, k, client, pinnedRequest("start", "lxc/200", nil))
			c.change(f)
			request := pinnedRequest("start", c.incarnation, nil)
			request.ExpectedRevision = &revision
			_, err := k.registration().Action(context.Background(), client, request)
			if len(f.writes) != c.writes {
				t.Fatalf("writes %v", f.writes)
			}
			if c.writes == 0 && (err == nil || resourcev2.ErrorCode(k.ClassifyError(err)) != "CONFLICT") {
				t.Fatalf("err %v", err)
			}
			if c.writes == 0 && c.name != "replaced" && !resourcev2.IsWriteRefused(err) {
				t.Fatalf("a refusal before the write is not told as one: %v", err)
			}
			if c.writes == 1 && err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A snapshot deleted by a fix is the one that was previewed: one taken anew
// under the name since is refused.
func TestAPinnedSnapshotDeleteRefusesASnapshotTakenAgain(t *testing.T) {
	k := kindOf(typeContainer)
	f, client := newFakePVE(t)
	input := map[string]any{"name": "pre"}
	revision := previewOf(t, k, client, pinnedRequest(actionDeleteSnapshot, "lxc/200", input))
	request := pinnedRequest(actionDeleteSnapshot, "lxc/200", input)
	again := snapshotRevision(proxmox.GuestRef{ID: "lxc/200", Node: "pve1"}, "lxc/200", "pre", 1600000000)
	request.ExpectedRevision = &again
	if _, err := k.registration().Action(context.Background(), client, request); err == nil || !resourcev2.IsWriteRefused(err) || len(f.writes) != 0 {
		t.Fatalf("err %v, writes %v", err, f.writes)
	}
	request.ExpectedRevision = &revision
	if _, err := k.registration().Action(context.Background(), client, request); err != nil || len(f.writes) != 1 || f.writes[0].method != http.MethodDelete {
		t.Fatalf("err %v, writes %v", err, f.writes)
	}
}

// An action that cannot be held to a revision refuses one, and writes nothing.
func TestAnUnpinnedActionRefusesARevision(t *testing.T) {
	k := kindOf(typeContainer)
	f, client := newFakePVE(t)
	revision := "p1:0"
	request := pinnedRequest("stop", "lxc/200", nil)
	request.ExpectedRevision = &revision
	if _, err := k.registration().Action(context.Background(), client, request); err == nil || len(f.writes) != 0 {
		t.Fatalf("err %v, writes %v", err, f.writes)
	}
}
