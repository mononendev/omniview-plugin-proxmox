package hostview

import (
	"context"
	"regexp"
	"strconv"
	"strings"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

// vcpuThread is a QEMU vCPU thread as QEMU names it with debug-threads.
var vcpuThread = regexp.MustCompile(`^CPU ([0-9]+)/KVM$`)

// GuestView is what the node shows of one guest: its processes, for a VM the
// threads of its QEMU process by kind, its network interfaces with their
// network device, and its volumes. Processes come from one read and are
// attributed by their own control group, never by a PID alone.
func GuestView(ctx context.Context, c *client.Client, guest Guest, commandLines bool) (map[string]any, error) {
	records, meta, err := list(ctx, c, "processes", processFields(commandLines)...)
	if err != nil {
		return nil, err
	}
	processes := []any{}
	var qemu []*v1.Process
	for _, r := range records {
		p := r.GetProcess()
		if p == nil {
			continue
		}
		if owner, ok := GuestOfGroup(p.GetCgroup()); !ok || owner != guest {
			continue
		}
		processes = append(processes, processRow(p, commandLines))
		if guest.Type == "qemu" && (p.GetName() == "kvm" || strings.HasPrefix(p.GetName(), "qemu")) {
			qemu = append(qemu, p)
		}
	}
	out := answer(meta, map[string]any{"guest": guest.Value(), "processes": processes, "commandLines": commandLines})
	if guest.Type == "qemu" {
		out["threads"] = qemuThreads(ctx, c, qemu)
	}
	interfaces, err := Interfaces(ctx, c)
	if err != nil {
		return nil, err
	}
	nics := []any{}
	for _, row := range interfaces {
		if g, ok := row["guest"].(map[string]any); ok && g["id"] == guest.Value()["id"] {
			nics = append(nics, row)
		}
	}
	out["interfaces"] = nics
	drives, err := Drives(ctx, c)
	if err != nil {
		return nil, err
	}
	volumes := []any{}
	for _, row := range drives["disks"].([]any) {
		if disk := row.(map[string]any); disk["vmid"] == int64(guest.VMID) {
			volumes = append(volumes, disk)
		}
	}
	out["volumes"] = volumes
	return out, nil
}

// qemuThreads are the threads of the VM's one QEMU process, by kind. More or
// fewer than one QEMU process gives a note, never a guess.
func qemuThreads(ctx context.Context, c *client.Client, qemu []*v1.Process) map[string]any {
	if len(qemu) != 1 {
		return map[string]any{"note": "The VM's group holds " + strconv.Itoa(len(qemu)) + " QEMU processes, so its threads are not shown."}
	}
	batch, err := c.ProcessInventory(ctx, qemu[0].GetRef(), v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_THREADS)
	if err != nil {
		return map[string]any{"note": "The threads of the QEMU process could not be read."}
	}
	inventory := batch.GetProcessInventory()
	threads := []any{}
	counts := map[string]int64{}
	for _, t := range inventory.GetThreads() {
		threadName := name(t.GetName())
		kind := threadKind(threadName)
		counts[kind]++
		row := map[string]any{"tid": int64(t.GetThreadId()), "name": threadName, "kind": kind}
		if m := vcpuThread.FindStringSubmatch(threadName); m != nil {
			n, _ := strconv.Atoi(m[1])
			row["vcpu"] = int64(n)
		}
		if t.CpuUserNs != nil && t.CpuSystemNs != nil {
			row["cpuSeconds"] = float64(t.GetCpuUserNs()+t.GetCpuSystemNs()) / 1e9
		}
		if t.State != nil {
			row["state"] = name(t.GetState())
		}
		threads = append(threads, row)
	}
	out := map[string]any{"pid": int64(qemu[0].GetRef().GetPid()), "threads": threads, "truncated": inventory.GetTruncated()}
	byKind := map[string]any{}
	for kind, n := range counts {
		byKind[kind] = n
	}
	out["byKind"] = byKind
	return out
}

// threadKind sorts QEMU threads by their names: vcpu, io (iothreads), vhost
// (kernel vhost workers named for QEMU) and other.
func threadKind(name string) string {
	switch {
	case vcpuThread.MatchString(name):
		return "vcpu"
	case strings.HasPrefix(name, "IO "):
		return "io"
	case strings.HasPrefix(name, "vhost-"):
		return "vhost"
	default:
		return "other"
	}
}
