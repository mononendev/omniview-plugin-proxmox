package resource

import (
	"context"
	"slices"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/link"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

const testFSID = "C4EDD188-6ADB-4DCC-934A-0123456789AB"

// keysOfKind is the keys of each record of a kind, as the host reads them with the kind's declarations.
func keysOfKind(t *testing.T, client *proxmox.Client, k *kind) map[string][]link.Key {
	t.Helper()
	extractor, err := link.NewExtractor(link.Core(), keysOf(k.typ))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := k.list(context.Background(), client)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]link.Key{}
	for _, e := range entries {
		out[e.ID] = extractor.Extract(e.Raw, nil, func(d link.Drop) { t.Errorf("%s: a key is dropped: %+v", e.ID, d) })
	}
	return out
}

// The records of a cluster with Ceph state what the Ceph plugin's records hold, in the values its kinds compare: the
// Ceph cluster and its pools hold their keys (each is the Ceph plugin's record seen again), a node refers to the CRUSH
// host of its name and an rbd storage to its pool. A storage of an external Ceph, and every other storage, has no key.
func TestTheRecordsStateTheKeysOfTheirCeph(t *testing.T) {
	s := newScene([]sceneNode{onlineNode("pve1")}, nil, nil)
	s.answers["/nodes/pve1/ceph/status"] = map[string]any{"fsid": testFSID, "health": map[string]any{"status": "HEALTH_OK"}}
	s.answers["/nodes/pve1/ceph/pool"] = []map[string]any{{"pool_name": "sbpool", "pool": 2}, {"pool_name": ".mgr", "pool": 1}}
	s.answers["/cluster/resources?type=storage"] = []map[string]any{
		{"id": "storage/pve1/sbpool", "type": "storage", "node": "pve1", "storage": "sbpool", "plugintype": "rbd", "status": "available"},
		{"id": "storage/pve1/vms", "type": "storage", "node": "pve1", "storage": "vms", "plugintype": "rbd", "status": "available"},
		{"id": "storage/pve1/far", "type": "storage", "node": "pve1", "storage": "far", "plugintype": "rbd", "status": "available"},
		{"id": "storage/pve1/local", "type": "storage", "node": "pve1", "storage": "local", "plugintype": "dir", "status": "available"},
	}
	s.answers["/storage"] = []map[string]any{
		{"storage": "sbpool", "type": "rbd", "pool": "sbpool"}, {"storage": "vms", "type": "rbd"},
		{"storage": "far", "type": "rbd", "pool": "data", "monhost": "10.1.0.1 10.1.0.2"}, {"storage": "local", "type": "dir"},
	}
	client := s.client(t)
	if _, err := client.CephStatus(context.Background()); err != nil {
		t.Fatal(err)
	}
	cephKindOf := func(typ string) *kind {
		return cephKinds[slices.IndexFunc(cephKinds, func(k *kind) bool { return k.typ == typ })]
	}
	fsid := "c4edd188-6adb-4dcc-934a-0123456789ab"
	manages, backedBy := string(resourcev2.RelManages), string(resourcev2.RelBackedBy)
	want := map[string]map[string][]link.Key{
		typeNode: {"node/pve1": {{Kind: link.KindCephHost, Value: fsid + "/pve1", Relationship: manages}}},
		typeStorage: {
			"storage/pve1/sbpool": {{Kind: link.KindCephPool, Value: fsid + "/sbpool", Relationship: backedBy}},
			"storage/pve1/vms":    {{Kind: link.KindCephPool, Value: fsid + "/rbd", Relationship: backedBy}},
			"storage/pve1/far":    nil, "storage/pve1/local": nil,
		},
		typeCephCluster: {testFSID: {{Kind: link.KindCephFSID, Value: fsid}}},
		typeCephPool: {
			"sbpool": {{Kind: link.KindCephPool, Value: fsid + "/sbpool"}},
			".mgr":   {{Kind: link.KindCephPool, Value: fsid + "/.mgr"}},
		},
	}
	got := map[string]map[string][]link.Key{
		typeNode:        keysOfKind(t, client, kindOf(typeNode)),
		typeStorage:     keysOfKind(t, client, kindOf(typeStorage)),
		typeCephCluster: keysOfKind(t, client, cephKindOf(typeCephCluster)),
		typeCephPool:    keysOfKind(t, client, cephKindOf(typeCephPool)),
	}
	for typ, records := range want {
		for id, keys := range records {
			if !slices.Equal(got[typ][id], keys) {
				t.Errorf("%s %s: keys %+v, want %+v", typ, id, got[typ][id], keys)
			}
		}
	}
	if err := link.Validate(link.Declarations{Owner: providerID, Types: map[string][]link.KeyField{
		typeNode: keysOf(typeNode), typeStorage: keysOf(typeStorage), typeCephCluster: keysOf(typeCephCluster), typeCephPool: keysOf(typeCephPool),
	}}); err != nil {
		t.Fatalf("the declarations: %v", err)
	}
}

// A connection that has not read `ceph status` states no key of Ceph, and a cluster without Ceph never does.
func TestNoKeyWithoutTheFSID(t *testing.T) {
	s := newScene([]sceneNode{onlineNode("pve1")}, nil, nil)
	client := s.client(t)
	entries, err := kindOf(typeNode).list(context.Background(), client)
	if err != nil {
		t.Fatal(err)
	}
	extractor, err := link.NewExtractor(link.Core(), keysOf(typeNode))
	if err != nil {
		t.Fatal(err)
	}
	if keys := extractor.Extract(entries[0].Raw, nil, nil); len(keys) != 0 {
		t.Fatalf("a node of a cluster without Ceph: %+v", keys)
	}
}
