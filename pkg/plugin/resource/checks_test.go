package resource

import (
	"os"
	"path/filepath"
	"slices"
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
