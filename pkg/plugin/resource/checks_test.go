package resource

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/checktest"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"go.yaml.in/yaml/v3"
)

// pluginDir holds plugin.yaml: the paths of the packs, their fixtures and their
// steps start there.
const pluginDir = "../../.."

// manifestPacks reads the packs that plugin.yaml ships.
func manifestPacks(t *testing.T) []check.Pack {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(pluginDir, "plugin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Checks struct {
			Packs []string `yaml:"packs"`
		} `yaml:"checks"`
	}
	if err := yaml.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Checks.Packs) == 0 {
		t.Fatal("plugin.yaml ships no check pack")
	}
	packs := make([]check.Pack, 0, len(manifest.Checks.Packs))
	for _, path := range manifest.Checks.Packs {
		data, err := os.ReadFile(filepath.Join(pluginDir, path))
		if err != nil {
			t.Fatal(err)
		}
		pack, err := check.DecodePack(data)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		packs = append(packs, pack)
	}
	return packs
}

// Every check fires, clears and cannot tell in its fixtures, with the
// evaluator the host runs.
func TestChecks(t *testing.T) {
	checktest.Run(t, manifestPacks(t), pluginDir)
}

// Every fact that the plugin derives is read by a check of its packs: a fact
// that nothing reads is a read and a declaration for nothing.
func TestEveryFactIsReadByACheck(t *testing.T) {
	var packs strings.Builder
	for _, name := range []string{"nodes", "storage", "guests", "tasks"} {
		data, err := os.ReadFile(filepath.Join(pluginDir, "checks", name+".yaml"))
		if err != nil {
			t.Fatal(err)
		}
		packs.Write(data)
	}
	for _, typ := range []string{typeNode, typeStorage, typeVM, typeContainer, typeTask} {
		for _, f := range factsOf(typ) {
			if !strings.Contains(packs.String(), "self.facts."+f.Name) {
				t.Errorf("%s: no check reads the fact %s", typ, f.Name)
			}
		}
	}
}

// A fixture declares a type as the plugin's catalog does: the facts that the
// plugin derives, of the kinds it derives them.
func TestFixturesDeclareTheCatalogsFacts(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join(pluginDir, "checks", "fixtures", "*.yaml"))
	if err != nil || len(paths) == 0 {
		t.Fatal(err, "no fixtures")
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var fixture struct {
			Types []struct {
				Type        string                           `yaml:"type"`
				Environment []resourcev2.EnvironmentIdentity `yaml:"environment"`
				Facts       []resourcev2.FactField           `yaml:"facts"`
			} `yaml:"types"`
		}
		if err := yaml.Unmarshal(data, &fixture); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		for _, typ := range fixture.Types {
			want := factsOf(typ.Type)
			if len(want) == 0 || !slices.EqualFunc(typ.Facts, want, func(a, b resourcev2.FactField) bool {
				return a.Name == b.Name && a.Kind == b.Kind && a.Track == b.Track
			}) {
				t.Errorf("%s: %s declares facts %v, the catalog %v", filepath.Base(path), typ.Type, typ.Facts, want)
			}
			if !slices.Equal(typ.Environment, environment("abcdefghijklmnopqrst")) {
				t.Errorf("%s: %s declares environment %v", filepath.Base(path), typ.Type, typ.Environment)
			}
		}
	}
}

// The pages that the packs name are there.
func TestThePagesOfThePacksExist(t *testing.T) {
	for _, pack := range manifestPacks(t) {
		for _, c := range pack.Checks {
			for _, fix := range c.Fixes {
				if fix.Steps == "" {
					continue
				}
				if _, err := os.Stat(filepath.Join(pluginDir, fix.Steps)); err != nil {
					t.Errorf("%s: %v", c.ID, err)
				}
			}
		}
	}
}

// A page warns before a step that can do harm, never after it, and names the
// commands that Proxmox VE has for the case.
func TestThePagesWarnBeforeTheHarmfulStep(t *testing.T) {
	harmful := []string{
		"unlock", "systemctl restart", "ha-manager set", "prune-backups", "zpool replace", "qm resume", "pvecm expected",
		"pvecm delnode", "zfs destroy", "lvextend", "qm disk move",
	}
	paths, err := filepath.Glob(filepath.Join(pluginDir, "checks", "steps", "*.md"))
	if err != nil || len(paths) == 0 {
		t.Fatal(err, "no pages")
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		warning := -1
		for i, line := range strings.Split(string(data), "\n") {
			if strings.Contains(line, "**Warning:**") && warning < 0 {
				warning = i
			}
			// Only a container's backup leaves a vzdump snapshot.
			if strings.Contains(line, "vzdump") && strings.Contains(line, "qm listsnapshot") {
				t.Errorf("%s:%d: a virtual machine's backup leaves no vzdump snapshot", filepath.Base(path), i+1)
			}
			if strings.Contains(line, "--dry-run") {
				continue
			}
			for _, command := range harmful {
				if strings.Contains(line, command) && (warning < 0 || warning > i) {
					t.Errorf("%s:%d: %q comes before its warning", filepath.Base(path), i+1, command)
				}
			}
		}
	}
}
