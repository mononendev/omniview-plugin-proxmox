package resource

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// The answers here are Proxmox VE's: its message in the status line, `{"data":null}` as the body.

// Proxmox writes a configuration key after key: an error says nothing of the keys before it. The configuration is read
// again, and only one that is still the one the edit started from proves that nothing was changed.
func TestAConfigEditThatFailedIsRefusedOnlyIfTheConfigurationIsUnchanged(t *testing.T) {
	serial := "only root can modify 'serial0' config for real devices"
	for _, c := range []struct {
		name, current string
		k             *kind
		id            string
		digest        any
		changed       bool
		refused       bool
		message       string
	}{
		{name: "a VM whose memory was written before the refused key", k: vms, id: "qemu/100", digest: "d1", changed: true,
			message: "Some of the changes may be saved: compare the configuration"},
		{name: "a VM whose configuration is unchanged", k: vms, id: "qemu/100", digest: "d1", refused: true, message: "Nothing was changed"},
		{name: "an edit without a digest is compared with the configuration it started from", k: vms, id: "qemu/100", digest: nil, changed: true,
			message: "Some of the changes may be saved"},
		{name: "a stopped container whose configuration is unchanged", k: cts, id: "lxc/200", digest: "d1", refused: true, message: "Nothing was changed"},
		{name: "a running container, whose resources change before its configuration", k: cts, id: "lxc/200", digest: "d1",
			current: `{"status":"running"}`, message: "Some of the changes may be saved"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, client := newFakePVE(t)
			f.writeCode, f.writeReason = http.StatusInternalServerError, serial
			if c.changed {
				f.changedDigest = "d2"
			}
			if c.current != "" {
				f.current = map[string]string{c.id: c.current}
			}
			input := map[string]any{"memory": 2048, "serial0": "/dev/ttyS0"}
			if c.digest != nil {
				input["digest"] = c.digest
			}
			_, err := actWith(c.k, client, actionUpdateConfig, c.id, input)
			if got := resourcev2.IsWriteRefused(err); got != c.refused {
				t.Fatalf("refused = %v, want %v: %v", got, c.refused, err)
			}
			opErr := opError(t, c.k, err)
			if !strings.Contains(opErr.Message, c.message) || !strings.Contains(opErr.Message, serial) {
				t.Fatalf("message %q, want %q and Proxmox's reason", opErr.Message, c.message)
			}
			// The host takes these classes for proof that nothing was written.
			if !c.refused && slices.Contains([]string{"CONFLICT", "INVALID_INPUT", "FORBIDDEN", "UNAUTHORIZED", "NOT_FOUND"}, opErr.Code) {
				t.Fatalf("code %s proves a refusal", opErr.Code)
			}
			if len(f.writes) != 1 || f.writes[0].method != http.MethodPut {
				t.Fatalf("writes %+v", f.writes)
			}
		})
	}
}

// The guest agent can run a command after Proxmox gave up waiting for it: no answer proves that it did not run.
func TestACommandOfTheGuestAgentIsNeverCalledNotRun(t *testing.T) {
	f, client := newFakePVE(t)
	f.writeCode, f.writeReason = http.StatusInternalServerError, "qmp command 'guest-exec' failed - got timeout"
	_, err := actWith(vms, client, actionGuestExec, "qemu/100", map[string]any{"command": []any{"touch", "/x"}, "timeoutSeconds": 1})
	opErr := opError(t, vms, err)
	if resourcev2.IsWriteRefused(err) || opErr.Code == "CONFLICT" || !strings.Contains(opErr.Message, "may have run") || !strings.Contains(opErr.Message, "twice") {
		t.Fatalf("refused %v: %+v", resourcev2.IsWriteRefused(err), opErr)
	}

	// Started, and its result could not be read: not known, whatever the read's status.
	f, client = newFakePVE(t)
	f.writeBody, f.execStatusCode = `{"data":{"pid":7}}`, http.StatusForbidden
	_, err = actWith(vms, client, actionGuestExec, "qemu/100", map[string]any{"command": []any{"touch", "/x"}, "timeoutSeconds": 1})
	opErr = opError(t, vms, err)
	if resourcev2.IsWriteRefused(err) || opErr.Code == "FORBIDDEN" || !strings.Contains(opErr.Message, "7") {
		t.Fatalf("refused %v: %+v", resourcev2.IsWriteRefused(err), opErr)
	}
}

// task is a task list item of the node, as Proxmox lists it; a task that ended has its status and end time.
func task(user, typ, id string, start int, ended bool) string {
	upid := fmt.Sprintf("UPID:pve1:0000%04d:00001:%08X:%s:%s:%s:", start, start, typ, id, user)
	item := fmt.Sprintf(`"upid":%q,"type":%q,"id":%q,"user":%q,"starttime":%d,"node":"pve1"`, upid, typ, id, user, start)
	// Proxmox gives every task of its active list a status: RUNNING until it ends.
	if ended {
		item += fmt.Sprintf(`,"endtime":%d,"status":"OK"`, start+5)
	} else {
		item += `,"status":"RUNNING"`
	}
	return "{" + item + "}"
}

// Proxmox's only error after it let the worker go is its record of the worker in the node's active tasks, under
// /var/log/pve/tasks/: such a 500 leaves the task running. Every other reason of its own comes before the fork.
func TestATaskWriteRefusedAfterItsWorkerStartedIsNotKnown(t *testing.T) {
	f, client := newFakePVE(t)
	const reason = "can't lock file '/var/log/pve/tasks/.active.lock' - got timeout"
	f.writeCode, f.writeReason = http.StatusInternalServerError, reason
	_, err := act(cts, client, "start", "lxc/200")
	if opErr := opError(t, cts, err); resourcev2.IsWriteRefused(err) || !strings.Contains(opErr.Message, reason) || opErr.Code == "CONFLICT" {
		t.Fatalf("refused %v: %+v", resourcev2.IsWriteRefused(err), opErr)
	}
	if len(f.writes) != 1 {
		t.Fatalf("writes %+v", f.writes)
	}
}

// A delete waits for the guest's running tasks, and for HA where it starts or moves the guest.
func TestDeleteRefusesAGuestWithATaskOrThatHAStartsOrMoves(t *testing.T) {
	f, client := newFakePVE(t)
	f.active = []string{task("root@pam", "vzdump", "200", 300, false)}
	_, err := mutate(cts, client, "delete", "lxc/200", nil)
	if opErr := opError(t, cts, err); opErr.Code != "CONFLICT" || !strings.Contains(opErr.Message, "vzdump") {
		t.Fatalf("delete during a backup: %+v", opErr)
	}
	for state, says := range map[string]string{
		"started":               "ha-manager set ct:200 --state stopped",
		"request_start":         "ha-manager set ct:200 --state stopped",
		"request_start_balance": "ha-manager set ct:200 --state stopped",
		"migrate":               "moving",
		"relocate":              "moving",
		"recovery":              "recover",
		"fence":                 "recover",
	} {
		f.active = nil
		f.current = map[string]string{"lxc/200": `{"status":"stopped","ha":{"managed":1,"state":"` + state + `"}}`}
		_, err = mutate(cts, client, "delete", "lxc/200", nil)
		if opErr := opError(t, cts, err); opErr.Code != "CONFLICT" || !strings.Contains(opErr.Message, says) {
			t.Errorf("HA %s: %+v", state, opErr)
		}
	}
	if len(f.writes) != 0 {
		t.Fatalf("writes %+v", f.writes)
	}
}

// A task that ended and is still in the list of the active ones, and HA states in which HA leaves a stopped guest
// alone, do not keep a person from a delete that Proxmox permits.
func TestDeleteOfAStoppedGuestThatNothingRunsIsSent(t *testing.T) {
	for _, state := range []string{"stopped", "error", "freeze", "request_stop", "", "some_new_state"} {
		f, client := newFakePVE(t)
		f.active = []string{task("root@pam", "vzdump", "200", 300, true)}
		f.current = map[string]string{"lxc/200": `{"status":"stopped","ha":{"managed":1,"state":"` + state + `"}}`}
		if _, err := mutate(cts, client, "delete", "lxc/200", nil); err != nil || len(f.writes) != 1 {
			t.Errorf("HA %q: %v, writes %+v", state, err, f.writes)
		}
	}
}

// The configuration that is read again tells only once the handler has ended: a lost answer leaves it working.
func TestAConfigEditWhoseAnswerWasLostIsNotKnown(t *testing.T) {
	for _, c := range []struct {
		name, reason, raw string
		code              int
	}{
		{name: "pveproxy gave up waiting", code: 596, reason: "Connection timed out"},
		{name: "a proxy's timeout", code: 504, reason: "Gateway Timeout"},
		{name: "a proxy's error page", code: 500, reason: "only root can modify 'serial0' config for real devices", raw: "<html></html>"},
		{name: "pveproxy could not reach the node", code: 595, reason: "Errors during connection establishment, proxy handshake"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, client := newFakePVE(t)
			f.writeCode, f.writeReason, f.writeRaw = c.code, c.reason, c.raw
			_, err := actWith(vms, client, actionUpdateConfig, "qemu/100", map[string]any{"memory": 2048, "digest": "d1"})
			if resourcev2.IsWriteRefused(err) || !strings.Contains(opError(t, vms, err).Message, "may be saved") {
				t.Fatalf("refused %v: %v", resourcev2.IsWriteRefused(err), err)
			}
		})
	}
}

// With a digest sent, Proxmox compares it before it writes anything.
func TestAConfigEditOfAConfigurationSomebodyElseChangedWroteNothing(t *testing.T) {
	f, client := newFakePVE(t)
	f.digest = "d9"
	f.writeCode, f.writeReason = http.StatusInternalServerError, "detected modified configuration - file changed by other user? Try again."
	_, err := actWith(cts, client, actionUpdateConfig, "lxc/200", map[string]any{"memory": 2048, "digest": "d1"})
	if opErr := opError(t, cts, err); !resourcev2.IsWriteRefused(err) || !strings.Contains(opErr.Message, "Somebody else changed") {
		t.Fatalf("refused %v: %+v", resourcev2.IsWriteRefused(err), opErr)
	}
}

// A running VM unplugs a CPU without writing its configuration, and can still unplug it after Proxmox gave up.
func TestAFailedHotplugOfARunningVMIsNotKnown(t *testing.T) {
	f, client := newFakePVE(t)
	f.writeCode, f.writeReason, f.writeRaw = http.StatusBadRequest, "Parameter verification failed.", `{"data":null,"errors":{"vcpus":"error unplugging cpu1"}}`
	_, err := actWith(vms, client, actionUpdateConfig, "qemu/100", map[string]any{"vcpus": 1, "digest": "d1"})
	if resourcev2.IsWriteRefused(err) || !strings.Contains(opError(t, vms, err).Message, "may be saved") {
		t.Fatalf("refused %v: %v", resourcev2.IsWriteRefused(err), err)
	}
}

// For some seconds after its requested state was set to started, HA's manager still says stopped: the requested state
// is read too. HA leaves a guest in error alone whatever is requested, and a read that is not permitted proves nothing.
func TestDeleteRefusesAGuestThatHAIsAskedToStart(t *testing.T) {
	for _, c := range []struct {
		name, manager, resource string
		code                    int
		refused                 bool
	}{
		{name: "asked to start, not started yet", manager: "stopped", resource: `{"sid":"ct:200","state":"started","type":"ct"}`, refused: true},
		{name: "asked to start by default", manager: "stopped", resource: `{"sid":"ct:200","type":"ct"}`, refused: true},
		{name: "asked to stay stopped", manager: "stopped", resource: `{"sid":"ct:200","state":"stopped","type":"ct"}`},
		{name: "in error, whatever is asked", manager: "error", resource: `{"sid":"ct:200","state":"started","type":"ct"}`},
		{name: "the requested state may not be read", manager: "stopped", code: http.StatusForbidden},
		{name: "removed from HA meanwhile", manager: "stopped", code: http.StatusInternalServerError},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, client := newFakePVE(t)
			f.current = map[string]string{"lxc/200": `{"status":"stopped","ha":{"managed":1,"state":"` + c.manager + `"}}`}
			f.haResource, f.haCode = c.resource, c.code
			_, err := mutate(cts, client, "delete", "lxc/200", nil)
			if c.refused {
				if opErr := opError(t, cts, err); opErr.Code != "CONFLICT" || !strings.Contains(opErr.Message, "ha-manager set ct:200 --state stopped") {
					t.Fatalf("delete: %+v", opErr)
				}
				return
			}
			if err != nil || len(f.writes) != 1 {
				t.Fatalf("delete: %v, writes %+v", err, f.writes)
			}
		})
	}
}
