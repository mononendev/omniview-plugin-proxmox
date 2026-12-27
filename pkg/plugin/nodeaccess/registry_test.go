package nodeaccess

import (
	"context"
	"testing"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

type noStatus struct{}

func (noStatus) ClusterStatus(context.Context) ([]proxmox.ClusterNode, error) { return nil, nil }
func (noStatus) APIHost() string                                              { return "" }

func mustNew(t *testing.T) *Access {
	t.Helper()
	a, err := New("c", nil, noStatus{})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestRegistry(t *testing.T) {
	a, b := mustNew(t), mustNew(t)
	Register("reg", a)
	Register("reg", b)   // a restart: the older access closes
	Unregister("reg", a) // the old generation's stop leaves the new one
	if got, ok := Lookup("reg"); !ok || got != b {
		t.Fatal("old stop removed the new access")
	}
	Unregister("reg", b)
	if _, ok := Lookup("reg"); ok {
		t.Fatal("stop left the access")
	}
	c := mustNew(t)
	Register("reg2", c)
	CloseAll()
	if _, ok := Lookup("reg2"); ok {
		t.Fatal("CloseAll left an access")
	}
}

func TestResolverReadsTheClusterStatus(t *testing.T) {
	r := resolver{api: statusOf{nodes: []proxmox.ClusterNode{{Name: "pve1", IP: "10.0.0.1"}, {Name: "pve2", Local: 1}, {Name: "pve3"}}, host: "pve.example"}}
	dir, err := r.Directory(context.Background())
	if err != nil || !dir.Complete || dir.Nodes["pve1"].Host != "10.0.0.1" || dir.Nodes["pve2"].Host != "pve.example" ||
		dir.Nodes["pve3"].Host != "" || dir.Nodes["pve3"].Note == "" {
		t.Fatalf("directory %+v, %v", dir, err)
	}
	forbidden := resolver{api: statusOf{err: &proxmox.APIError{StatusCode: 403}}}
	if dir, err := forbidden.Directory(context.Background()); err != nil || dir.Complete || dir.Note == "" {
		t.Fatalf("forbidden: %+v, %v", dir, err)
	}
}

type statusOf struct {
	nodes []proxmox.ClusterNode
	host  string
	err   error
}

func (s statusOf) ClusterStatus(context.Context) ([]proxmox.ClusterNode, error) {
	return s.nodes, s.err
}
func (s statusOf) APIHost() string { return s.host }
