.PHONY: generate manifests controller-gen legos build test discovery profiles jwt-demo race-agent-first race-control race-reexec separate coexist clean

# Run these in a privileged Linux container: loading eBPF programs and attaching uprobes needs one.
BUILD ?= build
LEGO_EBPF_MODULE := github.com/odigos-io/lego-ebpf
DETECTOR_MODULE := github.com/odigos-io/runtime-detector
# `go list -m` prints no directory for a module that is not downloaded yet.
LEGO_EBPF_DIR = $(shell go mod download $(LEGO_EBPF_MODULE) && go list -m -f '{{.Dir}}' $(LEGO_EBPF_MODULE))

# runtime-detector embeds its compiled eBPF programs but does not ship them, so run its own
# `make generate` in the module cache, as odiglet's Makefile does. Skipped once the objects exist.
generate:
	@LIB_PATH=$$(go mod download $(DETECTOR_MODULE) && go list -m -f '{{.Dir}}' $(DETECTOR_MODULE)) || exit 1; \
	if [ -z "$$(find "$$LIB_PATH" -name '*_bpfel.o' -print -quit)" ]; then \
		chmod -R +w "$$LIB_PATH" && GOWORK=off $(MAKE) -C "$$LIB_PATH" generate; \
	fi

# The CRDs of the mitigation.odigos.io API, generated into config/crd from the Go types (and their
# kubebuilder markers) in the lego-ebpf version go.mod requires. The output goes here, never into the
# module directory, which may be the read-only module cache.
manifests: controller-gen
	$(CONTROLLER_GEN) crd:crdVersions=v1 paths="$(LEGO_EBPF_MODULE)/pkg/apis/..." output:crd:artifacts:config=config/crd

# Per platform: the tree is also mounted into a Linux container, where a binary built on the host does not run.
LOCALBIN ?= $(CURDIR)/bin/$(shell go env GOOS)-$(shell go env GOARCH)
CONTROLLER_GEN ?= $(LOCALBIN)/controller-gen
# The same version as api/Makefile.
CONTROLLER_TOOLS_VERSION ?= v0.19.0

controller-gen: $(CONTROLLER_GEN)
$(CONTROLLER_GEN):
	mkdir -p $(LOCALBIN)
	GOBIN=$(LOCALBIN) go install sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_TOOLS_VERSION)

# The lego objects and manifests the engine links rules from, built by lego-ebpf's own Makefile.
legos:
	GOWORK=off $(MAKE) -C $(LEGO_EBPF_DIR) legos BUILD=$(CURDIR)/$(BUILD)

$(BUILD)/legoengine:
	go build -o $@ $(LEGO_EBPF_MODULE)/cmd/legoengine

build: generate
	go build -o $(BUILD)/mitigation ./cmd/mitigation

test: generate legos
	go test ./...

$(BUILD)/testproc:
	CGO_ENABLED=0 go build -o $@ ./tests/local/testproc

$(BUILD)/testproc-stripped:
	CGO_ENABLED=0 go build -ldflags="-s -w" -o $@ ./tests/local/testproc

discovery: build $(BUILD)/testproc
	@BUILD=$(BUILD) sh tests/local/discovery-test.sh

profiles: build $(BUILD)/testproc $(BUILD)/testproc-stripped
	@BUILD=$(BUILD) sh tests/local/profile-test.sh

jwt-demo: build legos $(BUILD)/legoengine
	@BUILD=$(BUILD) sh tests/local/jwt-demo.sh

race-agent-first: build legos
	@BUILD=$(BUILD) sh tests/local/race-agent-first.sh

race-control: build legos
	@BUILD=$(BUILD) sh tests/local/race-server-first-control.sh

race-reexec: build legos
	@BUILD=$(BUILD) sh tests/local/race-reexec.sh

separate: build legos
	@BUILD=$(BUILD) sh tests/local/separate-test.sh

coexist: build legos
	@BUILD=$(BUILD) sh tests/local/coexist.sh

clean:
	rm -rf $(BUILD)
