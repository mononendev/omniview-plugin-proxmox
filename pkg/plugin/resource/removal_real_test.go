package resource

import (
	"context"

	"crypto/sha256"
	"encoding/hex"
	"fmt"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/nodebroker"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodeaccess"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodeaccess/nodeaccesstest"
)

// standInSource is a broker that nobody can run: a manifest and an artifact of the version of the library in this
// binary, as scripts/embed-broker.sh writes them. It is enough for the library's own kept-copy scripts, which run on
// the test's node with /bin/sh, so these tests need no embedded broker and run in CI.
func standInSource(t *testing.T) *nodebroker.Source {
	t.Helper()
	version := ""
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, dep := range info.Deps {
			if dep.Path == nodebroker.Module {
				version = dep.Version
			}
		}
	}
	if version == "" {
		t.Skip("the library's version is not in this build")
	}
	// The node runs it only as a program that ends at once: the start fails after it was stored.
	binary := []byte("#!/bin/sh\nexit 1\n")
	digest := sha256.Sum256(binary)
	name := "systems-broker_" + version + "_linux_amd64"
	manifest := fmt.Sprintf(`{"schema_version":1,"artifacts":[{"name":%q,"platform":"linux","arch":"amd64","version":%q,"sha256":%q,"size":%d,`+
		`"protocol":{"min":1,"max":1},"build":{"commit":"abcdef0","time":"2026-12-31T00:00:00Z","go_version":"go1.27.4"}}]}`,
		name, version, hex.EncodeToString(digest[:]), len(binary))
	return nodebroker.NewSource(fstest.MapFS{"manifest.json": {Data: []byte(manifest)}, name: {Data: binary, Mode: 0o755}}, "omniview-proxmox-test")
}

// emptyScope is scope=” of the library's check script, as it reads inside the sh -c command.
const emptyScope = "scope='\"'\"''\"'\"'"

// ownScope is scope='own' of the library's removal script, in the same form.
const ownScope = "scope='\"'\"'own'\"'\"'"

// keptNode is a node with a kept copy that this installation made with the stand-in broker, behind a server whose
// check commands a test can break.
type keptNode struct {
	brokerNode
	failChecks, hangChecks, hangRemoval, sawRemoval atomic.Bool
}

func newKeptNode(t *testing.T) (*keptNode, *provider) {
	t.Helper()
	source := nodeaccess.Source
	nodeaccess.Source = standInSource(t)
	t.Cleanup(func() { nodeaccess.Source = source })
	n := &keptNode{brokerNode: newBrokerNode(t)}
	n.srv.OnCommand(func(command string) nodeaccesstest.Fate {
		if strings.Contains(command, "SB1K") && strings.Contains(command, ownScope) && n.hangRemoval.Load() {
			n.sawRemoval.Store(true)
			return nodeaccesstest.FateHang
		}
		// The check of the kept directory is the library's script with an empty scope; the removal has scope 'own'.
		// The command is the script inside sh -c with its quotes escaped once: scope='' becomes scope='"'"''"'"'.
		if strings.Contains(command, "SB1K") && strings.Contains(command, emptyScope) {
			switch {
			case n.hangChecks.Load():
				return nodeaccesstest.FateHang
			case n.failChecks.Load():
				return nodeaccesstest.FateFail
			}
		}
		return nodeaccesstest.FateRun
	})
	p := n.cluster(t, "{enabled: true, keep_broker: true}")
	// The first start uploads the stand-in, stores it as the kept copy and fails to run it: the copy stays.
	deadline := time.Now().Add(time.Minute)
	for m, _ := nodeaccess.Lookup("lab"); copies(t, n.home) == 0; {
		_, _ = m.AcquireBroker(context.Background(), "pve1")
		if time.Now().After(deadline) {
			t.Fatal("the stand-in was not kept")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(n.home, ".systems-broker-kept-v1")); err != nil {
		t.Fatal(err)
	}
	m, _ := nodeaccess.Lookup("lab")
	m.Retry("pve1")
	return n, p
}

// The removal works and the check after it fails: the real library says so in its own words, and the plugin takes
// it as removed and not checked: the node stays stopped, nothing is uploaded again, and what the node keeps is not
// known. When the library words that check otherwise, this goes red.
func TestARemovalWhoseCheckFailsIsRemovedAndNotChecked(t *testing.T) {
	n, _ := newKeptNode(t)
	n.failChecks.Store(true)
	answer, err := runSSHAction(t, "lab", actionBrokerRemoveKept, map[string]any{})
	if err != nil {
		t.Fatalf("the removal that worked answered with an error: %v", err)
	}
	broker := answer["broker"].(map[string]any)
	if broker["stopped"] != "removed_unchecked" || broker["kept"].(map[string]any)["state"] != "unknown" {
		t.Fatalf("%v", broker)
	}
	if copies(t, n.home) != 0 {
		t.Fatal("the removal did not remove the copy")
	}
	m, _ := nodeaccess.Lookup("lab")
	if _, err := m.AcquireBroker(context.Background(), "pve1"); err != nodeaccess.ErrCanceled {
		t.Fatalf("a page after it got %v", err)
	}
	if copies(t, n.home) != 0 {
		t.Fatal("a page uploaded the broker again")
	}
	// The next check that gets an answer settles the state.
	n.failChecks.Store(false)
	checked := runSSHActionOK(t, "lab", actionBrokerKept)["broker"].(map[string]any)
	if checked["stopped"] != "removed" || checked["kept"].(map[string]any)["state"] != "none" {
		t.Fatalf("after a check: %v", checked)
	}
}

// The time ends during the removal script itself: it is not known if the copy was removed. The node stays stopped, and the
// pages say that it is not known. (When the time ends during the check after it, the library knows that the removal went
// through, and the outcome is "removed, not checked".)
func TestARemovalThatRunsOutOfTimeIsNotKnownAndStaysStopped(t *testing.T) {
	n, _ := newKeptNode(t)
	short := removeKeptTimeout
	removeKeptTimeout = 3 * time.Second
	t.Cleanup(func() { removeKeptTimeout = short })
	n.hangRemoval.Store(true)
	answer, err := runSSHAction(t, "lab", actionBrokerRemoveKept, map[string]any{})
	if err != nil {
		t.Fatalf("%v", err)
	}
	broker := answer["broker"].(map[string]any)
	if broker["stopped"] != "removal_unknown" || broker["kept"].(map[string]any)["state"] != "unknown" {
		t.Fatalf("%v", broker)
	}
	n.hangRemoval.Store(false)
	checked := runSSHActionOK(t, "lab", actionBrokerKept)["broker"].(map[string]any)
	if checked["stopped"] != "stopped" {
		t.Fatalf("after a check: %v", checked)
	}
}

// The time ends during the check after a removal that went through: the library says so, and the node is removed, not
// checked.
func TestARemovalWhoseCheckRunsOutOfTimeIsRemovedAndNotChecked(t *testing.T) {
	n, _ := newKeptNode(t)
	short := removeKeptTimeout
	removeKeptTimeout = 3 * time.Second
	t.Cleanup(func() { removeKeptTimeout = short })
	n.hangChecks.Store(true)
	answer, err := runSSHAction(t, "lab", actionBrokerRemoveKept, map[string]any{})
	if err != nil {
		t.Fatalf("%v", err)
	}
	if got := answer["broker"].(map[string]any)["stopped"]; got != "removed_unchecked" {
		t.Fatalf("%v", answer["broker"])
	}
}

// A home that the group may write is refused by the library, rightly. A person with such a home and keep_broker: true
// gets no kept copy and no failure of the check: the node says it cannot tell, and the pages show nothing kept.
func TestAGroupWritableHomeKeepsNothingAndFailsNothing(t *testing.T) {
	n, _ := newKeptNode(t)
	if err := os.Chmod(n.home, 0o770); err != nil {
		t.Fatal(err)
	}
	answer := runSSHActionOK(t, "lab", actionBrokerKept)
	if answer["failure"] != nil {
		t.Fatalf("the check failed: %v", answer["failure"])
	}
	if state := keptOf(t, answer)["state"]; state != "unknown" {
		t.Fatalf("a group-writable home shows the state %v", state)
	}
}

// With the real broker, the same home does not stop a start: it runs without a kept copy, and says why.
func TestAStartInAGroupWritableHomeRunsWithoutAKeptCopy(t *testing.T) {
	n := newBrokerNode(t)
	if err := os.Chmod(n.home, 0o770); err != nil {
		t.Fatal(err)
	}
	p := n.cluster(t, "{enabled: true, keep_broker: true}")
	answer := readWhenStarted(t, sdkClient(t, p), ref(typeNode, "node/pve1"), actionLive)
	if answer["available"] != true {
		t.Fatalf("no values: %v", answer["broker"])
	}
	kept := answer["broker"].(map[string]any)["kept"].(map[string]any)
	if kept["state"] == "kept" || kept["notKeptBecause"] == nil {
		t.Fatalf("%v", kept)
	}
	if copies(t, n.home) != 0 {
		t.Fatal("a copy was kept in a home the group can write")
	}
}

// A person who leaves the page while a removal runs does not end it: the action's context is canceled and the removal
// still runs to its end, with its own time.
func TestAPageThatLeavesDuringARemovalDoesNotEndIt(t *testing.T) {
	n, _ := newKeptNode(t)
	gone, leave := context.WithCancel(context.Background())
	leave()
	value, err := brokerRemoveKept(gone, "lab", "pve1")
	if err != nil {
		t.Fatalf("%v", err)
	}
	native, err := resourcev2.NativeFromValue(value)
	if err != nil {
		t.Fatal(err)
	}
	if got := native.(map[string]any)["broker"].(map[string]any)["stopped"]; got != "removed" {
		t.Fatalf("%v", native)
	}
	if copies(t, n.home) != 0 {
		t.Fatal("the removal ended with the page")
	}
}

// A broker that ends at once ends the start at once, and the page shows how it ended, with the exit status and that
// its last words are in the log: the words come from the library, true and without the node's text.
func TestABrokerThatEndsAtOnceShowsItsExitStatusAndTheLog(t *testing.T) {
	source := nodeaccess.Source
	nodeaccess.Source = standInSource(t)
	t.Cleanup(func() { nodeaccess.Source = source })
	n := newBrokerNode(t)
	p := n.cluster(t, "{enabled: true}")
	c := sdkClient(t, p)
	began := time.Now()
	var broker map[string]any
	for time.Since(began) < 40*time.Second {
		answer := callOverSDK(t, c, ref(typeNode, "node/pve1"), actionLive)
		if broker, _ = answer["broker"].(map[string]any); broker["state"] == "failed" {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if broker["state"] != "failed" {
		t.Fatalf("the start did not end with a failure in 40 s: %v", broker)
	}
	if time.Since(began) > 30*time.Second {
		t.Fatalf("the failure came after %v, not at once", time.Since(began))
	}
	failure := broker["failure"].(map[string]any)
	text := failure["title"].(string) + " " + failure["message"].(string)
	if !strings.Contains(text, "exit status 1") || !strings.Contains(text, "last words are in the log") {
		t.Fatalf("%q", text)
	}
}

// A copy that this installation has no reference to: the real library refuses the removal with its own words, and the
// plugin says who may use the copy. This pins the library's wording ("keeps nothing") that the plugin recognises.
func TestARemovalWithoutAnOwnReferenceSaysSoWithTheRealLibrariesError(t *testing.T) {
	n, _ := newKeptNode(t)
	dir := filepath.Join(n.home, ".systems-broker-kept-v1")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Another installation's reference takes the place of ours, so that the copy stays and is not ours.
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "ref-") {
			data, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "ref-"+strings.Repeat("cd", 16)), data, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}
	_, err = runSSHAction(t, "lab", actionBrokerRemoveKept, map[string]any{})
	if err == nil || !strings.Contains(messageOf(err), "this installation has no reference on the node") {
		t.Fatalf("%v", err)
	}
	if copies(t, n.home) != 1 {
		t.Fatal("the copy of others was removed")
	}
	m, _ := nodeaccess.Lookup("lab")
	if m.Stopped("pve1") != "" {
		t.Fatalf("a refused removal left the node %q", m.Stopped("pve1"))
	}
}

// The connection is CUT while the removal script runs (not only a command that hangs): the library ends the removal at
// once with the loss of the connection, long before the limit. Nobody knows if the script went through, so it is not a
// failed removal: the node stays stopped, as "not known", no page uploads the broker again, and Try again does not
// wait and starts it.
func TestARemovalWhoseConnectionIsCutIsNotKnownAndStaysStopped(t *testing.T) {
	n, _ := newKeptNode(t)
	limit := removeKeptTimeout
	removeKeptTimeout = 30 * time.Second
	t.Cleanup(func() { removeKeptTimeout = limit })
	n.hangRemoval.Store(true)
	type result struct {
		answer map[string]any
		err    error
	}
	done := make(chan result, 1)
	began := time.Now()
	go func() {
		answer, err := runSSHAction(t, "lab", actionBrokerRemoveKept, map[string]any{})
		done <- result{answer, err}
	}()
	for !n.sawRemoval.Load() {
		if time.Since(began) > 20*time.Second {
			t.Fatal("the removal script never ran")
		}
		time.Sleep(20 * time.Millisecond)
	}
	n.srv.Drop()
	cut := time.Now()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("%v", r.err)
		}
		if got := r.answer["broker"].(map[string]any)["stopped"]; got != "removal_unknown" {
			t.Fatalf("%v", r.answer["broker"])
		}
		if took := time.Since(cut); took > 10*time.Second {
			t.Fatalf("the removal ended %v after the cut; the limit is %v", took, removeKeptTimeout)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the removal did not end after the cut")
	}
	m, _ := nodeaccess.Lookup("lab")
	if _, err := m.AcquireBroker(context.Background(), "pve1"); err != nodeaccess.ErrCanceled {
		t.Fatalf("a page after the cut got %v; nothing may start the broker before Try again", err)
	}
	n.hangRemoval.Store(false)
	retried := make(chan struct{})
	go func() { m.Retry("pve1"); close(retried) }()
	select {
	case <-retried:
	case <-time.After(5 * time.Second):
		t.Fatal("Try again waited for the removal that was cut")
	}
	if _, err := m.AcquireBroker(context.Background(), "pve1"); err == nodeaccess.ErrCanceled {
		t.Fatal("the node is still stopped after Try again")
	}
}
