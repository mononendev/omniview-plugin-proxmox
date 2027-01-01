package resource

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
	"github.com/omniviewdev/systems-broker/pkg/nodebroker"
	"github.com/omniviewdev/systems-broker/pkg/sshaccess"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodeaccess"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// While the broker uploads, the pages get the bytes that arrived on the node, the total and the time left, from the
// library's status, and nothing is invented when the library has no rate yet.
func TestAnUploadShowsItsBytesAndTimeLeft(t *testing.T) {
	status := nodebroker.Status{
		State: nodebroker.Starting, Phase: nodebroker.PhaseUploading,
		BytesSent: 2_000_000, BytesTotal: 6_200_000, Rate: 70_000, Kept: nodebroker.Kept{State: nodebroker.KeptUnknown},
	}
	out := brokerFields(status, true, "", nodeaccess.UploadSeen{Age: 20 * time.Second})
	if out["phase"] != "uploading" || out["bytesSent"] != int64(2_000_000) || out["bytesTotal"] != int64(6_200_000) || out["secondsLeft"] != int64(40) || out["keepBroker"] != true {
		t.Fatalf("%v", out)
	}
	if _, there := brokerFields(status, false, "", nodeaccess.UploadSeen{Age: 5 * time.Second})["secondsLeft"]; there {
		t.Fatal("an estimate before 10 s")
	}
	if _, there := brokerFields(nodebroker.Status{State: nodebroker.Ready}, false, "", nodeaccess.UploadSeen{})["bytesSent"]; there {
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
	out := brokerFields(nodebroker.Status{State: nodebroker.Failed, Failure: failure, NeedsRetry: true, Kept: nodebroker.Kept{State: nodebroker.KeptUnknown}}, false, "", nodeaccess.UploadSeen{})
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
		{"kept, with this installation's reference", nodebroker.Kept{State: nodebroker.KeptKept, Version: "v0.4.1", Size: 1, OwnReference: true}, "kept",
			map[string]any{"version": "v0.4.1", "size": int64(1), "checkedSecondsAgo": int64(0)}},
		{"none", nodebroker.Kept{State: nodebroker.KeptNone, SinceChecked: time.Second}, "none", map[string]any{"checkedSecondsAgo": int64(1)}},
		{"other version", nodebroker.Kept{State: nodebroker.KeptForeignVersion}, "foreign_version", map[string]any{"checkedSecondsAgo": int64(0)}},
		{"not asked", nodebroker.Kept{State: nodebroker.KeptUnknown}, "unknown", nil},
		{"not kept for want of space", nodebroker.Kept{State: nodebroker.KeptNone, Start: bootstrap.KeptResult{Outcome: bootstrap.KeptNotStored, Reason: bootstrap.KeptNoSpace}}, "none",
			map[string]any{"checkedSecondsAgo": int64(0), "notKeptBecause": "the file system of the SSH account's home directory has no space left for it"}},
	}
	for _, c := range cases {
		got := keptValue(c.kept)
		if got["state"] != c.state || len(got) != len(c.extra)+2 {
			t.Errorf("%s: %v", c.name, got)
		}
		if got["ownReference"] != c.kept.OwnReference {
			t.Errorf("%s: ownReference is %v", c.name, got["ownReference"])
		}
		for k, v := range c.extra {
			if got[k] != v {
				t.Errorf("%s: %s is %v, want %v", c.name, k, got[k], v)
			}
		}
	}
}

func TestACanceledStartIsShownAsCanceled(t *testing.T) {
	if brokerFields(nodebroker.Status{State: nodebroker.Idle}, false, nodeaccess.StopCanceled, nodeaccess.UploadSeen{})["canceled"] != true {
		t.Fatal("not shown")
	}
	if _, there := brokerFields(nodebroker.Status{State: nodebroker.Idle}, false, "", nodeaccess.UploadSeen{})["canceled"]; there {
		t.Fatal("shown without a cancel")
	}
}

// A byte count above the total, as a node's claim could give, is shown as the total, and a person's removal drops the
// reason of the earlier start, which is no longer true.
func TestOddProgressAndAStaleReasonAreNotShown(t *testing.T) {
	out := brokerFields(nodebroker.Status{State: nodebroker.Starting, Phase: nodebroker.PhaseUploading, BytesSent: 7_000_000, BytesTotal: 6_200_000}, false, "", nodeaccess.UploadSeen{})
	if out["bytesSent"] != int64(6_200_000) {
		t.Fatalf("%v", out)
	}
	kept := nodebroker.Kept{State: nodebroker.KeptNone, Start: bootstrap.KeptResult{Outcome: bootstrap.KeptNotStored, Reason: bootstrap.KeptNoSpace}}
	if _, there := brokerFields(nodebroker.Status{State: nodebroker.Idle, Kept: kept}, true, nodeaccess.StopRemoved, nodeaccess.UploadSeen{})["kept"].(map[string]any)["notKeptBecause"]; there {
		t.Fatal("the reason of the start before the removal is still shown")
	}
	if _, there := brokerFields(nodebroker.Status{State: nodebroker.Idle, Kept: kept}, true, "", nodeaccess.UploadSeen{})["kept"].(map[string]any)["notKeptBecause"]; !there {
		t.Fatal("the reason is gone without a removal")
	}
}

// The first estimates of an upload are far off: none before 10 s of upload and 5 % sent, and then rounded so that
// it does not jump. The same rule is in the Ceph plugin.
func TestTheTimeLeftIsShownLateAndRounded(t *testing.T) {
	// at is the answer when `sent` of `total` bytes arrived `age` after the upload began.
	at := func(sent, total int64, age time.Duration) (any, bool) {
		out := brokerFields(nodebroker.Status{State: nodebroker.Starting, Phase: nodebroker.PhaseUploading, BytesSent: sent, BytesTotal: total, Rate: 1e9}, false, "", nodeaccess.UploadSeen{Age: age})
		v, there := out["secondsLeft"]
		return v, there
	}
	const total = 6_400_000
	if _, there := at(1_000_000, total, 9*time.Second); there {
		t.Fatal("an estimate before 10 s of upload")
	}
	if _, there := at(total/20-1, total, time.Minute); there {
		t.Fatal("an estimate before 5 % was sent")
	}
	if _, there := at(0, total, time.Minute); there {
		t.Fatal("an estimate without a byte")
	}
	// 320 000 bytes in 10 s are 32 000 B/s: 6 080 000 bytes are 190 s.
	if v, there := at(total/20, total, 10*time.Second); !there || v != int64(190) {
		t.Fatalf("at the edges: %v %v", v, there)
	}
	// The library's own rate (here 1e9) changes nothing.
	for _, c := range []struct {
		left int64
		want int64
	}{{1, 5}, {5, 5}, {7, 10}, {29, 30}, {30, 30}, {34, 30}, {35, 40}, {68, 70}, {94, 90}, {96, 100}, {212, 210}} {
		// 1000 B/s over 1020 s: sent = 1 020 000.
		const sent = 1_020_000
		if v, _ := at(sent, sent+c.left*1000, 1020*time.Second); v != c.want {
			t.Errorf("%d s left shown as %v, want %d", c.left, v, c.want)
		}
	}
	if v, there := at(1_020_000, 1_020_000+900_000, 1020*time.Second); !there || v != int64(900) {
		t.Fatalf("15 minutes left: %v %v", v, there)
	}
	if _, there := at(1_020_000, 1_020_000+901_000, 1020*time.Second); there {
		t.Fatal("a time left above 15 minutes")
	}
}

// Samples of a real upload over 0.9 Mbit/s with 800 ms (the upload began at 14:14:55; 6.4 MB): the time shown is within
// a factor of 1.5 of the time that was really left. The first megabytes go into the buffers of the link at once and
// arrive late, so a rate that starts after them showed 11 minutes with 55 s to go.
func TestTheTimeLeftOfARealUploadIsWithinAFactorOf1AndAHalf(t *testing.T) {
	const total = 6_400_000
	for _, c := range []struct {
		at      string
		age     time.Duration
		sentMB  float64
		realSec float64
	}{
		{"14:15:28", 33, 2.1, 55}, {"14:15:35", 40, 2.4, 48}, {"14:15:41", 46, 3.0, 42}, {"14:15:45", 50, 3.6, 38},
		{"14:15:52", 57, 4.3, 31}, {"14:15:58", 63, 4.8, 25}, {"14:16:04", 69, 5.3, 19}, {"14:16:11", 76, 5.8, 12}, {"14:16:17", 82, 6.3, 6},
	} {
		out := brokerFields(nodebroker.Status{State: nodebroker.Starting, Phase: nodebroker.PhaseUploading, BytesSent: int64(c.sentMB * 1e6), BytesTotal: total}, false, "",
			nodeaccess.UploadSeen{Age: c.age * time.Second})
		shown, there := out["secondsLeft"].(int64)
		if !there {
			t.Errorf("%s: no time left", c.at)
			continue
		}
		if factor := max(float64(shown)/c.realSec, c.realSec/float64(shown)); factor > 1.5 {
			t.Errorf("%s: shown %d s, really %v s (factor %.2f)", c.at, shown, c.realSec, factor)
		}
	}
}

// After a removal that leaves the copy, because another program or computer uses it, the answer says so; when the
// copy is gone it does not.
func TestARemovalThatLeavesTheCopyIsSaidSo(t *testing.T) {
	stays := nodebroker.Status{State: nodebroker.Idle, Kept: nodebroker.Kept{State: nodebroker.KeptKept, Version: "v0.4.0", Size: 1}}
	if brokerFields(stays, true, nodeaccess.StopRemoved, nodeaccess.UploadSeen{})["usedByOthers"] != true {
		t.Fatal("not said")
	}
	if _, there := brokerFields(nodebroker.Status{State: nodebroker.Idle, Kept: nodebroker.Kept{State: nodebroker.KeptNone}}, true, nodeaccess.StopRemoved, nodeaccess.UploadSeen{})["usedByOthers"]; there {
		t.Fatal("said although the copy is gone")
	}
	if _, there := brokerFields(stays, true, nodeaccess.StopCanceled, nodeaccess.UploadSeen{})["usedByOthers"]; there {
		t.Fatal("said after a cancel")
	}
}

// The library says when a removal went through and only the check after it failed; every other error of RemoveKept is
// not that, and when the time ended it is not known.
func TestOnlyTheCheckAfterARemovalMayFailForItToCount(t *testing.T) {
	unchecked := &sshaccess.Error{Class: nodebroker.ClassKeptUnchecked, Message: "removed, not checked"}
	failed := &sshaccess.Error{Class: nodebroker.ClassKept, Title: "Broker copy not removed", Message: "The node refused."}
	lost := &sshaccess.Error{Class: nodebroker.ClassKept, Title: "Broker copy not handled", Message: "Failed while removing the broker kept on pve1."}
	unreached := &sshaccess.Error{Class: sshaccess.ClassNetwork, Title: "Node not reachable", Message: "no route"}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	for _, c := range []struct {
		name string
		err  error
		kept nodebroker.Kept
		ctx  context.Context
		want nodeaccess.Outcome
	}{
		{"check failed after the removal", unchecked, nodebroker.Kept{Removed: true}, context.Background(), nodeaccess.Removed},
		{"the class alone is not enough", unchecked, nodebroker.Kept{}, context.Background(), nodeaccess.NotRemoved},
		{"the flag alone is not enough", failed, nodebroker.Kept{Removed: true}, context.Background(), nodeaccess.NotRemoved},
		{"the node answered with a failure", failed, nodebroker.Kept{}, context.Background(), nodeaccess.NotRemoved},
		{"nothing was sent: the node was not reached", unreached, nodebroker.Kept{}, context.Background(), nodeaccess.NotRemoved},
		{"the exec session failed: cut connection, lost answer", lost, nodebroker.Kept{}, context.Background(), nodeaccess.RemovalUnknown},
		{"time ended", context.DeadlineExceeded, nodebroker.Kept{}, ended, nodeaccess.RemovalUnknown},
		{"not the time", context.DeadlineExceeded, nodebroker.Kept{}, context.Background(), nodeaccess.NotRemoved},
		{"no error", nil, nodebroker.Kept{Removed: true}, context.Background(), nodeaccess.NotRemoved},
	} {
		if got := removalOutcome(c.ctx, c.kept, c.err); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

// After a removal whose check got no answer, the pages are told that the state is not known, never what was kept
// before.
func TestARemovalThatWasNotCheckedShowsNoKeptState(t *testing.T) {
	stale := nodebroker.Status{State: nodebroker.Idle, Kept: nodebroker.Kept{State: nodebroker.KeptKept, Version: "v0.4.0", Size: 1}}
	out := brokerFields(stale, true, nodeaccess.StopRemovedUnchecked, nodeaccess.UploadSeen{})
	if out["kept"].(map[string]any)["state"] != "unknown" || out["stopped"] != "removed_unchecked" {
		t.Fatalf("%v", out)
	}
	if _, there := out["usedByOthers"]; there {
		t.Fatal("said that others use the copy without knowing")
	}
	foreign := nodebroker.Status{State: nodebroker.Idle, Kept: nodebroker.Kept{State: nodebroker.KeptForeignVersion}}
	if brokerFields(foreign, true, nodeaccess.StopRemoved, nodeaccess.UploadSeen{})["usedByOthers"] != true {
		t.Fatal("another version that stays is used by others")
	}
}

// A failure to ask Proxmox VE where a guest runs is worded from its class, and tells a passing cause, which the page
// asks again by itself, from a refusal, which it does not.
func TestAnAPIFailureOfAGuestPageIsWordedFromItsClass(t *testing.T) {
	timeout := &url.Error{Op: "Get", URL: "https://pve.example/api2/json", Err: context.DeadlineExceeded}
	refused := &url.Error{Op: "Get", URL: "https://pve.example/api2/json", Err: errors.New("connection refused")}
	for _, c := range []struct {
		err     error
		code    string
		contain string
	}{
		{timeout, "TIMEOUT", "did not answer in time"},
		{context.DeadlineExceeded, "TIMEOUT", "did not answer in time"},
		{refused, "UNAVAILABLE", "could not be reached"},
		{&proxmox.APIError{StatusCode: 502}, "UNAVAILABLE", "HTTP 502"},
		{&proxmox.APIError{StatusCode: 401}, "FORBIDDEN", "rejected the API token"},
		{&proxmox.APIError{StatusCode: 403}, "FORBIDDEN", "PVEAuditor"},
		{&proxmox.GuestNotFoundError{ID: "qemu/100"}, "NOT_FOUND", "does not list this guest"},
		{&proxmox.GuestReplacedError{}, "NOT_FOUND", "was replaced"},
		{&proxmox.APIError{StatusCode: 404}, "NOT_FOUND", "HTTP 404"},
		{&proxmox.APIError{StatusCode: 501}, "UNSUPPORTED", "HTTP 501"},
		{&proxmox.APIError{StatusCode: 400}, "INVALID_REQUEST", "HTTP 400"},
		{&proxmox.APIError{StatusCode: 408}, "UNAVAILABLE", "HTTP 408"},
		{&proxmox.APIError{StatusCode: 425}, "UNAVAILABLE", "HTTP 425"},
		{&proxmox.APIError{StatusCode: 429}, "UNAVAILABLE", "HTTP 429"},
		{errors.New("something else"), "UNAVAILABLE", "reason that the plugin cannot name"},
	} {
		got := apiReadError(c.err)
		var op *resourcev2.ResourceOperationError
		if !errors.As(got, &op) || op.Code != c.code || !strings.Contains(op.Message, c.contain) {
			t.Errorf("%v: %v", c.err, got)
			continue
		}
		if strings.Contains(op.Message, "provider could not") || strings.Contains(op.Message, "pve.example") || strings.Contains(op.Message, "(other)") || strings.Contains(op.Message, "(replaced)") {
			t.Errorf("%v: %q", c.err, op.Message)
		}
	}
	typed := &resourcev2.ResourceOperationError{Code: "CONFLICT", Message: "m"}
	if apiReadError(typed) != error(typed) {
		t.Error("an error that already has its words was changed")
	}
}
