package broker

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// fakeBundle is an embedded/ directory with one artifact of version.
func fakeBundle(version string, wire int) fstest.MapFS {
	binary := []byte("#!/bin/sh\necho broker\n")
	digest := sha256.Sum256(binary)
	name := "systems-broker_" + version + "_linux_amd64"
	manifest := fmt.Sprintf(`{"schema_version":1,"artifacts":[{"name":%q,"platform":"linux","arch":"amd64","version":%q,`+
		`"sha256":%q,"size":%d,"protocol":{"min":%d,"max":%d},"build":{"commit":"c","time":"t","go_version":"go1.27.4"}}]}`,
		name, version, hex.EncodeToString(digest[:]), len(binary), wire, wire)
	return fstest.MapFS{
		"embedded/.gitkeep":      {},
		"embedded/manifest.json": {Data: []byte(manifest)},
		"embedded/" + name:       {Data: binary},
	}
}

func TestAnEmptyEmbedDirectoryIsNotBundled(t *testing.T) {
	_, err := load(fstest.MapFS{"embedded/.gitkeep": {}}, t.TempDir(), "")
	if !errors.Is(err, ErrNotBundled) {
		t.Fatalf("load = %v", err)
	}
}

func TestTheBundleIsWrittenPrivatelyAndRepaired(t *testing.T) {
	root := t.TempDir()
	b, err := load(fakeBundle("v1", 1), root, "v1")
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(b.Dir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("dir %v, %v", info, err)
	}
	target := filepath.Join(b.Dir, b.Artifact.Name)
	if err := os.WriteFile(target, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := load(fakeBundle("v1", 1), root, "v1"); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(target); string(data) == "tampered" {
		t.Fatal("a changed artifact file was kept")
	}
}

// A bundle of another broker version or another wire version is refused:
// plugin and broker are built together.
func TestABundleThatDoesNotFitIsRefused(t *testing.T) {
	if _, err := load(fakeBundle("v1", 1), t.TempDir(), "v2"); err == nil || !strings.Contains(err.Error(), "v2") {
		t.Errorf("other version: %v", err)
	}
	if _, err := load(fakeBundle("v1", 2), t.TempDir(), "v1"); err == nil || !strings.Contains(err.Error(), "wire") {
		t.Errorf("other wire version: %v", err)
	}
	broken := fakeBundle("v1", 1)
	broken["embedded/systems-broker_v1_linux_amd64"] = &fstest.MapFile{Data: []byte("other")}
	if _, err := load(broken, t.TempDir(), "v1"); err == nil {
		t.Error("an artifact that does not match its manifest was accepted")
	}
}

// The broker this build embeds, if any, fits this plugin: its version is the
// module version go.mod pins and it speaks the client's wire version.
func TestTheEmbeddedBrokerFitsThisPlugin(t *testing.T) {
	if _, err := embedded.Open("embedded/manifest.json"); err != nil {
		t.Skip("not bundled: run make broker")
	}
	b, err := load(embedded, t.TempDir(), moduleVersion())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("bundled %s, %d bytes", b.Artifact.Name, b.Artifact.Size)
}

// Reading whether the broker is bundled writes nothing, and every Load
// writes again what is missing or changed.
//
//nolint:paralleltest // Setenv: the cache directory comes from the environment.
func TestOnlyALoadWritesAndEachLoadRepairs(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("HOME", cache)
	err := Bundled()
	if errors.Is(err, ErrNotBundled) {
		t.Skip("this build has no broker; run make broker")
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cache, "omniview-proxmox")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Bundled wrote to the cache: %v", err)
	}
	b, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(b.Dir, b.Artifact.Name)
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("a removed artifact was not written again: %v", err)
	}
}

// A cache that cannot take the broker is a CacheError naming the directory,
// never "not bundled", and a load after the repair works.
func TestACacheProblemIsNoMissingBundle(t *testing.T) {
	t.Parallel()
	bundle := fakeBundle("v1", 1)
	file := filepath.Join(t.TempDir(), "cache")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := load(bundle, file, "v1")
	if cache, ok := errors.AsType[*CacheError](err); !ok || cache.Dir != file || errors.Is(err, ErrNotBundled) {
		t.Fatalf("a cache root that is a file: %v", err)
	}
	root := t.TempDir()
	first, err := load(bundle, root, "v1")
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(first.Dir, first.Artifact.Name)
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := load(bundle, root, "v1"); !errors.As(err, new(*CacheError)) {
		t.Fatalf("a directory in place of the broker: %v", err)
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if _, err := load(bundle, root, "v1"); err != nil {
		t.Fatalf("a repaired cache: %v", err)
	}
}

// A load removes the directories of other broker builds that no plugin
// loaded for keepBuilds, and nothing else: a plugin of another version that
// runs beside this one keeps its own. A load marks its own build as used.
func TestALoadRemovesOnlyOldOtherBuilds(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	old := filepath.Join(root, strings.Repeat("ab", 32))
	recent := filepath.Join(root, strings.Repeat("cd", 32))
	other := filepath.Join(root, "notes")
	for _, dir := range []string{old, recent, other} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	long := time.Now().Add(-keepBuilds - time.Hour)
	for _, dir := range []string{old, other} {
		if err := os.Chtimes(dir, long, long); err != nil {
			t.Fatal(err)
		}
	}
	bundle, err := load(fakeBundle("v1", 1), root, "v1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("an old build was kept: %v", err)
	}
	for _, dir := range []string{recent, other} {
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("%s was removed: %v", dir, err)
		}
	}
	if err := os.Chtimes(bundle.Dir, long, long); err != nil {
		t.Fatal(err)
	}
	if _, err := load(fakeBundle("v1", 1), root, "v1"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(bundle.Dir); err != nil || time.Since(info.ModTime()) > time.Minute {
		t.Fatalf("a load did not mark its build as used: %v", err)
	}
}
