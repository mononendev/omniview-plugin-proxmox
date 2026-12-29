package nodeaccess

import (
	"context"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"

	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/log/logtest"
	"github.com/omniviewdev/systems-broker/pkg/sshsection"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodeaccess/nodeaccesstest"
)

// The shared manager's records reach the plugin's log, with the cluster
// and the failure class, and without accounts or paths.
func TestManagerRecordsReachThePluginLog(t *testing.T) {
	sink := &logtest.RecordingSink{}
	previous := logging.Default()
	logging.SetDefault(logging.New(logging.Config{Backend: logging.NewSinkBackend(sink), Level: logging.NewLevelController(logging.LevelDebug)}))
	t.Cleanup(func() { logging.SetDefault(previous) })

	var config net.ListenConfig
	listener, err := config.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := uint16(listener.Addr().(*net.TCPAddr).Port)
	_ = listener.Close() // nothing answers there
	dir := nodeaccesstest.PrivateDir(t)
	_, key := nodeaccesstest.Key(t, dir)
	known := filepath.Join(dir, "known_hosts")
	a, err := New("lab", &sshsection.Section{
		User: "secretaccount", Agent: new(false), IdentityFiles: []string{key}, KnownHostsFiles: []string{known},
		Nodes: map[string]sshsection.Node{"pve1": {Address: "127.0.0.1", Port: port}},
	}, noStatus{})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if _, err = a.Acquire(context.Background(), "pve1"); err == nil {
		t.Fatal("connected to a closed port")
	}
	var found bool
	for _, r := range sink.Records() {
		text := fmt.Sprint(r.Logger, r.Message, r.Fields)
		if strings.Contains(text, "secretaccount") || strings.Contains(text, dir) {
			t.Errorf("a record carries an account or a path: %s", text)
		}
		fields := r.ToMap()
		if r.Message == "ssh connect failed" && fields["cluster_id"] == "lab" && fields["error_class"] != nil && fields["node"] == "pve1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no connect failure in the log: %+v", sink.Records())
	}
}
