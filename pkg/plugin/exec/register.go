// Package exec registers the Proxmox shell capability: node shells and
// container shells over SSH or through PVE's termproxy (the API console),
// as the person chooses, and VM serial consoles through termproxy.
package exec

import (
	"errors"
	"fmt"
	"os"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	sdkexec "github.com/omniviewdev/plugin-sdk/pkg/v1/exec"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/sshsection"
)

const (
	pluginID     = "proxmox"
	keyNode      = "proxmox::v1::Node"
	keyContainer = "proxmox::v1::Container"
	keyVM        = "proxmox::v1::VirtualMachine"

	// ParamSerial selects the serial interface (serial0..serial3) of a VM
	// console. Defaults to serial0.
	ParamSerial = "serial"
	// ParamMode selects how a node or container shell opens: ssh or
	// termproxy. It is required; nothing chooses for the person.
	ParamMode = "mode"
)

// Register adds the exec capability to plugin.
func Register(plugin *sdk.Plugin) {
	if err := sdkexec.RegisterPlugin(plugin, sdkexec.PluginOpts{Handlers: handlers(connectionClient, connectionManager)}); err != nil {
		panic(fmt.Sprintf("register proxmox exec capability: %v", err))
	}
}

// clientFunc returns the API client for a session's connection; tests inject
// one pointing at a fake server.
type clientFunc func(ctx *types.PluginContext) (*proxmox.Client, error)

func connectionClient(ctx *types.PluginContext) (*proxmox.Client, error) {
	if ctx == nil {
		return nil, errors.New("no plugin context")
	}
	return proxmox.ClientForConnection(ctx.Connection)
}

// handlers lists one handler per shell-capable kind. DefaultCommand only
// labels the session: the mode decides what runs (a login shell or `pct
// enter` over SSH; for termproxy PVE decides: login for nodes, the container
// console, `qm terminal` on a VM serial port). The host opens a shell only
// with exactly the parameters a handler declares in its selectors; the UI's
// shellParams sends the same.
func handlers(clients clientFunc, managers managerFunc) []sdkexec.Handler {
	modes := sdkaction.TargetBuilder{Selectors: map[string]string{ParamMode: ""}}
	return []sdkexec.Handler{
		{
			Plugin:         pluginID,
			Resource:       keyNode,
			DefaultCommand: []string{"login"},
			TTYHandler:     modeHandler(managers, shellHandler(clients, managers, nodeTarget), sshHandler(managers, clients, nodeTarget)),
			HandlesResize:  true,
			TargetBuilder:  modes,
		},
		{
			Plugin:         pluginID,
			Resource:       keyContainer,
			DefaultCommand: []string{"lxc-console"},
			TTYHandler: modeHandler(managers, shellHandler(clients, managers, guestTarget(guestLXC)),
				sshHandler(managers, clients, guestTarget(guestLXC))),
			HandlesResize: true,
			TargetBuilder: modes,
		},
		{
			Plugin:         pluginID,
			Resource:       keyVM,
			DefaultCommand: []string{"qm", "terminal"},
			TTYHandler:     shellHandler(clients, nil, guestTarget(guestQemu)),
			HandlesResize:  true,
			TargetBuilder:  sdkaction.TargetBuilder{Selectors: map[string]string{ParamSerial: ""}},
		},
	}
}

// modeHandler opens the shell in the mode the request names, and refuses a
// request that names none or another: it never picks one by itself.
func modeHandler(managers managerFunc, termproxy, ssh sdkexec.TTYHandlerFunc) sdkexec.TTYHandlerFunc {
	return func(
		ctx *types.PluginContext,
		opts sdkexec.SessionOptions,
		tty *os.File,
		stopCh chan error,
		resize <-chan sdkexec.SessionResizeInput,
	) error {
		switch opts.Params[ParamMode] {
		case sshsection.ShellSSH:
			return ssh(ctx, opts, tty, stopCh, resize)
		case sshsection.ShellTermproxy:
			return termproxy(ctx, opts, tty, stopCh, resize)
		}
		suggestion := "Choose Console (API) from the Shell menu."
		if m, ok := managers(ctx); ok && m.Configured() {
			suggestion = "Choose SSH or Console (API) from the Shell menu."
		}
		stopCh <- shellError(errors.New("unknown shell mode"), "Unknown shell mode",
			fmt.Sprintf("The shell mode %q is not ssh or termproxy.", opts.Params[ParamMode]), suggestion, false)
		return nil
	}
}
