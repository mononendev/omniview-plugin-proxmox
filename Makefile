PLUGIN_ID := proxmox
PLATFORMS ?= darwin_arm64 darwin_amd64 linux_amd64 linux_arm64 windows_amd64 windows_arm64
# Releases pass the tag here; the default is whatever plugin.yaml says.
VERSION ?= $(shell sed -n 's/^version: *//p' plugin.yaml)

# Every Go subprocess uses this module, never an enclosing go.work or GOFLAGS.
override export GOWORK := off
override export GOFLAGS :=

# `ov plugin pack` runs the binary of this system in describe mode, so it is built too.
HOST_PLATFORM := $(shell go env GOOS)_$(shell go env GOARCH)
BUILD_PLATFORMS := $(sort $(PLATFORMS) $(HOST_PLATFORM))

.PHONY: init build build-go build-ui broker test package clean

init:
	cd ui && pnpm install --frozen-lockfile

# build/bin/plugin is where the host expects a locally built backend.
build-go:
	go build -o build/bin/plugin ./pkg

build-ui: init
	cd ui && pnpm build

build: build-go build-ui

# Builds the linux/amd64 systems broker the plugin embeds, from the pinned
# module source, with the broker module's own scripts/embed-broker.sh of that
# version. Without it the broker is "not bundled".
BROKER_MODULE := github.com/omniviewdev/systems-broker
broker:
	GOWORK=off go mod download $(BROKER_MODULE)
	bash "$$(GOWORK=off go list -m -f '{{.Dir}}' $(BROKER_MODULE))/scripts/embed-broker.sh" pkg/broker/embedded

test:
	go test ./...
	cd ui && pnpm typecheck
	cd ui && pnpm test

# Produces dist/<id>-<os>_<arch>.tar.gz, the names publish-plugin-action uploads.
# The UI build (omniviewBundleV1) writes ui/dist/ui-facts.json, which `ov plugin pack` reads.
package: build-ui broker
	rm -rf dist build/release
	@set -eu; for platform in $(BUILD_PLATFORMS); do \
		goos=$${platform%_*}; goarch=$${platform#*_}; \
		bin=plugin; [ "$$goos" = windows ] && bin=plugin.exe; \
		CGO_ENABLED=0 GOOS=$$goos GOARCH=$$goarch go build -trimpath -o build/release/$$platform/$$bin ./pkg; \
	done
	go build -o build/tools/ov github.com/omniviewdev/plugin-sdk/cmd/ov
	build/tools/ov plugin pack --binaries build/release --version $(VERSION)
	@set -eu; for platform in $(HOST_PLATFORM); do case " $(PLATFORMS) " in *" $$platform "*) ;; *) rm -f dist/$(PLUGIN_ID)-$$platform.tar.gz;; esac; done
	@set -eu; for archive in dist/*.tar.gz; do build/tools/ov plugin verify $$archive; done

clean:
	rm -rf build dist ui/dist
	find pkg/broker/embedded -mindepth 1 ! -name .gitkeep -delete
