package proxmox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// GuestNotFoundError is a guest ID absent from /cluster/resources.
type GuestNotFoundError struct {
	ID string
}

func (e *GuestNotFoundError) Error() string {
	return "guest " + e.ID + " not found in the cluster"
}

// GuestRef is a guest located at call time, for the write methods.
type GuestRef struct {
	// ID is the cluster resource ID, qemu/100 or lxc/200.
	ID   string
	Node string
	// Name is the guest's name, empty when it has none.
	Name string
	// Raw is the /cluster/resources entry the guest was found in.
	Raw json.RawMessage
}

// Label names the guest in messages: "web01 (qemu/100)", or the ID alone.
func (g GuestRef) Label() string {
	if g.Name == "" {
		return g.ID
	}
	return g.Name + " (" + g.ID + ")"
}

// path returns the guest's API path, /nodes/{node}/{type}/{vmid}, plus suffix.
func (g GuestRef) path(suffix string) string {
	typ, vmid, _ := strings.Cut(g.ID, "/")
	return "/nodes/" + url.PathEscape(g.Node) + "/" + url.PathEscape(typ) + "/" + url.PathEscape(vmid) + suffix
}

// FindGuest returns the guest with cluster resource ID id (qemu/100,
// lxc/200) on the node it currently runs on, read from /cluster/resources so
// a migrated guest is addressed at its new node. A missing guest is a
// *GuestNotFoundError.
func (c *Client) FindGuest(ctx context.Context, id string) (GuestRef, error) {
	typ, vmid, ok := strings.Cut(id, "/")
	if !ok || vmid == "" || (typ != "qemu" && typ != "lxc") {
		return GuestRef{}, &GuestNotFoundError{ID: id}
	}
	all, err := c.ClusterResources(forAction(ctx), ResourceTypeVM)
	if err != nil {
		return GuestRef{}, err
	}
	for _, e := range all {
		if e.ID != id {
			continue
		}
		var head struct {
			Node string `json:"node"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal(e.Raw, &head); err != nil {
			return GuestRef{}, fmt.Errorf("decode guest %s: %w", id, err)
		}
		if head.Node == "" {
			return GuestRef{}, fmt.Errorf("guest %s has no node", id)
		}
		return GuestRef{ID: id, Node: head.Node, Name: head.Name, Raw: e.Raw}, nil
	}
	return GuestRef{}, &GuestNotFoundError{ID: id}
}

// GuestState is what Proxmox says of a guest now (status/current): its
// status (running, stopped) and its lock (backup, migrate…), empty when it
// has none.
type GuestState struct {
	Status string `json:"status"`
	// QMPStatus is QEMU's own status of a VM that runs: running, paused,
	// io-error, suspended…; empty for a container.
	QMPStatus string `json:"qmpstatus"`
	Lock      string `json:"lock"`
	// PID is the process of a guest that runs (QEMU's, or the container's init), and Uptime how long it has run,
	// in seconds; both are left out or 0 for a guest that does not run. They are kept as Proxmox wrote them.
	PID    json.RawMessage `json:"pid"`
	Uptime json.RawMessage `json:"uptime"`
	// HA is whether HA manages the guest, and the state of HA's manager for it (not the requested state).
	HA struct {
		Managed int    `json:"managed"`
		State   string `json:"state"`
	} `json:"ha"`
}

// SameRun reports whether after is the same run of the guest as s, read before: the same status, QEMU status and
// process, an uptime that went on, and neither a lock nor HA, which can act on the guest later. A power action that
// failed and left its guest so changed nothing of how it runs.
func (s GuestState) SameRun(after GuestState) bool {
	if s.Lock != "" || after.Lock != "" || s.HA.Managed != 0 || after.HA.Managed != 0 ||
		s.Status == "" || s.Status != after.Status || s.QMPStatus != after.QMPStatus {
		return false
	}
	pid, ok1 := rawNumber(s.PID)
	afterPID, ok2 := rawNumber(after.PID)
	up, ok3 := rawNumber(s.Uptime)
	afterUp, ok4 := rawNumber(after.Uptime)
	// A guest that is not stopped has a process; one whose process is not told cannot be compared.
	return ok1 && ok2 && ok3 && ok4 && pid == afterPID && (pid == 0) == (s.Status == "stopped") && (pid == 0 || afterUp >= up)
}

// rawNumber reads a number Proxmox wrote as a number or a string, 0 when absent; ok is false for anything else.
func rawNumber(raw json.RawMessage) (n float64, ok bool) {
	text := strings.Trim(string(raw), `"`)
	if text == "" || text == "null" {
		return 0, true
	}
	n, err := strconv.ParseFloat(text, 64)
	return n, err == nil
}

// Task is a task of a node's list.
type Task struct {
	UPID    string `json:"upid"`
	Type    string `json:"type"`
	Status  string `json:"status"`
	EndTime int64  `json:"endtime"`
}

// HARequestedState is the state that HA is asked to keep the guest in
// (started, stopped, disabled, ignored), from its HA resource; started when
// the resource names none, HA's default. ok is false when HA does not manage
// the guest (Proxmox answers "no such resource").
func (c *Client) HARequestedState(ctx context.Context, g GuestRef) (state string, ok bool, err error) {
	typ, vmid, _ := strings.Cut(g.ID, "/")
	sid := map[string]string{"qemu": "vm:", "lxc": "ct:"}[typ] + vmid
	var resource struct {
		State string `json:"state"`
	}
	err = c.get(forAction(ctx), "/cluster/ha/resources/"+url.PathEscape(sid), nil, &resource)
	var apiErr *APIError
	switch {
	case errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusInternalServerError && strings.HasPrefix(apiErr.Reason, "no such resource"):
		return "", false, nil
	case err != nil:
		return "", false, err
	case resource.State == "":
		return "started", true, nil
	}
	return resource.State, true, nil
}

// ActiveTasks lists the tasks of the guest that run now. Proxmox gives each
// task of the node's active list the status RUNNING until it ends; the list
// can still hold one that ended, with its status and end time, until the node
// archives it: such a task is left out.
func (c *Client) ActiveTasks(ctx context.Context, g GuestRef) ([]Task, error) {
	_, vmid, _ := strings.Cut(g.ID, "/")
	var listed []Task
	if err := c.get(ctx, "/nodes/"+url.PathEscape(g.Node)+"/tasks", url.Values{"vmid": {vmid}, "source": {"active"}}, &listed); err != nil {
		return nil, err
	}
	running := listed[:0]
	for _, t := range listed {
		if t.EndTime == 0 && (t.Status == "" || t.Status == "RUNNING") {
			running = append(running, t)
		}
	}
	return running, nil
}

// GuestState reads the guest's state from its node, not from
// /cluster/resources, which can be some seconds old.
func (c *Client) GuestState(ctx context.Context, g GuestRef) (GuestState, error) {
	var state GuestState
	err := c.get(forAction(ctx), g.path("/status/current"), nil, &state)
	return state, err
}

// GuestStatusAction runs POST .../status/{action} (start, shutdown, reboot,
// stop, suspend, resume) and returns the task's UPID.
func (c *Client) GuestStatusAction(ctx context.Context, g GuestRef, action string) (string, error) {
	var upid string
	if err := c.post(ctx, TaskWrite, g.path("/status/"+url.PathEscape(action)), url.Values{}, &upid); err != nil {
		return "", err
	}
	return upid, nil
}

// DeleteGuest destroys the guest with DELETE /nodes/{node}/{type}/{vmid},
// removing it from backup jobs, replication and HA (purge) and destroying
// its unreferenced disks too. It returns the task's UPID. Proxmox refuses
// to destroy a running guest.
func (c *Client) DeleteGuest(ctx context.Context, g GuestRef) (string, error) {
	var upid string
	query := url.Values{"purge": {"1"}, "destroy-unreferenced-disks": {"1"}}
	if err := c.del(ctx, TaskWrite, g.path(""), query, &upid); err != nil {
		return "", err
	}
	return upid, nil
}

// GuestConfig returns the guest's configuration without its digest, and the
// digest that identifies this version of it for UpdateGuestConfig. Numbers
// are json.Number, so integers stay exact.
func (c *Client) GuestConfig(ctx context.Context, g GuestRef) (map[string]any, string, error) {
	var raw json.RawMessage
	if err := c.get(ctx, g.path("/config"), nil, &raw); err != nil {
		return nil, "", err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var config map[string]any
	if err := dec.Decode(&config); err != nil {
		return nil, "", fmt.Errorf("decode %s config: %w", g.ID, err)
	}
	digest, _ := config["digest"].(string)
	delete(config, "digest")
	return config, digest, nil
}

// VMPending returns Proxmox's current and pending VM configuration entries.
func (c *Client) VMPending(ctx context.Context, g GuestRef) ([]any, error) {
	var raw json.RawMessage
	if err := c.get(forAction(ctx), g.path("/pending"), nil, &raw); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var entries []any
	if err := dec.Decode(&entries); err != nil {
		return nil, fmt.Errorf("decode %s pending configuration: %w", g.ID, err)
	}
	return entries, nil
}

// UpdateGuestConfig sets the keys of set and deletes the keys in del with
// one PUT .../config. A non-empty digest makes Proxmox reject the change when
// the config was modified since the digest was read. base is the digest of
// the configuration the edit started from: digest, when one is sent.
//
// Proxmox writes the keys one after the other, so an error answer proves
// nothing by itself. The configuration is read again: when its digest is still
// base, and the guest is not a container that may be running (whose resources
// Proxmox changes before it writes its configuration), nothing was changed,
// and the APIError says so (NotRun).
func (c *Client) UpdateGuestConfig(ctx context.Context, g GuestRef, set map[string]string, del []string, digest, base string) error {
	form := url.Values{}
	for k, v := range set {
		form.Set(k, v)
	}
	if len(del) > 0 {
		keys := slices.Clone(del)
		slices.Sort(keys)
		form.Set("delete", strings.Join(keys, ","))
	}
	if digest != "" {
		form.Set("digest", digest)
	}
	err := c.put(ctx, ConfigWrite, g.path("/config"), form, nil)
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		switch {
		case digest != "" && ConfigModified(err):
			// Compared before anything is written.
			apiErr.NotRun = true
		case apiErr.ownAnswer() && base != "":
			apiErr.NotRun = c.configUnchanged(ctx, g, base, apiErr)
		}
	}
	return err
}

// configUnchanged reports whether the guest's configuration is the one of
// digest after Proxmox's handler ended with answer, and nothing else of the
// guest changed: a container that may run has its resources changed before
// its configuration is written, one that is stopped gets the volume of a new
// mount point before it, and a VM's hotplug or pending change, which fails
// with a 400 too, can unplug a device without writing it (and still unplug
// it later). A read that fails proves nothing.
func (c *Client) configUnchanged(ctx context.Context, g GuestRef, digest string, answer *APIError) bool {
	if _, current, err := c.GuestConfig(ctx, g); err != nil || current != digest {
		return false
	}
	container := strings.HasPrefix(g.ID, "lxc/")
	if container && changeFailed(answer) {
		return false
	}
	if container || answer.StatusCode == http.StatusBadRequest && !valueRefused(answer) {
		state, err := c.GuestState(ctx, g)
		return err == nil && state.Status == "stopped"
	}
	return true
}

// appliedErrors are the words of qemu-server (PVE 8 and 9) for a change it applied to a VM, in a 400 "Parameter
// verification failed" too: "hotplug problem - …" and "error unplugging cpuN" of a running VM, "unable to apply
// pending change …" of a stopped one, and pve-container's "unable to hotplug …".
var appliedErrors = []string{"hotplug problem", "unable to apply pending change", "error unplugging", "unable to hotplug"}

// valueRefused says that a 400 is Proxmox's refusal of a value before it wrote anything: "Parameter verification
// failed", with no word of a change it applied.
func valueRefused(answer *APIError) bool {
	return strings.HasPrefix(answer.Reason, "Parameter verification failed") && len(answer.Errors) > 0 && !changeFailed(answer)
}

// changeFailed says that a change failed while Proxmox applied it, after others of the same request may have been.
func changeFailed(answer *APIError) bool {
	for _, msg := range answer.Errors {
		for _, applied := range appliedErrors {
			if strings.Contains(msg, applied) {
				return true
			}
		}
	}
	return false
}

// CreateGuest creates guest vmid of guestType (qemu or lxc) on node with
// POST /nodes/{node}/{type}, the form holding its configuration, and
// returns the task's UPID.
func (c *Client) CreateGuest(ctx context.Context, node, guestType string, vmid int, form map[string]string) (string, error) {
	values := url.Values{}
	for k, v := range form {
		values.Set(k, v)
	}
	values.Set("vmid", strconv.Itoa(vmid))
	var upid string
	if err := c.post(ctx, TaskWrite, "/nodes/"+url.PathEscape(node)+"/"+url.PathEscape(guestType), values, &upid); err != nil {
		return "", err
	}
	return upid, nil
}

// CloneGuest clones the guest with POST .../clone and returns the task's UPID.
func (c *Client) CloneGuest(ctx context.Context, g GuestRef, form url.Values) (string, error) {
	var upid string
	if err := c.post(ctx, TaskWrite, g.path("/clone"), form, &upid); err != nil {
		return "", err
	}
	return upid, nil
}

// MigrateGuest moves the guest to another node with POST .../migrate and
// returns the task's UPID.
func (c *Client) MigrateGuest(ctx context.Context, g GuestRef, form url.Values) (string, error) {
	var upid string
	if err := c.post(ctx, TaskWrite, g.path("/migrate"), form, &upid); err != nil {
		return "", err
	}
	return upid, nil
}

// AgentExecStatus is the state of a command started through the QEMU
// guest agent.
type AgentExecStatus struct {
	Exited       int    `json:"exited"`
	ExitCode     *int   `json:"exitcode"`
	OutData      string `json:"out-data"`
	ErrData      string `json:"err-data"`
	OutTruncated int    `json:"out-truncated"`
	ErrTruncated int    `json:"err-truncated"`
}

// AgentExec starts command (program and arguments) in a VM through the QEMU
// guest agent with POST .../agent/exec, input fed to its stdin, and returns
// the process ID for AgentExecStatus.
func (c *Client) AgentExec(ctx context.Context, g GuestRef, command []string, input string) (int64, error) {
	form := url.Values{"command": command}
	if input != "" {
		form.Set("input-data", input)
	}
	var out struct {
		PID int64 `json:"pid"`
	}
	if err := c.post(ctx, AgentWrite, g.path("/agent/exec"), form, &out); err != nil {
		return 0, err
	}
	return out.PID, nil
}

// AgentExecStatus reads the state of guest agent process pid with
// GET .../agent/exec-status.
func (c *Client) AgentExecStatus(ctx context.Context, g GuestRef, pid int64) (AgentExecStatus, error) {
	var status AgentExecStatus
	query := url.Values{"pid": {strconv.FormatInt(pid, 10)}}
	if err := c.get(forAction(ctx), g.path("/agent/exec-status"), query, &status); err != nil {
		return AgentExecStatus{}, err
	}
	return status, nil
}

// GuestSnapshots lists the guest's snapshots with GET .../snapshot,
// including the "current" pseudo-snapshot Proxmox appends.
func (c *Client) GuestSnapshots(ctx context.Context, g GuestRef) ([]json.RawMessage, error) {
	var out []json.RawMessage
	if err := c.get(ctx, g.path("/snapshot"), nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// CreateSnapshot takes snapshot name of the guest with POST .../snapshot;
// vmstate (VMs only) saves the RAM too. It returns the task's UPID.
func (c *Client) CreateSnapshot(ctx context.Context, g GuestRef, name, description string, vmstate bool) (string, error) {
	form := url.Values{"snapname": {name}}
	if description != "" {
		form.Set("description", description)
	}
	if vmstate {
		form.Set("vmstate", "1")
	}
	var upid string
	if err := c.post(ctx, TaskWrite, g.path("/snapshot"), form, &upid); err != nil {
		return "", err
	}
	return upid, nil
}

// DeleteSnapshot removes snapshot name with DELETE .../snapshot/{name} and
// returns the task's UPID.
func (c *Client) DeleteSnapshot(ctx context.Context, g GuestRef, name string) (string, error) {
	var upid string
	if err := c.del(ctx, TaskWrite, g.path("/snapshot/"+url.PathEscape(name)), nil, &upid); err != nil {
		return "", err
	}
	return upid, nil
}

// RollbackSnapshot resets the guest to snapshot name with
// POST .../snapshot/{name}/rollback and returns the task's UPID.
func (c *Client) RollbackSnapshot(ctx context.Context, g GuestRef, name string) (string, error) {
	var upid string
	if err := c.post(ctx, TaskWrite, g.path("/snapshot/"+url.PathEscape(name)+"/rollback"), url.Values{}, &upid); err != nil {
		return "", err
	}
	return upid, nil
}
