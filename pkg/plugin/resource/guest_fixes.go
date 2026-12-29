package resource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// The actions that a check's fix runs: start, resume and delete-snapshot. Each
// answers a dry run with what it would change and a revision of what it read,
// and a run that names a revision writes nothing unless the guest is still at
// it. Proxmox VE takes no condition with these writes, so the revision is read
// again right before the write: what changes between that read and the write is
// not caught.

const actionDeleteSnapshot = "delete-snapshot"

// pinnedActions are the guest actions that answer a dry run and are held to its revision.
var pinnedActions = map[string]bool{"start": true, "resume": true, actionDeleteSnapshot: true}

// deleteSnapshotAction deletes one snapshot of the guest, by name. The snapshot
// kind deletes one too; this one is the guest's, for a fix of a guest's finding.
var deleteSnapshotAction = sdkaction.Descriptor{
	ID: actionDeleteSnapshot, Label: "Delete snapshot", Icon: "trash-2", Hidden: true,
	Description: "Delete one snapshot of the guest. The guest's current state is kept; the snapshot cannot be restored.",
	Scope:       sdkaction.ScopeInstance, Effect: sdkaction.EffectDestructive,
	Group: groupSnapshot, Order: 20, Preview: sdkaction.PreviewDryRun,
	Confirmation: &sdkaction.Confirmation{
		Title: "Delete a snapshot of {name}?", Label: "Delete snapshot",
		Message: "Deletes the snapshot. It cannot be restored.",
	},
	ParamsSchema: &sdkaction.Schema{
		Properties: map[string]sdkaction.SchemaProperty{
			"name": {Type: sdkaction.SchemaString, Description: "Name of the snapshot."},
		},
		Required:             []string{"name"},
		AdditionalProperties: new(false),
	},
}

// revisionOf hashes what a write was previewed for.
func revisionOf(kind string, parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return kind + ":" + hex.EncodeToString(sum[:16])
}

// powerState is the state a power action acts on: QEMU's own status (paused,
// io-error…) where Proxmox gives one, else the guest's status.
func powerState(state proxmox.GuestState) string {
	if state.QMPStatus != "" {
		return state.QMPStatus
	}
	return state.Status
}

// powerRevision names the guest and the state a start or a resume was previewed in.
func powerRevision(g proxmox.GuestRef, incarnation string, state proxmox.GuestState) string {
	return revisionOf("p1", g.ID, incarnation, g.Node, powerState(state), state.Lock, strconv.Itoa(state.HA.Managed))
}

// pinnedGuest is the guest of a pinned action, read now.
type pinnedGuest struct {
	g           proxmox.GuestRef
	incarnation string
	state       proxmox.GuestState
}

// readPinned finds the guest, holds it to the incarnation that the request
// names and reads its state. Without an incarnation nothing can be pinned.
func (k *kind) readPinned(ctx context.Context, client *proxmox.Client, ref resourcev2.ResourceReference) (pinnedGuest, error) {
	g, err := k.find(ctx, client, ref)
	if err != nil {
		return pinnedGuest{}, err
	}
	state, err := client.GuestState(ctx, g)
	if err != nil {
		return pinnedGuest{}, &writeError{privilege: privAudit, what: "read the state of " + k.noun + " " + g.ID, err: err}
	}
	p := pinnedGuest{g: g, state: state}
	if ref.Incarnation != nil {
		p.incarnation = *ref.Incarnation
	}
	return p, nil
}

// previewAction answers a dry run of a pinned guest action.
func (k *kind) previewAction(ctx context.Context, client *proxmox.Client, request resourcev2.ActionRequest) (sdkaction.Preview, error) {
	if request.TypeTarget != nil || !pinnedActions[request.Action] {
		return sdkaction.Preview{}, resourcev2.NewError("UNSUPPORTED", "The action "+request.Action+" has no dry run.")
	}
	if request.Action == actionDeleteSnapshot {
		return k.previewDeleteSnapshot(ctx, client, request)
	}
	p, err := k.readPinned(ctx, client, request.Reference)
	if err != nil {
		return sdkaction.Preview{}, err
	}
	preview := sdkaction.Preview{Changes: []sdkaction.Change{}, Warnings: []string{}, Blockers: []string{}}
	state := powerState(p.state)
	quoted := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	switch request.Action {
	case "start":
		switch {
		case state != "stopped":
			preview.Blockers = append(preview.Blockers, "The "+k.noun+" is "+state+": only a stopped guest can be started.")
		case p.state.Lock != "":
			preview.Blockers = append(preview.Blockers, "The "+k.noun+" is locked ("+p.state.Lock+"): Proxmox VE does not start it.")
		default:
			preview.Changes = append(preview.Changes, sdkaction.Change{Path: "/status", Op: sdkaction.ChangeReplace, Before: quoted(state), After: quoted("running")})
			if reason := bootFailure(ctx, client, p.g); reason != "" {
				preview.Warnings = append(preview.Warnings, cutUTF8("At the node's last boot its start failed: "+reason+". Unless that has been repaired since, it fails again.", sdkaction.MaxPreviewTextBytes))
			}
			if p.state.HA.Managed == 1 {
				preview.Warnings = append(preview.Warnings, "HA manages the "+k.noun+": the start asks HA to start it.")
			}
		}
	case "resume":
		switch state {
		case "running", "stopped":
			preview.Blockers = append(preview.Blockers, "The "+k.noun+" is "+state+": only a paused one can be resumed.")
		default:
			preview.Changes = append(preview.Changes, sdkaction.Change{Path: "/status", Op: sdkaction.ChangeReplace, Before: quoted(state), After: quoted("running")})
			if state == "io-error" {
				preview.Warnings = append(preview.Warnings, "It was paused by an I/O error. Unless the cause is gone, such as a full storage, it pauses again.")
				for _, said := range fullStorages(ctx, client, p.g) {
					preview.Warnings = append(preview.Warnings, cutUTF8(said, sdkaction.MaxPreviewTextBytes))
				}
			}
		}
	}
	if p.incarnation != "" {
		preview.Revision = powerRevision(p.g, p.incarnation, p.state)
	}
	return preview, nil
}

// fullStorages says of each storage with a disk of the guest that is full or
// not active on its node now: a resume then pauses it again at once.
func fullStorages(ctx context.Context, client *proxmox.Client, g proxmox.GuestRef) []string {
	detail, ok := client.GuestDetails(ctx, []proxmox.Guest{{ID: g.ID, Node: g.Node}})[g.ID]
	if !ok {
		return nil
	}
	all, err := client.RecentClusterResources(ctx, proxmox.ResourceTypeStorage)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range all {
		var st storageHead
		if json.Unmarshal(e.Raw, &st) != nil || st.Node != g.Node || !slices.Contains(detail.Storage, st.Storage) {
			continue
		}
		switch {
		case st.Status != "available":
			out = append(out, "The storage "+st.Storage+" of its disks is not active on its node.")
		case st.MaxDisk > 0 && percent(st.Disk, st.MaxDisk) >= storageFullPercent:
			out = append(out, fmt.Sprintf("The storage %s of its disks is still %g percent full: free space first.", st.Storage, percent(st.Disk, st.MaxDisk)))
		}
	}
	return out
}

// storageFullPercent is the use from which a resume preview calls a storage
// full: what is left cannot take a guest's writes for long.
const storageFullPercent = 99

// bootFailure is why the start of the guest failed at its node's last boot, or
// "" when it did not or that cannot be read.
func bootFailure(ctx context.Context, client *proxmox.Client, g proxmox.GuestRef) string {
	nodes, err := listNodes(ctx, client)
	if err != nil {
		return ""
	}
	for _, n := range nodes {
		if n.Node != g.Node || !n.online() {
			continue
		}
		boot, err := client.NodeBoot(ctx, n.Node, n.Uptime)
		if err != nil {
			return ""
		}
		start, err := client.BootStartOf(ctx, n.Node, boot)
		if err != nil || !start.Done {
			return ""
		}
		_, vmid, _ := strings.Cut(g.ID, "/")
		return start.Failed[vmid]
	}
	return ""
}

// holdToRevision refuses a pinned run whose guest is no longer at the revision
// the person saw. It writes nothing, so its refusal proves that nothing was written.
func (k *kind) holdToRevision(ctx context.Context, client *proxmox.Client, request resourcev2.ActionRequest) error {
	if request.ExpectedRevision == nil {
		return nil
	}
	p, err := k.readPinned(ctx, client, request.Reference)
	if err != nil {
		return err
	}
	if p.incarnation == "" || powerRevision(p.g, p.incarnation, p.state) != *request.ExpectedRevision {
		return resourcev2.WriteRefused(k.changed(request.Reference.Address.ID))
	}
	return nil
}

// snapshotRevision names the guest and the snapshot, by the time it was taken.
func snapshotRevision(g proxmox.GuestRef, incarnation, name string, taken int64) string {
	return revisionOf("s1", g.ID, incarnation, name, strconv.FormatInt(taken, 10))
}

// findSnapshot reads when the guest's snapshot name was taken; ok is false when it has none of that name.
func findSnapshot(ctx context.Context, client *proxmox.Client, g proxmox.GuestRef, name string) (int64, bool, error) {
	raws, err := client.GuestSnapshots(ctx, g)
	if err != nil {
		return 0, false, err
	}
	for _, raw := range raws {
		var head struct {
			Name     string `json:"name"`
			SnapTime int64  `json:"snaptime"`
		}
		if json.Unmarshal(raw, &head) == nil && head.Name == name && name != "current" {
			return head.SnapTime, true, nil
		}
	}
	return 0, false, nil
}

func snapshotParam(input resourcev2.Value) (string, error) {
	params, err := actionParams(input)
	if err != nil {
		return "", err
	}
	name, err := stringParam(params, "name", true)
	if err != nil {
		return "", err
	}
	if !snapshotName.MatchString(name) {
		return "", invalidParam("name", "name is the name of a snapshot: 2-40 letters, digits, _ or -, starting with a letter.")
	}
	return name, nil
}

func (k *kind) previewDeleteSnapshot(ctx context.Context, client *proxmox.Client, request resourcev2.ActionRequest) (sdkaction.Preview, error) {
	name, err := snapshotParam(request.Input)
	if err != nil {
		return sdkaction.Preview{}, err
	}
	g, err := k.find(ctx, client, request.Reference)
	if err != nil {
		return sdkaction.Preview{}, err
	}
	taken, ok, err := findSnapshot(ctx, client, g, name)
	if err != nil {
		return sdkaction.Preview{}, &writeError{privilege: privAudit, what: "read the snapshots of " + k.noun + " " + g.ID, err: err}
	}
	preview := sdkaction.Preview{Changes: []sdkaction.Change{}, Warnings: []string{}, Blockers: []string{}}
	if !ok {
		preview.Blockers = append(preview.Blockers, "The "+k.noun+" has no snapshot "+name+".")
		return preview, nil
	}
	when, _ := json.Marshal(time.Unix(taken, 0).UTC().Format(time.RFC3339))
	preview.Changes = append(preview.Changes, sdkaction.Change{Path: "/snapshots/" + escapePointer(name), Op: sdkaction.ChangeRemove, Before: `{"snaptime":` + string(when) + `}`})
	preview.Warnings = append(preview.Warnings, "A deleted snapshot cannot be restored. The guest's current state is kept.")
	if request.Reference.Incarnation != nil {
		preview.Revision = snapshotRevision(g, *request.Reference.Incarnation, name, taken)
	}
	return preview, nil
}

// deleteGuestSnapshot deletes one snapshot of the guest. With a revision, a
// snapshot that was taken again under the name since the dry run is refused.
func (k *kind) deleteGuestSnapshot(ctx context.Context, client *proxmox.Client, request resourcev2.ActionRequest) (resourcev2.Value, error) {
	name, err := snapshotParam(request.Input)
	if err != nil {
		return resourcev2.Value{}, err
	}
	g, err := k.find(ctx, client, request.Reference)
	if err != nil {
		return resourcev2.Value{}, err
	}
	if want := request.ExpectedRevision; want != nil {
		taken, ok, err := findSnapshot(ctx, client, g, name)
		if err != nil {
			return resourcev2.Value{}, &writeError{privilege: privAudit, what: "read the snapshots of " + k.noun + " " + g.ID, err: err}
		}
		if !ok || request.Reference.Incarnation == nil || snapshotRevision(g, *request.Reference.Incarnation, name, taken) != *want {
			return resourcev2.Value{}, resourcev2.WriteRefused(k.changed(g.ID))
		}
	}
	what := "delete snapshot " + name + " of " + g.Label()
	upid, err := client.DeleteSnapshot(ctx, g, name)
	if err != nil {
		return resourcev2.Value{}, &writeError{privilege: privSnapshot, what: what, err: err}
	}
	done, err := waitTask(ctx, client, g.Node, upid)
	// The guest's configuration changed: its snapshots are read again.
	client.ExpireGuest(g.ID)
	if err != nil {
		return resourcev2.Value{}, &writeError{privilege: privSnapshot, what: what, err: err}
	}
	message := "Deletion of snapshot " + name + " of " + g.Label() + " is still running."
	if done {
		message = "Deleted snapshot " + name + " of " + g.Label() + "."
	}
	return resourcev2.ValueFromNative(map[string]any{"message": message, "upid": upid})
}
