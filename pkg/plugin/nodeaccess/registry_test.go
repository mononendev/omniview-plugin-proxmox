package nodeaccess

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/omniviewdev/systems-broker/pkg/sshaccess"
	"github.com/omniviewdev/systems-broker/pkg/sshsection"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodeaccess/nodeaccesstest"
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

// A node whose address comes from the API, which is /cluster/status or the API URL, is never reached at an address
// of this computer: an SSH server here, such as the end of a tunnel to the API, must not answer as the node. A
// refused address gets no connection, and the failure names it. An address that the person writes under ssh.nodes
// is the person's own.
func TestANodeAtAnAddressOfThisComputerIsNotDialled(t *testing.T) {
	dir := nodeaccesstest.PrivateDir(t)
	signer, key := nodeaccesstest.Key(t, dir)
	srv := nodeaccesstest.Start(t, signer.PublicKey())
	known := filepath.Join(dir, "known_hosts")
	if err := os.WriteFile(known, []byte(srv.KnownHostsLine()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		status statusOf
	}{
		{"ip in /cluster/status", statusOf{nodes: []proxmox.ClusterNode{{Name: "pve1", IP: "127.0.0.1"}}}},
		{"host of the API URL", statusOf{nodes: []proxmox.ClusterNode{{Name: "pve1", Local: 1}}, host: "127.0.0.1"}},
		{"no ip, the node name", statusOf{nodes: []proxmox.ClusterNode{{Name: "localhost"}}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, err := New("lab", &sshsection.Section{
				User: "root", Agent: new(false), IdentityFiles: []string{key}, KnownHostsFiles: []string{known},
				Nodes: map[string]sshsection.Node{"pve1": {Port: srv.Port}, "localhost": {Port: srv.Port}},
			}, c.status)
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			before := srv.Accepted()
			node := c.status.nodes[0].Name
			_, err = a.Acquire(context.Background(), node)
			var failure *sshaccess.Error
			if !errors.As(err, &failure) || failure.Class != sshaccess.ClassAddressRefused || !strings.Contains(failure.Message, "127.0.0.1") {
				t.Fatalf("got %v", err)
			}
			if srv.Accepted() != before {
				t.Fatal("this computer's own SSH server was connected to")
			}
		})
	}
	a, err := New("lab", &sshsection.Section{
		User: "root", Agent: new(false), IdentityFiles: []string{key}, KnownHostsFiles: []string{known},
		Nodes: map[string]sshsection.Node{"pve1": {Address: "127.0.0.1", Port: srv.Port}},
	}, statusOf{nodes: []proxmox.ClusterNode{{Name: "pve1", IP: "127.0.0.1"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	lease, err := a.Acquire(context.Background(), "pve1")
	if err != nil {
		t.Fatalf("the person's own address: %v", err)
	}
	lease.Release()
}
