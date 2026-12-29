package resource

import (
	"context"
	"errors"
	"io/fs"
	"strings"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// actionClusterFiles answers what became of each cluster file of the settings. A host says only that the connections
// could not be read, and a file that does not exist is no failure at all: the Clusters page reads the reason here.
const actionClusterFiles = "cluster-files"

var clusterFilesAction = sdkaction.Descriptor{
	ID: actionClusterFiles, Label: "Why clusters are not listed", Icon: "circle-alert", Hidden: true,
	Description: "Read the cluster files of the settings and say which could not be used, and why. For the Clusters page.",
	Scope:       sdkaction.ScopePlugin, Effect: sdkaction.EffectRead, ParamsSchema: noParams(),
	Presentation: notForAgents(),
}

func pluginActions(configFiles func() ([]string, error)) *resourcev2.PluginActionRegistration {
	return &resourcev2.PluginActionRegistration{
		Actions: []sdkaction.Descriptor{clusterFilesAction},
		Action: func(_ context.Context, request resourcev2.ActionRequest) (resourcev2.Value, error) {
			if request.Action != actionClusterFiles {
				return resourcev2.Value{}, resourcev2.NewError("UNSUPPORTED", "The plugin has no action "+request.Action+".")
			}
			files, err := configFiles()
			if err != nil {
				return resourcev2.Value{}, &resourcev2.ResourceOperationError{Code: "PROVIDER_ERROR", Title: "Setting not readable",
					Message: "The setting that lists the cluster files could not be read.", Err: err}
			}
			return clusterFilesValue(files)
		},
	}
}

// reasonWithout is err without the file it names at its start: the page names the file itself.
func reasonWithout(file string, err error) string {
	text := err.Error()
	for _, prefix := range []string{"parse " + file + ": ", "read " + file + ": ", file + ": "} {
		if rest, ok := strings.CutPrefix(text, prefix); ok {
			return rest
		}
	}
	return text
}

// clusterFilesValue is the state of each file: "read", "missing" or "failed" with its reason, and the clusters whose
// ssh section was refused. A cluster id that two files define fails the second one, as the load does.
func clusterFilesValue(files []string) (resourcev2.Value, error) {
	owner := map[string]string{}
	out := make([]any, 0, len(files))
	for _, file := range files {
		clusters, err := proxmox.LoadFile(file)
		entry := map[string]any{"file": file, "state": "read", "clusters": int64(len(clusters)), "reason": "", "newer": false}
		sections := []any{}
		if err == nil {
			for _, c := range clusters {
				if prev, dup := owner[c.ID]; dup {
					err = duplicateCluster(c.ID, prev, file)
					break
				}
				owner[c.ID] = file
				if c.SSHInvalid != "" {
					sections = append(sections, map[string]any{"cluster": c.Name, "reason": c.SSHInvalid})
				}
			}
		}
		switch {
		case errors.Is(err, fs.ErrNotExist):
			entry["state"] = "missing"
		case err != nil:
			entry["state"], entry["reason"] = "failed", reasonWithout(file, err)
			entry["newer"] = errors.Is(err, proxmox.ErrUnknownKey)
		}
		entry["ssh"] = sections
		out = append(out, entry)
	}
	return resourcev2.ValueFromNative(map[string]any{"files": out})
}
