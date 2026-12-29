package resource

import (
	"fmt"
	"strings"
	"testing"

	logging "github.com/omniviewdev/plugin-sdk/log"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/hostview"
)

func filters(t *testing.T, action string, input map[string]any) (hostview.Query, error) {
	t.Helper()
	value, err := resourcev2.ValueFromNative(input)
	if err != nil {
		t.Fatal(err)
	}
	return hostQuery(action, value)
}

// A failed read logs its true cause as a class, never the broker's text.
func TestAFailedReadLogsItsCause(t *testing.T) {
	_, sink := observe(t)
	_ = liveError("pve1", &client.Error{Code: v1.Code_RESOURCE_EXHAUSTED, Message: "secret remote text"})
	r, ok := findLog(sink, logging.LevelWarn, "broker read failed")
	if !ok || logField(r, "node") != "pve1" || logField(r, "error_class") != "RESOURCE_EXHAUSTED" {
		t.Fatalf("%+v", sink.Records())
	}
	if strings.Contains(fmt.Sprint(r.Fields), "secret remote text") {
		t.Fatalf("the broker's text is logged: %v", r.Fields)
	}
	_ = liveError("pve1", fmt.Errorf("read: %w", hostview.ErrNoCgroupSelector))
	if r, ok := findLog(sink, logging.LevelWarn, "broker read failed"); !ok || logField(r, "error_class") == "" {
		t.Fatalf("%+v", sink.Records())
	}
}

// A view takes only its own filters, and a person's words for a guest and a
// socket state become what the broker selects by.
func TestHostViewFilters(t *testing.T) {
	q, err := filters(t, actionHostSockets, map[string]any{"name": " nginx ", "pid": int64(42), "guest": "lxc/201", "state": "listen"})
	if err != nil || q != (hostview.Query{Name: "nginx", PID: 42, Guest: hostview.Guest{Type: "lxc", VMID: 201}, State: "LISTEN"}) {
		t.Fatalf("%+v %v", q, err)
	}
	if q, err := filters(t, actionHostProcesses, map[string]any{"guest": "300"}); err != nil || q.Guest != (hostview.Guest{VMID: 300}) {
		t.Fatalf("a bare VMID: %+v %v", q, err)
	}
	for _, c := range []struct {
		action string
		input  map[string]any
	}{
		{actionHostDrives, map[string]any{"pid": int64(1)}},
		{actionHostServices, map[string]any{"guest": "300"}},
		{actionHostView, map[string]any{"guest": "300"}},
		{actionHostProcesses, map[string]any{"guest": "vm/300"}},
		{actionHostProcesses, map[string]any{"guest": "99"}},
		{actionHostProcesses, map[string]any{"pid": int64(0)}},
		{actionHostProcesses, map[string]any{"pid": int64(1) << 32}},
		{actionHostSockets, map[string]any{"state": "OPEN"}},
		{actionHostProcesses, map[string]any{"name": string(make([]byte, 257))}},
		{actionHostProcesses, map[string]any{"other": "x"}},
	} {
		if _, err := filters(t, c.action, c.input); err == nil {
			t.Errorf("%s accepted %v", c.action, c.input)
		}
	}
}
