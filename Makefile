BINARY_NAME := chaos-lab
BUILD_DIR := build
PLUGIN_DIR := bin/plugins
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
# Where `make install` puts the binaries. Set explicitly: under asdf, `go` runs with GOBIN pointing at
# the Go version's own folder, which is not on PATH and disappears on the next Go upgrade.
INSTALL_DIR ?= $(shell go env GOPATH)/bin
LDFLAGS := -ldflags "-X github.com/blairham/chaos-lab/command.Version=$(VERSION)"

.PHONY: all build examples examples-dotnet examples-csharp install test test-dotnet test-csharp integration fmt vet tidy proto clean check

all: build

build:
	@mkdir -p $(BUILD_DIR)
	go build $(LDFLAGS) -o $(BUILD_DIR)/$(BINARY_NAME) ./cmd/chaos-lab
	go build -o $(BUILD_DIR)/chaos-lab-exec-scenario ./cmd/chaos-lab-exec-scenario

# Every example scenario, as bin/plugins/<name>-scenario (the default plugin dir).
examples:
	@mkdir -p $(PLUGIN_DIR)
	@for d in examples/scenarios/go/*/; do \
		n=$$(basename $$d); go build -o $(PLUGIN_DIR)/$$n-scenario ./$$d || exit 1; \
	done

# The .NET example scenarios (dotnet; see .tool-versions), each installed in the plugin dir
# as a copy of the bridge plus the manifest naming the program it fronts. The manifest runs
# `dotnet <dll>` from here rather than the native launcher, which cannot find a runtime that
# a version manager (asdf) provides.
DOTNET_BUILD := $(CURDIR)/$(BUILD_DIR)/dotnet
examples-dotnet: build
	@mkdir -p $(PLUGIN_DIR)
	@for d in examples/scenarios/dotnet/*/; do \
		n=$$(basename $$d); out=$(DOTNET_BUILD)/$$n; \
		dotnet build -c Release -o $$out $$d || exit 1; \
		cp $(BUILD_DIR)/chaos-lab-exec-scenario $(PLUGIN_DIR)/csharp-$$n-scenario; \
		printf '{"name":"csharp-%s","dir":"%s","command":["dotnet","%s"]}\n' \
			$$n $(CURDIR) $$out/csharp-$$n-scenario.dll > $(PLUGIN_DIR)/csharp-$$n-scenario.json; \
	done

# The .NET SDK's tests (dotnet).
test-dotnet:
	dotnet test sdk/dotnet/ChaosLab.Sdk.Tests

# The names these targets had when the SDK was called the C# SDK.
examples-csharp: examples-dotnet
test-csharp: test-dotnet

install:
	GOBIN=$(INSTALL_DIR) go install $(LDFLAGS) ./cmd/chaos-lab
	GOBIN=$(INSTALL_DIR) go install ./cmd/chaos-lab-exec-scenario
	ln -sf $(BINARY_NAME) $(INSTALL_DIR)/chaoslab
	@echo "installed $(INSTALL_DIR)/$(BINARY_NAME) (and chaoslab, a link to it) and $(INSTALL_DIR)/chaos-lab-exec-scenario"

test:
	go test -race ./...

# The kube Target against a real cluster: exec, WipePaths and the conformance
# suite (internal/targettest), on a kind cluster of its own, created and deleted
# here, with a small Prometheus, which ContainerUsage reads. IT_CHAOS_MESH=1
# installs Chaos Mesh first (Helm, at CHAOS_MESH_VERSION), for
# the suite's Chaos Mesh mode. IT_VCLUSTER=1 runs the suite inside a vcluster on
# that cluster (scripts/it-vcluster.sh), with Chaos Mesh inside it and the
# host's Prometheus. CI runs the modes (integration.yml).
IT_CLUSTER ?= chaos-lab-it
IT_CHAOS_MESH ?= 0
IT_VCLUSTER ?= 0
# go test's own deadline for the integration package. Its 10m default was too
# close: with Chaos Mesh the package takes 9 to 10 minutes since the generic
# fault cases (#124, #135), where it took 5 before. 20m is about twice the
# slowest green run and still fits integration.yml's 30-minute job limit.
IT_TIMEOUT ?= 20m
CHAOS_MESH_VERSION ?= 2.8.10
VCLUSTER_VERSION ?= 0.38.1
IT_HOST := $(BUILD_DIR)/it.kubeconfig
IT_VC := $(BUILD_DIR)/it-vcluster.kubeconfig
ifeq ($(IT_VCLUSTER),1)
IT_KUBECONFIG := $(IT_VC)
IT_CONTEXT := vcluster-it
IT_KIND_CONFIG := --config internal/kubetarget/testdata/kind-vcluster.yaml
else
IT_KUBECONFIG := $(IT_HOST)
IT_CONTEXT := kind-$(IT_CLUSTER)
endif
integration:
	@mkdir -p $(BUILD_DIR)
	kind create cluster --name $(IT_CLUSTER) --kubeconfig $(IT_HOST) --wait 2m $(IT_KIND_CONFIG)
	s=0; \
	{ kubectl --kubeconfig $(IT_HOST) apply -f internal/kubetarget/testdata/prometheus.yaml && \
		kubectl --kubeconfig $(IT_HOST) -n monitoring rollout status deploy/prometheus --timeout=3m; } || s=$$?; \
	if [ $$s -eq 0 ] && [ "$(IT_VCLUSTER)" = 1 ]; then \
		./scripts/it-vcluster.sh $(IT_HOST) $(IT_VC) 31443 $(VCLUSTER_VERSION) || s=$$?; \
	fi; \
	if [ $$s -eq 0 ] && [ "$(IT_CHAOS_MESH)" = 1 ]; then \
		helm --kubeconfig $(IT_KUBECONFIG) --kube-context $(IT_CONTEXT) install chaos-mesh chaos-mesh \
			--repo https://charts.chaos-mesh.org --version $(CHAOS_MESH_VERSION) \
			-n chaos-mesh --create-namespace --wait --timeout 5m \
			--set chaosDaemon.runtime=containerd --set chaosDaemon.socketPath=/run/containerd/containerd.sock \
			--set dashboard.create=false --set controllerManager.replicaCount=1 || s=$$?; \
	fi; \
	[ $$s -ne 0 ] || CHAOS_LAB_IT_CHAOS_MESH=$(IT_CHAOS_MESH) CHAOS_LAB_IT_VCLUSTER=$(IT_VCLUSTER) \
		CHAOS_LAB_IT_KUBECONFIG=$(CURDIR)/$(IT_KUBECONFIG) CHAOS_LAB_IT_CONTEXT=$(IT_CONTEXT) \
		go test -tags integration -race -count=1 -timeout $(IT_TIMEOUT) -run '^TestIntegration' -v ./internal/kubetarget/ || s=$$?; \
	kind delete cluster --name $(IT_CLUSTER) --kubeconfig $(IT_HOST); exit $$s

fmt:
	go tool gofumpt -w . 2>/dev/null || gofmt -w .

vet:
	go vet ./...

tidy:
	go mod tidy

# Regenerate the Go stubs after changing pkg/chaos/chaos.proto. Needs protoc on PATH; the two Go
# plugins are built at their pinned versions into build/tools and passed explicitly, so neither a
# shim nor whatever happens to be on PATH decides what the stubs are generated with.
TOOLS_DIR := $(CURDIR)/$(BUILD_DIR)/tools
proto:
	@mkdir -p $(TOOLS_DIR)
	GOBIN=$(TOOLS_DIR) go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.11
	GOBIN=$(TOOLS_DIR) go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.1
	cd pkg/chaos && protoc \
		--plugin=protoc-gen-go=$(TOOLS_DIR)/protoc-gen-go \
		--plugin=protoc-gen-go-grpc=$(TOOLS_DIR)/protoc-gen-go-grpc \
		--go_out=. --go_opt=paths=source_relative \
		--go-grpc_out=. --go-grpc_opt=paths=source_relative chaos.proto

clean:
	rm -rf $(BUILD_DIR) $(PLUGIN_DIR) coverage.out coverage.html

# There is no lint target: golangci-lint runs as a pre-commit hook and in CI.
check: vet test
