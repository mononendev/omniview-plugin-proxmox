package resource

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// fakePVE answers the guest list, guest configs and task status, and
// records write requests. Writes answer write (status, body).
type fakePVE struct {
	t          *testing.T
	mu         sync.Mutex
	writes     []recorded
	writeCode  int
	writeBody  string
	taskStatus string // "stopped" or "running"
	taskCode   int    // of task status reads, 0 for 200
	exitStatus string
	// execStatus answers successive agent exec-status reads; the last repeats.
	execStatus []string
	execReads  int
	// current answers status/current of a guest ("lxc/200") with its data; a guest without one is in the state
	// /cluster/resources lists.
	current map[string]string
	// currentAfter, when it has the guest, answers its status/current once a write was sent.
	currentAfter map[string]string
	// writeReason, when set, is the reason phrase of the status line of a write's answer, where Proxmox puts its
	// error message.
	writeReason string
	// writeRaw, when set with writeReason, is the body of that answer in place of Proxmox's JSON.
	writeRaw string
	// digest is the config's digest, "d1" until a write sets changedDigest.
	digest        string
	changedDigest string
	// execStatusCode, when set, answers the agent's exec-status reads.
	execStatusCode int
	// active is the node's list of the active tasks of a guest, as JSON items.
	active []string
	// haResource answers the read of the guest's HA resource, haCode a refused read; none is Proxmox's 500 for a
	// guest that HA does not manage.
	haResource string
	haCode     int
}

type recorded struct {
	method string
	path   string
	query  url.Values
	form   url.Values
}

func newFakePVE(t *testing.T) (*fakePVE, *proxmox.Client) {
	t.Helper()
	f := &fakePVE{t: t, writeCode: http.StatusOK, writeBody: `{"data":"UPID:pve2:00001:task"}`, taskStatus: "stopped", exitStatus: "OK"}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	client, err := proxmox.NewClient(proxmox.Cluster{ID: "c", URL: srv.URL, TokenID: "root@pam!t", TokenSecret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	return f, client
}

func (f *fakePVE) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api2/json")
	switch {
	case r.Method == http.MethodGet && path == "/cluster/resources":
		_, _ = w.Write([]byte(`{"data":[{"id":"qemu/100","type":"qemu","vmid":100,"node":"pve2","name":"web01","status":"running"},` +
			`{"id":"lxc/200","type":"lxc","vmid":200,"node":"pve1","name":"ct","status":"stopped"}]}`))
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/status/current"):
		parts := strings.Split(path, "/")
		guest := parts[3] + "/" + parts[4]
		data, ok := f.currentAfter[guest]
		if !ok || len(f.writes) == 0 {
			data, ok = f.current[guest]
		}
		if !ok {
			data = map[string]string{"qemu/100": `{"status":"running"}`, "lxc/200": `{"status":"stopped"}`}[guest]
		}
		_, _ = w.Write([]byte(`{"data":` + data + `}`))
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/config"):
		digest := f.digest
		if digest == "" {
			digest = "d1"
		}
		_, _ = w.Write([]byte(`{"data":{"cores":2,"scsi0":"local-lvm:vm-100-disk-0,size=8G","digest":"` + digest + `"}}`))
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/cluster/ha/resources/"):
		switch sid := strings.TrimPrefix(path, "/cluster/ha/resources/"); {
		case f.haCode == http.StatusForbidden:
			answerWithReason(w, f.haCode, "Permission check failed (/, Sys.Audit)", `{"data":null}`)
		case f.haResource == "":
			answerWithReason(w, http.StatusInternalServerError, "no such resource '"+sid+"'", `{"data":null}`)
		default:
			_, _ = w.Write([]byte(`{"data":` + f.haResource + `}`))
		}
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/tasks") && r.URL.Query().Get("source") == "active":
		_, _ = w.Write([]byte(`{"data":[` + strings.Join(f.active, ",") + `]}`))
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/snapshot"):
		_, _ = w.Write([]byte(`{"data":[{"name":"pre","description":"before","snaptime":1700000000},{"name":"current","running":1}]}`))
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/agent/exec-status") && f.execStatusCode != 0:
		answerWithReason(w, f.execStatusCode, "Permission check failed", `{"data":null}`)
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/agent/exec-status"):
		f.execReads++
		_, _ = w.Write([]byte(`{"data":` + f.execStatus[min(f.execReads, len(f.execStatus))-1] + `}`))
	case r.Method == http.MethodGet && path == "/nodes/pve2/qemu/100/pending":
		_, _ = w.Write([]byte(`{"data":[{"key":"cores","value":"2","pending":"4"},{"key":"net0","value":"old","delete":2},{"key":"name","value":"web01"}]}`))
	case r.Method == http.MethodGet && strings.Contains(path, "/tasks/"):
		if !strings.HasSuffix(path, "/tasks/UPID:pve2:00001:task/status") {
			f.t.Errorf("task polled at %s", path)
		}
		if f.taskCode != 0 {
			w.WriteHeader(f.taskCode)
			return
		}
		_, _ = w.Write([]byte(`{"data":{"status":"` + f.taskStatus + `","exitstatus":"` + f.exitStatus + `"}}`))
	default:
		body, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(body))
		f.writes = append(f.writes, recorded{method: r.Method, path: path, query: r.URL.Query(), form: form})
		if f.changedDigest != "" {
			f.digest = f.changedDigest
		}
		if f.writeReason != "" {
			body := f.writeRaw
			if body == "" {
				body = `{"data":null}`
			}
			answerWithReason(w, f.writeCode, f.writeReason, body)
			return
		}
		w.WriteHeader(f.writeCode)
		_, _ = w.Write([]byte(f.writeBody))
	}
}

// answerWithReason writes the status line itself, as Proxmox does: its error message is the reason phrase.
func answerWithReason(w http.ResponseWriter, code int, reason, body string) {
	conn, buf, err := w.(http.Hijacker).Hijack()
	if err != nil {
		panic(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = fmt.Fprintf(buf, "HTTP/1.1 %d %s\r\nContent-Type: application/json;charset=UTF-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", code, reason, len(body), body)
	_ = buf.Flush()
}

var ctx = context.Background()

var (
	vms = guestKind(typeVM, "Virtual Machines", "virtual machine", "qemu")
	cts = guestKind(typeContainer, "Containers", "container", "lxc")
)

func opError(t *testing.T, k *kind, err error) *resourcev2.ResourceOperationError {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	var opErr *resourcev2.ResourceOperationError
	if !errors.As(k.ClassifyError(err), &opErr) {
		t.Fatalf("not classified: %v", err)
	}
	return opErr
}

func ref(typ, id string) resourcev2.ResourceReference {
	return reference(providerID, "test-authority", typ, id)
}

func act(k *kind, client *proxmox.Client, action, id string) (map[string]any, error) {
	return actWith(k, client, action, id, nil)
}

func actWith(k *kind, client *proxmox.Client, action, id string, params map[string]any) (map[string]any, error) {
	var input resourcev2.Value
	if params != nil {
		var err error
		if input, err = resourcev2.ValueFromNative(params); err != nil {
			return nil, err
		}
	}
	v, err := k.registration().Action(ctx, client, resourcev2.ActionRequest{
		Route: resourcev2.AccessRoute{Connection: "c"}, Reference: ref(k.typ, id), Action: action, Input: input,
	})
	if err != nil {
		return nil, err
	}
	native, err := resourcev2.NativeFromValue(v)
	if err != nil {
		return nil, err
	}
	return native.(map[string]any), nil
}

func mutate(k *kind, client *proxmox.Client, op, id string, input map[string]any) (resourcev2.Record, error) {
	in, err := resourcev2.ValueFromNative(input)
	if err != nil {
		return resourcev2.Record{}, err
	}
	return k.registration().Mutate(ctx, client, resourcev2.MutationRequest{
		Route: resourcev2.AccessRoute{Connection: "c"}, Reference: ref(k.typ, id), Operation: op, Input: in,
	})
}

// kindExpectation is the write surface one type declares.
type kindExpectation struct {
	writes    []resourcev2.Operation
	actions   string
	dangerous []string
	watched   bool
}

func TestKindsDeclareTheirWrites(t *testing.T) {
	guestWrites := []resourcev2.Operation{
		resourcev2.OperationAction, resourcev2.OperationCreate, resourcev2.OperationDelete,
	}
	want := map[string]kindExpectation{
		typeNode: {
			writes: []resourcev2.Operation{resourcev2.OperationAction}, watched: true,
			actions: "ssh-state,ssh-check-host-key,ssh-trust-host-key,live,broker-retry,broker-cancel,broker-kept,broker-remove-kept,host-processes,host-services,host-sockets,host-drives",
		},
		typeVM: {
			writes: guestWrites, watched: true, dangerous: []string{"stop", "guest-exec", "delete-snapshot"},
			actions: "start,shutdown,reboot,stop,suspend,resume,migrate,clone,guest-exec,pending,delete-snapshot,config,update-config,live,host-view,broker-retry,broker-cancel",
		},
		typeContainer: {
			writes: guestWrites, watched: true, dangerous: []string{"stop", "delete-snapshot"},
			actions: "start,shutdown,reboot,stop,migrate,clone,delete-snapshot,config,update-config,live,host-view,broker-retry,broker-cancel",
		},
		typeSnapshot: {
			writes:    []resourcev2.Operation{resourcev2.OperationAction, resourcev2.OperationCreate, resourcev2.OperationDelete},
			dangerous: []string{"rollback"}, actions: "rollback",
		},
	}
	allWrites := []resourcev2.Operation{
		resourcev2.OperationAction, resourcev2.OperationCreate, resourcev2.OperationMutationUpdate, resourcev2.OperationDelete,
	}
	hidden := []string{"delete-snapshot", "config", "pending", "update-config", "ssh-state", "ssh-check-host-key", "ssh-trust-host-key", "live", "broker-retry", "broker-cancel", "broker-kept", "broker-remove-kept", "host-processes", "host-services", "host-sockets", "host-drives", "host-view"}
	for _, k := range append(append([]*kind{}, staticKinds...), cephKinds...) {
		exp, ok := want[k.typ]
		if !ok {
			exp = kindExpectation{watched: true}
		}
		r := k.registration()
		var declared []resourcev2.Operation
		for _, c := range k.resourceType().Capabilities {
			declared = append(declared, c.Operation)
		}
		for _, op := range allWrites {
			if got, w := containsOp(declared, op), containsOp(exp.writes, op); got != w {
				t.Errorf("%s: declares %s = %v, want %v", k.typ, op, got, w)
			}
		}
		if got := containsOp(declared, resourcev2.OperationSourceUpdates); got != exp.watched || (r.Source != nil) != exp.watched {
			t.Errorf("%s: source = %v/%v, want %v", k.typ, got, r.Source != nil, exp.watched)
		}
		mutates := slices.ContainsFunc(exp.writes, func(op resourcev2.Operation) bool { return op != resourcev2.OperationAction })
		if (r.Mutate != nil) != mutates {
			t.Errorf("%s: mutate registered = %v", k.typ, r.Mutate != nil)
		}
		if (r.Action != nil) != (exp.actions != "") {
			t.Errorf("%s: action registered = %v", k.typ, r.Action != nil)
		}
		var ids []string
		for _, a := range r.Actions {
			if a.Scope != sdkaction.ScopeInstance {
				t.Errorf("%s %s: scope %q", k.typ, a.ID, a.Scope)
			}
			if a.ParamsSchema == nil {
				t.Errorf("%s %s: no params schema", k.typ, a.ID)
			}
			if destructive := a.Effect == sdkaction.EffectDestructive; destructive != slices.Contains(exp.dangerous, a.ID) {
				t.Errorf("%s %s: effect %q", k.typ, a.ID, a.Effect)
			}
			if a.Hidden != slices.Contains(hidden, a.ID) {
				t.Errorf("%s %s: hidden %v", k.typ, a.ID, a.Hidden)
			}
			// An agent must not open an SSH connection, start a broker or approve a host key.
			if (strings.HasPrefix(a.ID, "ssh-") || strings.HasPrefix(a.ID, "host-") || a.ID == "live" || strings.HasPrefix(a.ID, "broker-")) && (a.AgentEligible() || a.Presentation == nil || a.Presentation.Agent == nil || *a.Presentation.Agent) {
				t.Errorf("%s %s: offered to agents", k.typ, a.ID)
			}
			if a.Effect != sdkaction.EffectRead && a.Effect != sdkaction.EffectWrite && a.Effect != sdkaction.EffectDestructive {
				t.Errorf("%s %s: effect %q", k.typ, a.ID, a.Effect)
			}
			ids = append(ids, a.ID)
		}
		if got := strings.Join(ids, ","); got != exp.actions {
			t.Errorf("%s: actions %s, want %s", k.typ, got, exp.actions)
		}

	}
}

func containsOp(ops []resourcev2.Operation, op resourcev2.Operation) bool {
	for _, o := range ops {
		if o == op {
			return true
		}
	}
	return false
}

func TestLifecycleActionPostsAndWaitsForTask(t *testing.T) {
	f, client := newFakePVE(t)

	res, err := act(vms, client, "start", "qemu/100")
	if err != nil {
		t.Fatal(err)
	}
	if res["message"] != "Started web01 (qemu/100)." || res["upid"] != "UPID:pve2:00001:task" {
		t.Fatalf("unexpected result %+v", res)
	}
	if len(f.writes) != 1 || f.writes[0].method != http.MethodPost || f.writes[0].path != "/nodes/pve2/qemu/100/status/start" {
		t.Fatalf("unexpected writes %+v", f.writes)
	}

	f.exitStatus = "can't lock file '/var/lock/qemu-server/lock-100.conf' - got timeout"
	_, err = act(vms, client, "stop", "qemu/100")
	opErr := opError(t, vms, err)
	// The task ran and ended with an error: it may have done a part, so no class of a refusal.
	if opErr.Code != "PROVIDER_ERROR" || opErr.Title != "Task failed" || !strings.Contains(opErr.Message, "got timeout") || !strings.Contains(opErr.Message, "What the task did before the error stays") {
		t.Fatalf("unexpected error %+v", opErr)
	}
	if f.writes[1].path != "/nodes/pve2/qemu/100/status/stop" {
		t.Fatalf("stop posted to %s", f.writes[1].path)
	}
}

func TestLifecycleActionStillRunningAfterBound(t *testing.T) {
	f, client := newFakePVE(t)
	f.taskStatus = "running"
	f.exitStatus = ""
	defer func(d time.Duration) { taskWaitBound = d }(taskWaitBound)
	taskWaitBound = 50 * time.Millisecond

	res, err := act(vms, client, "shutdown", "qemu/100")
	if err != nil {
		t.Fatal(err)
	}
	if msg, _ := res["message"].(string); !strings.Contains(msg, "still running") {
		t.Fatalf("unexpected result %+v", res)
	}
}

func TestActionRejectsOtherKindsAndUnknownActions(t *testing.T) {
	_, client := newFakePVE(t)

	_, err := act(cts, client, "start", "qemu/100")
	if opErr := opError(t, cts, err); opErr.Code != "NOT_FOUND" {
		t.Fatalf("container kind acted on a VM: %+v", opErr)
	}
	_, err = act(cts, client, "suspend", "lxc/200")
	if opErr := opError(t, cts, err); opErr.Code != "UNSUPPORTED" {
		t.Fatalf("container suspend: %+v", opErr)
	}
}

func TestConfigActionReturnsConfigDigestAndNode(t *testing.T) {
	_, client := newFakePVE(t)

	res, err := act(vms, client, "config", "qemu/100")
	if err != nil {
		t.Fatal(err)
	}
	config, _ := res["config"].(map[string]any)
	if res["digest"] != "d1" || res["node"] != "pve2" || config["cores"] != int64(2) {
		t.Fatalf("unexpected result %+v", res)
	}
	if _, ok := config["digest"]; ok {
		t.Fatal("digest left in config")
	}
}

func TestPendingActionReturnsCurrentAndPendingValues(t *testing.T) {
	_, client := newFakePVE(t)
	res, err := act(vms, client, "pending", "qemu/100")
	if err != nil {
		t.Fatal(err)
	}
	entries, ok := res["entries"].([]any)
	if !ok || len(entries) != 3 {
		t.Fatalf("unexpected entries: %#v", res["entries"])
	}
	first := entries[0].(map[string]any)
	deleted := entries[1].(map[string]any)
	if first["value"] != "2" || first["pending"] != "4" || deleted["delete"] != int64(2) {
		t.Fatalf("unexpected pending values: %#v", entries)
	}
	if _, err := act(cts, client, "pending", "lxc/200"); err == nil {
		t.Fatal("pending action must not be available for containers")
	}
}

func TestDeleteDestroysStoppedGuestAndWaits(t *testing.T) {
	f, client := newFakePVE(t)

	rec, err := mutate(cts, client, "delete", "lxc/200", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Reference.Address.ID != "lxc/200" || rec.Body.Map["name"].String != "ct" {
		t.Fatalf("unexpected result %+v", rec)
	}
	w := f.writes[0]
	if w.method != http.MethodDelete || w.path != "/nodes/pve1/lxc/200" ||
		w.query.Get("purge") != "1" || w.query.Get("destroy-unreferenced-disks") != "1" {
		t.Fatalf("unexpected delete %+v", w)
	}
}

func TestDeleteRefusesAGuestThatIsNotStopped(t *testing.T) {
	f, client := newFakePVE(t)

	_, err := mutate(vms, client, "delete", "qemu/100", map[string]any{})
	if opErr := opError(t, vms, err); opErr.Code != "CONFLICT" || !strings.Contains(opErr.Message, "Stop the virtual machine") {
		t.Fatalf("delete of a running guest: %+v", opErr)
	}
	if len(f.writes) != 0 {
		t.Fatalf("a refused delete wrote %+v", f.writes)
	}
}

// A delete reads the state of the guest itself right before it: /cluster/resources can be some seconds old.
func TestDeleteReadsTheStateOfTheGuestRightBeforeIt(t *testing.T) {
	f, client := newFakePVE(t)
	f.current = map[string]string{"lxc/200": `{"status":"running"}`}
	_, err := mutate(cts, client, "delete", "lxc/200", map[string]any{})
	if opErr := opError(t, cts, err); opErr.Code != "CONFLICT" || opErr.Message != "Stop the container before deleting it." {
		t.Fatalf("delete of a container started since it was listed: %+v", opErr)
	}
	f.current = map[string]string{"lxc/200": `{"status":"stopped","lock":"backup"}`}
	_, err = mutate(cts, client, "delete", "lxc/200", map[string]any{})
	if opErr := opError(t, cts, err); opErr.Code != "CONFLICT" || !strings.Contains(opErr.Message, "locked (backup)") {
		t.Fatalf("delete of a locked container: %+v", opErr)
	}
	if len(f.writes) != 0 {
		t.Fatalf("a refused delete wrote %+v", f.writes)
	}
}

// Proxmox answers a write that it does not run with an error status and no task: nothing was done. Only an answer
// that was lost on the way leaves the outcome unknown.
func TestAWriteThatProxmoxRefusedWasNotMade(t *testing.T) {
	snaps := snapshotKind()
	for _, c := range []struct {
		name, reason, raw, exit string
		// current is the VM's status/current, stopped when empty.
		current string
		code    int
		write   func(*proxmox.Client) error
		refused bool
		k       *kind
		message string
	}{
		// The answers of the sandbox node (PVE 9.3) and of qemu-server's source.
		{name: "delete of a container started meanwhile", code: 500, reason: "unable to destroy CT 200 - container is running", k: cts, refused: true,
			message: "Stop the container before deleting it.",
			write:   func(c *proxmox.Client) error { _, err := mutate(cts, c, "delete", "lxc/200", nil); return err }},
		{name: "delete of a VM started meanwhile", code: 500, reason: "VM 100 is running - destroy failed", k: vms, refused: true,
			message: "Stop the virtual machine before deleting it.",
			write:   func(c *proxmox.Client) error { _, err := mutate(vms, c, "delete", "qemu/100", nil); return err }},
		{name: "start of a container whose configuration is gone", code: 500, reason: "Configuration file 'nodes/pve1/lxc/200.conf' does not exist", k: cts, refused: true,
			message: "Configuration file 'nodes/pve1/lxc/200.conf' does not exist",
			write:   func(c *proxmox.Client) error { _, err := act(cts, c, "start", "lxc/200"); return err }},
		// Proxmox answers a write to a locked guest with a task, which fails: a task that ran is no proof, nor is a
		// guest that holds a lock before and after it.
		{name: "start of a locked VM", exit: "VM is locked (backup)", current: `{"status":"stopped","lock":"backup"}`, k: vms, message: "VM is locked (backup)",
			write: func(c *proxmox.Client) error { _, err := act(vms, c, "start", "qemu/100"); return err }},
		{name: "delete of a snapshot that is gone", exit: "snapshot 'pre' does not exist", k: snaps, message: "snapshot 'pre' does not exist",
			write: func(c *proxmox.Client) error { _, err := mutate(snaps, c, "delete", "qemu/100/pre", nil); return err }},
		{name: "a gateway that timed out", code: 504, reason: "Gateway Timeout", k: cts,
			write: func(c *proxmox.Client) error { _, err := act(cts, c, "start", "lxc/200"); return err }},
		{name: "a 500 without Proxmox's reason", code: 500, reason: "Internal Server Error", k: cts,
			write: func(c *proxmox.Client) error { _, err := act(cts, c, "start", "lxc/200"); return err }},
		{name: "a proxy's 500 page", code: 500, reason: "CT is locked (backup)", raw: "<html><body>error</body></html>", k: cts,
			write: func(c *proxmox.Client) error { _, err := act(cts, c, "start", "lxc/200"); return err }},
		{name: "a proxy's empty 500", code: 500, reason: "CT is locked (backup)", raw: " ", k: cts,
			write: func(c *proxmox.Client) error { _, err := act(cts, c, "start", "lxc/200"); return err }},
		{name: "a proxy that found Proxmox unavailable", code: 503, reason: "Service Unavailable", k: cts,
			write: func(c *proxmox.Client) error { _, err := act(cts, c, "start", "lxc/200"); return err }},
		{name: "Cloudflare's unknown answer", code: 520, reason: "Unknown Error", k: cts,
			write: func(c *proxmox.Client) error { _, err := act(cts, c, "start", "lxc/200"); return err }},
		{name: "Cloudflare's timeout of the origin", code: 524, reason: "A Timeout Occurred", k: cts,
			write: func(c *proxmox.Client) error { _, err := act(cts, c, "start", "lxc/200"); return err }},
		{name: "a request timeout", code: 408, reason: "Request Timeout", k: cts,
			write: func(c *proxmox.Client) error { _, err := act(cts, c, "start", "lxc/200"); return err }},
		{name: "pveproxy that could not reach the node", code: 595, reason: "Errors during connection establishment, proxy handshake", k: cts, refused: true,
			write: func(c *proxmox.Client) error { _, err := act(cts, c, "start", "lxc/200"); return err }},
		{name: "pveproxy that has no such method", code: 501, reason: "Method 'POST /nodes/pve1/lxc/200/status/start' not implemented", k: cts, refused: true,
			write: func(c *proxmox.Client) error { _, err := act(cts, c, "start", "lxc/200"); return err }},
		{name: "a missing privilege", code: 403, reason: "Permission check failed (/vms/200, VM.PowerMgmt)", k: cts, refused: true,
			write: func(c *proxmox.Client) error { _, err := act(cts, c, "start", "lxc/200"); return err }},
		{name: "a proxy to the node that timed out", code: 596, reason: "Connection timed out", k: vms,
			write: func(c *proxmox.Client) error { _, err := act(vms, c, "stop", "qemu/100"); return err }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, client := newFakePVE(t)
			f.current = map[string]string{"qemu/100": cmp.Or(c.current, `{"status":"stopped"}`)}
			if c.code != 0 {
				f.writeCode, f.writeReason, f.writeRaw = c.code, c.reason, c.raw
			} else {
				f.exitStatus = c.exit
			}
			err := c.write(client)
			if got := resourcev2.IsWriteRefused(err); got != c.refused {
				t.Fatalf("refused = %v, want %v: %v", got, c.refused, err)
			}
			if len(f.writes) != 1 {
				t.Fatalf("writes %+v", f.writes)
			}
			if c.message != "" {
				if opErr := opError(t, c.k, err); !strings.Contains(opErr.Message, c.message) {
					t.Fatalf("message %q, want %q", opErr.Message, c.message)
				}
			}
		})
	}
}

func TestUpdateConfigEncodesChanges(t *testing.T) {
	f, client := newFakePVE(t)
	f.writeBody = `{"data":null}`

	input := map[string]any{
		"cores": 4, "memory": 2048.5, "onboot": true, "protection": false, "hostname": "ct2",
		"description": "", "tags": nil, "digest": "d1",
	}
	res, err := actWith(cts, client, actionUpdateConfig, "lxc/200", input)
	if err != nil {
		t.Fatal(err)
	}
	if res["message"] != "Updated the configuration of ct (lxc/200)." {
		t.Fatalf("unexpected result %+v", res)
	}
	w := f.writes[0]
	want := url.Values{
		"cores": {"4"}, "memory": {"2048.5"}, "onboot": {"1"}, "protection": {"0"}, "hostname": {"ct2"},
		"delete": {"description,tags"}, "digest": {"d1"},
	}
	if w.method != http.MethodPut || w.path != "/nodes/pve1/lxc/200/config" || w.form.Encode() != want.Encode() {
		t.Fatalf("unexpected update %s %s %v", w.method, w.path, w.form)
	}

	_, err = actWith(cts, client, actionUpdateConfig, "lxc/200", map[string]any{"net0": map[string]any{"x": 1}})
	opErr := opError(t, cts, err)
	if opErr.Code != "INVALID_INPUT" || opErr.Fields["/net0"] == "" {
		t.Fatalf("nested value: %+v", opErr)
	}
}

func TestGuestsDeclareNoUpdateMutation(t *testing.T) {
	_, client := newFakePVE(t)
	_, err := mutate(vms, client, "update", "qemu/100", map[string]any{"cores": 2})
	if opErr := opError(t, vms, err); opErr.Code != "UNSUPPORTED" {
		t.Fatalf("update mutation: %+v", opErr)
	}
	for _, c := range vms.resourceType().Capabilities {
		if c.Operation == resourcev2.OperationMutationUpdate {
			t.Fatal("guests still declare mutationUpdate")
		}
	}
}

func TestWriteErrorsAreClassified(t *testing.T) {
	f, client := newFakePVE(t)

	f.writeCode, f.writeBody = http.StatusForbidden, `{"data":null}`
	_, err := act(vms, client, "reboot", "qemu/100")
	opErr := opError(t, vms, err)
	if opErr.Code != "FORBIDDEN" || !strings.Contains(opErr.Message, "VM.PowerMgmt") ||
		len(opErr.Suggestions) != 1 || !strings.Contains(opErr.Suggestions[0], "PVEVMAdmin") {
		t.Fatalf("reboot 403: %+v", opErr)
	}
	_, err = mutate(cts, client, "delete", "lxc/200", map[string]any{})
	if opErr := opError(t, cts, err); opErr.Code != "FORBIDDEN" || !strings.Contains(opErr.Message, "VM.Allocate") {
		t.Fatalf("delete 403: %+v", opErr)
	}
	_, err = actWith(vms, client, actionUpdateConfig, "qemu/100", map[string]any{"cores": 2})
	if opErr := opError(t, vms, err); opErr.Code != "FORBIDDEN" || !strings.Contains(opErr.Message, "VM.Config.") {
		t.Fatalf("update 403: %+v", opErr)
	}

	f.writeCode = http.StatusBadRequest
	f.writeBody = `{"data":null,"errors":{"cores":"value must have a minimum value of 1","memory":"invalid format"}}`
	// A stopped container: the 400 is the handler's last word on an unchanged configuration.
	_, err = actWith(cts, client, actionUpdateConfig, "lxc/200", map[string]any{"cores": 0})
	opErr = opError(t, cts, err)
	wantFields := map[string]string{"/cores": "value must have a minimum value of 1", "/memory": "invalid format"}
	if opErr.Code != "INVALID_INPUT" || opErr.Message != "Proxmox rejected the request (Bad Request). Nothing was saved." ||
		len(opErr.Fields) != 2 || opErr.Fields["/cores"] != wantFields["/cores"] || opErr.Fields["/memory"] != wantFields["/memory"] {
		t.Fatalf("update 400: %+v", opErr)
	}

	// A read 403 keeps the read message.
	if opErr := opError(t, vms, &proxmox.APIError{StatusCode: http.StatusForbidden}); !strings.Contains(opErr.Message, "read") {
		t.Fatalf("read 403: %+v", opErr)
	}
}

func TestActionParamHelpers(t *testing.T) {
	in, err := resourcev2.ValueFromNative(map[string]any{
		"s": "x", "b": true, "i": int64(7), "u": uint64(8), "f": 9.0, "frac": 1.5, "l": []any{"a", "b"}, "bad": []any{1},
	})
	if err != nil {
		t.Fatal(err)
	}
	params, err := actionParams(in)
	if err != nil {
		t.Fatal(err)
	}
	if s, err := stringParam(params, "s", true); err != nil || s != "x" {
		t.Fatalf("string: %q %v", s, err)
	}
	if _, err := stringParam(params, "missing", true); err == nil {
		t.Fatal("missing required string accepted")
	}
	if _, err := stringParam(params, "b", false); err == nil {
		t.Fatal("boolean accepted as string")
	}
	if b, err := boolParam(params, "b"); err != nil || !b {
		t.Fatalf("bool: %v %v", b, err)
	}
	for key, want := range map[string]int64{"i": 7, "u": 8, "f": 9} {
		if n, ok, err := intParam(params, key); err != nil || !ok || n != want {
			t.Fatalf("int %s: %d %v %v", key, n, ok, err)
		}
	}
	if _, _, err := intParam(params, "frac"); err == nil {
		t.Fatal("fraction accepted as integer")
	}
	if _, ok, err := intParam(params, "missing"); ok || err != nil {
		t.Fatal("absent integer reported present")
	}
	if l, err := stringListParam(params, "l"); err != nil || strings.Join(l, ",") != "a,b" {
		t.Fatalf("list: %v %v", l, err)
	}
	if _, err := stringListParam(params, "bad"); err == nil {
		t.Fatal("non-string list accepted")
	}

	if p, err := actionParams(resourcev2.Value{}); err != nil || len(p) != 0 {
		t.Fatalf("absent input: %v %v", p, err)
	}
	str, _ := resourcev2.ValueFromNative("x")
	if _, err := actionParams(str); err == nil {
		t.Fatal("non-object input accepted")
	}
}

func TestCreateValidatesIDAndPostsConfig(t *testing.T) {
	f, client := newFakePVE(t)

	for _, id := range []string{"lxc/100", "qemu/", "qemu/abc", "qemu/0", "qemu/0100", "100"} {
		_, err := mutate(vms, client, "create", id, map[string]any{"node": "pve2"})
		if opErr := opError(t, vms, err); opErr.Code != "INVALID_INPUT" || !strings.Contains(opErr.Message, "qemu/<vmid>") {
			t.Fatalf("%s: %+v", id, opErr)
		}
	}
	_, err := mutate(vms, client, "create", "qemu/100", map[string]any{"node": "pve2", "vmid": "999"})
	if opErr := opError(t, vms, err); opErr.Code != "INVALID_INPUT" || opErr.Message != "vmid comes from the ID." {
		t.Fatalf("vmid in input: %+v", opErr)
	}
	for _, input := range []map[string]any{{"cores": 2}, {"node": "pve2", "digest": "d"}, {"node": "pve2", "tags": nil}} {
		_, err := mutate(vms, client, "create", "qemu/100", input)
		if opErr := opError(t, vms, err); opErr.Code != "INVALID_INPUT" {
			t.Fatalf("%v: %+v", input, opErr)
		}
	}
	if len(f.writes) != 0 {
		t.Fatalf("invalid creates wrote %+v", f.writes)
	}

	rec, err := mutate(vms, client, "create", "qemu/100", map[string]any{"node": "pve2", "name": "web01", "cores": 2})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Reference.Address.ID != "qemu/100" {
		t.Fatalf("unexpected record %+v", rec)
	}
	w := f.writes[0]
	want := url.Values{"vmid": {"100"}, "name": {"web01"}, "cores": {"2"}}
	if w.method != http.MethodPost || w.path != "/nodes/pve2/qemu" || w.form.Encode() != want.Encode() {
		t.Fatalf("unexpected create %s %s %v", w.method, w.path, w.form)
	}

	f.writeCode, f.writeBody = http.StatusForbidden, `{"data":null}`
	_, err = mutate(vms, client, "create", "qemu/101", map[string]any{"node": "pve2"})
	if opErr := opError(t, vms, err); opErr.Code != "FORBIDDEN" || !strings.Contains(opErr.Message, "VM.Allocate") {
		t.Fatalf("create 403: %+v", opErr)
	}
}

func TestMigrateMapsParamsPerGuestType(t *testing.T) {
	f, client := newFakePVE(t)

	res, err := actWith(vms, client, "migrate", "qemu/100", map[string]any{"target": "pve1", "online": true, "withLocalDisks": true})
	if err != nil {
		t.Fatal(err)
	}
	if res["message"] != "Migrated web01 (qemu/100) to pve1." || res["upid"] != "UPID:pve2:00001:task" {
		t.Fatalf("unexpected result %+v", res)
	}
	want := url.Values{"target": {"pve1"}, "online": {"1"}, "with-local-disks": {"1"}}
	if w := f.writes[0]; w.path != "/nodes/pve2/qemu/100/migrate" || w.form.Encode() != want.Encode() {
		t.Fatalf("vm migrate %s %v", w.path, w.form)
	}

	if _, err := actWith(cts, client, "migrate", "lxc/200", map[string]any{"target": "pve2", "restart": true}); err != nil {
		t.Fatal(err)
	}
	want = url.Values{"target": {"pve2"}, "restart": {"1"}}
	if w := f.writes[1]; w.path != "/nodes/pve1/lxc/200/migrate" || w.form.Encode() != want.Encode() {
		t.Fatalf("container migrate %s %v", w.path, w.form)
	}

	_, err = actWith(vms, client, "migrate", "qemu/100", map[string]any{})
	if opErr := opError(t, vms, err); opErr.Code != "INVALID_INPUT" {
		t.Fatalf("migrate without target: %+v", opErr)
	}
	_, err = actWith(vms, client, "migrate", "qemu/100", map[string]any{"target": "pve1", "online": "yes"})
	if opErr := opError(t, vms, err); opErr.Code != "INVALID_INPUT" {
		t.Fatalf("migrate with a string flag: %+v", opErr)
	}
	if len(f.writes) != 2 {
		t.Fatalf("invalid migrates wrote %+v", f.writes[2:])
	}
}

func TestCloneMapsParams(t *testing.T) {
	f, client := newFakePVE(t)

	res, err := actWith(vms, client, "clone", "qemu/100", map[string]any{
		"newid": 101, "name": "web02", "target": "pve1", "full": false, "storage": "local-lvm",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res["newID"] != "qemu/101" || res["upid"] != "UPID:pve2:00001:task" {
		t.Fatalf("unexpected result %+v", res)
	}
	want := url.Values{"newid": {"101"}, "name": {"web02"}, "target": {"pve1"}, "full": {"0"}, "storage": {"local-lvm"}}
	if w := f.writes[0]; w.method != http.MethodPost || w.path != "/nodes/pve2/qemu/100/clone" || w.form.Encode() != want.Encode() {
		t.Fatalf("clone %s %v", w.path, w.form)
	}

	if _, err := actWith(cts, client, "clone", "lxc/200", map[string]any{"newid": 201, "name": "ct2"}); err != nil {
		t.Fatal(err)
	}
	if w := f.writes[1]; w.path != "/nodes/pve1/lxc/200/clone" || w.form.Encode() != (url.Values{"newid": {"201"}, "hostname": {"ct2"}}).Encode() {
		t.Fatalf("container clone %s %v", w.path, w.form)
	}

	for _, params := range []map[string]any{{}, {"newid": 99}, {"newid": "101"}} {
		_, err := actWith(vms, client, "clone", "qemu/100", params)
		if opErr := opError(t, vms, err); opErr.Code != "INVALID_INPUT" {
			t.Fatalf("%v: %+v", params, opErr)
		}
	}

	f.writeCode, f.writeBody = http.StatusForbidden, `{"data":null}`
	_, err = actWith(vms, client, "clone", "qemu/100", map[string]any{"newid": 102})
	if opErr := opError(t, vms, err); opErr.Code != "FORBIDDEN" || !strings.Contains(opErr.Message, "VM.Clone") {
		t.Fatalf("clone 403: %+v", opErr)
	}
}

func TestGuestExecPollsUntilExited(t *testing.T) {
	f, client := newFakePVE(t)
	defer func(d time.Duration) { agentPollInterval = d }(agentPollInterval)
	agentPollInterval = 5 * time.Millisecond
	f.writeBody = `{"data":{"pid":7}}`
	f.execStatus = []string{`{"exited":0}`, `{"exited":0}`, `{"exited":1,"exitcode":3,"out-data":"hello\n","err-data":"e","out-truncated":1}`}

	res, err := actWith(vms, client, "guest-exec", "qemu/100", map[string]any{"command": []any{"sh", "-c", "echo hello; exit 3"}, "inputData": "in"})
	if err != nil {
		t.Fatal(err)
	}
	if f.execReads != 3 || res["exited"] != true || res["exitCode"] != int64(3) || res["stdout"] != "hello\n" ||
		res["stderr"] != "e" || res["stdoutTruncated"] != true || res["stderrTruncated"] != false || res["pid"] != int64(7) {
		t.Fatalf("unexpected result after %d reads: %+v", f.execReads, res)
	}
	w := f.writes[0]
	if w.path != "/nodes/pve2/qemu/100/agent/exec" || strings.Join(w.form["command"], "|") != "sh|-c|echo hello; exit 3" || w.form.Get("input-data") != "in" {
		t.Fatalf("exec %s %v", w.path, w.form)
	}

	f.execStatus, f.execReads = []string{`{"exited":0}`}, 0
	res, err = actWith(vms, client, "guest-exec", "qemu/100", map[string]any{"command": []any{"sleep", "999"}, "timeoutSeconds": 1})
	if err != nil {
		t.Fatal(err)
	}
	if res["exited"] != false || res["exitCode"] != nil {
		t.Fatalf("timed out exec: %+v", res)
	}

	for _, params := range []map[string]any{{}, {"command": []any{}}, {"command": []any{1}}, {"command": []any{"ls"}, "timeoutSeconds": 101}} {
		_, err := actWith(vms, client, "guest-exec", "qemu/100", params)
		if opErr := opError(t, vms, err); opErr.Code != "INVALID_INPUT" {
			t.Fatalf("%v: %+v", params, opErr)
		}
	}
	_, err = actWith(cts, client, "guest-exec", "lxc/200", map[string]any{"command": []any{"ls"}})
	if opErr := opError(t, cts, err); opErr.Code != "UNSUPPORTED" {
		t.Fatalf("container guest-exec: %+v", opErr)
	}
}

func TestSnapshotIDsParse(t *testing.T) {
	for id, want := range map[string][2]string{
		"qemu/100/pre":  {"qemu/100", "pre"},
		"lxc/200/a_b-c": {"lxc/200", "a_b-c"},
		"qemu/100":      {},
		"qemu/100/":     {},
		"node/pve1/x":   {},
		"qemu//x":       {},
		"qemu/1/2/x":    {},
	} {
		guest, name, ok := splitSnapshotID(id)
		if ok != (want[0] != "") || guest != want[0] || name != want[1] {
			t.Errorf("%s: %q %q %v", id, guest, name, ok)
		}
	}
}

func TestSnapshotsListWithoutCurrentAndGetByID(t *testing.T) {
	_, client := newFakePVE(t)
	snaps := snapshotKind()

	entries, err := snaps.list(ctx, client)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, e := range entries {
		ids = append(ids, e.ID)
	}
	slices.Sort(ids)
	if strings.Join(ids, ",") != "lxc/200/pre,qemu/100/pre" {
		t.Fatalf("listed %v", ids)
	}

	rec, err := snaps.get(ctx, client, resourcev2.GetRequest{Reference: ref(typeSnapshot, "qemu/100/pre"), Representation: representationID})
	if err != nil {
		t.Fatal(err)
	}
	refs := rec.Body.Map[refsField].Map
	if rec.Body.Map["description"].String != "before" || refs["vm"].String != "qemu/100" || refs["node"].String != "node/pve2" {
		t.Fatalf("unexpected record %+v", rec.Body.Map)
	}
	if _, ok := refs["container"]; ok {
		t.Fatal("VM snapshot has a container ref")
	}
	for _, id := range []string{"qemu/100/current", "qemu/100/missing", "qemu/999/pre", "pre"} {
		_, err := snaps.get(ctx, client, resourcev2.GetRequest{Reference: ref(typeSnapshot, id), Representation: representationID})
		if opErr := opError(t, snaps, err); opErr.Code != "NOT_FOUND" {
			t.Fatalf("%s: %+v", id, opErr)
		}
	}
}

func TestSnapshotListSkipsTemplatesAndUnknownGuests(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path == "/api2/json/cluster/resources" {
			_, _ = w.Write([]byte(`{"data":[{"id":"qemu/100","type":"qemu","node":"pve1","template":1},` +
				`{"id":"qemu/101","type":"qemu","node":"pve2","status":"unknown"},{"id":"lxc/200","type":"lxc","node":"pve1"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"name":"current"}]}`))
	}))
	defer srv.Close()
	client, err := proxmox.NewClient(proxmox.Cluster{ID: "c", URL: srv.URL, TokenID: "root@pam!t", TokenSecret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := snapshotKind().list(ctx, client)
	if err != nil || len(entries) != 0 {
		t.Fatalf("list %+v %v", entries, err)
	}
	if strings.Join(paths, ",") != "/api2/json/cluster/resources,/api2/json/nodes/pve1/lxc/200/config,/api2/json/nodes/pve1/lxc/200/snapshot" {
		t.Fatalf("read %v", paths)
	}
}

func TestSnapshotWrites(t *testing.T) {
	f, client := newFakePVE(t)
	snaps := snapshotKind()

	for _, id := range []string{"qemu/100/1bad", "qemu/100/a", "qemu/100/has.dot", "qemu/100"} {
		_, err := mutate(snaps, client, "create", id, map[string]any{})
		if opErr := opError(t, snaps, err); opErr.Code != "INVALID_INPUT" {
			t.Fatalf("%s: %+v", id, opErr)
		}
	}
	_, err := mutate(snaps, client, "create", "lxc/200/pre", map[string]any{"vmstate": true})
	if opErr := opError(t, snaps, err); opErr.Code != "INVALID_INPUT" {
		t.Fatalf("container vmstate: %+v", opErr)
	}
	if len(f.writes) != 0 {
		t.Fatalf("invalid creates wrote %+v", f.writes)
	}

	rec, err := mutate(snaps, client, "create", "qemu/100/pre", map[string]any{"description": "before", "vmstate": true})
	if err != nil || rec.Reference.Address.ID != "qemu/100/pre" {
		t.Fatalf("create: %+v %v", rec, err)
	}
	want := url.Values{"snapname": {"pre"}, "description": {"before"}, "vmstate": {"1"}}
	if w := f.writes[0]; w.method != http.MethodPost || w.path != "/nodes/pve2/qemu/100/snapshot" || w.form.Encode() != want.Encode() {
		t.Fatalf("create %s %s %v", w.method, w.path, w.form)
	}

	rec, err = mutate(snaps, client, "delete", "qemu/100/pre", map[string]any{})
	if err != nil || rec.Body.Map["name"].String != "pre" {
		t.Fatalf("delete: %+v %v", rec, err)
	}
	if w := f.writes[1]; w.method != http.MethodDelete || w.path != "/nodes/pve2/qemu/100/snapshot/pre" {
		t.Fatalf("delete %s %s", w.method, w.path)
	}

	res, err := act(snaps, client, "rollback", "qemu/100/pre")
	if err != nil || res["upid"] != "UPID:pve2:00001:task" {
		t.Fatalf("rollback: %+v %v", res, err)
	}
	if w := f.writes[2]; w.method != http.MethodPost || w.path != "/nodes/pve2/qemu/100/snapshot/pre/rollback" {
		t.Fatalf("rollback %s %s", w.method, w.path)
	}

	f.writeCode, f.writeBody = http.StatusForbidden, `{"data":null}`
	_, err = act(snaps, client, "rollback", "qemu/100/pre")
	if opErr := opError(t, snaps, err); opErr.Code != "FORBIDDEN" || !strings.Contains(opErr.Message, "VM.Snapshot.Rollback") {
		t.Fatalf("rollback 403: %+v", opErr)
	}
}

func TestCreatesStillRunningAfterBoundAreTimeouts(t *testing.T) {
	f, client := newFakePVE(t)
	f.taskStatus, f.exitStatus = "running", ""
	defer func(d time.Duration) { taskWaitBound = d }(taskWaitBound)
	taskWaitBound = 50 * time.Millisecond

	_, err := mutate(vms, client, "create", "qemu/101", map[string]any{"node": "pve2"})
	if opErr := opError(t, vms, err); opErr.Code != "TIMEOUT" || !strings.Contains(opErr.Message, "still running") {
		t.Fatalf("guest create: %+v", opErr)
	}
	snaps := snapshotKind()
	_, err = mutate(snaps, client, "create", "qemu/100/next", map[string]any{})
	if opErr := opError(t, snaps, err); opErr.Code != "TIMEOUT" || !strings.Contains(opErr.Message, "still running") {
		t.Fatalf("snapshot create: %+v", opErr)
	}
}

func TestDeletesStillRunningAfterBoundAreTimeouts(t *testing.T) {
	f, client := newFakePVE(t)
	f.taskStatus, f.exitStatus = "running", ""
	defer func(d time.Duration) { taskWaitBound = d }(taskWaitBound)
	taskWaitBound = 50 * time.Millisecond

	_, err := mutate(cts, client, "delete", "lxc/200", nil)
	if opErr := opError(t, cts, err); opErr.Code != "TIMEOUT" || !strings.Contains(opErr.Message, "still running") {
		t.Fatalf("guest delete: %+v", opErr)
	}
	snaps := snapshotKind()
	_, err = mutate(snaps, client, "delete", "qemu/100/pre", nil)
	if opErr := opError(t, snaps, err); opErr.Code != "TIMEOUT" || !strings.Contains(opErr.Message, "still running") {
		t.Fatalf("snapshot delete: %+v", opErr)
	}
}

// Proxmox took the write. That its task cannot be followed says nothing about the result.
func TestAWriteWhoseTaskCannotBeReadHasNoKnownResult(t *testing.T) {
	f, client := newFakePVE(t)
	f.taskCode = http.StatusUnauthorized
	check := func(what string, k *kind, err error) {
		t.Helper()
		if opErr := opError(t, k, err); opErr.Code != "TIMEOUT" || !strings.Contains(opErr.Message, "UPID:pve2:00001:task") {
			t.Errorf("%s: %+v", what, opErr)
		}
	}
	_, err := act(vms, client, "stop", "qemu/100")
	check("stop", vms, err)
	_, err = mutate(cts, client, "delete", "lxc/200", nil)
	check("delete", cts, err)

	// The SDK gives every error that wraps a deadline an empty message.
	f.taskCode, f.taskStatus, f.exitStatus = 0, "running", ""
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := waitTask(short, client, "pve2", "UPID:pve2:00001:task"); errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the deadline hides the message: %v", err)
	} else {
		check("deadline", vms, err)
	}
}

func TestSnapshotOfMissingGuestNamesTheGuest(t *testing.T) {
	_, client := newFakePVE(t)
	snaps := snapshotKind()

	_, err := mutate(snaps, client, "create", "qemu/999/pre", map[string]any{})
	if opErr := opError(t, snaps, err); opErr.Code != "NOT_FOUND" || !strings.Contains(opErr.Message, "guest qemu/999 ") ||
		!strings.Contains(opErr.Message, "qemu/999/pre") {
		t.Fatalf("create: %+v", opErr)
	}
}

// A task that ran may have done a part of its work: its failure is never told
// with a class that Omniview 0.37 takes for proof that nothing was written
// (refused.go: refused, refusedRun), nor with the SDK's proof, for any write.
func TestATaskThatRanIsNeverARefusal(t *testing.T) {
	refusals := map[string]bool{"FORBIDDEN": true, "PERMISSION_DENIED": true, "UNAUTHORIZED": true, "INVALID_INPUT": true,
		"CONFLICT": true, "NOT_FOUND": true, "INVALID_REQUEST": true}
	failed := &proxmox.TaskError{UPID: "UPID:pve1:1:2:3:qmdestroy:100:root@pam:", ExitStatus: "unable to remove disk: storage 'nas' is not online"}
	for _, err := range []error{
		failed,
		&writeError{privilege: "VM.Allocate", what: "delete virtual machine qemu/100", err: failed},
		&writeError{privilege: "VM.PowerMgmt", what: "start virtual machine qemu/100", err: failed},
		&writeError{privilege: privSnapshot, what: "roll virtual machine qemu/100 back", err: failed},
	} {
		classified := vms.ClassifyError(err)
		if code := resourcev2.ErrorCode(classified); refusals[code] || resourcev2.IsWriteRefused(writeOutcome(err)) {
			t.Errorf("%v: told as a refusal (%s)", err, code)
		}
		if !strings.Contains(classified.Error(), "What the task did before the error stays") {
			t.Errorf("%v: %v", err, classified)
		}
	}
}
