package proxmox

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/omniviewdev/systems-broker/pkg/sshsection"
)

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

// The section's own examples are tested in sshsection; here, that a cluster
// file carries it, and that an invalid or empty section is that cluster's
// error alone, with the line of the bad key.
func TestClusterFileCarriesTheSSHSection(t *testing.T) {
	clusters, err := LoadFile(writeConfig(t, clusterWithSSH("      user: root\n      nodes:\n        pve1: {port: 2222}\n")))
	if err != nil || clusters[0].SSH == nil || clusters[0].SSH.NodePort("pve1") != 2222 || clusters[0].SSHInvalid != "" {
		t.Fatalf("clusters = %+v, %v", clusters, err)
	}
	clusters, err = LoadFile(writeConfig(t, strings.TrimSuffix(clusterWithSSH(""), "    ssh:\n")))
	if err != nil || clusters[0].SSH != nil || clusters[0].SSHInvalid != "" {
		t.Fatalf("without ssh: %+v, %v", clusters[0].SSH, err)
	}
}

// keep_broker is a key of the broker section, read by the shared section: a bool, false unless it is set, and a
// value that is no bool is refused with its line, so that nothing is left on a node by a misspelled value.
func TestKeepBrokerIsReadFromTheBrokerSection(t *testing.T) {
	for _, c := range []struct {
		broker string
		keep   bool
	}{
		{"      broker: {enabled: true}\n", false},
		{"      broker: {enabled: true, keep_broker: true}\n", true},
		{"      broker: {enabled: true, keep_broker: false}\n", false},
	} {
		clusters, err := LoadFile(writeConfig(t, clusterWithSSH("      user: root\n"+c.broker)))
		if err != nil || clusters[0].SSH == nil || clusters[0].SSHInvalid != "" || clusters[0].SSH.Broker.KeepBroker != c.keep {
			t.Fatalf("%q: %+v, %v, %q", c.broker, clusters[0].SSH, err, clusters[0].SSHInvalid)
		}
	}
	clusters, err := LoadFile(writeConfig(t, clusterWithSSH("      user: root\n      broker: {enabled: true, keep_broker: \"yes\"}\n")))
	if err != nil || !strings.Contains(clusters[0].SSHInvalid, "line 9: ssh.broker.keep_broker must be true or false") {
		t.Fatalf("%q, %v", clusters[0].SSHInvalid, err)
	}
}

func TestAnInvalidSSHSectionIsItsClustersErrorAlone(t *testing.T) {
	other := `
  - id: other
    url: https://pve2.lan:8006
    token_id: root@pam!omni
    token_secret: s
`
	for _, c := range []struct{ section, want string }{
		{"      user: root\n      identity_file: x\n", "line 9: ssh.identity_file is not a key"},
		{"", "line 7: ssh has no value"},
	} {
		clusters, err := LoadFile(writeConfig(t, clusterWithSSH(c.section)+other))
		if err != nil || len(clusters) != 2 {
			t.Fatalf("%q: %v, %v", c.section, clusters, err)
		}
		if clusters[0].SSH != nil || !strings.Contains(clusters[0].SSHInvalid, c.want) || clusters[1].SSHInvalid != "" {
			t.Errorf("%q: lab %q, other %q", c.section, clusters[0].SSHInvalid, clusters[1].SSHInvalid)
		}
	}
	if _, err := LoadFile(writeConfig(t, clusterWithSSH("      user: root\n")+"    tls: x\n")); err == nil {
		t.Fatal("an unknown key of a cluster was accepted")
	}
}

func TestSameAPIIgnoresTheSSHSection(t *testing.T) {
	a := Cluster{ID: "a", URL: "https://pve:8006", TokenID: "u@pam!t", TokenSecret: "s", SSH: &sshsection.Section{User: "root"}}
	b := a
	b.SSH = &sshsection.Section{User: "admin"}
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

// A cluster whose ssh section is a YAML alias of another's gets the same
// strict check: a typo there is that cluster's error too.
func TestAnAliasedSSHSectionIsCheckedStrictly(t *testing.T) {
	clusters, err := LoadFile(writeConfig(t, `
clusters:
  - id: a
    url: https://pve.lan:8006
    token_id: root@pam!omni
    token_secret: s
    ssh: &s
      user: root
      nodes:
        pve1: {adress: 192.0.2.1}
  - id: b
    url: https://pve2.lan:8006
    token_id: root@pam!omni
    token_secret: s
    ssh: *s
`))
	if err != nil || len(clusters) != 2 {
		t.Fatalf("%v, %v", clusters, err)
	}
	for _, c := range clusters {
		if c.SSH != nil || !strings.Contains(c.SSHInvalid, "adress is not a key") {
			t.Errorf("%s: %q", c.ID, c.SSHInvalid)
		}
	}
}
