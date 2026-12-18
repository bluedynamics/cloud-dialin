# Image URL to use all building/pushing image targets
IMG ?= ghcr.io/bluedynamics/cloud-dialin-controller:dev
# YEAR defines the year value used for substituting the YEAR placeholder in the boilerplate header.
YEAR ?= $(shell date +%Y)

# Get the currently used golang install path (in GOPATH/bin, unless GOBIN is set)
ifeq (,$(shell go env GOBIN))
GOBIN=$(shell go env GOPATH)/bin
else
GOBIN=$(shell go env GOBIN)
endif

# CONTAINER_TOOL defines the container tool to be used for building images.
# Be aware that the target commands are only tested with Docker which is
# scaffolded by default. However, you might want to replace it to use other
# tools. (i.e. podman)
CONTAINER_TOOL ?= docker

# Setting SHELL to bash allows bash commands to be executed by recipes.
# Options are set to exit when a recipe line exits non-zero or a piped command fails.
SHELL = /usr/bin/env bash -o pipefail
.SHELLFLAGS = -ec

.PHONY: all
all: build

##@ General

# The help target prints out all targets with their descriptions organized
# beneath their categories. The categories are represented by '##@' and the
# target descriptions by '##'. The awk command is responsible for reading the
# entire set of makefiles included in this invocation, looking for lines of the
# file as xyz: ## something, and then pretty-format the target and help. Then,
# if there's a line with ##@ something, that gets pretty-printed as a category.
# More info on the usage of ANSI control characters for terminal formatting:
# https://en.wikipedia.org/wiki/ANSI_escape_code#SGR_parameters
# More info on the awk command:
# http://linuxcommand.org/lc3_adv_awk.php

.PHONY: help
help: ## Display this help.
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} /^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } ' $(MAKEFILE_LIST)

##@ Development

.PHONY: manifests
manifests: controller-gen ## Generate WebhookConfiguration, ClusterRole and CustomResourceDefinition objects.
	"$(CONTROLLER_GEN)" rbac:roleName=manager-role crd webhook paths="./..." output:crd:artifacts:config=config/crd/bases
	cp config/crd/bases/dialin.bluedynamics.eu_dialingateways.yaml config/crd/bases/dialin.bluedynamics.eu_dialinsites.yaml charts/cloud-dialin/crds/
	cp config/rbac/role.yaml charts/cloud-dialin/files/manager-role.yaml
	cp config/webhook/manifests.yaml charts/cloud-dialin/files/webhooks.yaml

.PHONY: check-generated
check-generated: manifests generate ## Fail if the generated files and the chart's copies of them are out of date with the Go types.
	@git diff --exit-code -- api config charts/cloud-dialin/crds charts/cloud-dialin/files || { \
		echo "Generated files are out of date. Run 'make manifests generate' and commit the result."; \
		exit 1; }

.PHONY: helm-lint
helm-lint: helm ## Lint the Helm chart with its default values and with the e2e values.
	"$(HELM)" lint charts/cloud-dialin
	"$(HELM)" lint charts/cloud-dialin -f e2e/setup/chart-values.yaml

.PHONY: helm-unittest
helm-unittest: helm helm-plugins ## Run the Helm chart's unit tests.
	HELM_PLUGINS="$(HELM_PLUGINS_DIR)" "$(HELM)" unittest charts/cloud-dialin

.PHONY: generate
generate: controller-gen ## Generate code containing DeepCopy, DeepCopyInto, and DeepCopyObject method implementations.
	"$(CONTROLLER_GEN)" object:headerFile="hack/boilerplate.go.txt",year=$(YEAR) paths="./..."

.PHONY: fmt
fmt: ## Run go fmt against code.
	go fmt ./...

.PHONY: vet
vet: ## Run go vet against code.
	go vet ./...

.PHONY: test
test: manifests generate fmt vet setup-envtest ## Run tests.
	KUBEBUILDER_ASSETS="$(shell "$(ENVTEST)" use $(ENVTEST_K8S_VERSION) --bin-dir "$(LOCALBIN)" -p path)" go test -race $$(go list ./... | grep -v /e2e) -coverprofile cover.out

.PHONY: test-slow
test-slow: setup-envtest ## Run the slow unit tests (build tag slow), which wait for WireGuard's own timers.
	KUBEBUILDER_ASSETS="$(shell "$(ENVTEST)" use $(ENVTEST_K8S_VERSION) --bin-dir "$(LOCALBIN)" -p path)" go test -tags slow ./internal/... -run '^(TestSilentRemote|TestRekeyAfterTakeover)' -count=1 -timeout 10m

.PHONY: test-capacity
test-capacity: setup-envtest ## Run the capacity check (build tag capacity) of one gateway pod's data plane and its slice calls against the spec's target.
	KUBEBUILDER_ASSETS="$(shell "$(ENVTEST)" use $(ENVTEST_K8S_VERSION) --bin-dir "$(LOCALBIN)" -p path)" go test -tags capacity ./internal/capacity/ -run '^(TestCapacity|TestSliceCallsAtTheTarget|TestSiteUpdatesAtTheTarget)$$' -count=1 -timeout 15m -v

.PHONY: lint
lint: golangci-lint ## Vet and lint with golangci-lint; .golangci.yml adds the slow and capacity tests' build tags.
	go vet -tags slow,capacity ./internal/...
	"$(GOLANGCI_LINT)" run

.PHONY: lint-e2e
lint-e2e: golangci-lint ## Vet and lint the e2e packages with their build tags.
	go vet -tags restart ./e2e/...
	"$(GOLANGCI_LINT)" run --build-tags restart ./e2e/...

.PHONY: lint-fix
lint-fix: golangci-lint ## Run golangci-lint linter and perform fixes
	"$(GOLANGCI_LINT)" run --fix

.PHONY: lint-config
lint-config: golangci-lint ## Verify golangci-lint linter configuration
	"$(GOLANGCI_LINT)" config verify

##@ End-to-end (kind)

# Only one kind cluster should exist at a time: this host has
# fs.inotify.max_user_instances=256, which several clusters exhaust.
CNI ?= kindnet
KIND ?= kind
KIND_CLUSTER = cloud-dialin-$(CNI)
KIND_NODE_IMAGE = kindest/node:v1.36.1
CILIUM_VERSION = 1.20.2
CERT_MANAGER_VERSION = v1.21.1
GATEWAY_IMG ?= ghcr.io/bluedynamics/cloud-dialin-gateway:dev
PREGATE_IMG ?= cloud-dialin-pregate:dev
REMOTE_IMG ?= cloud-dialin-remote:dev

.PHONY: e2e-remote-image
e2e-remote-image: ## Build the NAT'd remote image used by the e2e tests.
	$(CONTAINER_TOOL) build -t $(REMOTE_IMG) e2e/remote

.PHONY: e2e-cluster
e2e-cluster: ## Create the kind cluster for CNI=kindnet|cilium, install cert-manager and load the local images.
	$(KIND) create cluster --name $(KIND_CLUSTER) --image $(KIND_NODE_IMAGE) --config e2e/setup/kind-$(CNI).yaml
	if [ "$(CNI)" = cilium ]; then CILIUM_VERSION=$(CILIUM_VERSION) e2e/setup/install-cilium.sh $(KIND_CLUSTER); fi
	CERT_MANAGER_VERSION=$(CERT_MANAGER_VERSION) e2e/setup/install-cert-manager.sh $(KIND_CLUSTER)
	for img in $(GATEWAY_IMG) $(PREGATE_IMG); do \
		if $(CONTAINER_TOOL) image inspect $$img >/dev/null 2>&1; then \
			$(KIND) load docker-image $$img --name $(KIND_CLUSTER); \
		fi; \
	done

.PHONY: pregate
pregate: ## Run the restart-recovery pre-gate with the spike gateway in the CNI=kindnet|cilium cluster.
	$(CONTAINER_TOOL) build -f e2e/pregate/Dockerfile -t $(PREGATE_IMG) .
	$(KIND) load docker-image $(PREGATE_IMG) --name $(KIND_CLUSTER)
	PREGATE_IMG=$(PREGATE_IMG) REMOTE_IMG=$(REMOTE_IMG) e2e/pregate/run.sh $(KIND_CLUSTER)

# The e2e tests of package e2e/restart (build tag restart), by target.
E2E_RESTART_TESTS = TestRestart
E2E_DATAPLANE_TESTS = TestService|TestIsolation|TestDrain|TestNodeOutage
E2E_CONTROLLER_TESTS = TestChanging|TestCallers|TestSiteStatus
E2E_SLICE_TESTS = TestContainerRestart|TestTwoSlices

# e2e-go-test loads the controller, the gateway and the remote image, which
# the caller pod runs, into the cluster, deploys the controller (e2e-deploy),
# and runs the e2e tests matching $(1) with timeout $(2).
define e2e-go-test
	for img in $(IMG) $(GATEWAY_IMG) $(REMOTE_IMG); do $(KIND) load docker-image $$img --name $(KIND_CLUSTER); done
	$(MAKE) --no-print-directory e2e-deploy
	KIND_CLUSTER=$(KIND_CLUSTER) REMOTE_IMG=$(REMOTE_IMG) \
		go test -tags restart ./e2e/restart/ -v -count=1 -run '$(1)' -timeout $(2)
endef

.PHONY: test-restart
test-restart: lint-e2e docker-build docker-build-gateway e2e-remote-image ## Run the gateway restart-recovery tests in the CNI=kindnet|cilium cluster.
	$(call e2e-go-test,$(E2E_RESTART_TESTS),40m)

.PHONY: test-dataplane
test-dataplane: lint-e2e docker-build docker-build-gateway e2e-remote-image ## Run the data-plane tests (Service, isolation, drain, node outage) in the CNI=kindnet|cilium cluster.
	$(call e2e-go-test,$(E2E_DATAPLANE_TESTS),30m)

.PHONY: test-controller
test-controller: lint-e2e docker-build docker-build-gateway e2e-remote-image ## Run the controller tests (live site changes, allowed callers, site status) in the CNI=kindnet|cilium cluster.
	$(call e2e-go-test,$(E2E_CONTROLLER_TESTS),30m)

.PHONY: test-slices
test-slices: lint-e2e docker-build docker-build-gateway e2e-remote-image ## Run the slice tests (container restart in place, two slices for one pod) in the CNI=kindnet|cilium cluster.
	$(call e2e-go-test,$(E2E_SLICE_TESTS),20m)

.PHONY: test-e2e
test-e2e: lint-e2e docker-build docker-build-gateway e2e-remote-image ## Run the restart-recovery, the data-plane, the controller and the slice tests in the CNI=kindnet|cilium cluster.
	$(call e2e-go-test,$(E2E_RESTART_TESTS)|$(E2E_DATAPLANE_TESTS)|$(E2E_CONTROLLER_TESTS)|$(E2E_SLICE_TESTS),80m)

.PHONY: e2e-cluster-delete
e2e-cluster-delete: ## Delete the kind cluster for CNI=kindnet|cilium.
	$(KIND) delete cluster --name $(KIND_CLUSTER)

##@ Build

.PHONY: build
build: manifests generate fmt vet ## Build manager binary.
	go build -o bin/manager ./cmd/controller

.PHONY: build-gateway
build-gateway: fmt vet ## Build the gateway binary.
	go build -o bin/gateway ./cmd/gateway

.PHONY: run
run: manifests generate fmt vet ## Run a controller from your host.
	go run ./cmd/controller

# If you wish to build the manager image targeting other platforms you can use the --platform flag.
# (i.e. docker build --platform linux/arm64). However, you must enable docker buildKit for it.
# More info: https://docs.docker.com/develop/develop-images/build_enhancements/
# Override BASE_IMAGE to build from another registry, e.g.
# make docker-build IMG=<img> BASE_IMAGE=docker.io/library/golang:1.27
.PHONY: docker-build
docker-build: ## Build docker image with the manager.
	$(CONTAINER_TOOL) build -f Dockerfile.controller $(if $(BASE_IMAGE),--build-arg BASE_IMAGE=$(BASE_IMAGE)) -t ${IMG} .

.PHONY: docker-build-gateway
docker-build-gateway: ## Build the gateway image.
	$(CONTAINER_TOOL) build -f Dockerfile.gateway -t ${GATEWAY_IMG} .

.PHONY: docker-push
docker-push: ## Push docker image with the manager.
	$(CONTAINER_TOOL) push ${IMG}

# PLATFORMS defines the target platforms for the manager image be built to provide support to multiple
# architectures. (i.e. make docker-buildx IMG=myregistry/mypoperator:0.0.1). To use this option you need to:
# - be able to use docker buildx. More info: https://docs.docker.com/build/buildx/
# - have enabled BuildKit. More info: https://docs.docker.com/develop/develop-images/build_enhancements/
# - be able to push the image to your registry (i.e. if you do not set a valid value via IMG=<myregistry/image:<tag>> then the export will fail)
# To adequately provide solutions that are compatible with multiple platforms, you should consider using this option.
PLATFORMS ?= linux/arm64,linux/amd64,linux/s390x,linux/ppc64le
.PHONY: docker-buildx
docker-buildx: ## Build and push docker image for the manager for cross-platform support
	# copy existing Dockerfile and insert --platform=${BUILDPLATFORM} into Dockerfile.cross, and preserve the original Dockerfile
	sed -e '1 s/\(^FROM\)/FROM --platform=\$$\{BUILDPLATFORM\}/; t' -e ' 1,// s//FROM --platform=\$$\{BUILDPLATFORM\}/' Dockerfile.controller > Dockerfile.cross
	- $(CONTAINER_TOOL) buildx create --name cloud-dialin-builder
	$(CONTAINER_TOOL) buildx use cloud-dialin-builder
	- $(CONTAINER_TOOL) buildx build --push --platform=$(PLATFORMS) $(if $(BASE_IMAGE),--build-arg BASE_IMAGE=$(BASE_IMAGE)) --tag ${IMG} -f Dockerfile.cross .
	- $(CONTAINER_TOOL) buildx rm cloud-dialin-builder
	rm Dockerfile.cross

.PHONY: build-installer
build-installer: manifests generate kustomize ## Generate a consolidated YAML with CRDs and deployment.
	mkdir -p dist
	cd config/manager && "$(KUSTOMIZE)" edit set image controller=${IMG}
	"$(KUSTOMIZE)" build config/default > dist/install.yaml

##@ Deployment

ifndef ignore-not-found
  ignore-not-found = false
endif

.PHONY: install
install: manifests kustomize ## Install CRDs into the K8s cluster specified in ~/.kube/config.
	@out="$$( "$(KUSTOMIZE)" build config/crd 2>/dev/null || true )"; \
	if [ -n "$$out" ]; then echo "$$out" | "$(KUBECTL)" apply -f -; else echo "No CRDs to install; skipping."; fi

.PHONY: uninstall
uninstall: manifests kustomize ## Uninstall CRDs from the K8s cluster specified in ~/.kube/config. Call with ignore-not-found=true to ignore resource not found errors during deletion.
	@out="$$( "$(KUSTOMIZE)" build config/crd 2>/dev/null || true )"; \
	if [ -n "$$out" ]; then echo "$$out" | "$(KUBECTL)" delete --ignore-not-found=$(ignore-not-found) -f -; else echo "No CRDs to delete; skipping."; fi

.PHONY: deploy
deploy: manifests kustomize ## Deploy controller to the K8s cluster specified in ~/.kube/config.
	cd config/manager && "$(KUSTOMIZE)" edit set image controller=${IMG}
	"$(KUSTOMIZE)" build config/default | "$(KUBECTL)" apply -f -

# e2e-deploy targets the kind cluster of CNI by its context, never the current
# one. The restart makes a controller already deployed run the image loaded
# last: its tag stays :dev, so the apply alone would not replace the pod.
.PHONY: e2e-deploy
e2e-deploy: kustomize ## Deploy the controller with its CRDs and webhooks from config/e2e into the CNI=kindnet|cilium cluster (cert-manager must run), restart it and wait for its rollout.
	"$(KUSTOMIZE)" build config/e2e | "$(KUBECTL)" --context kind-$(KIND_CLUSTER) apply --server-side -f -
	"$(KUBECTL)" --context kind-$(KIND_CLUSTER) rollout restart deployment/cloud-dialin-controller-manager -n cloud-dialin-system
	"$(KUBECTL)" --context kind-$(KIND_CLUSTER) rollout status deployment/cloud-dialin-controller-manager -n cloud-dialin-system --timeout=180s

.PHONY: undeploy
undeploy: kustomize ## Undeploy controller from the K8s cluster specified in ~/.kube/config. Call with ignore-not-found=true to ignore resource not found errors during deletion.
	"$(KUSTOMIZE)" build config/default | "$(KUBECTL)" delete --ignore-not-found=$(ignore-not-found) -f -

##@ Dependencies

## Location to install dependencies to
LOCALBIN ?= $(shell pwd)/bin
$(LOCALBIN):
	mkdir -p "$(LOCALBIN)"

## Tool Binaries
KUBECTL ?= kubectl
KUSTOMIZE ?= $(LOCALBIN)/kustomize
CONTROLLER_GEN ?= $(LOCALBIN)/controller-gen
ENVTEST ?= $(LOCALBIN)/setup-envtest
GOLANGCI_LINT = $(LOCALBIN)/golangci-lint
HELM ?= $(LOCALBIN)/helm
# := and a name of our own: an exported HELM_PLUGINS must never point the
# helm-plugins recipe (which wipes this directory) outside bin/.
HELM_PLUGINS_DIR := $(LOCALBIN)/helm-plugins

## Tool Versions
KUSTOMIZE_VERSION ?= v5.8.3
CONTROLLER_TOOLS_VERSION ?= v0.23.0
HELM_VERSION ?= v4.3.3
HELM_UNITTEST_VERSION ?= v1.3.0

#ENVTEST_VERSION is the controller-runtime version to use for setup-envtest, derived from go.mod
ENVTEST_VERSION ?= $(shell v='$(call gomodver,sigs.k8s.io/controller-runtime)'; \
  [ -n "$$v" ] || { echo "Set ENVTEST_VERSION manually (controller-runtime replace has no tag)" >&2; exit 1; }; \
  printf '%s\n' "$$v")

#ENVTEST_K8S_VERSION is the version of Kubernetes to use for setting up ENVTEST binaries (i.e. 1.31)
ENVTEST_K8S_VERSION ?= $(shell v='$(call gomodver,k8s.io/api)'; \
  [ -n "$$v" ] || { echo "Set ENVTEST_K8S_VERSION manually (k8s.io/api replace has no tag)" >&2; exit 1; }; \
  printf '%s\n' "$$v" | sed -E 's/^v?[0-9]+\.([0-9]+).*/1.\1/')

GOLANGCI_LINT_VERSION ?= v2.16.0
.PHONY: kustomize
kustomize: $(KUSTOMIZE) ## Download kustomize locally if necessary.
$(KUSTOMIZE): $(LOCALBIN)
	$(call go-install-tool,$(KUSTOMIZE),sigs.k8s.io/kustomize/kustomize/v5,$(KUSTOMIZE_VERSION))

.PHONY: helm
helm: $(HELM) ## Download helm locally if necessary.
$(HELM): $(LOCALBIN)
	$(call go-install-tool,$(HELM),helm.sh/helm/v4/cmd/helm,$(HELM_VERSION))

# helm-unittest is a Helm plugin: installing it into bin/ leaves the user's
# own Helm plugins untouched.
.PHONY: helm-plugins
helm-plugins: $(LOCALBIN)/.helm-unittest-$(HELM_UNITTEST_VERSION) ## Install the helm-unittest plugin into bin/ if necessary.
$(LOCALBIN)/.helm-unittest-$(HELM_UNITTEST_VERSION): $(HELM)
	rm -rf "$(HELM_PLUGINS_DIR)"
	mkdir -p "$(HELM_PLUGINS_DIR)"
	HELM_PLUGINS="$(HELM_PLUGINS_DIR)" "$(HELM)" plugin install https://github.com/helm-unittest/helm-unittest.git --version $(HELM_UNITTEST_VERSION) --verify=false
	touch "$@"

.PHONY: controller-gen
controller-gen: $(CONTROLLER_GEN) ## Download controller-gen locally if necessary.
$(CONTROLLER_GEN): $(LOCALBIN)
	$(call go-install-tool,$(CONTROLLER_GEN),sigs.k8s.io/controller-tools/cmd/controller-gen,$(CONTROLLER_TOOLS_VERSION))

.PHONY: setup-envtest
setup-envtest: envtest ## Download the binaries required for ENVTEST in the local bin directory.
	@echo "Setting up envtest binaries for Kubernetes version $(ENVTEST_K8S_VERSION)..."
	@"$(ENVTEST)" use $(ENVTEST_K8S_VERSION) --bin-dir "$(LOCALBIN)" -p path || { \
		echo "Error: Failed to set up envtest binaries for version $(ENVTEST_K8S_VERSION)."; \
		exit 1; \
	}

.PHONY: envtest-assets
envtest-assets: ## Print the KUBEBUILDER_ASSETS path, to run envtest packages by hand with make -s envtest-assets.
	@$(MAKE) --no-print-directory -s envtest >&2
	@"$(ENVTEST)" use $(ENVTEST_K8S_VERSION) --bin-dir "$(LOCALBIN)" -p path

.PHONY: envtest
envtest: $(ENVTEST) ## Download setup-envtest locally if necessary.
$(ENVTEST): $(LOCALBIN)
	$(call go-install-tool,$(ENVTEST),sigs.k8s.io/controller-runtime/tools/setup-envtest,$(ENVTEST_VERSION))

.PHONY: golangci-lint
golangci-lint: $(GOLANGCI_LINT) ## Download golangci-lint locally if necessary.
$(GOLANGCI_LINT): | $(LOCALBIN)
	$(call go-install-tool,$(GOLANGCI_LINT),github.com/golangci/golangci-lint/v2/cmd/golangci-lint,$(GOLANGCI_LINT_VERSION))
	@test -f .custom-gcl.yml && { \
		echo "Building custom golangci-lint with plugins..." && \
		$(GOLANGCI_LINT) custom --destination $(LOCALBIN) --name golangci-lint-custom && \
		mv -f $(LOCALBIN)/golangci-lint-custom $(GOLANGCI_LINT); \
	} || true

# go-install-tool will 'go install' any package with custom target and name of binary, if it doesn't exist
# $1 - target path with name of binary
# $2 - package url which can be installed
# $3 - specific version of package
define go-install-tool
@[ -f "$(1)-$(3)" ] && [ "$$(readlink -- "$(1)" 2>/dev/null)" = "$(1)-$(3)" ] || { \
set -e; \
package=$(2)@$(3) ;\
echo "Downloading $${package}" ;\
rm -f "$(1)" ;\
GOBIN="$(LOCALBIN)" go install $${package} ;\
mv "$(LOCALBIN)/$$(basename "$(1)")" "$(1)-$(3)" ;\
} ;\
ln -sf "$$(realpath "$(1)-$(3)")" "$(1)"
endef

define gomodver
$(shell go list -m -f '{{if .Replace}}{{.Replace.Version}}{{else}}{{.Version}}{{end}}' $(1) 2>/dev/null)
endef
