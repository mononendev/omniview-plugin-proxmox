package live

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/observation"
)

// sample is a node health sample of broker instance at second s, with every
// counter grown by s times step.
func sample(instance string, s uint64, step uint64) *observation.NodeHealthSample {
	window := func() (uint64, uint64) { return s * 1e9, s*1e9 + 1e6 }
	start, end := window()
	cut := func(records ...*v1.Record) *observation.ProbeCut {
		return &observation.ProbeCut{HostID: "h", BootID: "b", CaptureStartNs: start, CaptureEndNs: end,
			ObservedUnixNano: int64(s) * 1e9, Complete: true, Records: records}
	}
	host := &v1.Host{
		LogicalCpus: 2, MonotonicNs: start, MemoryTotalBytes: 1000, MemoryAvailableBytes: 400,
		Cpus: []*v1.CPU{
			{Index: 0, UserNs: s * step, IdleNs: s * step, StealNs: 0},
			{Index: 1, UserNs: s * step, IdleNs: s * step},
		},
	}
	readTime, writeTime := s*step*4, s*step*2
	disk := &v1.Disk{Name: "sda", ReadBytes: s * step * 1000, Reads: s * step, ReadTimeNs: &readTime, Writes: s * step, WriteTimeNs: &writeTime, IoTimeMs: s * 500}
	return &observation.NodeHealthSample{
		Instance: instance,
		Host:     cut(&v1.Record{Value: &v1.Record_Host{Host: host}}),
		Disks:    cut(&v1.Record{Value: &v1.Record_Disk{Disk: disk}}),
		Unavailable: map[string]error{
			observation.SensorsProbe: errors.New("no hwmon class"),
		},
	}
}

func TestNodeValuesAreRatesBetweenTwoSamplesOfOneRun(t *testing.T) {
	var memo sync.Map
	reads := []*observation.NodeHealthSample{sample("a", 10, 100), sample("a", 12, 100), sample("b", 14, 100)}
	read := func(context.Context) (*observation.NodeHealthSample, error) {
		s := reads[0]
		reads = reads[1:]
		return s, nil
	}
	start := time.Unix(1000, 0)
	first, err := Node(context.Background(), &memo, read, start)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := first["cpu"].(map[string]any)["used"]; ok {
		t.Fatal("a first sample has a CPU share")
	}
	second, err := Node(context.Background(), &memo, read, start.Add(Floor))
	if err != nil {
		t.Fatal(err)
	}
	cpu := second["cpu"].(map[string]any)
	if cpu["used"] != 0.5 {
		t.Fatalf("cpu %v", cpu)
	}
	disk := second["disks"].([]any)[0].(map[string]any)
	if latency, _ := disk["readLatencySeconds"].(float64); disk["readBytesPerSecond"] != 100_000.0 || math.Abs(latency-4e-9) > 1e-15 || disk["busy"] != 0.5 {
		t.Fatalf("disk %v", disk)
	}
	// The node's own words never reach the view.
	if second["unavailable"].(map[string]any)[observation.SensorsProbe] != "could not be read" {
		t.Fatalf("unavailable %v", second["unavailable"])
	}
	restarted, err := Node(context.Background(), &memo, read, start.Add(2*Floor))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := restarted["cpu"].(map[string]any)["used"]; ok || restarted["instance"] != "b" {
		t.Fatal("a rate crossed a broker restart")
	}
	if _, ok := restarted["disks"].([]any)[0].(map[string]any)["readBytesPerSecond"]; ok {
		t.Fatal("a disk rate crossed a broker restart")
	}
}

// A page that asks again within the floor gets the last answer; the node
// is read at most once per Floor.
func TestReadsWithinTheFloorShareOneAnswer(t *testing.T) {
	var memo sync.Map
	reads := 0
	read := func(context.Context) (*observation.NodeHealthSample, error) {
		reads++
		return sample("a", uint64(10+reads), 100), nil
	}
	now := time.Unix(1000, 0)
	for _, at := range []time.Duration{0, time.Second, Floor - time.Millisecond} {
		if _, err := Node(context.Background(), &memo, read, now.Add(at)); err != nil {
			t.Fatal(err)
		}
	}
	if reads != 1 {
		t.Fatalf("%d reads within the floor", reads)
	}
	if _, err := Node(context.Background(), &memo, read, now.Add(Floor)); err != nil || reads != 2 {
		t.Fatalf("reads %d, %v", reads, err)
	}
}

func TestAFailedReadIsNotKept(t *testing.T) {
	var memo sync.Map
	failing := func(context.Context) (*observation.NodeHealthSample, error) { return nil, errors.New("gone") }
	if _, err := Node(context.Background(), &memo, failing, time.Unix(1000, 0)); err == nil {
		t.Fatal("no error")
	}
	if _, err := Node(context.Background(), &memo, func(context.Context) (*observation.NodeHealthSample, error) { return sample("a", 1, 1), nil }, time.Unix(1000, 1)); err != nil {
		t.Fatal(err)
	}
}

func TestGroupPathsAreProxmoxNames(t *testing.T) {
	for _, c := range []struct {
		typ  string
		id   int
		want string
	}{{"qemu", 300, "qemu.slice/300.scope"}, {"lxc", 201, "lxc/201"}} {
		if got, err := GroupPath(c.typ, c.id); err != nil || got != c.want {
			t.Errorf("%s %d: %q %v", c.typ, c.id, got, err)
		}
	}
	for _, c := range []struct {
		typ string
		id  int
	}{{"qemu", 99}, {"lxc", 1_000_000_000}, {"node", 300}} {
		if _, err := GroupPath(c.typ, c.id); err == nil {
			t.Errorf("%s %d accepted", c.typ, c.id)
		}
	}
}

func group(path string, usage uint64, start uint64) *v1.ResourceGroup {
	ok := v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_OK
	end := start + 1000
	current := uint64(5 << 20)
	return &v1.ResourceGroup{
		Ref:                  &v1.ResourceGroupRef{HostId: "h", BootId: "b", Path: path, ObjectId: 42},
		Cpu:                  &v1.ResourceGroupCPU{StatStatus: ok, UsageUsec: &usage, Max: &v1.ResourceGroupLimit{Status: ok, Unlimited: true}},
		Memory:               &v1.ResourceGroupMemory{CurrentStatus: ok, CurrentBytes: &current, Max: &v1.ResourceGroupLimit{Status: ok, Unlimited: true}},
		ReadStartMonotonicNs: &start, ReadEndMonotonicNs: &end,
	}
}

func TestGuestValues(t *testing.T) {
	var memo sync.Map
	samples := []*observation.ResourceGroupSample{
		{Instance: "a", HostID: "h", BootID: "b", ObservedUnixNano: 1, Groups: []*v1.ResourceGroup{group("lxc/201", 1_000_000, 1e9)}},
		{Instance: "a", HostID: "h", BootID: "b", ObservedUnixNano: 2, Groups: []*v1.ResourceGroup{group("lxc/201", 2_000_000, 3e9)}},
		{Instance: "a", HostID: "h", BootID: "b", ObservedUnixNano: 3},
	}
	read := func(_ context.Context, s *v1.ResourceGroupSelection, _ ...string) (*observation.ResourceGroupSample, error) {
		if len(s.GetRoots()) != 1 || s.GetRoots()[0] != "lxc/201" || s.GetDepth() != 0 || s.GetMaxGroups() != 1 {
			t.Fatalf("selection %v", s)
		}
		out := samples[0]
		samples = samples[1:]
		return out, nil
	}
	now := time.Unix(1000, 0)
	if _, err := Guest(context.Background(), &memo, "lxc/201", read, now); err != nil {
		t.Fatal(err)
	}
	second, err := Guest(context.Background(), &memo, "lxc/201", read, now.Add(Floor))
	if err != nil {
		t.Fatal(err)
	}
	if second["running"] != true || second["cpu"].(map[string]any)["usedCores"] != 0.5 || second["memory"].(map[string]any)["maxBytes"] != "unlimited" {
		t.Fatalf("second %v", second)
	}
	stopped, err := Guest(context.Background(), &memo, "lxc/201", read, now.Add(2*Floor))
	if err != nil {
		t.Fatal(err)
	}
	if stopped["running"] != false || stopped["cpu"] != nil || stopped["memory"] != nil {
		t.Fatalf("a stopped guest has values: %v", stopped)
	}
}

// A sensor without alarm flags has no alarm value, not "no", and the
// critical-low alarm counts.
func TestSensorAlarmsAreOnlyWhatTheChipSays(t *testing.T) {
	yes, no := true, false
	value := 40.0
	cut := &observation.ProbeCut{Records: []*v1.Record{
		{Value: &v1.Record_Sensor{Sensor: &v1.Sensor{Chip: "a", Value: &value}}},
		{Value: &v1.Record_Sensor{Sensor: &v1.Sensor{Chip: "b", Value: &value, CriticalLowAlarm: &yes}}},
		{Value: &v1.Record_Sensor{Sensor: &v1.Sensor{Chip: "c", Value: &value, Alarm: &no}}},
	}}
	got := sensorValues(cut)
	if _, ok := got[0].(map[string]any)["alarm"]; ok {
		t.Fatalf("a sensor without flags has an alarm value: %v", got[0])
	}
	if got[1].(map[string]any)["alarm"] != true || got[2].(map[string]any)["alarm"] != false {
		t.Fatalf("alarms %v %v", got[1], got[2])
	}
}
