// Package hostview reads what runs on a node, through its broker, for views a
// person opens: processes with the guest that owns them, services, sockets,
// and disks and drives with their shelf and slot. It also maps what the node
// sees to Proxmox VE guests: a control group to a vmid, a tap or veth
// interface to a guest and its network device, a volume to a vmid.
//
// Every row comes from one broker read, and a process is named by its PID
// together with its start token: a guest is read from that same record's
// control group, so a reused PID never shows another process's guest.
package hostview

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodetext"
)

// Guest is a Proxmox VE guest on the node: qemu or lxc, and its vmid.
type Guest struct {
	Type string
	VMID int
}

// Value is the guest as a view shows it.
func (g Guest) Value() map[string]any {
	return map[string]any{"type": g.Type, "vmid": int64(g.VMID), "id": g.Type + "/" + strconv.Itoa(g.VMID)}
}

var (
	// qemuGroup is a VM's scope: QEMU and its helpers.
	qemuGroup = regexp.MustCompile(`^/qemu\.slice/([1-9][0-9]{2,8})\.scope(/|$)`)
	// lxcGroup is a container's group: its limits and all its tasks.
	lxcGroup = regexp.MustCompile(`^/lxc/([1-9][0-9]{2,8})(/|$)`)
	// tap and veth interfaces carry the guest and its network device.
	tapInterface  = regexp.MustCompile(`^tap([1-9][0-9]{2,8})i([0-9]+)$`)
	vethInterface = regexp.MustCompile(`^veth([1-9][0-9]{2,8})i([0-9]+)$`)
	// volumes of a guest, as LVM and ZFS name them.
	lvmVolume = regexp.MustCompile(`^[^-].*-(?:vm|base)--([1-9][0-9]{2,8})--(?:disk|cloudinit|state)`)
	zfsVolume = regexp.MustCompile(`(?:^|/)(?:vm|subvol|base)-([1-9][0-9]{2,8})-(?:disk|cloudinit|state)`)
)

// GuestOfGroup is the guest whose control group path holds a process, as
// /proc/<pid>/cgroup gives it ("0::/qemu.slice/300.scope" or the path
// alone). The host-side lxc monitor and pve-container@ units are not the
// guest's.
func GuestOfGroup(path string) (Guest, bool) {
	path = strings.TrimPrefix(path, "0::")
	if m := qemuGroup.FindStringSubmatch(path); m != nil {
		vmid, _ := strconv.Atoi(m[1])
		return Guest{Type: "qemu", VMID: vmid}, true
	}
	if m := lxcGroup.FindStringSubmatch(path); m != nil {
		vmid, _ := strconv.Atoi(m[1])
		return Guest{Type: "lxc", VMID: vmid}, true
	}
	return Guest{}, false
}

// GuestOfInterface is the guest and network device (net<n>) of a tap or
// veth interface. Firewall helpers (fwbr, fwln, fwpr) are not a guest's.
func GuestOfInterface(name string) (Guest, int, bool) {
	for _, c := range []struct {
		re  *regexp.Regexp
		typ string
	}{{tapInterface, "qemu"}, {vethInterface, "lxc"}} {
		if m := c.re.FindStringSubmatch(name); m != nil {
			vmid, _ := strconv.Atoi(m[1])
			device, _ := strconv.Atoi(m[2])
			return Guest{Type: c.typ, VMID: vmid}, device, true
		}
	}
	return Guest{}, 0, false
}

// VMIDOfVolume is the vmid a block device's LVM or ZFS name belongs to.
// The name says the vmid, not whether it is a VM or a container.
func VMIDOfVolume(dm, zvol string) (int, bool) {
	for _, c := range []struct {
		re   *regexp.Regexp
		name string
	}{{lvmVolume, dm}, {zfsVolume, zvol}} {
		if m := c.re.FindStringSubmatch(c.name); m != nil {
			vmid, _ := strconv.Atoi(m[1])
			return vmid, true
		}
	}
	return 0, false
}

// Bounds of one view, and of the node's text in it.
const (
	pageRecords    = 1000
	maxPages       = 32
	maxName        = 256
	maxText        = 1024
	maxCommandLine = 4096
)

// name and text are the node's words, cleaned and bounded.
func name(s string) string { return nodetext.Clean(s, maxName) }
func text(s string) string { return nodetext.Clean(s, maxText) }

// ErrTooMany is a view whose rows do not fit its bound.
var ErrTooMany = errors.New("hostview: the node has more rows than a view shows")

// list reads every page of a probe, with the given fields.
func list(ctx context.Context, c *client.Client, probe string, fields ...string) ([]*v1.Record, *v1.Metadata, error) {
	var records []*v1.Record
	var meta *v1.Metadata
	cursor := ""
	for range maxPages {
		batch, err := c.Call(ctx, &v1.Request{Probe: probe, Limit: pageRecords, Cursor: cursor, Fields: fields})
		if err != nil {
			return nil, nil, err
		}
		if meta == nil {
			meta = batch.GetMetadata()
		}
		records = append(records, batch.GetRecords()...)
		if cursor = batch.GetNextCursor(); cursor == "" {
			return records, meta, nil
		}
	}
	return nil, nil, ErrTooMany
}

// processFields are the process fields a view reads; arguments only when
// the person's connection lets them see command lines.
func processFields(commandLines bool) []string {
	fields := []string{"ref", "parent_pid", "name", "state", "user_id", "cpu_user_ns", "cpu_system_ns",
		"rss_bytes", "threads", "start_unix_nano", "cgroup"}
	if commandLines {
		fields = append(fields, "executable", "arguments")
	}
	return fields
}

// processKey is a process's identity: its PID and its start token.
func processKey(ref *v1.ProcessRef) string {
	return strconv.FormatUint(uint64(ref.GetPid()), 10) + ":" + strconv.FormatUint(ref.GetStartToken(), 10)
}

func processRow(p *v1.Process, commandLines bool) map[string]any {
	row := map[string]any{
		"id": processKey(p.GetRef()), "pid": int64(p.GetRef().GetPid()), "startToken": strconv.FormatUint(p.GetRef().GetStartToken(), 10),
		"parentPid": int64(p.GetParentPid()), "name": name(p.GetName()), "state": name(p.GetState()), "user": name(p.GetUserId()),
	}
	if p.RssBytes != nil {
		row["rssBytes"] = int64(p.GetRssBytes())
	}
	if p.Threads != nil {
		row["threads"] = int64(p.GetThreads())
	}
	if p.CpuUserNs != nil && p.CpuSystemNs != nil {
		row["cpuSeconds"] = float64(p.GetCpuUserNs()+p.GetCpuSystemNs()) / 1e9
	}
	if p.GetStartUnixNano() > 0 {
		row["started"] = time.Unix(0, p.GetStartUnixNano()).UTC().Format(time.RFC3339)
	}
	if cgroup := strings.TrimPrefix(p.GetCgroup(), "0::"); cgroup != "" {
		row["group"] = text(cgroup)
	}
	if guest, ok := GuestOfGroup(p.GetCgroup()); ok {
		row["guest"] = guest.Value()
	}
	if commandLines && len(p.GetArguments()) != 0 {
		row["commandLine"] = nodetext.Clean(strings.Join(p.GetArguments(), " "), maxCommandLine)
	}
	return row
}

// Processes are the node's processes, each with the guest that owns it.
func Processes(ctx context.Context, c *client.Client, commandLines bool) (map[string]any, error) {
	records, meta, err := list(ctx, c, "processes", processFields(commandLines)...)
	if err != nil {
		return nil, err
	}
	rows := []any{}
	for _, r := range records {
		if p := r.GetProcess(); p != nil {
			rows = append(rows, processRow(p, commandLines))
		}
	}
	return answer(meta, map[string]any{"processes": rows, "commandLines": commandLines}), nil
}

// Services are the node's systemd services.
func Services(ctx context.Context, c *client.Client) (map[string]any, error) {
	records, meta, err := list(ctx, c, "services")
	if err != nil {
		return nil, err
	}
	rows := []any{}
	for _, r := range records {
		s := r.GetService()
		if s == nil {
			continue
		}
		row := map[string]any{
			"name": name(s.GetName()), "description": text(s.GetDescription()), "load": name(s.GetLoadState()),
			"active": name(s.GetActiveState()), "sub": name(s.GetSubState()),
		}
		if s.GetMainPid() != 0 {
			row["mainPid"] = int64(s.GetMainPid())
		}
		if s.LastExitStatus != nil {
			row["lastExitStatus"] = int64(s.GetLastExitStatus())
		}
		rows = append(rows, row)
	}
	return answer(meta, map[string]any{"services": rows}), nil
}

// Sockets are the node's sockets in its own network namespace, each with the
// processes that own it, named and given their guest from one process read.
func Sockets(ctx context.Context, c *client.Client) (map[string]any, error) {
	records, meta, err := list(ctx, c, "network.sockets")
	if err != nil {
		return nil, err
	}
	processes, _, err := list(ctx, c, "processes", processFields(false)...)
	if err != nil {
		return nil, err
	}
	byKey := map[string]*v1.Process{}
	for _, r := range processes {
		if p := r.GetProcess(); p != nil {
			byKey[processKey(p.GetRef())] = p
		}
	}
	rows := []any{}
	for _, r := range records {
		s := r.GetSocket()
		if s == nil {
			continue
		}
		owners := []any{}
		for _, ref := range s.GetOwners() {
			owner := map[string]any{"pid": int64(ref.GetPid())}
			// The owner is named only when the process read has the same lifetime.
			if p, ok := byKey[processKey(ref)]; ok {
				owner["name"] = name(p.GetName())
				if guest, ok := GuestOfGroup(p.GetCgroup()); ok {
					owner["guest"] = guest.Value()
				}
			}
			owners = append(owners, owner)
		}
		rows = append(rows, map[string]any{
			"id": text(r.GetId()), "protocol": name(s.GetProtocol()), "family": name(s.GetFamily()),
			"local": endpoint(s.GetLocalAddress(), s.GetLocalPort()), "remote": endpoint(s.GetRemoteAddress(), s.GetRemotePort()),
			"state": name(s.GetState()), "owners": owners, "ownershipComplete": s.GetOwnershipComplete(),
		})
	}
	return answer(meta, map[string]any{"sockets": rows}), nil
}

func endpoint(address string, port uint32) string {
	if strings.Contains(address, ":") {
		address = "[" + address + "]"
	}
	return name(address) + ":" + strconv.FormatUint(uint64(port), 10)
}

// Drives are the node's block devices with their drive, its shelf and slot
// when an enclosure tells them, and the guest a volume belongs to.
func Drives(ctx context.Context, c *client.Client) (map[string]any, error) {
	topology, err := c.DriveTopology(ctx)
	if err != nil {
		return nil, err
	}
	enclosures := map[string]*v1.Enclosure{}
	for _, r := range topology.Batch.GetRecords() {
		if e := r.GetEnclosure(); e != nil {
			enclosures[r.GetId()] = e
		}
	}
	slots := map[string]*v1.DriveSlot{}
	for _, s := range topology.Slots {
		if s.GetDriveKey() != "" {
			slots[s.GetDriveKey()] = s
		}
	}
	rows := []any{}
	for _, d := range topology.Disks {
		row := map[string]any{"name": name(d.GetName()), "virtual": d.GetVirtualDevice(), "removable": d.GetRemovable()}
		if d.SizeBytes != nil {
			row["sizeBytes"] = int64(d.GetSizeBytes())
		}
		if d.ByPath != nil {
			row["path"] = text(d.GetByPath())
		}
		if d.DeviceMapperName != nil {
			row["volume"] = text(d.GetDeviceMapperName())
		}
		if d.ZvolName != nil {
			row["volume"] = text(d.GetZvolName())
		}
		if len(d.GetHolders()) != 0 {
			row["holders"] = text(strings.Join(d.GetHolders(), ", "))
		}
		if vmid, ok := VMIDOfVolume(d.GetDeviceMapperName(), d.GetZvolName()); ok {
			row["vmid"] = int64(vmid)
		}
		if drive := d.GetDrive(); drive.GetKey() != "" {
			row["drive"] = driveValue(drive)
			if slot, ok := slots[drive.GetKey()]; ok {
				row["slot"] = slotValue(slot, enclosures[slot.GetEnclosureId()])
			}
		}
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b any) int {
		return strings.Compare(a.(map[string]any)["name"].(string), b.(map[string]any)["name"].(string))
	})
	return answer(topology.Batch.GetMetadata(), map[string]any{
		"disks": rows, "enclosures": int64(len(enclosures)), "partial": topology.Partial(),
	}), nil
}

func driveValue(d *v1.DriveRef) map[string]any {
	out := map[string]any{"key": name(d.GetKey()), "transport": enumWord(d.GetTransport().String(), "DRIVE_TRANSPORT_")}
	for key, value := range map[string]*string{"serial": d.Serial, "model": d.Model, "vendor": d.Vendor, "wwn": d.Wwn} {
		if value != nil {
			out[key] = name(*value)
		}
	}
	return out
}

// slotValue is a drive's place: its shelf (enclosure) and slot, and how sure
// the broker is of the join.
func slotValue(s *v1.DriveSlot, e *v1.Enclosure) map[string]any {
	out := map[string]any{"evidence": string(client.DriveSlotEvidence(s))}
	if s.SlotNumber != nil {
		out["slot"] = int64(s.GetSlotNumber())
	}
	if s.Label != nil {
		out["label"] = name(s.GetLabel())
	}
	if e != nil {
		shelf := strings.TrimSpace(e.GetVendor() + " " + e.GetProduct())
		if e.LogicalIdentifier != nil {
			shelf = strings.TrimSpace(shelf + " " + strconv.FormatUint(e.GetLogicalIdentifier(), 16))
		}
		out["shelf"] = name(shelf)
	}
	if s.GetPredictedFailure() || s.GetFaultSensed() {
		out["fault"] = true
	}
	return out
}

// Interfaces are the node's network interfaces, each with the guest and
// network device a tap or veth interface belongs to, and its bridge.
func Interfaces(ctx context.Context, c *client.Client) ([]map[string]any, error) {
	records, _, err := list(ctx, c, "network.interfaces")
	if err != nil {
		return nil, err
	}
	names := map[uint32]string{}
	for _, r := range records {
		if i := r.GetInterface(); i != nil {
			names[i.GetIndex()] = i.GetName()
		}
	}
	var rows []map[string]any
	for _, r := range records {
		i := r.GetInterface()
		if i == nil {
			continue
		}
		row := map[string]any{"name": name(i.GetName()), "up": i.GetUp(), "rxBytes": int64(i.GetRxBytes()), "txBytes": int64(i.GetTxBytes())}
		if bridge := names[i.GetMasterIndex()]; i.GetMasterIndex() != 0 && bridge != "" {
			row["bridge"] = name(bridge)
		}
		if i.GetHardwareAddress() != "" {
			row["mac"] = name(i.GetHardwareAddress())
		}
		if guest, device, ok := GuestOfInterface(i.GetName()); ok {
			row["guest"], row["device"] = guest.Value(), "net"+strconv.Itoa(device)
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// answer adds the read's time and limits to a view's rows.
func answer(meta *v1.Metadata, out map[string]any) map[string]any {
	if meta.GetObservedUnixNano() > 0 {
		out["time"] = time.Unix(0, meta.GetObservedUnixNano()).UTC().Format(time.RFC3339Nano)
	}
	if len(meta.GetLimitations()) != 0 {
		limitations := make([]any, len(meta.GetLimitations()))
		for i, l := range meta.GetLimitations() {
			limitations[i] = text(l)
		}
		out["limitations"] = limitations
	}
	if meta.GetPartial() {
		out["partial"] = true
	}
	return out
}

func enumWord(name, prefix string) string { return strings.ToLower(strings.TrimPrefix(name, prefix)) }
