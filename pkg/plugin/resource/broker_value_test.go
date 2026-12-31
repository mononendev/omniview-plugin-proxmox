package resource

import (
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
	out := brokerFields(status, true, "")
	if out["phase"] != "uploading" || out["bytesSent"] != int64(2_000_000) || out["bytesTotal"] != int64(6_200_000) || out["secondsLeft"] != int64(60) || out["keepBroker"] != true {
		t.Fatalf("%v", out)
	}
	status.Rate = 0
	if _, there := brokerFields(status, false, "")["secondsLeft"]; there {
		t.Fatal("an estimate without a rate")
	}
	if _, there := brokerFields(nodebroker.Status{State: nodebroker.Ready}, false, "")["bytesSent"]; there {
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
	out := brokerFields(nodebroker.Status{State: nodebroker.Failed, Failure: failure, NeedsRetry: true, Kept: nodebroker.Kept{State: nodebroker.KeptUnknown}}, false, "")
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
	if brokerFields(nodebroker.Status{State: nodebroker.Idle}, false, nodeaccess.StopCanceled)["canceled"] != true {
		t.Fatal("not shown")
	}
	if _, there := brokerFields(nodebroker.Status{State: nodebroker.Idle}, false, "")["canceled"]; there {
		t.Fatal("shown without a cancel")
	}
}

// A byte count above the total, as a node's claim could give, is shown as the total, and a person's removal drops the
// reason of the earlier start, which is no longer true.
func TestOddProgressAndAStaleReasonAreNotShown(t *testing.T) {
	out := brokerFields(nodebroker.Status{State: nodebroker.Starting, Phase: nodebroker.PhaseUploading, BytesSent: 7_000_000, BytesTotal: 6_200_000}, false, "")
	if out["bytesSent"] != int64(6_200_000) {
		t.Fatalf("%v", out)
	}
	kept := nodebroker.Kept{State: nodebroker.KeptNone, Start: bootstrap.KeptResult{Outcome: bootstrap.KeptNotStored, Reason: bootstrap.KeptNoSpace}}
	if _, there := brokerFields(nodebroker.Status{State: nodebroker.Idle, Kept: kept}, true, nodeaccess.StopRemoved)["kept"].(map[string]any)["notKeptBecause"]; there {
		t.Fatal("the reason of the start before the removal is still shown")
	}
	if _, there := brokerFields(nodebroker.Status{State: nodebroker.Idle, Kept: kept}, true, "")["kept"].(map[string]any)["notKeptBecause"]; !there {
		t.Fatal("the reason is gone without a removal")
	}
}
