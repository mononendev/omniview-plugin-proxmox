package proxmox

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestGuestDetailsReadVolumesAndIncarnationFromConfigs(t *testing.T) {
	qemu100 := `{"scsi0":"local-lvm:vm-100-disk-0,iothread=1,size=32G","efidisk0":"local-lvm:vm-100-disk-1,size=4M",` +
		`"ide2":"local:iso/debian.iso,media=cdrom","ide0":"none,media=cdrom","unused0":"nfs:100/vm-100-disk-2.qcow2",` +
		`"scsi1":"/dev/disk/by-id/ata-DISK,size=1T","net0":"virtio=BC:24:11:00:00:01,bridge=vmbr0",` +
		`"smbios1":"manufacturer=QUNNRQ==,base64=1,uuid=9FEB3465-0000-4000-8000-000000000100",` +
		`"description":"backup:weekly","cores":4}`
	configs := map[string]string{
		"/api2/json/nodes/pve1/qemu/100/config": qemu100,
		"/api2/json/nodes/pve2/qemu/100/config": qemu100,
		"/api2/json/nodes/pve2/lxc/200/config": `{"rootfs":"local-zfs:subvol-200-disk-0,size=8G",` +
			`"mp0":"/mnt/host,mp=/data","mp1":"tank:subvol-200-disk-1,mp=/srv,size=100G"}`,
	}
	var (
		mu       sync.Mutex
		requests []string
		failing  = map[string]bool{"/api2/json/nodes/pve1/qemu/101/config": true}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, r.URL.Path)
		body, ok := configs[r.URL.Path]
		if !ok || failing[r.URL.Path] {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"data":` + body + `}`))
	}))
	defer srv.Close()
	client, err := NewClient(Cluster{ID: "c", URL: srv.URL, TokenID: "root@pam!t", TokenSecret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	takeRequests := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := requests
		requests = nil
		return out
	}

	guests := []Guest{{ID: "qemu/100", Node: "pve1"}, {ID: "qemu/101", Node: "pve1"}, {ID: "lxc/200", Node: "pve2"}}
	want := map[string]GuestDetail{
		// Disks, EFI vars, ISO and unused disks; not the empty drive,
		// passed-through device, NIC or a description that looks like a volume.
		"qemu/100": {Storage: []string{"local", "local-lvm", "nfs"}, Incarnation: "9feb3465-0000-4000-8000-000000000100"},
		// Bind mounts have no storage. qemu/101's config cannot be read.
		"lxc/200": {Storage: []string{"local-zfs", "tank"}, Incarnation: "lxc/200"},
	}
	if got := client.GuestDetails(ctx, guests); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	takeRequests()

	// Within the TTL only the guest without a result is read again.
	client.GuestDetails(ctx, guests)
	if got := takeRequests(); !reflect.DeepEqual(got, []string{"/api2/json/nodes/pve1/qemu/101/config"}) {
		t.Fatalf("cached read requested %q", got)
	}

	// A migrated guest is read from its new node at once.
	guests[0].Node = "pve2"
	if got := client.GuestDetails(ctx, guests); !reflect.DeepEqual(got, want) {
		t.Fatalf("after migration got %v, want %v", got, want)
	}
	if got := takeRequests(); !reflect.DeepEqual(got, []string{"/api2/json/nodes/pve1/qemu/101/config", "/api2/json/nodes/pve2/qemu/100/config"}) &&
		!reflect.DeepEqual(got, []string{"/api2/json/nodes/pve2/qemu/100/config", "/api2/json/nodes/pve1/qemu/101/config"}) {
		t.Fatalf("after migration requested %q", got)
	}

	// After the TTL a failed read keeps the previous result.
	for id, cached := range client.storage.guests {
		cached.readAt = time.Now().Add(-guestConfigTTL)
		client.storage.guests[id] = cached
	}
	mu.Lock()
	failing["/api2/json/nodes/pve2/qemu/100/config"] = true
	mu.Unlock()
	if got := client.GuestDetails(ctx, guests); !reflect.DeepEqual(got, want) {
		t.Fatalf("after failed refresh got %v, want %v", got, want)
	}
}

// A guest recreated under the same ID within the cache's lifetime is refused
// by VerifyGuest, and the next list then has the new guest.
func TestVerifyGuestRefusesAndExpiresAReplacedGuest(t *testing.T) {
	uuid := "aaaa"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"smbios1":"uuid=` + uuid + `"}}`))
	}))
	defer srv.Close()
	client, err := NewClient(Cluster{ID: "c", URL: srv.URL, TokenID: "root@pam!t", TokenSecret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	guests := []Guest{{ID: "qemu/100", Node: "pve1"}}
	g := GuestRef{ID: "qemu/100", Node: "pve1"}
	listed := func() string { return client.GuestDetails(ctx, guests)["qemu/100"].Incarnation }

	if got := listed(); got != "aaaa" {
		t.Fatalf("listed %q", got)
	}
	if err := client.VerifyGuest(ctx, g, "aaaa"); err != nil {
		t.Fatal(err)
	}
	uuid = "bbbb"
	var replaced *GuestReplacedError
	if err := client.VerifyGuest(ctx, g, "aaaa"); !errors.As(err, &replaced) || replaced.ID != "qemu/100" {
		t.Fatalf("a replaced guest: %v", err)
	}
	if got := listed(); got != "bbbb" {
		t.Fatalf("listed %q after the refusal, want the new guest", got)
	}
}

// A list that waits for a slow config neither delays the refusal of a write
// to a replaced guest nor caches what it read before it.
func TestVerifyGuestDoesNotWaitForAList(t *testing.T) {
	var mu sync.Mutex
	uuid := "aaaa"
	setUUID := func(s string) { mu.Lock(); defer mu.Unlock(); uuid = s }
	slow, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api2/json/nodes/pve1/qemu/101/config" {
			close(slow)
			<-release
		}
		mu.Lock()
		defer mu.Unlock()
		_, _ = w.Write([]byte(`{"data":{"smbios1":"uuid=` + uuid + `"}}`))
	}))
	defer srv.Close()
	client, err := NewClient(Cluster{ID: "c", URL: srv.URL, TokenID: "root@pam!t", TokenSecret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	client.GuestDetails(ctx, []Guest{{ID: "qemu/100", Node: "pve1"}})

	listed := make(chan struct{})
	go func() {
		defer close(listed)
		client.GuestDetails(ctx, []Guest{{ID: "qemu/100", Node: "pve1"}, {ID: "qemu/101", Node: "pve1"}})
	}()
	<-slow
	setUUID("bbbb")
	refused := make(chan error, 1)
	go func() { refused <- client.VerifyGuest(ctx, GuestRef{ID: "qemu/100", Node: "pve1"}, "aaaa") }()
	var replaced *GuestReplacedError
	select {
	case err := <-refused:
		if !errors.As(err, &replaced) {
			t.Errorf("a replaced guest: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the refusal waits for the list")
	}
	close(release)
	<-listed
	if got := client.GuestDetails(ctx, []Guest{{ID: "qemu/100", Node: "pve1"}})["qemu/100"].Incarnation; got != "bbbb" {
		t.Fatalf("listed %q after the refusal, want the new guest", got)
	}
}
