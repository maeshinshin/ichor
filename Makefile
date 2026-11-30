# Placeholders build-ichor-embed refuses: they name no registry, so no cluster can pull them.
PLACEHOLDER_IMG := controller:latest
PLACEHOLDER_IMG_UI := ichor-ui:latest
# Image URL to use all building/pushing image targets
IMG ?= $(PLACEHOLDER_IMG)
# Image URL for the ichor-ui image target
IMG_UI ?= $(PLACEHOLDER_IMG_UI)
# Image URL for the installer image target
IMG_INSTALLER ?= ichor-installer:latest
# VERSION is linked into every Ichor binary (internal/version); "dev" means unversioned.
VERSION ?= dev
LDFLAGS := -X github.com/maeshinshin/ichor/internal/version.Version=$(VERSION)
# YEAR is pinned: it lands in committed zz_generated headers, so the clock must not drive it.
YEAR ?= 2026

# Get the currently used golang install path (in GOPATH/bin, unless GOBIN is set)
ifeq (,$(shell go env GOBIN))
GOBIN=$(shell go env GOPATH)/bin
else
GOBIN=$(shell go env GOBIN)
endif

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
manifests: controller-gen manifests-ichor-ui ## Generate WebhookConfiguration, ClusterRole and CustomResourceDefinition objects.
	"$(CONTROLLER_GEN)" rbac:roleName=manager-role crd webhook paths="$(CONTROLLER_GEN_PATHS)" output:crd:artifacts:config=config/crd/bases
	$(MAKE) sync-crds

.PHONY: sync-crds
sync-crds: ## Sync config/crd/bases/ into dist/chart/templates/crd/ (CONTRIBUTING.md explains why, in place of kubebuilder edit --plugins=helm/v2-alpha).
	go run ./internal/tools/synccrds

CILIUM_CHART_VERSION ?= 1.20.5
CILIUM_CHART_SHA256 ?= 0c7592eb75179ecf46dd3ec22145916f0164c4401214ea15afb5b230b1d11a21

.PHONY: cilium-chart
cilium-chart: ## Fetch the pinned Cilium chart into pkg/cni/cilium/chart/ and verify its SHA-256.
	curl -fsSL -o pkg/cni/cilium/chart/cilium-$(CILIUM_CHART_VERSION).tgz https://helm.cilium.io/cilium-$(CILIUM_CHART_VERSION).tgz
	echo "$(CILIUM_CHART_SHA256)  pkg/cni/cilium/chart/cilium-$(CILIUM_CHART_VERSION).tgz" | sha256sum -c -

GATEWAY_API_VERSION ?= v1.6.1
GATEWAY_API_SHA256 ?= 24d931f22abd8e40c973264319ead7cfa09d0fb7716b7ab1ee2ff174cb063a73
# The seven CRDs Cilium's gatewayAPI reads; the standard channel's ListenerSet, TCPRoute and UDPRoute are left out.
GATEWAY_API_CRDS ?= backendtlspolicies gatewayclasses gateways grpcroutes httproutes referencegrants tlsroutes

.PHONY: gateway-api-crds
gateway-api-crds: ## Fetch the pinned Gateway API standard-channel install, verify its SHA-256 and extract the CRDs that ichor init --gateway-api applies.
	mkdir -p bin/gateway-api
	curl -fsSL -o bin/gateway-api/standard-install.yaml https://github.com/kubernetes-sigs/gateway-api/releases/download/$(GATEWAY_API_VERSION)/standard-install.yaml
	echo "$(GATEWAY_API_SHA256)  bin/gateway-api/standard-install.yaml" | sha256sum -c -
	go run ./internal/tools/gatewayapicrds -in bin/gateway-api/standard-install.yaml -out pkg/cni/gatewayapi/crds.yaml -names "$(GATEWAY_API_CRDS)" -version $(GATEWAY_API_VERSION)

.PHONY: cilium-goldens
cilium-goldens: ## Regenerate pkg/cni/cilium/testdata/bootstrap-*.golden.yaml from the embedded Cilium chart.
	go run ./internal/tools/ciliumgolden

.PHONY: bump-cilium-patch
bump-cilium-patch: ## Move the embedded Cilium chart to the newest patch of its minor, if the images are signed (hack/bump-cilium-patch.sh; CI runs it daily).
	hack/bump-cilium-patch.sh

.PHONY: check-cilium-bump
check-cilium-bump: ## Run the rewrite half of the Cilium patch bot (hack/bump-cilium-rewrite.sh) on a made-up next patch in a throwaway copy, then the tests the bot's pull request must pass.
	hack/check-cilium-bump.sh

# The foreign-cluster e2e tests (test/e2e/foreign) install this one-minor-older chart as the
# Cilium a foreign cluster starts with, so adopt's takeover of a live 1.19 is covered.
FOREIGN_CILIUM_CHART_VERSION ?= 1.19.10
FOREIGN_CILIUM_CHART_SHA256 ?= b7252afca3413a33e2b987c954e52441e96979e411e1495ecc6aefe8cd258863

.PHONY: foreign-cilium-chart
foreign-cilium-chart: ## Fetch the pinned Cilium 1.19 chart the foreign-cluster e2e tests install and verify its SHA-256 (a no-op when the file is already there and matches).
	@f=pkg/cni/cilium/chart/cilium-$(FOREIGN_CILIUM_CHART_VERSION).tgz; \
	if echo "$(FOREIGN_CILIUM_CHART_SHA256)  $$f" | sha256sum -c --status -; then exit 0; fi; \
	curl -fsSL -o $$f https://helm.cilium.io/cilium-$(FOREIGN_CILIUM_CHART_VERSION).tgz && \
	echo "$(FOREIGN_CILIUM_CHART_SHA256)  $$f" | sha256sum -c -

# TestA6Refused installs this chart, two minors below the embedded chart (cilium.ChartVersion). The digest is the one helm.cilium.io's
# index.yaml lists for it.
FOREIGN_OLD_CILIUM_CHART_VERSION ?= 1.16.19
FOREIGN_OLD_CILIUM_CHART_SHA256 ?= 91672864f438a2a45fbfac65b0f8b42a8dd76e9e712cabe602311c34f290f7a3

.PHONY: foreign-old-cilium-chart
foreign-old-cilium-chart: ## Fetch the pinned Cilium 1.16 chart TestA6Refused installs into bin/foreign/chart116/ and verify its SHA-256.
	mkdir -p bin/foreign/chart116
	curl -fsSL -o bin/foreign/chart116/cilium-$(FOREIGN_OLD_CILIUM_CHART_VERSION).tgz https://helm.cilium.io/cilium-$(FOREIGN_OLD_CILIUM_CHART_VERSION).tgz
	echo "$(FOREIGN_OLD_CILIUM_CHART_SHA256)  bin/foreign/chart116/cilium-$(FOREIGN_OLD_CILIUM_CHART_VERSION).tgz" | sha256sum -c -

.PHONY: adr-index
adr-index: ## Regenerate docs/adr/README.md's index table from each ADR's own Decided:/Status: line.
	go run ./internal/tools/adrindex

.PHONY: check-claims
check-claims: ## Fail when a Markdown file or Go comment states that something was tested, measured, verified or confirmed (internal/tools/claimcheck). make test runs it too.
	go test -count=1 ./internal/tools/claimcheck/

.PHONY: check-release-record
check-release-record: ## Fail when the packaged chart's (hack/assemble-chart.sh, as make helm-package builds it) Helm release record exceeds the 1,048,576 bytes a Secret holds; prints the size and headroom (internal/tools/releaserecord).
	@# The release packages with the image digests pinned, which adds bytes to values.yaml, so the gate pins placeholder digests of the same length.
	@work=$$(mktemp -d) && trap 'rm -rf "$$work"' EXIT && \
	for n in ichor-controller ichor-ui; do echo "ghcr.io/maeshinshin/$$n@sha256:$$(printf '%064d' 0)" >> "$$work/digests.txt"; done && \
	IMAGE_DIGESTS="$$work/digests.txt" APP_VERSION="$(APP_VERSION)" hack/assemble-chart.sh $(HELM_CHART_DIR) "$$work" && \
	go run ./internal/tools/releaserecord "$$work/ichor"

.PHONY: renovate-validate
renovate-validate: ## Validate renovate.json with the Renovate config validator at the pinned version (renovate@44.198.3, strict); needs the npm registry on first run. Not part of lint: CI does not run it.
	npx --yes --package renovate@44.198.3 -- renovate-config-validator --strict

.PHONY: docs-reference
docs-reference: ## Regenerate docs/reference/cli (from the ichor command tree) and docs/reference/crds (from config/crd/bases); run after manifests.
	go run ./internal/tools/gendocs

.PHONY: third-party-notices
third-party-notices: ui-install ## Regenerate THIRD-PARTY-NOTICES from go.mod, the Go module cache, ui/package-lock.json and the embedded Cilium chart.
	go run ./internal/tools/thirdpartynotices

.PHONY: generate
generate: controller-gen ## Generate mirror types (go generate) plus DeepCopy, DeepCopyInto, and DeepCopyObject method implementations.
	go generate ./...
	"$(CONTROLLER_GEN)" object:headerFile="hack/boilerplate.go.txt",year=$(YEAR) paths="$(CONTROLLER_GEN_PATHS)"
	"$(CONTROLLER_GEN)" object:headerFile="hack/boilerplate.typedconfig.go.txt",year=$(YEAR) paths="{./pkg/typedconfig,./pkg/ichorconfig}"

.PHONY: fmt
fmt: ## Run go fmt against code.
	go fmt ./...

.PHONY: vet
vet: ## Run go vet against code.
	go vet ./...
	# internal/uiapi/rbac_markers.go lives behind the ichorui_rbac build tag so
	# make manifests never merges its markers into manager-role; that tag also means the
	# file is never type-checked by a plain "go vet ./..." (or "go build"/"go test"). This
	# is the one place that compiles it, so a syntax or type error in it is still caught.
	go vet -tags ichorui_rbac ./internal/uiapi/...
	# The e2e tree is behind the e2e tag, so a plain "go vet ./..." never type-checks it. A call
	# that no longer matches a helper's signature fails here, not on a cluster run.
	go vet -tags e2e ./test/...
	# The installembed tag is vetted in build-ichor-embed, right after it copies the generated
	# manifest in, because its file cannot be type-checked until that copy exists.
	# uiembed is not vetted anywhere in this Makefile: its file embeds cmd/ichor-ui/dist, which only
	# ui-build writes (npm ci, the field index and a Vite build). CI makes it in make ui-ci, after
	# make test, so vet would have to wait for the whole UI build.
	# ignore_autogenerated is not vetted: controller-gen's tag for regenerating the zz_generated files,
	# and no build selects it. Selecting it removes the DeepCopy methods that k8s.io/apimachinery needs.

.PHONY: test
test: manifests generate fmt vet setup-envtest build-installer ## Run tests.
	# -timeout: internal/controller alone takes about 470s on a GitHub runner and 530s on a
	# 4-core workstation, close to Go's default 10m. The ceiling sits well above both; see
	# the timing note in internal/controller/suite_test.go.
	KUBEBUILDER_ASSETS="$(shell "$(ENVTEST)" use $(ENVTEST_K8S_VERSION) --bin-dir "$(LOCALBIN)" -p path)" go test -timeout 30m $$(go list ./... | grep -v '/test/e2e$$') -coverprofile cover.out

.PHONY: remote-gate
remote-gate: ## Run the full gate (go test, lint, ui-ci) for HEAD as parallel Jobs in the cluster and namespace GATE_CONTEXT and GATE_NAMESPACE name; logs in remote-gate-out/.
	hack/remote-gate.sh

# cluster-gate: the gate as one Job in a cluster (hack/cluster-gate.sh). Nothing is hardcoded: the
# kubeconfig defaults to $KUBECONFIG or ~/.kube/config, the context to the kubeconfig's current one.
GATE_KUBECONFIG ?= $(or $(KUBECONFIG),$(HOME)/.kube/config)
GATE_CONTEXT ?=
GATE_NAMESPACE ?= ichor-e2e
GATE_REF ?= HEAD
GATE_IMAGE ?= docker.io/library/golang:1.27.4-bookworm
GATE_STORAGE_CLASS ?=
GATE_CACHE_SIZE ?= 20Gi
# GATE_NAMESPACE is not exported: its default would reach remote-gate, which requires it set; cluster-gate.sh defaults it.
export GATE_KUBECONFIG GATE_CONTEXT GATE_REF GATE_IMAGE GATE_STORAGE_CLASS GATE_CACHE_SIZE

.PHONY: cluster-gate
cluster-gate: ## Run the gate (make test, then make lint) for GATE_REF (default HEAD; committed files only, uncommitted changes are not sent) as a Job in GATE_NAMESPACE on GATE_KUBECONFIG/GATE_CONTEXT; exits non-zero if it fails. GATE_RENDER=1 make cluster-gate prints the manifests only.
	@hack/cluster-gate.sh

.PHONY: test-e2e
test-e2e: test-e2e-prereqs manifests generate fmt vet ## Run the PR-sized (short) e2e set against the cluster given by KUBECONFIG.
	go test -tags=e2e ./test/e2e/ -v -ginkgo.v -ginkgo.label-filter=short

.PHONY: controller-static
controller-static: ## Build a statically linked controller binary to copy into the verification pod (not an image)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o "$(LOCALBIN)/manager-static" cmd/main.go

# --- talosctl-qemu harness (CI, GitHub's ubuntu-24.04 runners) ---
TEST_E2E_KUBECONFIG ?= $(LOCALBIN)/test-e2e.kubeconfig

.PHONY: setup-test-e2e
setup-test-e2e: ## Provision the throwaway qemu Talos cluster CI's e2e job runs against; publishes KUBECONFIG and ICHOR_E2E_TALOS_NODES
	mkdir -p $(LOCALBIN)
	KUBECONFIG=$(TEST_E2E_KUBECONFIG) talosctl cluster create qemu --name ichor-test-e2e --workers 1 | tee $(LOCALBIN)/test-e2e-create.log
	@if [ -n "$$GITHUB_ENV" ]; then echo "KUBECONFIG=$(TEST_E2E_KUBECONFIG)" >> "$$GITHUB_ENV"; fi
	# shortcut: scrapes the worker's address out of "talosctl cluster create"'s
	# human-readable summary table, a format never observed (this sandbox has no root to
	# run talosctl cluster create qemu) and not a documented interface; upgrade the first
	# time a QEMU-capable CI run goes red because the scrape found nothing, by replacing
	# it with the provisioner's state directory under ~/.talos/clusters/<name>/ or a
	# machine-readable talosctl output if one exists by then.
	$(eval TEST_E2E_WORKER := $(shell grep -i worker $(LOCALBIN)/test-e2e-create.log | grep -oE '[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+' | head -1))
	@test -n "$(TEST_E2E_WORKER)" || { echo "setup-test-e2e: no worker address found in $(LOCALBIN)/test-e2e-create.log; refusing to run talosctl reset without an explicit node"; exit 1; }
	talosctl --context ichor-test-e2e reset --nodes $(TEST_E2E_WORKER) --graceful=false --reboot --wait
	# talosctl --wait also passes when the worker only rebooted. The worker is wiped only once its insecure
	# API answers (maintenance mode), so wait for that before the e2e nodes are published.
	@n=0; until talosctl --nodes $(TEST_E2E_WORKER) version --insecure >/dev/null 2>&1; do n=$$((n+1)); [ $$n -lt 60 ] || { echo "setup-test-e2e: worker $(TEST_E2E_WORKER) did not answer in maintenance mode after the reset"; exit 1; }; sleep 5; done
	@if [ -n "$$GITHUB_ENV" ]; then echo "ICHOR_E2E_TALOS_NODES=$(TEST_E2E_WORKER)" >> "$$GITHUB_ENV"; fi

.PHONY: cleanup-test-e2e
cleanup-test-e2e: ## Tear down the cluster setup-test-e2e provisioned; a no-op if there is nothing to tear down
	@KUBECONFIG=$(TEST_E2E_KUBECONFIG) talosctl cluster destroy --name ichor-test-e2e || echo "cleanup-test-e2e: talosctl cluster destroy failed (expected when setup-test-e2e never created the cluster); look for a leftover cluster" >&2

.PHONY: lint
lint: golangci-lint proto-lint ## Run golangci-lint and buf lint (proto-lint is a prerequisite so CI catches proto drift)
	"$(GOLANGCI_LINT)" run

.PHONY: lint-config
lint-config: golangci-lint ## Verify golangci-lint linter configuration
	"$(GOLANGCI_LINT)" config verify

##@ Build

.PHONY: build
build: manifests generate fmt vet ## Build manager binary.
	go build -ldflags "$(LDFLAGS)" -o bin/manager ./cmd

.PHONY: build-ichor
build-ichor: fmt vet ## Build the ichor CLI binary (placeholder install manifest; see build-ichor-embed).
	go build -ldflags "$(LDFLAGS)" -o bin/ichor ./cmd/ichor

# Runs before build-installer, which keeps the placeholders: make test, make deploy and hack/remote-gate.sh apply
# that manifest to clusters that load images locally, so only the embed path refuses them.
.PHONY: check-embed-images
check-embed-images:
	@if [ "$(IMG)" = "$(PLACEHOLDER_IMG)" ] || [ "$(IMG_UI)" = "$(PLACEHOLDER_IMG_UI)" ]; then \
	  [ "$(IMG)" != "$(PLACEHOLDER_IMG)" ] || echo "build-ichor-embed: IMG is still the placeholder $(PLACEHOLDER_IMG); set IMG to the pushed controller image." >&2; \
	  [ "$(IMG_UI)" != "$(PLACEHOLDER_IMG_UI)" ] || echo "build-ichor-embed: IMG_UI is still the placeholder $(PLACEHOLDER_IMG_UI); set IMG_UI to the pushed ichor-ui image." >&2; \
	  echo "The embedded manifest would name images no cluster can pull. Working form:" >&2; \
	  echo "  make build-ichor-embed VERSION=v0.0.8-abc1234 IMG=ghcr.io/maeshinshin/ichor-controller:v0.0.8-abc1234 IMG_UI=ghcr.io/maeshinshin/ichor-ui:v0.0.8-abc1234 IMAGE_DIGESTS=bin/digests.txt" >&2; \
	  exit 1; \
	fi
	@for pair in IMG=$(IMG) IMG_UI=$(IMG_UI); do \
	  name=$${pair%%=*}; img=$${pair#*=}; last=$${img##*/}; \
	  case "$$last" in \
	    *:latest) echo "build-ichor-embed: $$name is $$img, which is tagged latest; tag it with the version being built." >&2; exit 1 ;; \
	    *:*) ;; \
	    *) echo "build-ichor-embed: $$name is $$img, which has no tag; tag it with the version being built." >&2; exit 1 ;; \
	  esac; \
	  case "$$img" in */*) host=$${img%%/*}; case "$$host" in *:*) echo "build-ichor-embed: warning: $$name is $$img, which names the registry $$host with a port. The nodes pull it over HTTPS unless a registry mirror covers $$host, and a plain-HTTP registry then fails with ImagePullBackOff. Name the image under the host the mirror serves, e.g. ghcr.io, and give ichor init --registry-mirror ghcr.io=http://$$host." >&2 ;; esac ;; esac; \
	done

# build-installer runs from the recipe, not as a prerequisite: under make -k a failed check does not stop a prerequisite
# from running, and build-installer would rewrite dist/install.yaml with the placeholders.
.PHONY: build-ichor-embed
build-ichor-embed: check-embed-images ## Build the ichor CLI with Ichor's own install manifest embedded (what `ichor init` applies).
	$(MAKE) build-installer
	cp dist/install.yaml internal/installmanifest/install.yaml
	cp dist/network-policies.yaml internal/installmanifest/network-policies.yaml
	go vet -tags installembed ./internal/installmanifest/...
	CGO_ENABLED=0 go build -tags installembed -ldflags "$(LDFLAGS)" -o bin/ichor ./cmd/ichor
	@# A dynamically linked ichor needs its loader, so it does not run in a minimal container (a busybox pod). file says so only for ELF, so a macOS build passes.
	@if file -b bin/ichor | grep -q 'dynamically linked'; then echo "build-ichor-embed: bin/ichor is dynamically linked and will not run in a minimal container: $$(file -b bin/ichor)" >&2; exit 1; fi

.PHONY: run
run: manifests generate fmt vet ## Run a controller from your host.
	go run ./cmd

# The images are built by ko (.ko.yaml: linux/amd64 and linux/arm64 indexes, no container runtime). A layout in
# OCI_DIR/<name> is the compiled image; crane pushes it as it is, so the digest printed is the index digest.
OCI_DIR ?= bin/oci
## Registry host (and port) the images are pushed to: REGISTRY/maeshinshin/<name>:VERSION.
REGISTRY ?=
## A plain-HTTP local registry by default; the release workflow sets it empty for ghcr.io.
CRANE_INSECURE ?= --insecure
# ko-layout NAME IMPORT_PATH: compile one image into OCI_DIR/NAME without a registry (registry.invalid is a placeholder: nothing is pushed).
define ko-layout
@test "$(VERSION)" != dev || { echo "VERSION must not be 'dev', e.g. VERSION=v0.0.8-abc1234" >&2; exit 1; }
mkdir -p $(2)/kodata && cp THIRD-PARTY-NOTICES $(2)/kodata/
rm -rf $(OCI_DIR)/$(1)
mkdir -p $(2)/kodata && cp LICENSE NOTICE $(2)/kodata/
VERSION="$(VERSION)" KO_DOCKER_REPO=registry.invalid ko build --bare --push=false --oci-layout-path $(OCI_DIR)/$(1) $(2)
endef
# crane-push NAME: push OCI_DIR/NAME as REGISTRY/maeshinshin/NAME:VERSION and append its repo@digest line to DIGEST_FILE.
define crane-push
crane push $(CRANE_INSECURE) $(OCI_DIR)/$(1) "$(REGISTRY)/maeshinshin/$(1):$(VERSION)" | tee -a "$(DIGEST_FILE)"
endef

# The digest flow: the installer image embeds the install manifest, so it is built last,
# from a manifest that names the controller and ichor-ui images by digest (IMAGE_DIGESTS, below). Each step is a
# target so the release workflow can run them in separate jobs; demo-images runs them all.
IMAGE_TAG_CTL = ghcr.io/maeshinshin/ichor-controller:$(VERSION)
IMAGE_TAG_UI = ghcr.io/maeshinshin/ichor-ui:$(VERSION)
## File of "<repo>@<digest>" lines (the images-push-* targets write it) that build-installer and helm-package pin the controller and ichor-ui images with.
IMAGE_DIGESTS ?=
DIGEST_FILE ?= bin/digests.txt

.PHONY: demo-images
demo-images: ## Build the three images with ko and push them to REGISTRY (VERSION=v0.0.8-abc1234 REGISTRY=localhost:5000), both platforms; the install manifest names the controller and UI images by digest (DIGEST_FILE=bin/digests.txt); the tree stays unchanged.
	$(MAKE) images-build-core VERSION="$(VERSION)"
	$(MAKE) images-push-core VERSION="$(VERSION)" REGISTRY="$(REGISTRY)" DIGEST_FILE="$(DIGEST_FILE)"
	$(MAKE) images-build-installer VERSION="$(VERSION)" IMAGE_DIGESTS="$(DIGEST_FILE)"
	$(MAKE) images-push-installer VERSION="$(VERSION)" REGISTRY="$(REGISTRY)" DIGEST_FILE="$(DIGEST_FILE)"

.PHONY: images-build-core
images-build-core: ui-build ## Compile the controller and ichor-ui images into OCI_DIR (no registry).
	$(call ko-layout,ichor-controller,./cmd)
	$(call ko-layout,ichor-ui,./cmd/ichor-ui)

.PHONY: images-push-core
images-push-core: ## Push the controller and ichor-ui images from images-build-core (DIGEST_FILE receives their repo@digest lines).
	mkdir -p "$$(dirname "$(DIGEST_FILE)")"
	: > "$(DIGEST_FILE)"
	$(call crane-push,ichor-controller)
	$(call crane-push,ichor-ui)

.PHONY: images-build-installer
images-build-installer: ## Render the install manifest with the digests in IMAGE_DIGESTS (or tags, if empty), embed it and compile the installer image into OCI_DIR.
	$(MAKE) build-installer IMG=$(IMAGE_TAG_CTL) IMG_UI=$(IMAGE_TAG_UI) IMAGE_DIGESTS="$(IMAGE_DIGESTS)"
	cp dist/install.yaml internal/installmanifest/install.yaml
	cp dist/network-policies.yaml internal/installmanifest/network-policies.yaml
	$(call ko-layout,ichor-installer,./cmd/ichor)
	@# The same CLI, static, for the demo and hardware tests (they run it from bin/img/ichor/ichor).
	CGO_ENABLED=0 go build -tags installembed -trimpath -ldflags "-s -w $(LDFLAGS)" -o bin/img/ichor/ichor ./cmd/ichor

.PHONY: images-push-installer
images-push-installer: ## Push the installer image from images-build-installer (its repo@digest line is appended to DIGEST_FILE).
	$(call crane-push,ichor-installer)

# The two-step flow with tags in the manifest (no digests): build, then push to a registry of your own
# (docs/development/build-from-source.md). The release workflow uses the digest flow above.
.PHONY: demo-images-build
demo-images-build: images-build-core ## Compile the three images into OCI_DIR, the install manifest naming the images by tag (no registry).
	$(MAKE) images-build-installer VERSION="$(VERSION)"

.PHONY: demo-images-push
demo-images-push: images-push-core images-push-installer ## Push the images from demo-images-build (DIGEST_FILE=<path> receives repo@digest lines).

# KO_DOCKER_REPO=kind.local makes ko load each image into this kind cluster itself, and ko reads KIND_CLUSTER_NAME from the environment.
KIND_CLUSTER_NAME ?= kind

.PHONY: images-kind
images-kind: ui-build ## Build the controller and ichor-ui for this machine and load them into the kind cluster (KIND_CLUSTER_NAME) as kind.local/<name>:latest.
	for n in ichor-controller:./cmd ichor-ui:./cmd/ichor-ui; do \
	  VERSION="$(VERSION)" KO_DOCKER_REPO=kind.local/$${n%%:*} ko build --bare --platform linux/$$(go env GOARCH) $${n#*:}; \
	done

## Where build-installer writes install.yaml and network-policies.yaml.
INSTALL_OUT ?= dist

.PHONY: build-installer
build-installer: manifests generate kustomize ## Generate a consolidated YAML with CRDs and deployment. IMAGE_DIGESTS (repo@digest lines) pins IMG and IMG_UI by digest as <repo>:<tag>@<digest>; without it they stay tags.
	@# Built from a temp copy of config/, so the tracked kustomization.yaml files are never edited.
	mkdir -p $(INSTALL_OUT)
	@work=$$(mktemp -d) && trap 'rm -rf "$$work"' EXIT && cp -r config "$$work/config" && \
	ctl='${IMG}' && ui='${IMG_UI}' && \
	if [ -n "$(IMAGE_DIGESTS)" ]; then \
	  ctl=$$(hack/pin-image.sh "$(IMAGE_DIGESTS)" ichor-controller "$$ctl") && ui=$$(hack/pin-image.sh "$(IMAGE_DIGESTS)" ichor-ui "$$ui"); \
	fi && \
	(cd "$$work/config/manager" && "$(KUSTOMIZE)" edit set image controller="$$ctl") && \
	(cd "$$work/config/manager-ui" && "$(KUSTOMIZE)" edit set image ichor-ui="$$ui") && \
	"$(KUSTOMIZE)" build "$$work/config/installer" > $(INSTALL_OUT)/install.yaml && \
	"$(KUSTOMIZE)" build "$$work/config/cilium-network-policy" > $(INSTALL_OUT)/network-policies.yaml

##@ Deployment

# KUBE_CONTEXT is optional: when set, every kubectl call in the targets below is pinned to that kubeconfig context; when empty, kubectl uses the current-context.
KUBE_CONTEXT ?=
KUBE_CONTEXT_FLAG = $(if $(KUBE_CONTEXT),--context $(KUBE_CONTEXT))
# Server-side apply, as the installer applies (internal/installer FieldOwner): client-side apply keeps the whole
# object in last-applied-configuration, which the 262,144-byte annotation limit refuses for a large CRD.
KUBECTL_SSA = --server-side --force-conflicts --field-manager=ichor-installer

.PHONY: install
install: manifests kustomize ## Install CRDs into the K8s cluster specified in ~/.kube/config. Set KUBE_CONTEXT to pick a context other than the current one.
	@crds="$$( "$(KUSTOMIZE)" build config/crd )"; \
	if [ -n "$$crds" ]; then echo "$$crds" | "$(KUBECTL)" $(KUBE_CONTEXT_FLAG) apply $(KUBECTL_SSA) -f -; else echo "No CRDs to install; skipping."; fi

.PHONY: deploy
deploy: build-installer ## Deploy controller to the K8s cluster specified in ~/.kube/config. Set KUBE_CONTEXT to pick a context other than the current one.
	"$(KUBECTL)" $(KUBE_CONTEXT_FLAG) apply $(KUBECTL_SSA) -f dist/install.yaml

##@ Dependencies

## Location to install dependencies to
LOCALBIN ?= $(shell pwd)/bin
$(LOCALBIN):
	mkdir -p "$(LOCALBIN)"

## Tool Binaries
KUBECTL ?= kubectl
KUSTOMIZE ?= $(LOCALBIN)/kustomize
# controller-gen (unlike `go list ./...`) descends into dot directories, so "./..." would walk
# a git worktree kept in a dot directory of the repository, whose nested go.mod files may be broken (missing go.sum) and fail
# the whole run. List the real code roots instead; "{a,b}" is its multi-path syntax.
CONTROLLER_GEN_PATHS ?= {./api/...,./cmd/...,./internal/...,./pkg/...}
CONTROLLER_GEN ?= $(LOCALBIN)/controller-gen
ENVTEST ?= $(LOCALBIN)/setup-envtest
GOLANGCI_LINT ?= $(LOCALBIN)/golangci-lint

## Tool Versions
KUSTOMIZE_VERSION ?= v5.8.1
CONTROLLER_TOOLS_VERSION ?= v0.21.0

#ENVTEST_VERSION is the controller-runtime version to use for setup-envtest, derived from go.mod
ENVTEST_VERSION ?= $(shell v='$(call gomodver,sigs.k8s.io/controller-runtime)'; \
  [ -n "$$v" ] || { echo "Set ENVTEST_VERSION manually (controller-runtime replace has no tag)" >&2; exit 1; }; \
  printf '%s\n' "$$v")

#ENVTEST_K8S_VERSION is the version of Kubernetes to use for setting up ENVTEST binaries (i.e. 1.31)
ENVTEST_K8S_VERSION ?= $(shell v='$(call gomodver,k8s.io/api)'; \
  [ -n "$$v" ] || { echo "Set ENVTEST_K8S_VERSION manually (k8s.io/api replace has no tag)" >&2; exit 1; }; \
  printf '%s\n' "$$v" | sed -E 's/^v?[0-9]+\.([0-9]+).*/1.\1/')

GOLANGCI_LINT_VERSION ?= v2.15.0
.PHONY: kustomize
kustomize: $(KUSTOMIZE) ## Download kustomize locally if necessary.
$(KUSTOMIZE): $(LOCALBIN)
	$(call go-install-tool,$(KUSTOMIZE),sigs.k8s.io/kustomize/kustomize/v5,$(KUSTOMIZE_VERSION))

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

.PHONY: envtest
envtest: $(ENVTEST) ## Download setup-envtest locally if necessary.
$(ENVTEST): $(LOCALBIN)
	$(call go-install-tool,$(ENVTEST),sigs.k8s.io/controller-runtime/tools/setup-envtest,$(ENVTEST_VERSION))

.PHONY: golangci-lint
golangci-lint: $(GOLANGCI_LINT) ## Download golangci-lint locally if necessary, and build it with the plugins of .custom-gcl.yml.
	@# The custom build replaces the versioned binary, so the symlink stays valid and go-install-tool skips next time.
	@# The binary itself is asked for the plugin on every run (this target is phony): a marker file, or the file target
	@# alone, would keep a plain go install over the same path.
	@if [ -f .custom-gcl.yml ] && ! "$(GOLANGCI_LINT)" linters 2>/dev/null | grep -q '^logcheck:'; then \
		$(call golangci-lint-go-floor) \
		echo "Building custom golangci-lint with plugins..." && \
		$(GOLANGCI_LINT) custom --destination $(LOCALBIN) --name golangci-lint-custom && \
		mv -f $(LOCALBIN)/golangci-lint-custom "$(GOLANGCI_LINT)-$(GOLANGCI_LINT_VERSION)"; \
	fi

# golangci-lint-go-floor refuses a build made with a Go older than go.mod's go directive: the build uses the Go on PATH,
# and a golangci-lint built with an older Go refuses to run. GOTOOLCHAIN=local so the Go named is the one on PATH.
golangci-lint-go-floor = want=$$(awk '$$1 == "go" {print $$2; exit}' go.mod); have=$$(GOTOOLCHAIN=local go env GOVERSION | sed 's/^go//'); [ "$$(printf '%s\n' "$$want" "$$have" | sort -V | head -n1)" = "$$want" ] || { echo "golangci-lint: the Go on PATH is go$$have, but go.mod requires go$$want. Refusing to build golangci-lint; the existing binary is untouched. Run make inside nix develop." >&2; exit 1; };

$(GOLANGCI_LINT): $(LOCALBIN)
	$(call go-install-tool,$(GOLANGCI_LINT),github.com/golangci/golangci-lint/v2/cmd/golangci-lint,$(GOLANGCI_LINT_VERSION),golangci-lint-go-floor)

# go-install-tool will 'go install' any package with custom target and name of binary, if it doesn't exist
# $1 - target path with name of binary
# $2 - package url which can be installed
# $3 - specific version of package
# $4 - optional name of a make function run before any build; it must exit non-zero to stop the build
define go-install-tool
@# realpath (not readlink) so a bin/ that is a symlink to another checkout counts as installed; it fails when the tool is not installed yet, which the install below handles. go version reports the Go a
@# binary was built with; a rebuild replaces the plugin-enabled golangci-lint, which its target then rebuilds.
@[ -f "$(1)-$(3)" ] && [ "$$(realpath -- "$(1)" 2>/dev/null)" = "$$(realpath -- "$(1)-$(3)")" ] && [ "$$(go version "$(1)-$(3)" 2>/dev/null | awk '{print $$NF}')" = "$$(go env GOVERSION)" ] || { \
set -e; \
$(if $(4),$(call $(4))) \
package=$(2)@$(3) ;\
echo "Downloading $${package}" ;\
rm -f "$(1)" ;\
GOBIN="$(LOCALBIN)" go install $${package} ;\
mv "$(LOCALBIN)/$$(basename "$(1)")" "$(1)-$(3)" ;\
} ;\
ln -sf "$$(realpath "$(1)-$(3)")" "$(1)"
endef

define gomodver
$(shell go list -m -f '{{if .Replace}}{{.Replace.Version}}{{else}}{{.Version}}{{end}}' $(1))
endef

##@ Helm Deployment

## Helm binary to use for deploying the chart
HELM ?= helm
## Namespace to deploy the Helm release
HELM_NAMESPACE ?= ichor-system
## Name of the Helm release
HELM_RELEASE ?= ichor
## Path to the Helm chart directory
HELM_CHART_DIR ?= dist/chart
## Additional arguments to pass to helm commands
HELM_EXTRA_ARGS ?=

.PHONY: install-helm
install-helm: ## Check that Helm is on the PATH; the dev shell provides it.
	@# command -v fails when helm is absent; the message turns that into a clear "run inside nix develop"
	@command -v $(HELM) >/dev/null 2>&1 || { echo "helm not found: run inside nix develop" >&2; exit 1; }

.PHONY: helm-deploy
helm-deploy: install-helm ## Deploy manager to the K8s cluster via Helm. Specify an image with IMG.
	$(HELM) upgrade --install $(HELM_RELEASE) $(HELM_CHART_DIR) \
		--namespace $(HELM_NAMESPACE) \
		--create-namespace \
		--set manager.image.repository=$${IMG%:*} \
		--set manager.image.tag=$${IMG##*:} \
		--wait \
		--timeout 5m \
		$(HELM_EXTRA_ARGS)

## Chart version and appVersion for helm-package (a release tag vX.Y.Z gives CHART_VERSION=X.Y.Z, APP_VERSION=vX.Y.Z, the image tag).
CHART_VERSION ?= $(shell sed -n 's/^version: //p' $(HELM_CHART_DIR)/Chart.yaml)
APP_VERSION ?= v$(CHART_VERSION)
CHART_DIST ?= bin/chart

.PHONY: helm-package
helm-package: ## Package the chart into CHART_DIST (bin/chart) with CHART_VERSION and APP_VERSION. IMAGE_DIGESTS pins the default controller and ichor-ui images by digest.
	@work=$$(mktemp -d) && trap 'rm -rf "$$work"' EXIT && IMAGE_DIGESTS="$(IMAGE_DIGESTS)" APP_VERSION="$(APP_VERSION)" hack/assemble-chart.sh $(HELM_CHART_DIR) "$$work" && \
	$(HELM) package "$$work/ichor" --version $(CHART_VERSION) --app-version $(APP_VERSION) --destination $(CHART_DIST)


# The image names the install manifest carries (IMAGE_TAG_CTL and IMAGE_TAG_UI above).
RELEASE_REGISTRY ?= ghcr.io/maeshinshin
RELEASE_DIR ?= bin/release

# A snapshot build embeds tags (ADR 0122), so only the release path calls this: make release and the goreleaser hook.
.PHONY: check-release-digests
check-release-digests:
	@[ -n "$(IMAGE_DIGESTS)" ] || { echo "release: IMAGE_DIGESTS is empty; set it to the release workflow's digests.txt (ICHOR_IMAGE_DIGESTS for goreleaser) so the manifest names the images by digest." >&2; exit 1; }

.PHONY: release
release: check-release-digests ## Build the local release artifacts for VERSION=vX.Y.Z into bin/release (CLI with its install manifest, install.yaml, chart); pushes and tags nothing. IMAGE_DIGESTS=<the release workflow's digests.txt> names the controller and ichor-ui images by digest.
	@echo "$(VERSION)" | grep -Eq '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)(\.(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*))*)?$$' || { echo "release: VERSION must be a semver tag with a leading v, like v0.1.0 (got '$(VERSION)'; dev is not a release)" >&2; exit 1; }
	$(MAKE) build-ichor-embed IMG=$(RELEASE_REGISTRY)/ichor-controller:$(VERSION) IMG_UI=$(RELEASE_REGISTRY)/ichor-ui:$(VERSION) IMG_INSTALLER=$(RELEASE_REGISTRY)/ichor-installer:$(VERSION)
	mkdir -p $(RELEASE_DIR)
	cp bin/ichor $(RELEASE_DIR)/ichor
	cp dist/install.yaml dist/network-policies.yaml $(RELEASE_DIR)/
	$(MAKE) helm-package CHART_VERSION=$(VERSION:v%=%) APP_VERSION=$(VERSION) CHART_DIST=$(RELEASE_DIR)

# The empty group \2 keeps sed from reading \1 and the version's first digit as \10.
.PHONY: release-prep
release-prep: ## Before pushing the tag vX.Y.Z (VERSION=vX.Y.Z): set the release number in README.md, and fail if CHANGELOG.md has no "## vX.Y.Z " section. Tags and pushes nothing.
	@echo "$(VERSION)" | grep -Eq '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$$' || { echo "release-prep: VERSION must be a final semver tag with a leading v, like v0.1.0 (got '$(VERSION)')" >&2; exit 1; }
	@grep -q '^## $(VERSION) ' CHANGELOG.md || { echo "release-prep: CHANGELOG.md has no section starting '## $(VERSION) '; the release workflow takes the release notes from it" >&2; exit 1; }
	sed -i -E 's/(VERSION=|--version )()[0-9]+\.[0-9]+\.[0-9]+/\1\2$(VERSION:v%=%)/' README.md

.PHONY: helm-status
helm-status: ## Show Helm release status.
	$(HELM) status $(HELM_RELEASE) --namespace $(HELM_NAMESPACE)


##@ Connect API (proto)

.PHONY: proto-generate
proto-generate: ## Regenerate Go types and Connect handlers/clients from proto/ into gen/go.
	buf generate

.PHONY: proto-lint
proto-lint: ## Lint the proto/ sources with buf.
	buf lint

.PHONY: proto-breaking
proto-breaking: ## Check proto/ for breaking changes against main; a no-op until proto/ lands on main.
	@# cat-file fails when main has no proto/ yet, which is the no-op branch below
	@if git cat-file -e main:proto 2>/dev/null; then \
		buf breaking proto --against '.git#branch=main,subdir=proto'; \
	else \
		echo "proto-breaking: proto/ does not exist on main yet; nothing to compare"; \
	fi
##@ UI

# ui/ (Vite + Preact + TypeScript, preactcn components) is embedded into the
# ichor-ui binary. None of these targets are prerequisites of the
# existing `build`/`test`/`lint` targets above: cmd/ichor-ui builds against a
# committed placeholder (see cmd/ichor-ui/webfs_dev.go) when the UI hasn't
# been built, so Go-only workflows never need npm.

.PHONY: ui-install
ui-install: ## Install UI dependencies (npm ci).
	cd ui && npm ci --ignore-scripts

# The field search index holds Talos's field descriptions, and the repository holds none of Talos's prose
# (TestNoUpstreamProse), so it is written here, untracked, before anything reads it.
.PHONY: ui-fieldindex
ui-fieldindex: ## Write ui/src/gen/fieldindex.json, the UI's field search index (from the CRD schema and the Talos machinery documentation tables).
	go run ./internal/tools/gendocs fieldindex

.PHONY: ui-build
ui-build: ui-install ui-fieldindex ## Build the UI; Vite writes straight into cmd/ichor-ui/dist, stamped with VERSION (the page reloads when the backend runs another one).
	cd ui && ICHOR_VERSION="$(VERSION)" npm run build

.PHONY: ui-typecheck
ui-typecheck: ui-install ui-fieldindex ## Type-check the UI (tsc --noEmit).
	cd ui && npm run typecheck

.PHONY: ui-lint
ui-lint: ui-install ## Lint the UI (eslint).
	cd ui && npm run lint

.PHONY: ui-ci
ui-ci: ui-typecheck ui-lint ui-test ui-build ## Install, type-check, lint, test and build the UI, in order.

.PHONY: build-ichor-ui
build-ichor-ui: ui-build ## Build the ichor-ui binary with the real UI embedded.
	go build -tags uiembed -o bin/ichor-ui ./cmd/ichor-ui

##@ ichor-ui RBAC

# internal/uiapi's own +kubebuilder:rbac markers live behind the ichorui_rbac build tag
# (see internal/uiapi/rbac_markers.go) so the `manifests` target above -- which scans
# CONTROLLER_GEN_PATHS with no special tags -- never sees them and never merges them into
# manager-role. This target is the only one that passes --load-build-tags=ichorui_rbac,
# so the UI backend's ClusterRole stays in its own file, generated on its own.

.PHONY: manifests-ichor-ui
manifests-ichor-ui: controller-gen ## Generate the UI backend's own ClusterRole, kept separate from manager-role.
	"$(CONTROLLER_GEN)" --load-build-tags=ichorui_rbac rbac:roleName=ichor-ui-role paths="./internal/uiapi/..." output:dir=config/rbac/ichor-ui

##@ UI screens

.PHONY: ui-test
ui-test: ui-install ui-fieldindex ## Run the UI's own unit tests (node --test; no test framework dependency added).
	cd ui && npm test

.PHONY: ui-proto-generate
ui-proto-generate: ui-install ## Regenerate the TS Connect client into ui/src/gen. Run before plain `buf generate`/`make proto-generate` if ui/node_modules is missing - buf.gen.yaml's TS plugin resolves to ui/node_modules/.bin/protoc-gen-es.
	buf generate

.PHONY: ui-shots
ui-shots: ui-fieldindex ## Screenshot signed-in UI pages (desktop+phone, light+dark): make ui-shots OUT=.ui-shots/x [PATHS="/config"]; URL=http://host/ TOKEN=<ID token> shoots a running server instead. Fails rather than shoot a sign-in page.
	node hack/ui-shots.mjs "$(OUT)" "$(URL)" $(PATHS)

# Documentation site: the Markdown in docs/ rendered by Astro in
# site/, searched with Pagefind, published to GitHub Pages by
# .github/workflows/docs.yml. DOCS_SITE and DOCS_BASE (default
# https://ichor.maesh.dev and /) move it, e.g. for a fork.
# One build is one version at <DOCS_BASE>/<DOCS_VERSION>/ (next, the default, or
# a release tag vX.Y.Z); docs-site-all builds them all.

.PHONY: docs-install
docs-install: ## Install the docs site's dependencies (npm ci; docs-audit reports advisories, so npm ci's own count is off).
	cd site && npm ci --ignore-scripts --no-audit

# All dependencies, high and above. The ui step in test.yml uses --omit=dev; this one does not, on purpose:
# the build tools (Astro, Tailwind, Pagefind) are what the CI build runs, and the devDependency, the shadcn CLI,
# runs on the maintainer's machine when a component is added, so a high advisory in it matters too.
# Reported but accepted (maintainer, 2026-11-22), low and no fixed version: deepmerge 4.3.1 (GHSA-gcqx-w48m-w2h4)
# via shadcn. A build-time dev dependency that is not shipped in site/dist. Upgrade when shadcn drops deepmerge or
# deepmerge publishes a fix, and remove this note. The
# overrides in site/package.json pin postcss-selector-parser and minimatch to their patched versions.
.PHONY: docs-audit
docs-audit: ## Fail on a high or critical advisory in the docs site's dependencies, dev included.
	@echo "docs-audit: advisories below the high threshold are reported and do not fail this target; the Makefile records which are accepted and why."
	cd site && npm audit --audit-level=high

.PHONY: docs-diagrams
docs-diagrams: ## Re-export the draw.io diagrams in docs/images (NAME.light.drawio.svg is the source) as the light and dark SVG pair: make docs-diagrams [SOURCE=docs/images/NAME.light.drawio.svg].
	node hack/docs-diagrams.mjs $(SOURCE)

.PHONY: docs-site
docs-site: docs-install ## Build the docs site (the "next" version, docs/ of the working tree) into site/dist: Astro, the internal link check, then the Pagefind index.
	cd site && npm run build

.PHONY: docs-site-all
docs-site-all: docs-install ## Build next and every release tag (v* tags) into site/dist-all, with versions.json and the latest/ redirects, as CI publishes it.
	cd site && npm run build:all

.PHONY: docs-dev
docs-dev: docs-install ## Live preview of docs/ at http://localhost:4321/ichor/next/ (the search needs make docs-site).
	cd site && npm run dev

.PHONY: docs-preview
docs-preview: ## Serve site/dist under its base path, as GitHub Pages would (run make docs-site first).
	cd site && npm run preview

.PHONY: docs-check
docs-check: docs-audit docs-site-all ## Build all versions of the docs site, then drive them in headless Chromium (search, sidebar, links, Copy page, version switcher and banner, phone width): make docs-check OUT=.docs-shots.
	node hack/docs-shots.mjs "$(or $(OUT),.docs-shots)" site/dist-all

include test/harness/harness.mk
