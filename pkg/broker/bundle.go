// Package broker holds the systems broker that the plugin embeds and hands it
// to bootstrap as a verified artifact directory. `make broker` fills
// embedded/ with the linux/amd64 broker of the module version go.mod pins and
// its manifest; without it the plugin still builds, and every broker feature
// reports that the broker is not bundled. Nothing is ever downloaded.
package broker

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"sync"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
)

//go:embed all:embedded
var embedded embed.FS

// Module is the Go module the embedded broker is built from.
const Module = "github.com/omniviewdev/systems-broker"

// Protocol is the broker wire version this plugin's client speaks.
var Protocol = bootstrap.ProtocolRange{Min: 1, Max: 1}

// The only platform the plugin deploys to: Proxmox VE runs on linux/amd64.
const (
	Platform = "linux"
	Arch     = "amd64"
)

// ErrNotBundled is returned by a build without the embedded broker.
var ErrNotBundled = errors.New("the systems broker is not bundled in this build of the plugin (make broker)")

// Bundle is the embedded broker, written to a private directory for bootstrap.
type Bundle struct {
	Manifest bootstrap.Manifest
	Artifact bootstrap.Artifact
	// Dir holds the artifact file named Artifact.Name.
	Dir string
}

// Bundled reports whether this build holds a broker that fits the plugin,
// as Load would find it. It writes nothing.
var Bundled = sync.OnceValue(func() error {
	_, _, _, err := read(embedded, moduleVersion())
	return err
})

// CacheError is a cache directory that cannot take the bundled broker: the
// build holds it, but this computer cannot write it for a start. Each Load
// tries again, so a repaired cache works at the next start.
type CacheError struct {
	// Dir is the cache directory, or empty when there is none.
	Dir string
	Err error
}

func (e *CacheError) Error() string {
	return "broker: cannot write the bundled broker to the cache " + e.Dir + ": " + e.Err.Error()
}

func (e *CacheError) Unwrap() error { return e.Err }

// Load writes the embedded broker below the user cache directory for a
// start. Each call checks the file again, so a removed or replaced one is
// written anew, and removes the directories of old builds of other plugin
// versions.
func Load() (*Bundle, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, &CacheError{Err: err}
	}
	return load(embedded, filepath.Join(cache, "omniview-proxmox", "broker"), moduleVersion())
}

// load reads the manifest and artifact under embedded/ in fsys, checks them
// against this plugin, and writes the artifact to a private directory below
// root named by its SHA-256. version is the broker module version this
// binary was built with; empty skips that check, as in a development
// workspace.
func load(fsys fs.FS, root, version string) (*Bundle, error) {
	manifest, artifact, binary, err := read(fsys, version)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(root, artifact.SHA256)
	if err := materialise(dir, artifact.Name, binary); err != nil {
		return nil, &CacheError{Dir: root, Err: err}
	}
	// The directory's time says when a plugin last used this build. A mark
	// that fails costs at most a write of the build at a later start.
	now := time.Now()
	_ = os.Chtimes(dir, now, now)
	removeOtherBuilds(root, artifact.SHA256, now)
	return &Bundle{Manifest: manifest, Artifact: artifact, Dir: dir}, nil
}

// read is the manifest and artifact under embedded/ in fsys, checked
// against this plugin and each other.
func read(fsys fs.FS, version string) (bootstrap.Manifest, bootstrap.Artifact, []byte, error) {
	data, err := fs.ReadFile(fsys, "embedded/manifest.json")
	if errors.Is(err, fs.ErrNotExist) {
		return bootstrap.Manifest{}, bootstrap.Artifact{}, nil, ErrNotBundled
	}
	if err != nil {
		return bootstrap.Manifest{}, bootstrap.Artifact{}, nil, fmt.Errorf("broker: %w", err)
	}
	manifest, err := bootstrap.ParseManifest(data, nil, nil)
	if err != nil {
		return bootstrap.Manifest{}, bootstrap.Artifact{}, nil, fmt.Errorf("broker: bundled manifest: %w", err)
	}
	artifact, err := pickArtifact(manifest, version)
	if err != nil {
		return bootstrap.Manifest{}, bootstrap.Artifact{}, nil, err
	}
	binary, err := fs.ReadFile(fsys, path.Join("embedded", artifact.Name))
	if err != nil {
		return bootstrap.Manifest{}, bootstrap.Artifact{}, nil, fmt.Errorf("broker: bundled artifact: %w", err)
	}
	digest := sha256.Sum256(binary)
	if hex.EncodeToString(digest[:]) != artifact.SHA256 || int64(len(binary)) != artifact.Size {
		return bootstrap.Manifest{}, bootstrap.Artifact{}, nil, errors.New("broker: the bundled artifact does not match its manifest")
	}
	return manifest, artifact, binary, nil
}

// keepBuilds is how long the build of another plugin version stays after
// its plugin last loaded it: two versions that run side by side keep their
// own, and a build no plugin uses goes.
const keepBuilds = 7 * 24 * time.Hour

// removeOtherBuilds removes the directories of other broker builds below
// root, named by their SHA-256 like keep, that no plugin loaded for
// keepBuilds before now. A directory that cannot be removed stays; it costs
// only space.
func removeOtherBuilds(root, keep string, now time.Time) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if _, err := hex.DecodeString(name); !e.IsDir() || name == keep || len(name) != sha256.Size*2 || err != nil {
			continue
		}
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > keepBuilds {
			_ = os.RemoveAll(filepath.Join(root, name))
		}
	}
}

// pickArtifact is the manifest's one linux/amd64 artifact, of the module version
// this plugin was built with, speaking this plugin's wire version.
func pickArtifact(manifest bootstrap.Manifest, version string) (bootstrap.Artifact, error) {
	for _, a := range manifest.Artifacts {
		if a.Platform != Platform || a.Arch != Arch {
			continue
		}
		if version != "" && a.Version != version {
			return a, fmt.Errorf("broker: the bundled broker is %s, but the plugin was built with %s %s", a.Version, Module, version)
		}
		if a.Protocol.Min > Protocol.Max || a.Protocol.Max < Protocol.Min {
			return a, fmt.Errorf("broker: the bundled broker speaks wire versions %d-%d; the plugin speaks %d-%d",
				a.Protocol.Min, a.Protocol.Max, Protocol.Min, Protocol.Max)
		}
		return a, nil
	}
	return bootstrap.Artifact{}, fmt.Errorf("broker: the bundled manifest has no %s/%s artifact", Platform, Arch)
}

// materialise writes binary as dir/name unless an identical file is there.
// dir is created private; a file with other content is replaced.
func materialise(dir, name string, binary []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("broker: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("broker: %w", err)
	}
	target := filepath.Join(dir, name)
	if existing, err := os.ReadFile(target); err == nil && bytes.Equal(existing, binary) {
		return nil
	}
	temp, err := os.CreateTemp(dir, ".artifact-*")
	if err != nil {
		return fmt.Errorf("broker: %w", err)
	}
	defer func() { _ = os.Remove(temp.Name()) }()
	if _, err := temp.Write(binary); err != nil {
		_ = temp.Close()
		return fmt.Errorf("broker: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("broker: %w", err)
	}
	if err := os.Rename(temp.Name(), target); err != nil {
		return fmt.Errorf("broker: %w", err)
	}
	return nil
}

// moduleVersion is the broker module version in this binary's build info,
// or empty in a development workspace, where it is "(devel)".
func moduleVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, dep := range info.Deps {
		if dep.Path == Module {
			if dep.Replace != nil || dep.Version == "(devel)" {
				return ""
			}
			return dep.Version
		}
	}
	return ""
}
