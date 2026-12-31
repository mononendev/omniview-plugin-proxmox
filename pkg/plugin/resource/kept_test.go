package resource

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodeaccess"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// copies counts the broker programs kept in a node's home.
func copies(t *testing.T, home string) int {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(home, ".systems-broker-kept-v1"))
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "bin-") {
			n++
		}
	}
	return n
}

func keptOf(t *testing.T, answer map[string]any) map[string]any {
	t.Helper()
	broker, _ := answer["broker"].(map[string]any)
	kept, _ := broker["kept"].(map[string]any)
	if kept == nil {
		t.Fatalf("no kept state in %v", answer)
	}
	return kept
}

// A node keeps the broker only when keep_broker asks for it. When the option is off again, the copy that lies on
// the node is found when a person asks, shown, and removed by a person; nothing starts the broker again until the
// person asks, because an open page would upload it at once.
func TestAKeptCopyIsFoundAndRemovedAfterTheOptionIsOff(t *testing.T) {
	node := newBrokerNode(t)

	p := node.cluster(t, "{enabled: true, keep_broker: true}")
	c := sdkClient(t, p)
	pve1 := ref(typeNode, "node/pve1")
	if answer := readWhenStarted(t, c, pve1, actionLive); answer["available"] != true {
		t.Fatalf("live: %v", answer)
	}
	if n := copies(t, node.home); n != 1 {
		t.Fatalf("%d copies kept in %s, want 1", n, node.home)
	}
	state := runSSHActionOK(t, "lab", actionBrokerKept)
	kept := keptOf(t, state)
	if kept["state"] != "kept" || kept["version"] == "" || kept["size"].(int64) <= 0 {
		t.Fatalf("kept after a start with the option on: %v", kept)
	}
	if state["broker"].(map[string]any)["keepBroker"] != true {
		t.Fatalf("keepBroker: %v", state["broker"])
	}
	if _, err := p.StopConnection(context.Background(), "lab"); err != nil {
		t.Fatal(err)
	}

	// The option is off now. A start does not look at the home; the copy is found only when a person asks.
	p = node.cluster(t, "{enabled: true}")
	c = sdkClient(t, p)
	if answer := readWhenStarted(t, c, pve1, actionLive); answer["available"] != true {
		t.Fatalf("live with the option off: %v", answer)
	}
	if got := keptOf(t, runSSHActionOK(t, "lab", actionSSHState))["state"]; got == "kept" {
		t.Fatalf("a start with the option off already knew the copy: %v", got)
	}
	state = runSSHActionOK(t, "lab", actionBrokerKept)
	if got := keptOf(t, state); got["state"] != "kept" {
		t.Fatalf("the old copy was not found: %v", got)
	}
	if state["broker"].(map[string]any)["keepBroker"] != false {
		t.Fatalf("keepBroker: %v", state["broker"])
	}

	removed := runSSHActionOK(t, "lab", actionBrokerRemoveKept)
	if got := keptOf(t, removed)["state"]; got != "none" {
		t.Fatalf("after the removal: %v", removed)
	}
	if n := copies(t, node.home); n != 0 {
		t.Fatalf("%d copies left after the removal", n)
	}
	// The open page would upload the broker again at once: nothing starts it before the person asks.
	if answer := callOverSDK(t, c, pve1, actionLive); answer["available"] != false || answer["broker"].(map[string]any)["canceled"] != true {
		t.Fatalf("live after the removal: %v", answer)
	}
	if answer := callOverSDK(t, c, pve1, actionBrokerRetry); answer["broker"].(map[string]any)["canceled"] == true {
		t.Fatalf("retry kept it stopped: %v", answer)
	}
	if answer := readWhenStarted(t, c, pve1, actionLive); answer["available"] != true {
		t.Fatalf("live after the retry: %v", answer)
	}
	if n := copies(t, node.home); n != 0 {
		t.Fatalf("a start with the option off kept a copy")
	}
}

func runSSHActionOK(t *testing.T, connection, action string) map[string]any {
	t.Helper()
	out, err := runSSHAction(t, connection, action, map[string]any{})
	if err != nil {
		t.Fatalf("%s: %v", action, err)
	}
	return out
}

// Removal, the question to the node and the cancel are for people: the host offers an agent only an action whose
// presentation does not opt out, and the one that deletes asks the person to confirm.
func TestBrokerActionsOfAPersonAreNeverOfferedToAgents(t *testing.T) {
	for _, d := range []sdkaction.Descriptor{brokerCancelAction, brokerKeptAction, brokerRemoveKeptAction, brokerRetryAction} {
		if d.AgentEligible() || d.Presentation == nil || d.Presentation.Agent == nil || *d.Presentation.Agent || d.Presentation.Palette == nil || *d.Presentation.Palette || !d.Hidden {
			t.Errorf("%s is offered beyond a person's page", d.ID)
		}
	}
	if d := brokerRemoveKeptAction; d.Confirmation == nil || d.Confirmation.Label == "" || d.Effect != sdkaction.EffectWrite {
		t.Errorf("the removal does not ask the person to confirm: %+v", d)
	}
	if brokerRemoveKeptAction.Label != "Remove from the node" {
		t.Errorf("label %q", brokerRemoveKeptAction.Label)
	}
	// Only the node offers the removal and the question; a guest offers just the cancel.
	node := nodeKind().writes.descriptors()
	names := map[string]bool{}
	for _, d := range node {
		names[d.ID] = true
	}
	if !names[actionBrokerKept] || !names[actionBrokerRemoveKept] || !names[actionBrokerCancel] {
		t.Errorf("node actions: %v", names)
	}
	for _, d := range (&kind{guestType: "qemu", noun: "VM"}).actionDescriptors() {
		if d.ID == actionBrokerKept || d.ID == actionBrokerRemoveKept {
			t.Errorf("a guest offers %s", d.ID)
		}
	}
}

// The removal of this installation takes its own reference, and the copy only when no other reference names it: a
// second program or computer on the node keeps its copy. A removal that fails leaves the node as it was, and the
// cancel action is what stops a start.
func TestRemovalKeepsACopyThatAnotherInstallationUses(t *testing.T) {
	node := newBrokerNode(t)
	p := node.cluster(t, "{enabled: true, keep_broker: true}")
	c := sdkClient(t, p)
	pve1 := ref(typeNode, "node/pve1")
	if answer := readWhenStarted(t, c, pve1, actionLive); answer["available"] != true {
		t.Fatalf("live: %v", answer)
	}
	dir := filepath.Join(node.home, ".systems-broker-kept-v1")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var mine string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "ref-") {
			mine = e.Name()
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, mine))
	if err != nil {
		t.Fatal(err)
	}
	other := "ref-" + strings.Repeat("ab", 16)
	if err := os.WriteFile(filepath.Join(dir, other), data, 0o600); err != nil {
		t.Fatal(err)
	}
	runSSHActionOK(t, "lab", actionBrokerRemoveKept)
	if n := copies(t, node.home); n != 1 {
		t.Fatalf("%d copies after a removal while another installation uses it, want 1", n)
	}
	if _, err := os.Stat(filepath.Join(dir, other)); err != nil {
		t.Fatalf("the other installation's reference: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, mine)); err == nil {
		t.Fatal("this installation's reference stayed")
	}
	// Nothing of ours is left: the button's answer says who uses the copy.
	if _, err := runSSHAction(t, "lab", actionBrokerRemoveKept, map[string]any{}); err == nil || !strings.Contains(err.Error()+messageOf(err), "another program or computer") {
		t.Fatalf("second removal: %v", err)
	}
}

func messageOf(err error) string {
	var op *resourcev2.ResourceOperationError
	if errors.As(err, &op) {
		return op.Message
	}
	return ""
}

func TestACancelActionStopsTheNodeUntilRetry(t *testing.T) {
	node := newBrokerNode(t)
	p := node.cluster(t, "{enabled: true}")
	c := sdkClient(t, p)
	pve1 := ref(typeNode, "node/pve1")
	callOverSDK(t, c, pve1, actionLive) // starts the upload; the answer carries its progress
	answer := runSSHActionOK(t, "lab", actionBrokerCancel)
	if answer["broker"].(map[string]any)["stopped"] != "canceled" {
		t.Fatalf("%v", answer)
	}
	if got := callOverSDK(t, c, pve1, actionLive); got["available"] != false || got["broker"].(map[string]any)["stopped"] != "canceled" {
		t.Fatalf("a page after the cancel: %v", got)
	}
	callOverSDK(t, c, pve1, actionBrokerRetry)
	if got := readWhenStarted(t, c, pve1, actionLive); got["available"] != true {
		t.Fatalf("after Try again: %v", got)
	}
}

// A removal that cannot reach the node leaves the broker as it was, and not "removed".
func TestAFailedRemovalDoesNotLeaveTheNodeStopped(t *testing.T) {
	node := newBrokerNode(t)
	p := node.cluster(t, "{enabled: true}")
	c := sdkClient(t, p)
	pve1 := ref(typeNode, "node/pve1")
	if got := readWhenStarted(t, c, pve1, actionLive); got["available"] != true {
		t.Fatalf("live: %v", got)
	}
	node.srv.Close()
	if _, err := runSSHAction(t, "lab", actionBrokerRemoveKept, map[string]any{}); err == nil {
		t.Fatal("a removal on a node that is gone worked")
	}
	m, _ := nodeaccess.Lookup("lab")
	if m.Stopped("pve1") != "" {
		t.Fatalf("a failed removal left the node %q", m.Stopped("pve1"))
	}
}

func cancelRequest(t *testing.T, id string, input map[string]any) resourcev2.ActionRequest {
	t.Helper()
	in, err := resourcev2.ValueFromNative(input)
	if err != nil {
		t.Fatal(err)
	}
	return resourcev2.ActionRequest{Route: resourcev2.AccessRoute{Connection: "c"}, Reference: ref(typeVM, id), Action: actionBrokerCancel, Input: in}
}

// A guest's cancel ends the start on the node that the API names for the guest, whatever node the page says: a guest
// that has moved, or a crafted name, must not end the start of another node.
func TestAGuestCancelTakesTheNodeTheAPINames(t *testing.T) {
	_, client := newFakePVE(t)
	node, err := vms.guestCancelNode(ctx, client, cancelRequest(t, "qemu/100", map[string]any{"node": "pve1"}))
	if err != nil || node != "pve2" {
		t.Fatalf("node %q, %v; the API says pve2", node, err)
	}
}

// Only when the API fails does the page's node stand in, so that a person can still end an upload.
func TestAGuestCancelTakesTheNodeOfThePageWhenTheAPIFails(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	gone, err := proxmox.NewClient(proxmox.Cluster{ID: "c", URL: srv.URL, TokenID: "root@pam!t", TokenSecret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	srv.Close()
	node, err := vms.guestCancelNode(ctx, gone, cancelRequest(t, "qemu/100", map[string]any{"node": "pve1"}))
	if err != nil || node != "pve1" {
		t.Fatalf("node %q, %v; the page says pve1", node, err)
	}
}

// With the API failing and no name, the failure of the API is the answer; nothing is guessed.
func TestAGuestCancelWithoutAnyNodeFailsWithTheAPIsError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	gone, err := proxmox.NewClient(proxmox.Cluster{ID: "c", URL: srv.URL, TokenID: "root@pam!t", TokenSecret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	srv.Close()
	node, err := vms.guestCancelNode(ctx, gone, cancelRequest(t, "qemu/100", map[string]any{}))
	if err == nil || node != "" {
		t.Fatalf("node %q, %v", node, err)
	}
}

// While the API fails, a guest page that waits for its node's start still gets the state of the start, with its
// progress. Any other failure of the API stays the failure: a guest the API never named, or a node that does not start.
func TestAGuestPageGetsTheStartWhileTheAPIFails(t *testing.T) {
	node := newBrokerNode(t)
	p := node.cluster(t, "{enabled: true}")
	c := sdkClient(t, p)
	request := resourcev2.ActionRequest{Route: resourcev2.AccessRoute{Connection: "lab"}, Reference: ref(typeVM, "qemu/100")}
	lastNodes.Store("lab/qemu/100", "pve1")
	passing := apiReadError(context.DeadlineExceeded)
	if _, ok := startingWithoutAPI(request, passing); ok {
		t.Fatal("answered before any start")
	}
	if answer := callOverSDK(t, c, ref(typeNode, "node/pve1"), actionLive); answer["broker"].(map[string]any)["state"] != "starting" {
		t.Skipf("the local upload was quicker than the test: %v", answer["broker"])
	}
	value, ok := startingWithoutAPI(request, passing)
	if !ok {
		t.Fatal("no answer while the node's broker starts")
	}
	native, err := resourcev2.NativeFromValue(value)
	if err != nil {
		t.Fatal(err)
	}
	answer := native.(map[string]any)
	if answer["available"] != false || answer["broker"].(map[string]any)["state"] != "starting" {
		t.Fatalf("%v", answer)
	}
	// A refusal of the API is no reason to show the start of a node as the guest's answer.
	for _, refusal := range []error{&proxmox.APIError{StatusCode: 403}, &proxmox.APIError{StatusCode: 404}, &proxmox.GuestNotFoundError{ID: "qemu/100"}} {
		if _, ok := startingWithoutAPI(request, apiReadError(refusal)); ok {
			t.Fatalf("answered for the refusal %v", refusal)
		}
	}
	other := request
	other.Reference = ref(typeVM, "qemu/999")
	if _, ok := startingWithoutAPI(other, passing); ok {
		t.Fatal("answered for a guest the API never named")
	}
}
