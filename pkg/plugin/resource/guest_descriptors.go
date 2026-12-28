package resource

import (
	"encoding/json"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

const (
	actionConfig       = "config"
	actionPending      = "pending"
	actionUpdateConfig = "update-config"
	actionMigrate      = "migrate"
	actionClone        = "clone"
	actionGuestExec    = "guest-exec"
)

// Menu groups of the guest actions.
const (
	groupPower    = "power"
	groupManage   = "manage"
	groupSnapshot = "snapshot"
)

// guestAction is one lifecycle action: POST .../status/{id}.
type guestAction struct {
	id, label, icon string
	order           int32
	effect          sdkaction.Effect
	// description and confirm take the noun of the guest kind.
	description func(noun string) string
	confirm     func(noun string) string
	// done is the past-tense verb of the result message: "Started".
	done string
	// qemuOnly actions are not offered for containers.
	qemuOnly bool
	// when are the availability conditions; reason says why they fail.
	when   []sdkaction.Condition
	reason string
}

func text(s string) func(string) string { return func(string) string { return s } }

func withNoun(prefix, suffix string) func(string) string {
	return func(noun string) string { return prefix + noun + suffix }
}

// Conditions over the guest body.
func fieldEquals(field, value string) sdkaction.Condition {
	return sdkaction.Condition{
		Field: []string{field}, Op: sdkaction.ConditionEquals,
		Value: &sdkaction.Scalar{Kind: "string", String: value},
	}
}

func fieldNotEquals(field, value string) sdkaction.Condition {
	return sdkaction.Condition{
		Field: []string{field}, Op: sdkaction.ConditionNotEquals,
		Value: &sdkaction.Scalar{Kind: "string", String: value},
	}
}

func fieldPresent(field string) sdkaction.Condition {
	return sdkaction.Condition{Field: []string{field}, Op: sdkaction.ConditionPresent}
}

// notTemplate holds for every guest that is not a template (a missing
// template field holds too).
var notTemplate = sdkaction.Condition{
	Field: []string{"template"}, Op: sdkaction.ConditionNotEquals,
	Value: &sdkaction.Scalar{Kind: "int64", Int: "1"},
}

var guestActions = []guestAction{
	{
		id: "start", label: "Start", icon: "play", order: 10, effect: sdkaction.EffectWrite, done: "Started",
		description: withNoun("Start the ", "."),
		confirm:     withNoun("Starts the ", "."),
		when:        []sdkaction.Condition{fieldEquals("status", "stopped"), notTemplate},
		reason:      "Only a stopped guest that is not a template can be started.",
	},
	{
		id: "shutdown", label: "Shut down", icon: "power", order: 20, effect: sdkaction.EffectWrite, done: "Shut down",
		description: text("Shut the guest down cleanly (ACPI or the guest agent for VMs, the init system for containers)."),
		confirm:     withNoun("Asks the guest OS to shut the ", " down."),
		when:        []sdkaction.Condition{fieldEquals("status", "running"), notTemplate},
		reason:      "Only a running guest can be shut down.",
	},
	{
		id: "reboot", label: "Reboot", icon: "rotate-cw", order: 30, effect: sdkaction.EffectWrite, done: "Rebooted",
		description: text("Reboot the guest cleanly."),
		confirm:     withNoun("Asks the guest OS to restart the ", "."),
		when:        []sdkaction.Condition{fieldEquals("status", "running"), notTemplate},
		reason:      "Only a running guest can be rebooted.",
	},
	{
		id: "stop", label: "Stop", icon: "square", order: 40, effect: sdkaction.EffectDestructive, done: "Stopped",
		description: text("Stop the guest immediately, like pulling the power plug. Unsaved guest data is lost."),
		confirm: withNoun("Stops the ", " immediately, like pulling the power plug. "+
			"Unsaved data in the guest is lost."),
		when:   []sdkaction.Condition{fieldPresent("status"), fieldNotEquals("status", "stopped")},
		reason: "Only a guest that is not stopped can be stopped.",
	},
	{
		id: "suspend", label: "Suspend", icon: "pause", order: 50, effect: sdkaction.EffectWrite, done: "Suspended", qemuOnly: true,
		description: text("Pause the virtual machine's execution in memory."),
		confirm:     text("Pauses the virtual machine in memory."),
		when:        []sdkaction.Condition{fieldEquals("status", "running"), notTemplate},
		reason:      "Only a running virtual machine can be suspended.",
	},
	{
		id: "resume", label: "Resume", icon: "play", order: 60, effect: sdkaction.EffectWrite, done: "Resumed", qemuOnly: true,
		description: text("Resume a paused virtual machine."),
		confirm:     text("Resumes the paused virtual machine."),
		when: []sdkaction.Condition{
			fieldPresent("status"), fieldNotEquals("status", "running"), fieldNotEquals("status", "stopped"),
		},
		reason: "Only a paused virtual machine can be resumed.",
	},
}

// noParams is the schema of an action that takes none.
func noParams() *sdkaction.Schema {
	return &sdkaction.Schema{AdditionalProperties: new(false)}
}

// availability is the advisory availability of an action over the native body.
func availability(reason string, when ...sdkaction.Condition) *sdkaction.Availability {
	return &sdkaction.Availability{Representation: representationID, Reason: reason, When: when}
}

// descriptor builds the lifecycle descriptor for a guest kind with this noun.
func (a guestAction) descriptor(noun string) sdkaction.Descriptor {
	return sdkaction.Descriptor{
		ID: a.id, Label: a.label, Icon: a.icon, Description: a.description(noun),
		Scope: sdkaction.ScopeInstance, Effect: a.effect,
		Group: groupPower, Order: a.order,
		ParamsSchema: noParams(),
		Confirmation: &sdkaction.Confirmation{Title: a.label + " {name}?", Message: a.confirm(noun), Label: a.label},
		Availability: availability(a.reason, a.when...),
	}
}

var configAction = sdkaction.Descriptor{
	ID: actionConfig, Label: "Configuration", Icon: "file-text", Hidden: true,
	Description: "Read the guest's configuration and its digest.",
	Scope:       sdkaction.ScopeInstance, Effect: sdkaction.EffectRead, ParamsSchema: noParams(),
}

var pendingAction = sdkaction.Descriptor{
	ID: actionPending, Label: "Pending configuration", Icon: "file-diff", Hidden: true,
	Description: "Read the VM's current and pending configuration.",
	Scope:       sdkaction.ScopeInstance, Effect: sdkaction.EffectRead, ParamsSchema: noParams(),
}

var updateConfigAction = sdkaction.Descriptor{
	ID: actionUpdateConfig, Label: "Update configuration", Icon: "settings-2", Hidden: true,
	Description: "Change configuration keys of the guest. An empty string or null deletes a key; digest rejects concurrent changes.",
	Scope:       sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite,
	ParamsSchema: &sdkaction.Schema{
		Properties: map[string]sdkaction.SchemaProperty{
			"digest": {Type: sdkaction.SchemaString, Description: "Digest of the configuration the change is based on."},
		},
	},
}

var cloneAction = sdkaction.Descriptor{
	ID: actionClone, Label: "Clone", Icon: "copy",
	Description: "Clone the guest to a new VMID, optionally onto another node or storage, and wait for the copy.",
	Scope:       sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite,
	Group: groupManage, Order: 20,
	Presentation: &sdkaction.Presentation{Palette: new(true)},
	ParamsSchema: &sdkaction.Schema{
		Properties: map[string]sdkaction.SchemaProperty{
			"newid":   {Type: sdkaction.SchemaInteger, Minimum: sdkaction.Number("100"), Description: "VMID of the clone."},
			"name":    {Type: sdkaction.SchemaString, Description: "Name (hostname for containers) of the clone."},
			"target":  {Type: sdkaction.SchemaString, Description: "Node to create the clone on; default the guest's node."},
			"full":    {Type: sdkaction.SchemaBoolean, Description: "Full copy instead of a linked clone (templates only)."},
			"storage": {Type: sdkaction.SchemaString, Description: "Target storage for a full clone."},
		},
		Required: []string{"newid"},
	},
}

var guestExecAction = sdkaction.Descriptor{
	ID: actionGuestExec, Label: "Run Command", Icon: "square-terminal",
	Description: "Run a command through the QEMU guest agent and return its exit code and output. Needs the agent running in the VM. " +
		"On timeout the result has exited:false and the guest process may keep running.",
	Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectDestructive,
	Group: groupManage, Order: 30,
	Presentation: &sdkaction.Presentation{Palette: new(true)},
	Confirmation: &sdkaction.Confirmation{
		Title: "Run Command {name}?", Label: "Run Command",
		Message: "Runs a command in the virtual machine through the QEMU guest agent.",
	},
	Availability: availability("Only a running virtual machine can run a command.", fieldEquals("status", "running")),
	ParamsSchema: &sdkaction.Schema{
		Properties: map[string]sdkaction.SchemaProperty{
			"command": {
				Type: sdkaction.SchemaArray, Description: "Program and arguments; no shell is implied.",
				Items: &sdkaction.SchemaProperty{Type: sdkaction.SchemaString},
			},
			"inputData": {Type: sdkaction.SchemaString, Description: "Data written to the command's standard input."},
			"timeoutSeconds": {
				Type: sdkaction.SchemaInteger, Minimum: sdkaction.Number("1"), Maximum: sdkaction.Number("100"),
				Description: "How long to wait for the command to exit; default 30.",
			},
		},
		Required: []string{"command"},
	},
}

// migrateAction declares migrate with this guest type's options.
func (k *kind) migrateAction() sdkaction.Descriptor {
	props := map[string]sdkaction.SchemaProperty{
		"target": {Type: sdkaction.SchemaString, Description: "Node to migrate to."},
	}
	if k.guestType == "qemu" {
		props["online"] = sdkaction.SchemaProperty{Type: sdkaction.SchemaBoolean, Description: "Live-migrate a running VM."}
		props["withLocalDisks"] = sdkaction.SchemaProperty{Type: sdkaction.SchemaBoolean, Description: "Copy local disks to the target."}
	} else {
		props["restart"] = sdkaction.SchemaProperty{Type: sdkaction.SchemaBoolean, Description: "Restart-migrate a running container."}
	}
	return sdkaction.Descriptor{
		ID: actionMigrate, Label: "Migrate", Icon: "route",
		Description: "Migrate the " + k.noun + " to another node of the cluster and wait for the migration.",
		Scope:       sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite,
		Group: groupManage, Order: 10,
		Presentation: &sdkaction.Presentation{Palette: new(true)},
		ParamsSchema: &sdkaction.Schema{Properties: props, Required: []string{"target"}},
	}
}

// actions lists the lifecycle actions of this guest kind.
func (k *kind) actions() []guestAction {
	out := make([]guestAction, 0, len(guestActions))
	for _, a := range guestActions {
		if a.qemuOnly && k.guestType != "qemu" {
			continue
		}
		out = append(out, a)
	}
	return out
}

// actionDescriptors declares the lifecycle actions, migrate, clone, the
// guest agent exec (VMs), the config reads and the config update.
func (k *kind) actionDescriptors() []sdkaction.Descriptor {
	actions := k.actions()
	out := make([]sdkaction.Descriptor, 0, len(actions)+7)
	for _, a := range actions {
		out = append(out, a.descriptor(k.noun))
	}
	out = append(out, k.migrateAction(), cloneAction)
	if k.guestType == "qemu" {
		out = append(out, guestExecAction, pendingAction)
	}
	out = append(out, configAction, updateConfigAction, liveAction, hostViewAction, brokerRetryAction)
	return out
}

// rollbackAction restores a guest to a snapshot.
var rollbackAction = sdkaction.Descriptor{
	ID: actionRollback, Label: "Rollback", Icon: "history",
	Description: "Reset the guest to this snapshot. Changes made since the snapshot are lost.",
	Scope:       sdkaction.ScopeInstance, Effect: sdkaction.EffectDestructive,
	Group: groupSnapshot, Order: 10,
	Presentation: &sdkaction.Presentation{Palette: new(true)},
	Confirmation: &sdkaction.Confirmation{
		Title: "Rollback {name}?", Label: "Rollback",
		Message: "Resets the guest to this snapshot. Changes made since the snapshot are lost.",
	},
	ParamsSchema: noParams(),
}

// guestStatus reads the status of a guest body.
func guestStatus(raw json.RawMessage) (status string) {
	var head struct {
		Status string `json:"status"`
	}
	_ = json.Unmarshal(raw, &head)
	return head.Status
}
