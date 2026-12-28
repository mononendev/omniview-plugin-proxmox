package nodeaccess

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/nodebroker"
	"github.com/omniviewdev/systems-broker/pkg/observation"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/broker"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/hostview"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/live"
)

// localBroker runs the bundled broker on this machine with exactly the
// grants g, as a node runs it.
func localBroker(t *testing.T, g nodebroker.Grants) *client.Client {
	t.Helper()
	bundle, err := broker.Source.Load()
	if errors.Is(err, nodebroker.ErrNotBundled) {
		t.Skip("this build has no broker; run make broker")
	}
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	// The cached artifact is for uploads only; this machine runs a copy.
	binary, err := os.ReadFile(filepath.Join(bundle.Dir, bundle.Artifact.Name))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "broker")
	if err := os.WriteFile(path, binary, 0o700); err != nil {
		t.Fatal(err)
	}
	c, err := client.Local(ctx, path, &client.LocalOptions{
		AllowProcessInventory: g.ProcessInventory, AllowDriveTopology: g.DriveTopology,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// selfRef is this test process as the broker names it.
func selfRef(t *testing.T, c *client.Client) *v1.ProcessRef {
	t.Helper()
	batch, err := c.Call(context.Background(), &v1.Request{
		Probe: "processes", Operation: v1.Operation_LIST, Filter: &v1.Filter{Pid: uint32(os.Getpid())},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range batch.GetRecords() {
		if p := r.GetProcess(); p.GetRef().GetPid() == uint32(os.Getpid()) {
			return p.GetRef()
		}
	}
	t.Fatal("this process is not listed")
	return nil
}

// Every view works with exactly the grants the broker gets, and the grants
// are needed: without them the QEMU threads and the drives are refused.
func TestEveryViewWorksWithExactlyTheBrokersGrants(t *testing.T) {
	ctx := context.Background()
	c := localBroker(t, brokerGrants)
	if _, err := observation.ReadNodeHealth(ctx, c); err != nil {
		t.Fatalf("Live (node): %v", err)
	}
	path, _ := live.GroupPath("qemu", 100)
	if _, err := live.Guest(ctx, &sync.Map{}, path, func(ctx context.Context, selection *v1.ResourceGroupSelection, fields ...string) (*observation.ResourceGroupSample, error) {
		return observation.ReadResourceGroups(ctx, c, selection, fields...)
	}, time.Now()); err != nil {
		t.Fatalf("Live (guest): %v", err)
	}
	for name, read := range map[string]func() error{
		"processes": func() error { _, err := hostview.Processes(ctx, hostview.Of(c), hostview.Query{}, true); return err },
		"services":  func() error { _, err := hostview.Services(ctx, hostview.Of(c), hostview.Query{}); return err },
		"sockets":   func() error { _, err := hostview.Sockets(ctx, hostview.Of(c), hostview.Query{}); return err },
		"drives":    func() error { _, err := hostview.Drives(ctx, c, hostview.Query{}); return err },
		"guest": func() error {
			_, err := hostview.GuestView(ctx, c, hostview.Guest{Type: "qemu", VMID: 100}, hostview.Query{}, false)
			return err
		},
	} {
		if err := read(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := c.ProcessInventory(ctx, selfRef(t, c), v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_THREADS); err != nil {
		t.Fatalf("QEMU threads: %v", err)
	}
	if _, err := c.ProcessDetail(ctx, selfRef(t, c)); err == nil {
		t.Fatal("process detail is read without a grant")
	}

	bare := localBroker(t, nodebroker.Grants{})
	if _, err := bare.ProcessInventory(ctx, selfRef(t, bare), v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_THREADS); err == nil {
		t.Fatal("threads are read without the process inventory grant")
	}
	if _, err := bare.DriveTopology(ctx); err == nil {
		t.Fatal("drives are read without the drive topology grant")
	}
}
