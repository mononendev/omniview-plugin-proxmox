#!/usr/bin/env bash
# Builds the systems broker that the plugin embeds: linux/amd64, from the
# source of the exact module version go.mod pins, with the exact Go version
# that module asks for. It writes pkg/broker/embedded/{manifest.json,<binary>}.
# Nothing is downloaded at run time; without this step the plugin builds and
# its broker features say "not bundled".
set -euo pipefail

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$root"
export GOWORK=off GOTOOLCHAIN=local GOFLAGS=

module=github.com/omniviewdev/systems-broker
out=pkg/broker/embedded

# A replace would build other source than the version the bundle is labelled
# with; the bundle is only ever built from the pinned module.
replaced=$(go list -m -f '{{if .Replace}}{{.Replace.Path}}{{with .Replace.Version}}@{{.}}{{end}}{{end}}' "$module")
if [[ -n "$replaced" ]]; then
  echo "broker: go.mod replaces $module with $replaced; the bundle is built only from the pinned version" >&2
  exit 1
fi
go mod download "$module"
version=$(go list -m -f '{{.Version}}' "$module")
source=$(go list -m -f '{{.Dir}}' "$module")
[[ -n "$version" && -d "$source" ]] || { echo "broker: module $module is not in the module cache" >&2; exit 1; }

# The exact Go version of the broker module, or its toolchain line.
want=$(awk '/^toolchain /{print $2; found=1} END{}' "$source/go.mod")
[[ -n "$want" ]] || want="go$(awk '/^go /{print $2}' "$source/go.mod")"
have=$(go env GOVERSION)
if [[ "$have" != "$want" ]]; then
  echo "broker: $module@$version needs $want; this is $have" >&2
  exit 1
fi

# The wire version the broker speaks, read from its source, becomes the
# manifest's protocol range; the plugin's tests check that it fits its client.
wire=$(awk '$1 == "wireVersion" && $2 == "uint32" && $3 == "=" {print $4}' "$source/internal/protocol/protocol.go")
[[ "$wire" =~ ^[0-9]+$ ]] || { echo "broker: cannot read the wire version of $module@$version" >&2; exit 1; }

name="systems-broker_${version}_linux_amd64"
staging=$(mktemp -d)
trap 'rm -rf -- "$staging"' EXIT
# The module cache is read-only and holds the module's own go.mod and go.sum,
# so this builds the pinned source with the broker's dependency versions.
(cd "$source" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOFLAGS=-mod=readonly \
  go build -trimpath -buildvcs=false -ldflags='-s -w' -o "$staging/$name" ./cmd/broker)

sha=$(sha256sum "$staging/$name" | awk '{print $1}')
size=$(wc -c < "$staging/$name" | tr -d '[:space:]')
commit=${version##*-}
time=$(go list -m -f '{{if .Time}}{{.Time.UTC.Format "2006-01-02T15:04:05Z"}}{{end}}' "$module")
cat > "$staging/manifest.json" <<JSON
{"schema_version":1,"artifacts":[{"name":"$name","platform":"linux","arch":"amd64","version":"$version","sha256":"$sha","size":$size,"protocol":{"min":$wire,"max":$wire},"build":{"commit":"$commit","time":"$time","go_version":"$have"}}]}
JSON

find "$out" -mindepth 1 ! -name .gitkeep -delete
mv -- "$staging/$name" "$out/$name"
mv -- "$staging/manifest.json" "$out/manifest.json"
printf 'broker: embedded %s (%s bytes, wire %s, %s)\n' "$name" "$size" "$wire" "$have"
