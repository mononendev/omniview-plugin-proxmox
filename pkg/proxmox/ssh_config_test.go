package proxmox

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/ssh"
)

// publicKeyLine is a fresh host public key as in ssh_host_ed25519_key.pub.
func publicKeyLine(t *testing.T) string {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))) + " root@pve1"
}

func clusterWithSSH(ssh string) string {
	return `
clusters:
  - id: lab
    url: https://pve.lan:8006
    token_id: root@pam!omni
    token_secret: s
    ssh:
` + ssh
}

func TestSSHSectionIsOptionalAndFull(t *testing.T) {
	clusters, err := LoadFile(writeConfig(t, clusterWithSSH(`      user: root
      port: 2222
      agent: false
      identity_files: [~/.ssh/pve_ed25519]
      ssh_config: ~/.ssh/config
      known_hosts_files: [~/.config/omniview-proxmox/known_hosts]
      host_keys:
        pve1: ["`+publicKeyLine(t)+`"]
      shell: termproxy
      nodes:
        pve1: {address: 10.0.0.11, port: 22, user: admin}
        pve2: {alias: pve2-admin}
        pve3: {address: pve3.example.org, jump: [bastion.example.org:2222, "jump@10.1.1.1"]}
`)))
	if err != nil {
		t.Fatal(err)
	}
	s := clusters[0].SSH
	if s == nil || s.AgentEnabled() || s.DefaultShell() != ShellTermproxy || s.NodeUser("pve1") != "admin" || s.NodeUser("pve2") != "root" ||
		s.NodePort("pve1") != 22 || s.NodePort("pve2") != 2222 || len(s.Nodes["pve3"].Jump) != 2 {
		t.Fatalf("ssh = %+v", s)
	}
	keys, err := s.PinnedKeys("pve1")
	if err != nil || len(keys) != 1 {
		t.Fatalf("pins = %v, %v", keys, err)
	}

	clusters, err = LoadFile(writeConfig(t, clusterWithSSH("      user: root\n")))
	if err != nil || !clusters[0].SSH.AgentEnabled() || clusters[0].SSH.DefaultShell() != ShellSSH || clusters[0].SSH.NodePort("pve1") != 0 {
		t.Fatalf("defaults: %+v, %v", clusters[0].SSH, err)
	}
	clusters, err = LoadFile(writeConfig(t, strings.TrimSuffix(clusterWithSSH(""), "    ssh:\n")))
	if err != nil || clusters[0].SSH != nil {
		t.Fatalf("without ssh: %+v, %v", clusters[0].SSH, err)
	}
}

func TestSSHSectionRejectsMistakes(t *testing.T) {
	cases := map[string]string{
		"no user":               "      port: 22\n",
		"unknown key":           "      user: root\n      password: x\n",
		"unknown node key":      "      user: root\n      nodes:\n        pve1: {address: a.b, via: pve2}\n",
		"user with @":           "      user: root@pam\n",
		"unknown shell":         "      user: root\n      shell: auto\n",
		"no known hosts":        "      user: root\n      known_hosts_files: []\n",
		"alias with address":    "      user: root\n      nodes:\n        pve1: {alias: x, address: 10.0.0.1}\n",
		"alias with jump":       "      user: root\n      nodes:\n        pve1: {alias: x, jump: [j]}\n",
		"alias pattern":         "      user: root\n      nodes:\n        pve1: {alias: 'pve*'}\n",
		"bad node name":         "      user: root\n      nodes:\n        'pve 1': {address: 10.0.0.1}\n",
		"bad address":           "      user: root\n      nodes:\n        pve1: {address: 'a b'}\n",
		"five jumps":            "      user: root\n      nodes:\n        pve1: {jump: [a, b, c, d, e]}\n",
		"jump list in one":      "      user: root\n      nodes:\n        pve1: {jump: ['a,b']}\n",
		"pin not a key":         "      user: root\n      host_keys:\n        pve1: [SHA256:abc]\n",
		"pin list empty":        "      user: root\n      host_keys:\n        pve1: []\n",
		"port out of range":     "      user: root\n      port: 70000\n",
		"empty identity path":   "      user: root\n      identity_files: ['']\n",
		"node user with spaces": "      user: root\n      nodes:\n        pve1: {user: 'a b'}\n",
	}
	for name, ssh := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := LoadFile(writeConfig(t, clusterWithSSH(ssh))); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestSameAPIIgnoresTheSSHSection(t *testing.T) {
	a := Cluster{ID: "a", URL: "https://pve:8006", TokenID: "u@pam!t", TokenSecret: "s", SSH: &SSH{User: "root"}}
	b := a
	b.SSH = &SSH{User: "admin"}
	if !a.SameAPI(b) {
		t.Fatal("an ssh change replaced the API client")
	}
	b.TokenSecret = "other"
	if a.SameAPI(b) {
		t.Fatal("a token change kept the API client")
	}
}

func TestClusterStatusListsNodesAndTellsAMissingPrivilege(t *testing.T) {
	var forbidden atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api2/json/cluster/status" {
			http.NotFound(w, r)
			return
		}
		if forbidden.Load() {
			http.Error(w, "Permission check failed (/, Sys.Audit)", http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"type":"cluster","name":"lab","quorate":1},` +
			`{"type":"node","name":"pve1","ip":"10.0.0.11","local":1,"online":1,"nodeid":1},` +
			`{"type":"node","name":"pve2","ip":"10.0.0.12","local":0,"online":0,"nodeid":2}]}`))
	}))
	defer srv.Close()
	client, err := NewClient(Cluster{ID: "lab", URL: srv.URL, TokenID: "root@pam!omni", TokenSecret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := client.ClusterStatus(context.Background())
	if err != nil || len(nodes) != 2 || nodes[0] != (ClusterNode{Name: "pve1", IP: "10.0.0.11", Local: 1, Online: 1}) || nodes[1].Online != 0 {
		t.Fatalf("nodes = %+v, %v", nodes, err)
	}
	if client.APIHost() != "127.0.0.1" {
		t.Fatalf("APIHost = %q", client.APIHost())
	}
	forbidden.Store(true)
	if _, err := client.ClusterStatus(context.Background()); !IsForbidden(err) {
		t.Fatalf("err = %v, want forbidden", err)
	}
}
