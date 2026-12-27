package proxmox

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/sshsection"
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
// file carries it, and that an invalid section refuses the file.
func TestClusterFileCarriesTheSSHSection(t *testing.T) {
	clusters, err := LoadFile(writeConfig(t, clusterWithSSH("      user: root\n      nodes:\n        pve1: {port: 2222}\n")))
	if err != nil || clusters[0].SSH == nil || clusters[0].SSH.NodePort("pve1") != 2222 {
		t.Fatalf("clusters = %+v, %v", clusters, err)
	}
	if _, err := LoadFile(writeConfig(t, clusterWithSSH("      user: root\n      identity_file: x\n"))); err == nil {
		t.Fatal("an unknown key of the section was accepted")
	}
	clusters, err = LoadFile(writeConfig(t, strings.TrimSuffix(clusterWithSSH(""), "    ssh:\n")))
	if err != nil || clusters[0].SSH != nil {
		t.Fatalf("without ssh: %+v, %v", clusters[0].SSH, err)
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
