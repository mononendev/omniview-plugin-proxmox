package resource

import (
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
