package nodeaccess

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/pkg/sshauth"
	"github.com/omniviewdev/systems-broker/pkg/sshtarget"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodeaccess/nodeaccesstest"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/sshsection"
)

// Whatever a jump host does, rekey at any point of the route's handshakes
// or offer any of several keys, the key a person is shown for approval is the
// key that approval writes, and it is named for the host that offered it.
func TestApprovedKeyIsTheShownKeyWhateverTheJumpDoes(t *testing.T) {
	for _, rekey := range []uint64{0, 256, 300, 512, 700, 1008, 1500, 4096} {
		for _, jumpTrusted := range []bool{true, false} {
			for run := range 3 {
				t.Run(fmt.Sprintf("rekey=%d/jump-trusted=%v/%d", rekey, jumpTrusted, run), func(t *testing.T) {
					approveAlongTheRoute(t, rekey, jumpTrusted, run)
				})
			}
		}
	}
}

func approveAlongTheRoute(t *testing.T, rekey uint64, jumpTrusted bool, run int) {
	dir := nodeaccesstest.PrivateDir(t)
	signer, keyPath := nodeaccesstest.Key(t, dir)
	target := nodeaccesstest.Start(t, signer.PublicKey())
	jump := nodeaccesstest.StartJump(t, rekey, signer.PublicKey())
	knownHosts := filepath.Join(dir, "known_hosts")
	trusted := ""
	if jumpTrusted {
		trusted = jump.KnownHostsLine(run%len(jump.Keys)) + "\n"
	}
	if err := os.WriteFile(knownHosts, []byte(trusted), 0o600); err != nil {
		t.Fatal(err)
	}
	section := &sshsection.Section{
		User: "root", Agent: new(false), IdentityFiles: []string{keyPath}, KnownHostsFiles: []string{knownHosts},
		Nodes: map[string]sshsection.Node{"pve1": {Address: "127.0.0.1", Port: target.Port, Jump: []string{"root@" + jump.Address()}}},
	}
	jumpKeys := make([]string, len(jump.Keys))
	for i, k := range jump.Keys {
		jumpKeys[i] = ssh.FingerprintSHA256(k.PublicKey())
	}
	targetKey := ssh.FingerprintSHA256(target.HostKey.PublicKey())

	for round := 0; ; round++ {
		m := NewManager(Config{Cluster: "c", SSH: section, API: &fakeAPI{}})
		lease, err := m.Acquire(context.Background(), "pve1")
		if err == nil {
			lease.Release()
			m.Close()
			if round == 0 && !jumpTrusted {
				t.Fatal("connected through an unknown jump host")
			}
			return
		}
		var failure *Error
		if !errors.As(err, &failure) || failure.Class != ClassHostKeyUnknown || failure.HostKey == nil || round > 2 {
			m.Close()
			t.Fatalf("round %d: %v", round, err)
		}
		shown := *failure.HostKey
		state, _ := m.State(context.Background(), "pve1")
		if state.HostKey == nil || *state.HostKey != shown {
			m.Close()
			t.Fatalf("round %d: the dialog shows %+v, the failure %+v", round, state.HostKey, shown)
		}
		switch {
		case shown.Jump && (!slices.Contains(jumpKeys, shown.Fingerprint) || !strings.HasPrefix(shown.Hop, "jump host ")):
			t.Fatalf("round %d: shown as the jump host's: %+v", round, shown)
		case !shown.Jump && (shown.Fingerprint != targetKey || !strings.HasPrefix(shown.Hop, "pve1 ")):
			t.Fatalf("round %d: shown as the node's: %+v (node %s, jump %v)", round, shown, targetKey, jumpKeys)
		}
		before := lines(t, knownHosts)
		if _, err := m.Trust(context.Background(), "pve1", shown.Fingerprint); err != nil {
			m.Close()
			t.Fatalf("round %d: Trust of the shown key: %v", round, err)
		}
		m.Close()
		after := lines(t, knownHosts)
		if len(after) != len(before)+1 {
			t.Fatalf("round %d: Trust wrote %d lines", round, len(after)-len(before))
		}
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.Join(strings.Fields(after[len(after)-1])[1:], " ")))
		if err != nil {
			t.Fatal(err)
		}
		if written := ssh.FingerprintSHA256(key); written != shown.Fingerprint {
			t.Fatalf("round %d: shown %s (%s), written %s", round, shown.Fingerprint, shown.Hop, written)
		}
	}
}

func lines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.FieldsFunc(string(data), func(r rune) bool { return r == '\n' })
}

// The order of host-key callbacks along a route is the servers' to choose: a
// jump host can rekey, and its key be checked again, after the node's key
// was refused. The offer shown is the refused one, named for its hop.
func TestShownKeyIgnoresALaterCallbackOfAnotherHop(t *testing.T) {
	jumpServer := nodeaccesstest.StartJump(t, 0)
	nodeSigner, _ := nodeaccesstest.Key(t, nodeaccesstest.PrivateDir(t))
	jumpTarget, nodeTarget := &sshtarget.Target{Name: "bastion", Host: "127.0.0.1", Port: jumpServer.Port, User: "root"},
		&sshtarget.Target{Name: "pve1", Host: "192.0.2.11", Port: 22, User: "root"}
	p := &plan{target: nodeTarget, jumps: []*sshtarget.Target{jumpTarget}, pins: make([][]ssh.PublicKey, 2)}
	offered := nodeSigner.PublicKey()
	unknown := &sshauth.UnknownHostError{
		Host: "192.0.2.11", Remote: "192.0.2.11:22", Algorithm: offered.Type(), Fingerprint: ssh.FingerprintSHA256(offered),
		KnownHostsPath: "/k/known_hosts",
	}
	progress := &progress{}
	jumpCheck := progress.verify(0, func(string, net.Addr, ssh.PublicKey) error { return nil })
	nodeCheck := progress.verify(1, func(string, net.Addr, ssh.PublicKey) error { return unknown })
	remote := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 22}
	_ = jumpCheck("127.0.0.1", remote, jumpServer.Keys[0].PublicKey())
	refusal := nodeCheck("192.0.2.11:22", remote, offered)
	// The jump host rekeys after the node's refusal.
	_ = jumpCheck("127.0.0.1", remote, jumpServer.Keys[1].PublicKey())

	m := NewManager(Config{Cluster: "c", SSH: &sshsection.Section{User: "root"}, API: &fakeAPI{}})
	defer m.Close()
	reached, prompt := progress.state()
	err := m.classify(context.Background(), "pve1", p, reached, prompt, fmt.Errorf("sshroute: target \"pve1\" authenticating: %w", refusal))
	var failure *Error
	if !errors.As(err, &failure) || failure.HostKey == nil {
		t.Fatalf("classify = %v", err)
	}
	if k := failure.HostKey; k.Fingerprint != unknown.Fingerprint || k.Jump || !strings.HasPrefix(k.Hop, "pve1 ") || k.Address != unknown.Remote {
		t.Fatalf("shown %+v, offered by pve1 %s", k, unknown.Fingerprint)
	}
}
