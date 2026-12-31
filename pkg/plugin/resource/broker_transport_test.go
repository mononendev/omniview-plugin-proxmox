package resource

import (
	"context"
	"errors"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	sdkplugin "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	"github.com/omniviewdev/systems-broker/pkg/nodebroker"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodeaccess"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodeaccess/nodeaccesstest"
)

// sdkClient serves p over the SDK's own gRPC server and client, as the host
// calls the plugin: with the SDK's deadline on every action.
func sdkClient(t *testing.T, p *provider) *sdkplugin.Client {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer(sdkplugin.ServerOptions()...)
	sdkplugin.RegisterServer(server, p)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///plugin", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return sdkplugin.NewClient(conn)
}

// brokerNode is this machine as a node over an in-process SSH server that runs commands with /bin/sh, with its
// own home: the plugin deploys and runs its bundled broker here, as on a node, and nothing of it reaches the
// home of the person who runs the tests.
type brokerNode struct {
	srv       *nodeaccesstest.Server
	home      string
	user, key string
	known     string
}

func newBrokerNode(t *testing.T) brokerNode {
	t.Helper()
	if err := nodeaccess.Source.Bundled(); errors.Is(err, nodebroker.ErrNotBundled) {
		t.Skip("this build has no broker; run make broker")
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	// The library trusts a home only when every directory above it is private to the account, whatever the umask of
	// the test run: TempDir makes its numbered directory with 0777 less the umask, so the modes are set here.
	for dir := base; dir != filepath.Dir(filepath.Dir(base)); dir = filepath.Dir(dir) {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	home := filepath.Join(base, "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatal(err)
	}
	// The node's shell, and the plugin's own cache for the broker, live below the node's home.
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	dir := nodeaccesstest.PrivateDir(t)
	signer, key := nodeaccesstest.Key(t, dir)
	srv := nodeaccesstest.Start(t, signer.PublicKey())
	srv.RunCommands()
	known := filepath.Join(dir, "known_hosts")
	if err := os.WriteFile(known, []byte(srv.KnownHostsLine()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return brokerNode{srv: srv, home: home, user: me.Username, key: key, known: known}
}

// cluster starts connection "lab" on the node with the given broker section, such as "{enabled: true}".
func (n brokerNode) cluster(t *testing.T, section string) *provider {
	t.Helper()
	p, err := startedProviderWith(t, noCephPVE(nil), "    ssh:\n      user: "+n.user+"\n      agent: false\n"+
		"      identity_files: ["+n.key+"]\n      known_hosts_files: ["+n.known+"]\n"+
		"      broker: "+section+"\n"+
		"      nodes:\n        pve1: {address: 127.0.0.1, port: "+strconv.Itoa(int(n.srv.Port))+"}\n")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// brokerCluster starts connection "lab" whose node pve1 is this machine.
func brokerCluster(t *testing.T) (*provider, *nodeaccesstest.Server) {
	t.Helper()
	n := newBrokerNode(t)
	return n.cluster(t, "{enabled: true, command_lines: true}"), n.srv
}

func callOverSDK(t *testing.T, c *sdkplugin.Client, reference resourcev2.ResourceReference, action string) map[string]any {
	t.Helper()
	input, _ := resourcev2.ValueFromNative(map[string]any{})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	catalog, err := c.Catalog(ctx, resourcev2.CatalogRequest{Route: lab})
	if err != nil {
		t.Fatal(err)
	}
	ctx = resourcev2.WithCatalogRevision(ctx, catalog.Revision)
	out, err := c.Action(ctx, resourcev2.ActionRequest{Route: lab, Reference: reference, Action: action, Input: input})
	if err != nil {
		t.Fatalf("%s: %v", action, err)
	}
	native, err := resourcev2.NativeFromValue(out)
	if err != nil {
		t.Fatal(err)
	}
	return native.(map[string]any)
}

// readWhenStarted asks as a page does until the answer has values: a start of the broker is not waited for by one
// action, which answers with the progress.
func readWhenStarted(t *testing.T, c *sdkplugin.Client, reference resourcev2.ResourceReference, action string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		answer := callOverSDK(t, c, reference, action)
		if answer["available"] == true || time.Now().After(deadline) {
			return answer
		}
		if broker, _ := answer["broker"].(map[string]any); broker["state"] != "starting" && broker["state"] != "idle" {
			return answer
		}
	}
}

// Every broker action answers through the SDK's transport, whose action
// deadline is ten minutes: the broker refuses requests longer than five.
func TestBrokerActionsAnswerThroughTheSDKTransport(t *testing.T) {
	p, srv := brokerCluster(t)
	c := sdkClient(t, p)
	node := ref(typeNode, "node/pve1")
	for _, action := range []string{actionLive, actionHostProcesses, actionHostServices, actionHostSockets, actionHostDrives} {
		answer := readWhenStarted(t, c, node, action)
		if answer["available"] != true {
			t.Fatalf("%s: %v", action, answer)
		}
	}
	vm := ref(typeVM, "qemu/100")
	for _, action := range []string{actionLive, actionHostView} {
		if answer := readWhenStarted(t, c, vm, action); answer["available"] != true {
			t.Fatalf("guest %s: %v", action, answer)
		}
	}
	if answer := callOverSDK(t, c, node, actionBrokerRetry); answer["broker"] == nil {
		t.Fatalf("broker-retry: %v", answer)
	}
	if answer := callOverSDK(t, c, vm, actionBrokerRetry); answer["broker"] == nil {
		t.Fatalf("guest broker-retry: %v", answer)
	}
	if srv.Accepted() != 1 {
		t.Fatalf("%d SSH connections, want the one shared", srv.Accepted())
	}
	// Stopping the connection ends the broker on the node.
	owner := ownerOf(srv.Commands())
	if owner == "" {
		t.Fatalf("no owner in %q", srv.Commands())
	}
	if _, err := p.StopConnection(context.Background(), "lab"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for runningWith(owner) {
		if time.Now().After(deadline) {
			t.Fatal("the broker still runs after the connection stopped")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

var ownerPattern = regexp.MustCompile(`omniview-proxmox-[0-9a-f]{24}`)

func ownerOf(commands []string) string {
	for _, c := range commands {
		if m := ownerPattern.FindString(c); m != "" {
			return m
		}
	}
	return ""
}

// runningWith reports whether a process of this machine names owner.
func runningWith(owner string) bool {
	dirs, _ := os.ReadDir("/proc")
	for _, d := range dirs {
		cmdline, err := os.ReadFile(filepath.Join("/proc", d.Name(), "cmdline"))
		if err == nil && strings.Contains(string(cmdline), owner) {
			return true
		}
	}
	return false
}
