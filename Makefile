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
manifests: controller-gen ## Generate WebhookConfiguration and CustomResourceDefinition objects.
	"$(CONTROLLER_GEN)" crd webhook paths="./api/...;./operator/..." output:crd:artifacts:config=config/crd/bases

.PHONY: generate
generate: controller-gen ## Generate code containing DeepCopy, DeepCopyInto, and DeepCopyObject method implementations.
	"$(CONTROLLER_GEN)" object:headerFile="hack/boilerplate.go.txt" paths="./api/..."

.PHONY: fmt
fmt: ## Run go fmt against code.
	go fmt ./...

.PHONY: vet
vet: ## Run go vet against code.
	go vet ./...

.PHONY: test
test: manifests generate fmt envtest ## Run tests.
	assets="$$("$(ENVTEST)" use $(ENVTEST_K8S_VERSION) --bin-dir "$(LOCALBIN)" -p path)"; \
	KUBEBUILDER_ASSETS="$$assets" go test $$(go list ./... | grep -v /e2e)

.PHONY: coverage
coverage: manifests generate fmt envtest ## Run tests with coverage profile.
	assets="$$("$(ENVTEST)" use $(ENVTEST_K8S_VERSION) --bin-dir "$(LOCALBIN)" -p path)"; \
	KUBEBUILDER_ASSETS="$$assets" go test $$(go list ./... | grep -v /e2e) -coverprofile cover.out

.PHONY: sqlc-generate
sqlc-generate: sqlc ## Regenerate the sqlc query code for core and every module block in sqlc.yaml.
	"$(SQLC)" generate

.PHONY: sqlc-diff
sqlc-diff: sqlc ## Fail when the committed sqlc code differs from what sqlc.yaml generates.
	"$(SQLC)" diff

.PHONY: lint
lint: golangci-lint ## Run golangci-lint linter
	"$(GOLANGCI_LINT)" run

.PHONY: lint-fix
lint-fix: golangci-lint ## Run golangci-lint linter and perform fixes
	"$(GOLANGCI_LINT)" run --fix

.PHONY: lint-config
lint-config: golangci-lint ## Verify golangci-lint linter configuration
	"$(GOLANGCI_LINT)" config verify

# The vessel boot path is thousands of lines of bash that `go test` never runs:
# a typo in it fails in a pod, on a session someone was waiting on.
#
# The git hooks and a harness directory's executables carry no extension but are the same kind of code.
.PHONY: lint-shell
lint-shell: shellcheck ## Run shellcheck over every tracked shell script
	@files=$$(git ls-files '*.sh' 'vessel/git-hooks/*' \
	  'gateway/modules/*/image/harnesses/*/boot' 'gateway/modules/*/image/harnesses/*/render-mcp' \
	  'gateway/modules/*/image/harnesses/*/title' 'gateway/modules/*/image/harnesses/*/suggest' \
	  'gateway/modules/*/image/harnesses/*/classify-turn' 'gateway/modules/*/image/harnesses/*/prepare-workdir' \
	  'gateway/modules/*/image/harnesses/*/restore' 'gateway/modules/*/image/harnesses/*/render-settings' \
	  'gateway/modules/*/image/libexec/*[!s]' 'gateway/modules/*/image/hooks/*[!n]' 'gateway/modules/*/image/pr-body.d/*' \
	  'gateway/modules/*/image/prepare-commit-msg.d/*'); \
	  [ -n "$$files" ] || { echo "no shell scripts found"; exit 1; }; \
	  "$(SHELLCHECK)" $$files

.PHONY: vulncheck
vulncheck: govulncheck ## Run govulncheck against Go packages
	"$(GOVULNCHECK)" ./...

##@ Build

.PHONY: build
build: manifests generate fmt vet ## Build the operator binary.
	go build -o bin/operator operator/cmd/main.go

.PHONY: run
run: manifests generate fmt vet ## Run the operator from your host (against your current kubeconfig).
	go run ./operator/cmd/

# Deploys go through the Helm chart at helm/poseidon. `make manifests` writes the CRDs to config/crd/bases/;
# copy the Vessel CRD to helm/poseidon/templates/crds/vessel-crd.yaml with it.

##@ Dependencies

## Location to install dependencies to
LOCALBIN ?= $(shell pwd)/bin
$(LOCALBIN):
	mkdir -p "$(LOCALBIN)"

## Tool Binaries
CONTROLLER_GEN ?= $(LOCALBIN)/controller-gen
ENVTEST ?= $(LOCALBIN)/setup-envtest
GOLANGCI_LINT = $(LOCALBIN)/golangci-lint
GOVULNCHECK = $(LOCALBIN)/govulncheck
SHELLCHECK = $(LOCALBIN)/shellcheck
SQLC = $(LOCALBIN)/sqlc
APIDIFF = $(LOCALBIN)/apidiff

## Tool Versions
CONTROLLER_TOOLS_VERSION ?= v0.20.1

#ENVTEST_VERSION is the version of controller-runtime release branch to fetch the envtest setup script (i.e. release-0.20)
ENVTEST_VERSION ?= $(shell v='$(call gomodver,sigs.k8s.io/controller-runtime)'; \
  [ -n "$$v" ] || { echo "Set ENVTEST_VERSION manually (controller-runtime replace has no tag)" >&2; exit 1; }; \
  printf '%s\n' "$$v" | sed -E 's/^v?([0-9]+)\.([0-9]+).*/release-\1.\2/')

#ENVTEST_K8S_VERSION is the version of Kubernetes to use for setting up ENVTEST binaries (i.e. 1.31)
ENVTEST_K8S_VERSION ?= $(shell v='$(call gomodver,k8s.io/api)'; \
  [ -n "$$v" ] || { echo "Set ENVTEST_K8S_VERSION manually (k8s.io/api replace has no tag)" >&2; exit 1; }; \
  printf '%s\n' "$$v" | sed -E 's/^v?[0-9]+\.([0-9]+).*/1.\1/')

GOLANGCI_LINT_VERSION ?= v2.14.0
# renovate: datasource=go depName=golang.org/x/vuln
GOVULNCHECK_VERSION ?= v1.11.0
# renovate: datasource=github-releases depName=koalaman/shellcheck
SHELLCHECK_VERSION ?= v0.12.0
# The version the committed sqlc code was generated with; a different one rewrites headers.
SQLC_VERSION ?= v1.31.1
APIDIFF_VERSION ?= v0.0.0-20261218190411-d2ce13eaf1d9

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
golangci-lint: $(GOLANGCI_LINT) ## Download golangci-lint locally if necessary.
$(GOLANGCI_LINT): $(LOCALBIN)
	$(call go-install-tool,$(GOLANGCI_LINT),github.com/golangci/golangci-lint/v2/cmd/golangci-lint,$(GOLANGCI_LINT_VERSION))

.PHONY: govulncheck
govulncheck: $(GOVULNCHECK) ## Download govulncheck locally if necessary.
$(GOVULNCHECK): $(LOCALBIN)
	$(call go-install-tool,$(GOVULNCHECK),golang.org/x/vuln/cmd/govulncheck,$(GOVULNCHECK_VERSION))

.PHONY: apidiff
apidiff: $(APIDIFF) ## Fail on an incompatible change to a package downstream modules import (hack/apidiff).
	APIDIFF="$(APIDIFF)" ./hack/apidiff/check.sh $(BASE)

.PHONY: apidiff-bin
apidiff-bin: $(APIDIFF) ## Download apidiff locally if necessary.
$(APIDIFF): $(LOCALBIN)
	$(call go-install-tool,$(APIDIFF),golang.org/x/exp/cmd/apidiff,$(APIDIFF_VERSION))

.PHONY: sqlc
sqlc: $(SQLC) ## Download sqlc locally if necessary.
$(SQLC): $(LOCALBIN)
	$(call go-install-tool,$(SQLC),github.com/sqlc-dev/sqlc/cmd/sqlc,$(SQLC_VERSION))

# shellcheck ships as a static Haskell binary, not a Go package, so it cannot go
# through go-install-tool. Pinned like every other tool here so a new release
# cannot turn a green PR red on its own. The tarball lands in a file rather than
# piping straight into tar, because a curl retry restarts the stream and would
# hand the pipe a corrupt archive.
.PHONY: shellcheck
shellcheck: $(SHELLCHECK) ## Download shellcheck locally if necessary.
$(SHELLCHECK): $(LOCALBIN)
	@[ -x "$(SHELLCHECK)-$(SHELLCHECK_VERSION)" ] || { \
	set -e ;\
	os=$$(uname -s | tr '[:upper:]' '[:lower:]') ;\
	arch=$$(uname -m) ;\
	[ "$$arch" != arm64 ] || arch=aarch64 ;\
	echo "Downloading shellcheck $(SHELLCHECK_VERSION) ($$os.$$arch)" ;\
	tmp=$$(mktemp -d) ;\
	curl -fsSL --retry 5 --retry-all-errors --retry-delay 2 \
	  -o "$$tmp/shellcheck.tar.gz" \
	  "https://github.com/koalaman/shellcheck/releases/download/$(SHELLCHECK_VERSION)/shellcheck-$(SHELLCHECK_VERSION).$$os.$$arch.tar.gz" ;\
	tar -xzf "$$tmp/shellcheck.tar.gz" -C "$$tmp" ;\
	mv "$$tmp/shellcheck-$(SHELLCHECK_VERSION)/shellcheck" "$(SHELLCHECK)-$(SHELLCHECK_VERSION)" ;\
	rm -rf "$$tmp" ;\
	}
	ln -sf "$$(realpath "$(SHELLCHECK)-$(SHELLCHECK_VERSION)")" "$(SHELLCHECK)"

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
