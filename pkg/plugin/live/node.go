// Package live reads what a node's broker measures now, for the page a person
// has open: a node's CPU, memory, pressure, disks, network, sensors and clock,
// and a guest's resource group. Every answer carries the node's own time of
// measurement. These values are a series of their own: they are never joined
// with the API's RRD history, and a rate is given only between two samples of
// one broker run, never across a restart.
package live

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/observation"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodetext"
)

// Floor is the shortest interval between two reads of one node or guest: a
// request sooner gets the last answer again.
const Floor = 2 * time.Second

// maxGap is the longest interval between two samples that still gives rates.
const maxGap = 30 * time.Second

// Memo is where a reader keeps its state for one broker run.
type Memo interface {
	LoadOrStore(key, value any) (any, bool)
}

// nodeState is the last node sample of a broker run, and its answer.
type nodeState struct {
	mu     sync.Mutex
	last   *observation.NodeHealthSample
	at     time.Time
	answer map[string]any
}

// Node returns the node's values now, or the answer of the last read when it
// is younger than Floor. Reads of one node are serialized: concurrent pages
// share one read.
func Node(ctx context.Context, memo Memo, read func(context.Context) (*observation.NodeHealthSample, error), now time.Time) (map[string]any, error) {
	value, _ := memo.LoadOrStore("live/node", &nodeState{})
	state := value.(*nodeState)
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.answer != nil && now.Sub(state.at) < Floor {
		return state.answer, nil
	}
	sample, err := read(ctx)
	if err != nil {
		return nil, err
	}
	previous := state.last
	if previous != nil && now.Sub(state.at) > maxGap {
		previous = nil
	}
	answer := nodeAnswer(previous, sample)
	state.last, state.at, state.answer = sample, now, answer
	return answer, nil
}

// nodeAnswer projects a sample, with rates against previous when both come
// from one broker run.
func nodeAnswer(previous, current *observation.NodeHealthSample) map[string]any {
	out := map[string]any{"instance": current.Instance}
	if previous != nil && previous.Instance != current.Instance {
		previous = nil
	}
	var rates observation.NodeHealthRates
	if previous != nil {
		rates = observation.NodeHealthDelta(previous, current)
	}
	if host := current.Host.HostRecord(); host != nil {
		out["time"] = unixTime(current.Host.ObservedUnixNano)
		var old *v1.Host
		if previous != nil && previous.Host != nil && previous.Host.BootID == current.Host.BootID {
			old = previous.Host.HostRecord()
		}
		out["cpu"] = cpuValues(old, host)
		out["memory"] = memoryValues(host, arcOf(current.ZFS), rates)
		out["pressure"] = pressureValues(host, rates)
		if clock := host.GetClock(); clock != nil {
			out["clock"] = map[string]any{
				"synchronized": clock.GetSynchronized(), "state": enumWord(clock.GetState().String(), "CLOCK_STATE_"),
				"offsetSeconds": float64(clock.GetOffsetNs()) / 1e9, "maxErrorSeconds": float64(clock.GetMaximumErrorNs()) / 1e9,
			}
		}
	}
	if current.Disks != nil {
		out["disks"] = diskValues(cutOf(previous, func(s *observation.NodeHealthSample) *observation.ProbeCut { return s.Disks }), current.Disks, rates)
	}
	if current.Interfaces != nil {
		out["network"] = networkValues(cutOf(previous, func(s *observation.NodeHealthSample) *observation.ProbeCut { return s.Interfaces }), current.Interfaces, rates)
	}
	if current.Sensors != nil {
		out["sensors"] = sensorValues(current.Sensors)
	}
	if arc := arcOf(current.ZFS); arc != nil && rates.ZfsArcHitRatio != nil {
		if memory, ok := out["memory"].(map[string]any); ok {
			if cache, ok := memory["zfsCache"].(map[string]any); ok {
				cache["hitRatio"] = *rates.ZfsArcHitRatio
			}
		}
	}
	if len(current.Unavailable) != 0 {
		unavailable := make(map[string]any, len(current.Unavailable))
		for probe, err := range current.Unavailable {
			unavailable[probe] = unavailableWords(err)
		}
		out["unavailable"] = unavailable
	}
	return out
}

func cutOf(s *observation.NodeHealthSample, pick func(*observation.NodeHealthSample) *observation.ProbeCut) *observation.ProbeCut {
	if s == nil {
		return nil
	}
	return pick(s)
}

func unixTime(ns int64) string { return time.Unix(0, ns).UTC().Format(time.RFC3339Nano) }

// cpuValues is the share of CPU time that ran work between two host reads:
// user, nice, system, IRQ and soft IRQ, of all time including idle, I/O
// wait and steal. Without a previous read of the same boot it is absent.
func cpuValues(previous, current *v1.Host) map[string]any {
	out := map[string]any{"logicalCPUs": int64(current.GetLogicalCpus())}
	for key, value := range map[string]*float64{"load1": current.Load1, "load5": current.Load5, "load15": current.Load15} {
		if value != nil {
			out[key] = *value
		}
	}
	if previous == nil || current.GetMonotonicNs() <= previous.GetMonotonicNs() ||
		current.GetLogicalCpus() != previous.GetLogicalCpus() {
		return out
	}
	before, after := totalCPU(previous), totalCPU(current)
	var total, busy, iowait, steal float64
	for i := range after {
		if after[i] < before[i] {
			return out
		}
		d := float64(after[i] - before[i])
		total += d
		switch i {
		case cpuIdle:
		case cpuIOWait:
			iowait += d
		case cpuSteal:
			steal += d
		default:
			busy += d
		}
	}
	if total > 0 {
		out["used"], out["ioWait"], out["steal"] = busy/total, iowait/total, steal/total
	}
	return out
}

const (
	cpuIdle   = 3
	cpuIOWait = 4
	cpuSteal  = 7
)

// totalCPU sums the counters of all CPUs, or takes the aggregate row.
func totalCPU(h *v1.Host) [8]uint64 {
	var sum [8]uint64
	for _, c := range h.GetCpus() {
		row := [8]uint64{c.GetUserNs(), c.GetNiceNs(), c.GetSystemNs(), c.GetIdleNs(), c.GetIowaitNs(), c.GetIrqNs(), c.GetSoftirqNs(), c.GetStealNs()}
		if c.GetIndex() == math.MaxUint32 {
			return row
		}
		for i := range sum {
			sum[i] += row[i]
		}
	}
	return sum
}

// memoryValues shows the ZFS cache apart: MemAvailable does not count the
// part of it the kernel can take back.
func memoryValues(h *v1.Host, arc *v1.ZfsArc, rates observation.NodeHealthRates) map[string]any {
	out := map[string]any{
		"totalBytes": int64(h.GetMemoryTotalBytes()), "availableBytes": int64(h.GetMemoryAvailableBytes()),
		"swapTotalBytes": int64(h.GetSwapTotalBytes()), "swapUsedBytes": int64(h.GetSwapTotalBytes() - min(h.GetSwapFreeBytes(), h.GetSwapTotalBytes())),
	}
	if detail := h.GetMemoryDetail(); detail != nil && detail.CachedBytes != nil {
		out["pageCacheBytes"] = int64(detail.GetCachedBytes())
	}
	if arc != nil && arc.SizeBytes != nil {
		cache := map[string]any{"sizeBytes": int64(arc.GetSizeBytes())}
		if reclaimable := observation.ZfsArcReclaimableBytes(arc, h); reclaimable != nil {
			cache["reclaimableBytes"] = int64(*reclaimable)
		}
		if available := observation.AvailableMemoryWithZfsArcBytes(h, arc); available != nil {
			out["availableWithZfsCacheBytes"] = int64(*available)
		}
		out["zfsCache"] = cache
	}
	optional(out, "swapInBytesPerSecond", rates.SwapInBytesPerSecond)
	optional(out, "swapOutBytesPerSecond", rates.SwapOutBytesPerSecond)
	if rates.OOMKills != nil {
		out["oomKills"] = int64(*rates.OOMKills)
	}
	return out
}

// pressureValues are the shares of wall time in which tasks stalled, from
// the cumulative PSI totals between two reads; the kernel's own 10 s averages
// are given beside them.
func pressureValues(h *v1.Host, rates observation.NodeHealthRates) map[string]any {
	out := map[string]any{}
	optional(out, "cpuSome", rates.CPUSomeStall)
	optional(out, "memorySome", rates.MemorySomeStall)
	optional(out, "memoryFull", rates.MemoryFullStall)
	optional(out, "ioSome", rates.IOSomeStall)
	optional(out, "ioFull", rates.IOFullStall)
	avg10 := map[string]any{}
	for key, p := range map[string]*v1.Pressure{"cpu": h.GetCpuPressure(), "memory": h.GetMemoryPressure(), "io": h.GetIoPressure()} {
		if p.GetSome() != nil {
			avg10[key+"Some"] = p.GetSome().GetAvg10() / 100
		}
		if p.GetFull() != nil && key != "cpu" {
			avg10[key+"Full"] = p.GetFull().GetAvg10() / 100
		}
	}
	out["avg10"] = avg10
	return out
}

// diskValues are each disk's throughput, operations, average latency per
// completed request, and busy share, between two disk reads.
func diskValues(previous, current *observation.ProbeCut, rates observation.NodeHealthRates) []any {
	seconds := interval(previous, current)
	old := map[string]*v1.Disk{}
	if seconds > 0 {
		for _, r := range previous.Records {
			if d := r.GetDisk(); d != nil {
				old[d.GetName()] = d
			}
		}
	}
	queue := map[string]*float64{}
	for _, d := range rates.Disks {
		queue[d.Name] = d.QueueDepth
	}
	out := []any{}
	for _, r := range current.Records {
		d := r.GetDisk()
		if d == nil {
			continue
		}
		entry := map[string]any{"name": nodetext.Clean(d.GetName(), maxName)}
		if was := old[d.GetName()]; was != nil && was.GetMajor() == d.GetMajor() && was.GetMinor() == d.GetMinor() {
			counter(entry, "readBytesPerSecond", was.GetReadBytes(), d.GetReadBytes(), seconds)
			counter(entry, "writeBytesPerSecond", was.GetWriteBytes(), d.GetWriteBytes(), seconds)
			counter(entry, "readsPerSecond", was.GetReads(), d.GetReads(), seconds)
			counter(entry, "writesPerSecond", was.GetWrites(), d.GetWrites(), seconds)
			latency(entry, "readLatencySeconds", was.ReadTimeNs, d.ReadTimeNs, was.GetReads(), d.GetReads())
			latency(entry, "writeLatencySeconds", was.WriteTimeNs, d.WriteTimeNs, was.GetWrites(), d.GetWrites())
			if d.GetIoTimeMs() >= was.GetIoTimeMs() {
				entry["busy"] = min(1, float64(d.GetIoTimeMs()-was.GetIoTimeMs())/1e3/seconds)
			}
			optional(entry, "queueDepth", queue[d.GetName()])
		}
		out = append(out, entry)
	}
	return out
}

// networkValues are each interface's throughput and its errors and drops in
// the interval, between two interface reads. The loopback is left out.
func networkValues(previous, current *observation.ProbeCut, rates observation.NodeHealthRates) []any {
	seconds := interval(previous, current)
	type key struct {
		ns    string
		index uint32
		name  string
	}
	old := map[key]*v1.Interface{}
	if seconds > 0 {
		for _, r := range previous.Records {
			if i := r.GetInterface(); i != nil {
				old[key{i.GetNamespace(), i.GetIndex(), i.GetName()}] = i
			}
		}
	}
	links := map[key]observation.LinkHealthRate{}
	for _, l := range rates.Interfaces {
		links[key{l.Namespace, l.Index, l.Name}] = l
	}
	out := []any{}
	for _, r := range current.Records {
		i := r.GetInterface()
		if i == nil || i.GetName() == "lo" {
			continue
		}
		k := key{i.GetNamespace(), i.GetIndex(), i.GetName()}
		entry := map[string]any{"name": nodetext.Clean(i.GetName(), maxName), "up": i.GetUp()}
		if i.LinkSpeedBitsPerSecond != nil {
			entry["speedBitsPerSecond"] = int64(i.GetLinkSpeedBitsPerSecond())
		}
		if was := old[k]; was != nil && i.GetCountersAvailable() == was.GetCountersAvailable() {
			counter(entry, "rxBytesPerSecond", was.GetRxBytes(), i.GetRxBytes(), seconds)
			counter(entry, "txBytesPerSecond", was.GetTxBytes(), i.GetTxBytes(), seconds)
			events(entry, "rxErrors", was.RxErrors, i.RxErrors)
			events(entry, "txErrors", was.TxErrors, i.TxErrors)
			events(entry, "rxDrops", was.RxDrops, i.RxDrops)
			events(entry, "txDrops", was.TxDrops, i.TxDrops)
		}
		if l, ok := links[k]; ok {
			if l.RxCRCErrors != nil {
				entry["crcErrors"] = int64(*l.RxCRCErrors)
			}
			if l.CarrierChanges != nil {
				entry["carrierChanges"] = int64(*l.CarrierChanges)
			}
		}
		out = append(out, entry)
	}
	return out
}

// sensorValues are the readings of the node's hardware monitors.
// maxName bounds a name from the node: a disk, an interface, a sensor.
const maxName = 128

// unavailableWords says why a probe gave no values, in the plugin's words:
// the node's own text stays out of the view.
func unavailableWords(err error) string {
	if remote, ok := errors.AsType[*client.Error](err); ok {
		switch remote.Code {
		case v1.Code_UNSUPPORTED:
			return "not supported on this node"
		case v1.Code_PERMISSION_DENIED:
			return "not permitted to the broker's account"
		}
	}
	return "could not be read"
}

func sensorValues(cut *observation.ProbeCut) []any {
	out := []any{}
	for _, r := range cut.Records {
		s := r.GetSensor()
		if s == nil || s.Value == nil {
			continue
		}
		entry := map[string]any{"chip": nodetext.Clean(s.GetChip(), maxName), "kind": enumWord(s.GetKind().String(), "SENSOR_KIND_"), "value": s.GetValue()}
		if s.Label != nil {
			entry["label"] = nodetext.Clean(s.GetLabel(), maxName)
		}
		if s.Critical != nil {
			entry["critical"] = s.GetCritical()
		}
		if s.Maximum != nil {
			entry["maximum"] = s.GetMaximum()
		}
		// Only what the chip says: no flag at all is no value, not "no".
		flags := []*bool{s.Alarm, s.CriticalAlarm, s.CriticalLowAlarm, s.MaximumAlarm, s.MinimumAlarm, s.Fault}
		for _, flag := range flags {
			if flag != nil {
				entry["alarm"] = slices.ContainsFunc(flags, func(f *bool) bool { return f != nil && *f })
				break
			}
		}
		out = append(out, entry)
	}
	return out
}

// interval is the time between two cuts of one host and boot, in seconds,
// from the midpoints of their collection windows; zero when they cannot be
// compared or the windows are too wide against it.
func interval(previous, current *observation.ProbeCut) float64 {
	if previous == nil || current == nil || previous.HostID != current.HostID || previous.BootID != current.BootID ||
		previous.CaptureStartNs == 0 || current.CaptureStartNs == 0 {
		return 0
	}
	a := previous.CaptureStartNs/2 + previous.CaptureEndNs/2
	b := current.CaptureStartNs/2 + current.CaptureEndNs/2
	if b <= a {
		return 0
	}
	elapsed := float64(b - a)
	spread := float64(previous.CaptureEndNs-previous.CaptureStartNs+current.CaptureEndNs-current.CaptureStartNs) / 2
	if spread*10 > elapsed || elapsed > float64(maxGap) {
		return 0
	}
	return elapsed / 1e9
}

func counter(out map[string]any, key string, before, after uint64, seconds float64) {
	if after >= before && seconds > 0 {
		out[key] = float64(after-before) / seconds
	}
}

func events(out map[string]any, key string, before, after *uint64) {
	if before != nil && after != nil && *after >= *before {
		out[key] = int64(*after - *before)
	}
}

func latency(out map[string]any, key string, beforeNs, afterNs *uint64, beforeCount, afterCount uint64) {
	if beforeNs == nil || afterNs == nil || *afterNs < *beforeNs || afterCount <= beforeCount {
		return
	}
	out[key] = float64(*afterNs-*beforeNs) / 1e9 / float64(afterCount-beforeCount)
}

func optional(out map[string]any, key string, value *float64) {
	if value != nil && !math.IsNaN(*value) && !math.IsInf(*value, 0) {
		out[key] = *value
	}
}

func arcOf(cut *observation.ProbeCut) *v1.ZfsArc {
	if cut == nil {
		return nil
	}
	for _, r := range cut.Records {
		if arc := r.GetZfsArc(); arc != nil {
			return arc
		}
	}
	return nil
}

// enumWord turns SENSOR_KIND_TEMPERATURE into temperature.
func enumWord(name, prefix string) string {
	return strings.ToLower(strings.TrimPrefix(name, prefix))
}
