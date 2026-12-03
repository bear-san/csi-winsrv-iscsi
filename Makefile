GOLANGCI_LINT_VERSION ?= v2.15.0
# The golden config targets a specific golangci-lint release, so a pinned copy is
# installed into bin/ instead of relying on whatever version is on PATH.
GOLANGCI_LINT := $(CURDIR)/bin/golangci-lint-$(GOLANGCI_LINT_VERSION)
GORELEASER_VERSION ?= v2.20.3
GORELEASER := $(CURDIR)/bin/goreleaser-$(GORELEASER_VERSION)

.PHONY: all
all: generate fmt lint test build

.PHONY: generate
generate:
	buf lint
	buf generate

$(GOLANGCI_LINT):
	GOBIN=$(CURDIR)/bin/tmp go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
	mv $(CURDIR)/bin/tmp/golangci-lint $@
	rmdir $(CURDIR)/bin/tmp

$(GORELEASER):
	GOBIN=$(CURDIR)/bin/tmp go install github.com/goreleaser/goreleaser/v2@$(GORELEASER_VERSION)
	mv $(CURDIR)/bin/tmp/goreleaser $@
	rmdir $(CURDIR)/bin/tmp

.PHONY: fmt
fmt: $(GOLANGCI_LINT)
	$(GOLANGCI_LINT) fmt
	GOOS=windows $(GOLANGCI_LINT) fmt

.PHONY: lint
# Windows-only files are excluded by build constraints, so lint runs once per target OS.
lint: $(GOLANGCI_LINT)
	$(GOLANGCI_LINT) run
	GOOS=windows $(GOLANGCI_LINT) run

.PHONY: test
test:
	go test -race ./...

.PHONY: build
build:
	GOOS=linux go build ./...
	GOOS=windows go build ./...
	# Type-checks Windows-only tests, which cannot run on other hosts.
	GOOS=windows go vet -tags integration ./...

.PHONY: build-agent
build-agent:
	GOOS=windows GOARCH=amd64 go build -o bin/csi-winsrv-iscsi-agent.exe ./cmd/csi-winsrv-iscsi-agent

.PHONY: release-check
release-check: $(GORELEASER)
	$(GORELEASER) check

# Builds the release binaries, archives, and images locally without publishing anything.
.PHONY: snapshot
snapshot: $(GORELEASER)
	$(GORELEASER) release --snapshot --clean

.PHONY: manifests
manifests:
	kubectl kustomize deploy/kubernetes
