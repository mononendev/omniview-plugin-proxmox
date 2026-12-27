package broker

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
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
