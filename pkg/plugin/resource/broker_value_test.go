package resource

import (
	"context"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
	"github.com/omniviewdev/systems-broker/pkg/nodebroker"
	"github.com/omniviewdev/systems-broker/pkg/sshaccess"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodeaccess"
)

// While the broker uploads, the pages get the bytes that arrived on the node, the total and the time left, from the
// library's status, and nothing is invented when the library has no rate yet.
func TestAnUploadShowsItsBytesAndTimeLeft(t *testing.T) {
	status := nodebroker.Status{
		State: nodebroker.Starting, Phase: nodebroker.PhaseUploading,
		BytesSent: 2_000_000, BytesTotal: 6_200_000, Rate: 70_000, Kept: nodebroker.Kept{State: nodebroker.KeptUnknown},
	}
	out := brokerFields(status, true, "", 20*time.Second)
	if out["phase"] != "uploading" || out["bytesSent"] != int64(2_000_000) || out["bytesTotal"] != int64(6_200_000) || out["secondsLeft"] != int64(60) || out["keepBroker"] != true {
		t.Fatalf("%v", out)
	}
	status.Rate = 0
	if _, there := brokerFields(status, false, "", 20*time.Second)["secondsLeft"]; there {
		t.Fatal("an estimate without a rate")
	}
	if _, there := brokerFields(nodebroker.Status{State: nodebroker.Ready}, false, "", 0)["bytesSent"]; there {
		t.Fatal("progress of a broker that runs")
	}
}

// A failed start shows the library's own words for its cause, unchanged: the plugin guesses nothing.
func TestAFailureShowsTheLibrariesOwnReason(t *testing.T) {
	failure := &sshaccess.Error{
		Class: nodebroker.ClassStart, Title: "Broker upload stalled",
		Message:    "No byte of the broker arrived on pve1 for 30 s; 2.1 of 6.2 MB were sent in 3 min.",
		Suggestion: "Check the link, then try again.", Retryable: true,
	}
	out := brokerFields(nodebroker.Status{State: nodebroker.Failed, Failure: failure, NeedsRetry: true, Kept: nodebroker.Kept{State: nodebroker.KeptUnknown}}, false, "", 0)
	got := out["failure"].(map[string]any)
	if got["title"] != failure.Title || got["message"] != failure.Message || got["suggestion"] != failure.Suggestion || out["needsRetry"] != true {
		t.Fatalf("%v", out)
	}
}

func TestWhatTheNodeKeepsIsShownByItsOwnAccount(t *testing.T) {
	cases := []struct {
		name  string
		kept  nodebroker.Kept
		state string
		extra map[string]any
	}{
		{"kept", nodebroker.Kept{State: nodebroker.KeptKept, Version: "v0.4.0", Size: 15_823_008, SinceChecked: 12 * time.Second}, "kept",
			map[string]any{"version": "v0.4.0", "size": int64(15_823_008), "checkedSecondsAgo": int64(12)}},
		{"none", nodebroker.Kept{State: nodebroker.KeptNone, SinceChecked: time.Second}, "none", map[string]any{"checkedSecondsAgo": int64(1)}},
		{"other version", nodebroker.Kept{State: nodebroker.KeptForeignVersion}, "foreign_version", map[string]any{"checkedSecondsAgo": int64(0)}},
		{"not asked", nodebroker.Kept{State: nodebroker.KeptUnknown}, "unknown", nil},
		{"not kept for want of space", nodebroker.Kept{State: nodebroker.KeptNone, Start: bootstrap.KeptResult{Outcome: bootstrap.KeptNotStored, Reason: bootstrap.KeptNoSpace}}, "none",
			map[string]any{"checkedSecondsAgo": int64(0), "notKeptBecause": "the file system of the SSH account's home directory has no space left for it"}},
	}
	for _, c := range cases {
		got := keptValue(c.kept)
		if got["state"] != c.state || len(got) != len(c.extra)+1 {
			t.Errorf("%s: %v", c.name, got)
		}
		for k, v := range c.extra {
			if got[k] != v {
				t.Errorf("%s: %s is %v, want %v", c.name, k, got[k], v)
			}
		}
	}
}

func TestACanceledStartIsShownAsCanceled(t *testing.T) {
	if brokerFields(nodebroker.Status{State: nodebroker.Idle}, false, nodeaccess.StopCanceled, 0)["canceled"] != true {
		t.Fatal("not shown")
	}
	if _, there := brokerFields(nodebroker.Status{State: nodebroker.Idle}, false, "", 0)["canceled"]; there {
		t.Fatal("shown without a cancel")
	}
}

// A byte count above the total, as a node's claim could give, is shown as the total, and a person's removal drops the
// reason of the earlier start, which is no longer true.
func TestOddProgressAndAStaleReasonAreNotShown(t *testing.T) {
	out := brokerFields(nodebroker.Status{State: nodebroker.Starting, Phase: nodebroker.PhaseUploading, BytesSent: 7_000_000, BytesTotal: 6_200_000}, false, "", 0)
	if out["bytesSent"] != int64(6_200_000) {
		t.Fatalf("%v", out)
	}
	kept := nodebroker.Kept{State: nodebroker.KeptNone, Start: bootstrap.KeptResult{Outcome: bootstrap.KeptNotStored, Reason: bootstrap.KeptNoSpace}}
	if _, there := brokerFields(nodebroker.Status{State: nodebroker.Idle, Kept: kept}, true, nodeaccess.StopRemoved, 0)["kept"].(map[string]any)["notKeptBecause"]; there {
		t.Fatal("the reason of the start before the removal is still shown")
	}
	if _, there := brokerFields(nodebroker.Status{State: nodebroker.Idle, Kept: kept}, true, "", 0)["kept"].(map[string]any)["notKeptBecause"]; !there {
		t.Fatal("the reason is gone without a removal")
	}
}

// The first estimates of an upload are far off: none before 10 s of upload and 5 % sent, and then rounded so that
// it does not jump. The same rule is in the Ceph plugin.
func TestTheTimeLeftIsShownLateAndRounded(t *testing.T) {
	at := func(sent, total int64, rate float64, uploaded time.Duration) (any, bool) {
		out := brokerFields(nodebroker.Status{State: nodebroker.Starting, Phase: nodebroker.PhaseUploading, BytesSent: sent, BytesTotal: total, Rate: rate}, false, "", uploaded)
		v, there := out["secondsLeft"]
		return v, there
	}
	const total = 6_400_000
	if _, there := at(1_000_000, total, 100_000, 9*time.Second); there {
		t.Fatal("an estimate before 10 s of upload")
	}
	if _, there := at(total/20-1, total, 100_000, time.Minute); there {
		t.Fatal("an estimate before 5 % was sent")
	}
	if v, there := at(total/20, total, 100_000, 10*time.Second); !there || v != int64(60) {
		t.Fatalf("at the edges: %v %v", v, there)
	}
	for _, c := range []struct {
		left int64
		want int64
	}{{7, 7}, {29, 29}, {30, 30}, {34, 30}, {35, 40}, {68, 70}, {94, 90}, {96, 100}, {212, 210}} {
		sent := int64(1_000_000)
		if v, _ := at(sent, sent+c.left*1000, 1000, 20*time.Second); v != c.want {
			t.Errorf("%d s left shown as %v, want %d", c.left, v, c.want)
		}
	}
}

// After a removal that leaves the copy, because another program or computer uses it, the answer says so; when the
// copy is gone it does not.
func TestARemovalThatLeavesTheCopyIsSaidSo(t *testing.T) {
	stays := nodebroker.Status{State: nodebroker.Idle, Kept: nodebroker.Kept{State: nodebroker.KeptKept, Version: "v0.4.0", Size: 1}}
	if brokerFields(stays, true, nodeaccess.StopRemoved, 0)["usedByOthers"] != true {
		t.Fatal("not said")
	}
	if _, there := brokerFields(nodebroker.Status{State: nodebroker.Idle, Kept: nodebroker.Kept{State: nodebroker.KeptNone}}, true, nodeaccess.StopRemoved, 0)["usedByOthers"]; there {
		t.Fatal("said although the copy is gone")
	}
	if _, there := brokerFields(stays, true, nodeaccess.StopCanceled, 0)["usedByOthers"]; there {
		t.Fatal("said after a cancel")
	}
}

// An error of the check after a removal is a removal that worked; every other error of RemoveKept is not, and when
// the time ended it is not known.
func TestOnlyTheCheckAfterARemovalMayFailForItToCount(t *testing.T) {
	kept := func(message string) error {
		return &sshaccess.Error{Class: nodebroker.ClassKept, Message: message}
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	for _, c := range []struct {
		err  error
		ctx  context.Context
		want nodeaccess.Outcome
	}{
		{kept("Failed while checking the broker kept on pve1. Check the node."), context.Background(), nodeaccess.Removed},
		{kept("Failed while removing the broker kept on pve1."), context.Background(), nodeaccess.NotRemoved},
		{kept("The directory that the broker is kept in is not private to the SSH account. Nothing was removed."), context.Background(), nodeaccess.NotRemoved},
		{&sshaccess.Error{Class: sshaccess.ClassNetwork, Message: "Failed while checking the broker kept on pve1."}, context.Background(), nodeaccess.NotRemoved},
		{context.DeadlineExceeded, ended, nodeaccess.RemovalUnknown},
		{context.DeadlineExceeded, context.Background(), nodeaccess.NotRemoved},
		{nil, context.Background(), nodeaccess.NotRemoved},
	} {
		if got := removalOutcome(c.ctx, c.err); got != c.want {
			t.Errorf("%v: %v", c.err, got)
		}
	}
}

// After a removal whose check got no answer, the pages are told that the state is not known, never what was kept
// before.
func TestARemovalThatWasNotCheckedShowsNoKeptState(t *testing.T) {
	stale := nodebroker.Status{State: nodebroker.Idle, Kept: nodebroker.Kept{State: nodebroker.KeptKept, Version: "v0.4.0", Size: 1}}
	out := brokerFields(stale, true, nodeaccess.StopRemovedUnchecked, 0)
	if out["kept"].(map[string]any)["state"] != "unknown" || out["stopped"] != "removed_unchecked" {
		t.Fatalf("%v", out)
	}
	if _, there := out["usedByOthers"]; there {
		t.Fatal("said that others use the copy without knowing")
	}
	foreign := nodebroker.Status{State: nodebroker.Idle, Kept: nodebroker.Kept{State: nodebroker.KeptForeignVersion}}
	if brokerFields(foreign, true, nodeaccess.StopRemoved, 0)["usedByOthers"] != true {
		t.Fatal("another version that stays is used by others")
	}
}
