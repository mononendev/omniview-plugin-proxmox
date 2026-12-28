package resource

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"golang.org/x/crypto/ssh"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodeaccess"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodeaccess/nodeaccesstest"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
	"github.com/omniviewdev/systems-broker/pkg/nodebroker"
	"github.com/omniviewdev/systems-broker/pkg/sshaccess"
	"github.com/omniviewdev/systems-broker/pkg/sshsection"
)

type noStatus struct{}

func (noStatus) ClusterStatus(context.Context) ([]proxmox.ClusterNode, error) { return nil, nil }
func (noStatus) APIHost() string                                              { return "" }

func runSSHAction(t *testing.T, connection, action string, input map[string]any) (map[string]any, error) {
	t.Helper()
	value, err := resourcev2.ValueFromNative(input)
	if err != nil {
		t.Fatal(err)
	}
	out, err := sshAction(context.Background(), nil, resourcev2.ActionRequest{
		Route: resourcev2.AccessRoute{Connection: connection}, Reference: ref(typeNode, "node/pve1"), Action: action, Input: value,
	})
	if err != nil {
		return nil, err
	}
	native, err := resourcev2.NativeFromValue(out)
	if err != nil {
		t.Fatal(err)
	}
	return native.(map[string]any), nil
}

func code(err error) string {
	var opErr *resourcev2.ResourceOperationError
	if errors.As(err, &opErr) {
		return opErr.Code
	}
	return ""
}

func TestSSHActionsApproveAHostKeyThroughState(t *testing.T) {
	dir := nodeaccesstest.PrivateDir(t)
	signer, keyPath := nodeaccesstest.Key(t, dir)
	srv := nodeaccesstest.Start(t, signer.PublicKey())
	knownHosts := filepath.Join(dir, "known_hosts")
	if err := os.WriteFile(knownHosts, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := nodeaccess.New("ssh-actions", &sshsection.Section{
		User: "root", Agent: new(false), IdentityFiles: []string{keyPath}, KnownHostsFiles: []string{knownHosts},
		Nodes: map[string]sshsection.Node{"pve1": {Address: "127.0.0.1", Port: srv.Port}},
	}, noStatus{})
	if err != nil {
		t.Fatal(err)
	}
	nodeaccess.Register("ssh-actions", m)
	t.Cleanup(func() { nodeaccess.Unregister("ssh-actions", m) })

	state, err := runSSHAction(t, "ssh-actions", actionSSHState, nil)
	if err != nil || state["state"] != "idle" || state["configured"] != true || srv.Accepted() != 0 {
		t.Fatalf("state = %v, %v (accepted %d)", state, err, srv.Accepted())
	}
	if broker, _ := state["broker"].(map[string]any); broker["state"] != string(nodebroker.Off) {
		t.Fatalf("broker = %v", state["broker"])
	}
	// Without broker.enabled the live action answers why there are no values,
	// and never connects.
	liveAnswer, err := runSSHAction(t, "ssh-actions", actionLive, nil)
	if failure, _ := liveAnswer["failure"].(map[string]any); err != nil || liveAnswer["available"] != false ||
		failure["class"] != string(nodebroker.ClassOff) || srv.Accepted() != 0 {
		t.Fatalf("live = %v, %v (accepted %d)", liveAnswer, err, srv.Accepted())
	}
	endpoint, _ := state["endpoint"].(map[string]any)
	if endpoint["host"] != "127.0.0.1" || endpoint["source"] != sshaccess.SourceConfig || endpoint["user"] != "root" {
		t.Fatalf("endpoint = %v", endpoint)
	}
	if _, err := runSSHAction(t, "ssh-actions", actionSSHTrustKey, map[string]any{"fingerprint": "SHA256:x"}); code(err) != "CONFLICT" {
		t.Fatalf("trust before a check = %v", err)
	}

	checked, err := runSSHAction(t, "ssh-actions", actionSSHCheck, nil)
	if err != nil || checked["state"] != "host_key_unknown" {
		t.Fatalf("check = %v, %v", checked, err)
	}
	key, _ := checked["hostKey"].(map[string]any)
	want := ssh.FingerprintSHA256(srv.HostKey.PublicKey())
	if key["fingerprint"] != want || key["algorithm"] != ssh.KeyAlgoED25519 || key["knownHostsFile"] != knownHosts ||
		key["verify"] != "ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub" {
		t.Fatalf("host key = %v", key)
	}
	if _, err := runSSHAction(t, "ssh-actions", actionSSHTrustKey, nil); code(err) != "INVALID_INPUT" {
		t.Fatalf("trust without a fingerprint = %v", err)
	}
	if _, err := runSSHAction(t, "ssh-actions", actionSSHTrustKey, map[string]any{"fingerprint": want}); err != nil {
		t.Fatalf("trust: %v", err)
	}
	checked, err = runSSHAction(t, "ssh-actions", actionSSHCheck, nil)
	if err != nil || checked["state"] != "connected" || checked["hostKey"] != nil {
		t.Fatalf("check after trust = %v, %v", checked, err)
	}
}

func TestSSHActionsWithoutSSH(t *testing.T) {
	if _, err := runSSHAction(t, "never-started", actionSSHState, nil); code(err) != "CONNECTION_NOT_STARTED" {
		t.Fatalf("state of a stopped connection = %v", err)
	}
	m, err := nodeaccess.New("plain", nil, noStatus{})
	if err != nil {
		t.Fatal(err)
	}
	nodeaccess.Register("plain", m)
	t.Cleanup(func() { nodeaccess.Unregister("plain", m) })
	state, err := runSSHAction(t, "plain", actionSSHCheck, nil)
	if err != nil || state["configured"] != false {
		t.Fatalf("check without ssh = %v, %v", state, err)
	}
	if _, err := runSSHAction(t, "plain", actionSSHTrustKey, map[string]any{"fingerprint": "SHA256:x"}); code(err) != "UNSUPPORTED" {
		t.Fatalf("trust without ssh = %v", err)
	}
}
