package resource

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/omniviewdev/plugin-sdk/pkg/link"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// The keys that join the records of this plugin to the records of other plugins (the SDK's pkg/link): what Proxmox
// VE knows of the cluster's own Ceph, whose fsid `ceph status` gives. The Ceph plugin holds ceph.fsid on its
// connection and its cluster, ceph.host ("<fsid>/<CRUSH host>") on its hosts and ceph.pool ("<fsid>/<pool>") on its
// pools. These kinds are exclusive: two records that hold one value are one thing seen twice. So this plugin holds a
// key only where its record is that thing, the Ceph cluster (ceph.fsid) and a Ceph pool (ceph.pool), and refers to
// one from a record that is not: a node manages the CRUSH host of its name, which Ceph gives the node's host name, and
// an rbd storage is backed by its pool. Its connection lists no ceph.fsid: a connection key is always held, and a
// Proxmox VE cluster is not its Ceph. A storage of an external Ceph (monhost in storage.cfg) names a pool of a cluster
// whose fsid Proxmox VE does not know: it has no key. Nothing is read for the keys but the storage configuration of a
// cluster with an rbd storage; before the connection has read `ceph status`, a record has no key.

// keysField is the object the plugin adds to a record with the values of its keys that the body does not hold as
// they are.
const keysField = "keys"

// linkKeys is the value of keysField.
type linkKeys struct {
	CephHost string `json:"cephHost,omitempty"`
	CephPool string `json:"cephPool,omitempty"`
}

// keysOf is what the records of a type hold and refer to.
func keysOf(typ string) []link.KeyField {
	switch typ {
	case typeNode:
		return []link.KeyField{{Kind: link.KindCephHost, Path: keysField + ".cephHost", Relationship: string(resourcev2.RelManages)}}
	case typeStorage:
		return []link.KeyField{{Kind: link.KindCephPool, Path: keysField + ".cephPool", Relationship: string(resourcev2.RelBackedBy)}}
	case typeCephCluster:
		return []link.KeyField{{Kind: link.KindCephFSID, Path: "fsid"}}
	case typeCephPool:
		return []link.KeyField{{Kind: link.KindCephPool, Path: keysField + ".cephPool"}}
	}
	return nil
}

// cephScoped is a name of the cluster's Ceph as the Ceph kinds write it.
func cephScoped(fsid, name string) string { return fsid + "/" + name }

// addKeys writes keysField into the nodes and the rbd storages of a cluster whose Ceph the connection knows.
func addKeys(ctx context.Context, client *proxmox.Client, entryType string, entries []proxmox.Entry) error {
	fsid := client.CephFSID()
	if fsid == "" || entryType != "node" && entryType != "storage" {
		return nil
	}
	var definitions map[string]proxmox.StorageDefinition
	var definitionsErr error
	for i := range entries {
		var head struct {
			Node       string `json:"node"`
			Storage    string `json:"storage"`
			PluginType string `json:"plugintype"`
		}
		if err := json.Unmarshal(entries[i].Raw, &head); err != nil {
			return fmt.Errorf("decode %s: %w", entries[i].ID, err)
		}
		var keys linkKeys
		switch {
		case entryType == "node" && head.Node != "":
			keys.CephHost = cephScoped(fsid, head.Node)
		case entryType == "storage" && head.PluginType == "rbd":
			if definitions == nil && definitionsErr == nil {
				// A token without Datastore.Audit reads no storage configuration: its storages have no key.
				definitions, definitionsErr = client.StorageDefinitions(ctx)
			}
			def, ok := definitions[head.Storage]
			if !ok || def.MonHost != "" {
				continue
			}
			pool := def.Pool
			if pool == "" {
				pool = "rbd"
			}
			keys.CephPool = cephScoped(fsid, pool)
		default:
			continue
		}
		raw, err := withField(entries[i].Raw, keysField, keys)
		if err != nil {
			return fmt.Errorf("encode %s: %w", entries[i].ID, err)
		}
		entries[i].Raw = raw
	}
	return nil
}

// cephPools lists the Ceph pools with the key each holds. A connection that has not read `ceph status` yet reads it
// once for the fsid.
func cephPools(client *proxmox.Client, ctx context.Context) ([]proxmox.Entry, error) {
	pools, err := client.CephPools(ctx)
	if err != nil {
		return nil, err
	}
	fsid := client.CephFSID()
	if fsid == "" {
		if _, err := client.CephStatus(ctx); err != nil {
			return pools, nil
		}
		fsid = client.CephFSID()
	}
	for i := range pools {
		raw, err := withField(pools[i].Raw, keysField, linkKeys{CephPool: cephScoped(fsid, pools[i].ID)})
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", pools[i].ID, err)
		}
		pools[i].Raw = raw
	}
	return pools, nil
}
