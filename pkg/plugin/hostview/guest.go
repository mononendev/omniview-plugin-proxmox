package hostview

import (
	"context"
	"maps"
	"regexp"
	"strconv"
	"strings"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

// vcpuThread is a QEMU vCPU thread as QEMU names it with debug-threads.
var vcpuThread = regexp.MustCompile(`^CPU ([0-9]+)/KVM$`)

// GuestView is what the node shows of one guest: the processes of its
// control group that q selects, ordered and cut as the node's view orders
// them, for a VM the threads of its QEMU process by kind, its network
// interfaces with their network device, and its volumes. The broker reads
// only the guest's control group, and every process is attributed by its
// own record's control group, never by a PID alone.
func GuestView(ctx context.Context, c *client.Client, guest Guest, q Query, commandLines bool) (map[string]any, error) {
	processes, err := guestProcesses(ctx, Of(c), guest, q, commandLines)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	if guest.Type == "qemu" {
		out["threads"] = qemuThreads(ctx, c, processes.qemu)
	}
	if out["interfaces"], err = guestInterfaces(ctx, Of(c), guest); err != nil {
		return nil, err
	}
	topology, err := c.DriveTopology(ctx)
	if err != nil {
		return nil, err
	}
	out["volumes"] = drives(topology, Query{Guest: Guest{VMID: guest.VMID}})["disks"]
	// The processes have the room the rest of the answer leaves.
	left, _ := answerRoom.less(out)
	return processes.value(out, left), nil
}

// guestRead is a read of a guest's processes: those q selects, and its
// QEMU processes whether q selects them or not.
type guestRead struct {
	guest        Guest
	q            Query
	commandLines bool
	top          *best[*v1.Process]
	meta         *v1.Metadata
	qemu         []*v1.Process
}

func guestProcesses(ctx context.Context, src Source, guest Guest, q Query, commandLines bool) (*guestRead, error) {
	read := &guestRead{guest: guest, q: q, commandLines: commandLines}
	q.Guest = guest
	var err error
	read.top, read.meta, err = readProcesses(ctx, src, q, commandLines, func(p *v1.Process) {
		if guest.Type == "qemu" && (p.GetName() == "kvm" || strings.HasPrefix(p.GetName(), "qemu")) && len(read.qemu) < 2 {
			read.qemu = append(read.qemu, p)
		}
	})
	if err != nil {
		return nil, err
	}
	return read, nil
}

// value adds the processes that fit in left to out.
func (r *guestRead) value(out map[string]any, left room) map[string]any {
	maps.Copy(out, r.top.value("processes", left, func(p *v1.Process) map[string]any { return processRow(p, r.commandLines) }))
	out["guest"], out["commandLines"], out["cpuWindowSeconds"] = r.guest.Value(), r.commandLines, CPUWindow.Seconds()
	return answer(r.meta, r.q, out)
}

// qemuThreads are the threads of the VM's one QEMU process, by kind. More or
// fewer than one QEMU process gives a note, never a guess.
func qemuThreads(ctx context.Context, c *client.Client, qemu []*v1.Process) map[string]any {
	switch len(qemu) {
	case 0:
		return map[string]any{"note": "The VM's group holds no QEMU process, so no threads are shown."}
	case 1:
	default:
		return map[string]any{"note": "The VM's group holds more than one QEMU process, so its threads are not shown."}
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
