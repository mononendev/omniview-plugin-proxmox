// Package metric serves node and guest metrics from the Proxmox VE RRD
// archives (/nodes/{node}/rrddata and the per-guest rrddata endpoints).
package metric

import (
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
	sdkmetric "github.com/omniviewdev/plugin-sdk/pkg/v1/metric"
)

// Resource keys served, from the resource capability.
const (
	keyNode      = "proxmox::v1::Node"
	keyVM        = "proxmox::v1::VirtualMachine"
	keyContainer = "proxmox::v1::Container"
)

const (
	pluginID = "proxmox"
	// maxTargets is the most targets one query reads.
	maxTargets = 64
	// maxSampleAge is how old a current sample may be and still count as live.
	maxSampleAge = 3 * time.Minute
	// currentWindow is the span an RRD point averages for the shortest timeframe.
	currentWindow = time.Minute
	// rrdConcurrency bounds the parallel RRD reads of one query.
	rrdConcurrency = 4
)

// Finite units and shapes.
const (
	unitRatio          = "ratio"
	unitBytes          = "bytes"
	unitBytesPerSecond = "bytes_per_second"
	unitCount          = "count"
	shapeCurrent       = "current"
	shapeRange         = "range"
)

// series maps a metric to the RRD field it is read from.
type series struct {
	id, name, unit, description string
	field                       string
}

var (
	cpu    = series{"cpu", "CPU usage", unitRatio, "CPU usage as a fraction of the allotted CPU, from the RRD archive.", "cpu"}
	netIn  = series{"net_in", "Network in", unitBytesPerSecond, "Network receive rate.", "netin"}
	netOut = series{"net_out", "Network out", unitBytesPerSecond, "Network transmit rate.", "netout"}

	nodeSeries = []series{
		cpu,
		{"iowait", "IO wait", unitRatio, "Fraction of CPU time spent waiting for IO.", "iowait"},
		{"memory", "Memory used", unitBytes, "Memory in use.", "memused"},
		{"memory_total", "Memory total", unitBytes, "Installed memory.", "memtotal"},
		{"rootfs", "Root filesystem used", unitBytes, "Used space of the root filesystem.", "rootused"},
		{"rootfs_total", "Root filesystem total", unitBytes, "Size of the root filesystem.", "roottotal"},
		netIn,
		netOut,
		{"load", "Load average", unitCount, "One-minute load average.", "loadavg"},
	}

	guestSeries = []series{
		cpu,
		{"memory", "Memory used", unitBytes, "Memory in use.", "mem"},
		{"memory_total", "Memory total", unitBytes, "Memory allotted to the guest.", "maxmem"},
		netIn,
		netOut,
		{"disk_read", "Disk read", unitBytesPerSecond, "Disk read rate.", "diskread"},
		{"disk_write", "Disk write", unitBytesPerSecond, "Disk write rate.", "diskwrite"},
	}
)

// kind is how one resource key's metrics are fetched.
type kind struct {
	// guestType is "qemu" or "lxc"; empty for nodes.
	guestType string
	series    []series
}

var kinds = map[string]kind{
	keyNode:      {series: nodeSeries},
	keyVM:        {guestType: "qemu", series: guestSeries},
	keyContainer: {guestType: "lxc", series: guestSeries},
}

// Register adds the metric and signals capabilities to the plugin. Both read
// the same archives: the app's pages read signals.
func Register(plugin *sdk.Plugin) {
	if err := sdkmetric.RegisterPlugin(plugin, sdkmetric.PluginOpts{
		ProviderInfo: sdkmetric.ProviderInfo{
			ID:          pluginID,
			Name:        "Proxmox VE",
			Icon:        "SiProxmox",
			Description: "Node and guest metrics from the Proxmox VE RRD archives",
		},
		ResourceMetricsCatalogFunc: catalog,
		QueryResourcesFunc:         queryResources,
	}); err != nil {
		panic(err)
	}
	if err := signalsplugin.RegisterPlugin(plugin, &signalsProvider{now: time.Now}); err != nil {
		panic(err)
	}
}
