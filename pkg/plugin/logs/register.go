// Package logs streams node journals and Ceph daemon logs through the
// Proxmox VE syslog API (GET /nodes/{node}/syslog), and task logs.
package logs

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	logsv2 "github.com/omniviewdev/plugin-sdk/pkg/v2/logs"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// Resource keys served, from the resource capability.
const (
	keyNode       = "proxmox::v1::Node"
	keyCephOSD    = "proxmox::v1::CephOSD"
	keyCephMon    = "proxmox::v1::CephMonitor"
	keyCephMgr    = "proxmox::v1::CephManager"
	keyCephMDS    = "proxmox::v1::CephMetadataServer"
	keyTask       = "proxmox::v1::Task"
	labelNode     = "node"
	labelUnit     = "unit"
	labelUPID     = "upid"
	wholeJournal  = "syslog"
	sourceIDSep   = ":"
	osdNamePrefix = "osd."
)

// Source kinds: a journal of a node and the log of a task.
const (
	kindJournal = "journal"
	kindTask    = "task"
)

// sourceInstance is the instance of a journal source: it never restarts.
const sourceInstance = "1"

// cephUnits maps the Ceph daemon kinds to their systemd unit template.
var cephUnits = map[string]string{
	keyCephOSD: "ceph-osd@",
	keyCephMon: "ceph-mon@",
	keyCephMgr: "ceph-mgr@",
	keyCephMDS: "ceph-mds@",
}

// streamRequest is what a source is opened with.
type streamRequest struct {
	// Follow keeps the stream open for new lines.
	Follow bool
	// TailLines is the number of last lines wanted; 0 means the default.
	TailLines int64
	// SinceTime asks for the lines since a time.
	SinceTime *time.Time
}

// Register adds the log.v2 capability to the plugin.
func Register(plugin *sdk.Plugin) {
	if err := logsv2.RegisterPlugin(plugin, pluginOpts()); err != nil {
		panic(fmt.Sprintf("register proxmox log capability: %v", err))
	}
}

// pluginOpts declares the resources that have logs and the two kinds of source.
func pluginOpts() logsv2.PluginOpts {
	journalResource := logsv2.LogResource{
		Dimensions: []logsv2.SourceDimension{{Key: labelNode, Label: "Node"}, {Key: labelUnit, Label: "Unit"}},
		Options: []logsv2.LogOption{
			{Kind: logsv2.OptionSince, Label: "Since"},
			{Kind: logsv2.OptionTail, Label: "Tail"},
		},
	}
	resources := make(map[string]logsv2.LogResource, len(cephUnits)+2)
	for _, key := range []string{keyNode, keyCephOSD, keyCephMon, keyCephMgr, keyCephMDS} {
		r := journalResource
		r.Resolve = resolveJournal(key)
		resources[key] = r
	}
	resources[keyTask] = logsv2.LogResource{
		Resolve:    resolveTask,
		Dimensions: []logsv2.SourceDimension{{Key: labelNode, Label: "Node"}},
		Options:    []logsv2.LogOption{{Kind: logsv2.OptionTail, Label: "Tail"}},
	}
	return logsv2.PluginOpts{
		Resources: resources,
		Kinds: map[string]logsv2.SourceKind{
			kindJournal: {Open: openJournal},
			kindTask:    {Open: openTask},
		},
	}
}

// resolveJournal resolves the single source of a resource: one node's
// journal, whole or restricted to the daemon's unit.
func resolveJournal(key string) logsv2.SourceResolver {
	return func(_ *types.PluginContext, req logsv2.ResolveRequest) (*logsv2.ResolveResult, error) {
		return &logsv2.ResolveResult{Sources: sourcesFor(key, req.Origin.ResourceID, req.Origin.ResourceData)}, nil
	}
}

// sourcesFor builds the single source of a journal resource. A resource that
// has no journal has no source.
func sourcesFor(key, resourceID string, body *resourcev2.Value) []logsv2.LogSource {
	node, unit, err := locate(key, resourceID, proxmox.ResourceData(body))
	if err != nil {
		logger().Debugw(context.Background(), "log source not supported", "kind", key, "error_class", "invalid_resource")
		return nil
	}
	name := unit
	if name == "" {
		name = wholeJournal
	}
	return []logsv2.LogSource{{
		ID:       node + sourceIDSep + name,
		Kind:     kindJournal,
		Label:    node + " " + name,
		Labels:   map[string]string{labelNode: node, labelUnit: unit},
		Default:  true,
		Instance: sourceInstance,
	}}
}

// openJournal opens the journal sourcesFor labelled. A resumed stream asks
// for the lines since the last one delivered and no backlog.
func openJournal(ctx *types.PluginContext, req logsv2.OpenRequest) (io.ReadCloser, error) {
	node, unit := req.Source.Labels[labelNode], req.Source.Labels[labelUnit]
	if node == "" {
		return nil, resourcev2.NewError("INVALID_REQUEST", "The log source has no node.")
	}
	client, err := proxmox.ClientForConnection(ctx.Connection)
	if err != nil {
		logger().Warnw(ctx.Context, "journal client unavailable", append([]any{"node", node}, errFields(err)...)...)
		return nil, err
	}
	sr := streamRequest{Follow: req.Follow, TailLines: req.TailLines, SinceTime: req.SinceTime}
	if req.Resume != nil {
		after := req.Resume.After
		sr.SinceTime, sr.TailLines = &after, 0
	}
	return open(ctx.Context, client, node, unit, sr)
}

// locate returns the node whose journal holds the resource's log and the
// systemd unit to filter it by (empty for a whole node journal). Ceph
// daemons carry their node in `host`; nodes are /cluster/resources entries.
func locate(key, resourceID string, data map[string]any) (node, unit string, err error) {
	if key == keyNode {
		node = stringField(data, "node")
		if node == "" {
			id := stringField(data, "id")
			if id == "" {
				id = resourceID
			}
			node = strings.TrimPrefix(id, "node/")
		}
		if node == "" {
			return "", "", fmt.Errorf("no node name in the resource")
		}
		return node, "", nil
	}

	prefix, ok := cephUnits[key]
	if !ok {
		return "", "", fmt.Errorf("no logs for resource %s", key)
	}
	node = stringField(data, "host")
	if node == "" {
		return "", "", fmt.Errorf("the Ceph daemon has no host")
	}
	name := stringField(data, "name")
	if key == keyCephOSD {
		id, isNum := strings.CutPrefix(name, osdNamePrefix)
		if _, err := strconv.Atoi(id); !isNum || err != nil {
			n, ok := data["id"].(int64)
			if !ok {
				return "", "", fmt.Errorf("cannot tell the OSD id of %q", name)
			}
			id = strconv.FormatInt(n, 10)
		}
		name = id
	}
	if name == "" {
		return "", "", fmt.Errorf("the Ceph daemon has no name")
	}
	return node, prefix + name, nil
}

func stringField(data map[string]any, key string) string {
	s, _ := data[key].(string)
	return s
}
