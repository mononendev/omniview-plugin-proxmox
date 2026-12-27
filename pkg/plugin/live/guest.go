package live

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/observation"
)

// GroupPath is the control group of a running guest on its node, as
// Proxmox VE names it: qemu.slice/<vmid>.scope for a VM (QEMU and its
// helpers), lxc/<vmid> for a container (its limits and all its tasks).
func GroupPath(guestType string, vmid int) (string, error) {
	if vmid < 100 || vmid > 999_999_999 {
		return "", errors.New("live: a vmid is 100 to 999999999")
	}
	switch guestType {
	case "qemu":
		return "qemu.slice/" + strconv.Itoa(vmid) + ".scope", nil
	case "lxc":
		return "lxc/" + strconv.Itoa(vmid), nil
	}
	return "", errors.New("live: a guest is qemu or lxc")
}

// groupFields are the sections read of a guest's group.
var groupFields = []string{
	observation.ResourceGroupCPU, observation.ResourceGroupMemory, observation.ResourceGroupMemoryStat,
	observation.ResourceGroupMemoryEvents, observation.ResourceGroupSwap, observation.ResourceGroupPids,
	observation.ResourceGroupIO, observation.ResourceGroupPressure,
}

// Selection selects exactly one guest group.
func Selection(path string) *v1.ResourceGroupSelection {
	return &v1.ResourceGroupSelection{Roots: []string{path}, Depth: 0, MaxGroups: 1}
}

// ReadGroup is the read Guest uses: observation.ReadResourceGroups of one
// group with the fields live shows.
type ReadGroup func(ctx context.Context, selection *v1.ResourceGroupSelection, fields ...string) (*observation.ResourceGroupSample, error)

type guestState struct {
	mu     sync.Mutex
	last   *observation.ResourceGroupSample
	at     time.Time
	answer map[string]any
}

// Guest returns the values of a guest's control group now, or the last
// answer when it is younger than Floor. A guest that does not run has no
// group: its answer says so and holds no values, never zeros.
func Guest(ctx context.Context, memo Memo, path string, read ReadGroup, now time.Time) (map[string]any, error) {
	value, _ := memo.LoadOrStore("live/guest/"+path, &guestState{})
	state := value.(*guestState)
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.answer != nil && now.Sub(state.at) < Floor {
		return state.answer, nil
	}
	sample, err := read(ctx, Selection(path), groupFields...)
	if err != nil {
		return nil, err
	}
	var rates []observation.ResourceGroupRate
	if state.last != nil && now.Sub(state.at) <= maxGap {
		rates = observation.ResourceGroupRates(state.last, sample, max(Floor, now.Sub(state.at)))
	}
	answer := guestAnswer(sample, path, rates)
	state.last, state.at, state.answer = sample, now, answer
	return answer, nil
}

func guestAnswer(sample *observation.ResourceGroupSample, path string, rates []observation.ResourceGroupRate) map[string]any {
	out := map[string]any{"instance": sample.Instance, "time": unixTime(sample.ObservedUnixNano), "group": path}
	var group *v1.ResourceGroup
	for _, g := range sample.Groups {
		if g.GetRef().GetPath() == path || len(sample.Groups) == 1 {
			group = g
		}
	}
	if group == nil {
		out["running"] = false
		return out
	}
	out["running"] = true
	var rate *observation.ResourceGroupRate
	for i := range rates {
		if rates[i].ObjectID == group.GetRef().GetObjectId() && rates[i].Elapsed > 0 {
			rate = &rates[i]
		}
	}
	out["cpu"] = groupCPU(group.GetCpu(), rate)
	out["memory"] = groupMemory(group.GetMemory(), rate)
	if pids := group.GetPids(); ok(pids.GetCurrentStatus()) {
		tasks := map[string]any{"current": int64(pids.GetCurrent())}
		limit(tasks, "max", pids.GetMax())
		out["tasks"] = tasks
	}
	if rate != nil {
		pressure := map[string]any{}
		optional(pressure, "cpuSome", rate.CPUSomeStall)
		optional(pressure, "cpuFull", rate.CPUFullStall)
		optional(pressure, "memorySome", rate.MemorySomeStall)
		optional(pressure, "memoryFull", rate.MemoryFullStall)
		optional(pressure, "ioSome", rate.IOSomeStall)
		optional(pressure, "ioFull", rate.IOFullStall)
		out["pressure"] = pressure
	}
	out["io"] = groupIO(group.GetIo(), rate)
	return out
}

// groupCPU is CPU time used in cores, and how often the group's own limit
// throttled it.
func groupCPU(cpu *v1.ResourceGroupCPU, rate *observation.ResourceGroupRate) map[string]any {
	out := map[string]any{}
	if quota := cpu.GetMax(); ok(quota.GetStatus()) && !quota.GetUnlimited() && quota.Value != nil && cpu.GetPeriodUsec() > 0 {
		out["limitCores"] = float64(quota.GetValue()) / float64(cpu.GetPeriodUsec())
	}
	if rate != nil {
		optional(out, "usedCores", rate.CPUCores)
		optional(out, "throttledPeriods", rate.ThrottledPeriodRatio)
	}
	if ok(cpu.GetThrottlingStatus()) && cpu.NrThrottled != nil {
		out["throttledPeriodsSinceStart"] = int64(cpu.GetNrThrottled())
	}
	return out
}

// groupMemory is the group's memory with its limits, and its OOM kills.
func groupMemory(m *v1.ResourceGroupMemory, rate *observation.ResourceGroupRate) map[string]any {
	out := map[string]any{}
	if ok(m.GetCurrentStatus()) && m.CurrentBytes != nil {
		out["currentBytes"] = int64(m.GetCurrentBytes())
	}
	if ok(m.GetPeakStatus()) && m.PeakBytes != nil {
		out["peakBytes"] = int64(m.GetPeakBytes())
	}
	if ok(m.GetStatStatus()) {
		if v := m.GetStat().AnonBytes; v != nil {
			out["anonBytes"] = int64(*v)
		}
		if v := m.GetStat().FileBytes; v != nil {
			out["fileBytes"] = int64(*v)
		}
	}
	limit(out, "maxBytes", m.GetMax())
	limit(out, "highBytes", m.GetHigh())
	if ok(m.GetSwapCurrentStatus()) && m.SwapCurrentBytes != nil {
		out["swapBytes"] = int64(m.GetSwapCurrentBytes())
	}
	limit(out, "swapMaxBytes", m.GetSwapMax())
	if ok(m.GetEventsStatus()) && m.GetEvents().OomKill != nil {
		out["oomKillsSinceStart"] = int64(m.GetEvents().GetOomKill())
	}
	if rate != nil && rate.OOMKills != nil {
		out["oomKills"] = int64(*rate.OOMKills)
	}
	return out
}

// groupIO is block I/O the group's tasks submitted, per device. It leaves
// out I/O the kernel issues for them (ZFS, kernel RBD, writeback) and
// network storage, so no rows do not mean that nothing was stored.
func groupIO(io *v1.ResourceGroupIO, rate *observation.ResourceGroupRate) map[string]any {
	out := map[string]any{"available": ok(io.GetStatus())}
	if rate == nil || !ok(io.GetStatus()) {
		return out
	}
	devices := []any{}
	for _, d := range rate.IO {
		entry := map[string]any{"device": strconv.FormatUint(uint64(d.Major), 10) + ":" + strconv.FormatUint(uint64(d.Minor), 10)}
		optional(entry, "readBytesPerSecond", d.ReadBytesPerSecond)
		optional(entry, "writeBytesPerSecond", d.WriteBytesPerSecond)
		optional(entry, "readsPerSecond", d.ReadOpsPerSecond)
		optional(entry, "writesPerSecond", d.WriteOpsPerSecond)
		devices = append(devices, entry)
	}
	out["devices"] = devices
	return out
}

func ok(status v1.ResourceGroupFieldStatus) bool {
	return status == v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_OK
}

// limit sets key to the limit's value, or keyUnlimited when there is none.
func limit(out map[string]any, key string, l *v1.ResourceGroupLimit) {
	switch {
	case !ok(l.GetStatus()):
	case l.GetUnlimited():
		out[key] = "unlimited"
	case l.Value != nil:
		out[key] = int64(l.GetValue())
	}
}
