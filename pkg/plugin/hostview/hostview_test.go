package hostview

import (
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestControlGroupsNameTheirGuest(t *testing.T) {
	for path, want := range map[string]Guest{
		"0::/qemu.slice/300.scope":      {"qemu", 300},
		"/qemu.slice/300.scope/vcpu0":   {"qemu", 300},
		"/lxc/201":                      {"lxc", 201},
		"0::/lxc/201/ns/system.slice/x": {"lxc", 201},
	} {
		if got, ok := GuestOfGroup(path); !ok || got != want {
			t.Errorf("%q: %v %v", path, got, ok)
		}
	}
	// The lxc monitor, a container's host-side unit, other slices and names
	// that only look alike are not a guest's.
	for _, path := range []string{
		"/lxc.monitor/201", "/system.slice/pve-container@201.service", "/qemu.slice", "/qemu.slice/300.scope.bak",
		"/qemu.slice/0300.scope", "/lxc/99", "/lxc/2010000000", "/user.slice/lxc/201", "", "0::/",
	} {
		if g, ok := GuestOfGroup(path); ok {
			t.Errorf("%q gave %v", path, g)
		}
	}
}

func TestInterfacesNameTheirGuestAndDevice(t *testing.T) {
	if g, device, ok := GuestOfInterface("tap300i1"); !ok || g != (Guest{"qemu", 300}) || device != 1 {
		t.Errorf("tap300i1: %v %d %v", g, device, ok)
	}
	if g, device, ok := GuestOfInterface("veth201i0"); !ok || g != (Guest{"lxc", 201}) || device != 0 {
		t.Errorf("veth201i0: %v %d %v", g, device, ok)
	}
	// Firewall helpers carry the same traffic: never a guest's.
	for _, name := range []string{"fwbr300i0", "fwln300i0", "fwpr300p0", "tap300", "veth201i0p", "vmbr0", "tap99i0"} {
		if _, _, ok := GuestOfInterface(name); ok {
			t.Errorf("%q is a guest's", name)
		}
	}
}

func TestVolumesNameTheirVMID(t *testing.T) {
	for _, c := range []struct {
		dm, zvol string
		want     int
	}{
		{"pve-vm--300--disk--0", "", 300},
		{"pve-vm--300--cloudinit", "", 300},
		{"", "tank/subvol-201-disk-0", 201},
		{"", "rpool/data/vm-105-disk-1", 105},
	} {
		if got, ok := VMIDOfVolume(c.dm, c.zvol); !ok || got != c.want {
			t.Errorf("%q %q: %d %v", c.dm, c.zvol, got, ok)
		}
	}
	for _, c := range [][2]string{{"pve-root", ""}, {"pve-data-tpool", ""}, {"", "tank"}, {"ceph--a-osd--block--b", ""}} {
		if _, ok := VMIDOfVolume(c[0], c[1]); ok {
			t.Errorf("%v names a vmid", c)
		}
	}
}

// A command line is shown only with the connection's opt-in, and a process
// is named by its PID with its start token.
func TestCommandLinesNeedTheOptIn(t *testing.T) {
	p := &v1.Process{Ref: &v1.ProcessRef{Pid: 42, StartToken: 7}, Name: "kvm", Cgroup: "0::/qemu.slice/300.scope",
		Arguments: []string{"/usr/bin/kvm", "-id", "300", "-secret", "pw"}}
	hidden := processRow(p, false)
	if _, ok := hidden["commandLine"]; ok || hidden["id"] != "42:7" {
		t.Fatalf("without the opt-in: %v", hidden)
	}
	if shown := processRow(p, true); shown["commandLine"] != "/usr/bin/kvm -id 300 -secret pw" {
		t.Fatalf("with the opt-in: %v", shown)
	}
	if fields := processFields(false); contains(fields, "arguments") || contains(fields, "executable") {
		t.Fatalf("arguments are read without the opt-in: %v", fields)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func TestQEMUThreadsAreSortedByName(t *testing.T) {
	for name, want := range map[string]string{"CPU 0/KVM": "vcpu", "CPU 15/KVM": "vcpu", "IO iothread0": "io", "vhost-3843": "vhost", "kvm": "other", "CPU x/KVM": "other"} {
		if got := threadKind(name); got != want {
			t.Errorf("%q: %s", name, got)
		}
	}
}

func TestASlotNamesItsShelf(t *testing.T) {
	number, label, id := uint32(4), "Slot 04", uint64(0x500a)
	s := &v1.DriveSlot{EnclosureId: "enclosure/1", SlotNumber: &number, Label: &label, DriveKey: new("wwn:5000"), Join: v1.SlotJoin_SLOT_JOIN_SAS_ADDRESS}
	vendor, product := "LSI", "SAS2X36"
	got := slotValue(s, &v1.Enclosure{Vendor: &vendor, Product: &product, LogicalIdentifier: &id})
	if got["shelf"] != "LSI SAS2X36 500a" || got["slot"] != int64(4) || got["label"] != "Slot 04" || got["evidence"] != "enclosure" {
		t.Fatalf("slot %v", got)
	}
}

// Text from the node is cleaned and bounded before a person sees it.
func TestRowsHoldCleanBoundedText(t *testing.T) {
	p := &v1.Process{Ref: &v1.ProcessRef{Pid: 1, StartToken: 1}, Name: "x\x1b[2Jy\u202e", Arguments: []string{strings.Repeat("a", 10000)}}
	row := processRow(p, true)
	if row["name"] != "x[2Jy" || len([]rune(row["commandLine"].(string))) > maxCommandLine {
		t.Fatalf("row %v", row["name"])
	}
}
