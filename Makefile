DIST_DIR := dist
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
LDFLAGS := -ldflags "-s -w -X main.Version=$(VERSION)"
IMAGE ?= localcloud-aws:$(VERSION)
EKS_IMAGE ?= localcloud-aws-eks:$(VERSION)
# The repository holds two Go modules: the root one (the gateway and the pack)
# and eks/ (kind-aws's add-ons, provider and image). go.work joins them, but
# `go test ./...` at the root reaches only the first.
MODULES := . eks

.PHONY: all build plugins image image-eks test e2e-eks e2e-plugins fmt vet tidy clean check run ui ui-dev ui-test conformance

all: build

# dist/gateway (the server the image runs) and dist/pack (the plugin localcloud
# launches), and the cluster-providers plugins.
build: plugins
	@mkdir -p $(DIST_DIR)
	go build $(LDFLAGS) -o $(DIST_DIR)/gateway ./cmd/gateway
	go build $(LDFLAGS) -o $(DIST_DIR)/pack ./cmd/pack
	cd eks && go build $(LDFLAGS) -o ../$(DIST_DIR)/eks ./cmd/eks

# The cluster-providers plugins, named for their addresses' last segment:
# dist/plugins/localaws (cluster/addon/localaws), eks (cluster/addon/eks) and
# kind-aws (cluster/provider/kind-aws). An untagged build installs the :dev
# images (make image image-eks).
plugins:
	@mkdir -p $(DIST_DIR)/plugins
	go build $(LDFLAGS) -o $(DIST_DIR)/plugins/localaws ./plugins/localaws
	cd eks && go build $(LDFLAGS) -o ../$(DIST_DIR)/plugins/eks ./plugins/eks
	cd eks && go build $(LDFLAGS) -o ../$(DIST_DIR)/plugins/kind-aws ./plugins/kind-aws

run: build
	./$(DIST_DIR)/gateway

# The web console (web/, React and Cloudscape) builds into internal/console/dist,
# which the binary embeds: run `make ui build` for a binary with the console.
# Without it the console serves a page saying how to build it.
ui:
	cd web && npm ci && npm run build
	touch internal/console/dist/.keep

# The console's browser tests (web/e2e, Playwright) against a real gateway
# built from this tree on :4610. Locally, PLAYWRIGHT_CHANNEL=chrome uses the
# installed Chrome instead of downloading Playwright's browser.
ui-test: ui
	cd web && npx playwright test

# Serve the console from Vite, with hot reload, against a gateway on :4566.
ui-dev:
	cd web && npm ci && npm run dev

image:
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE) -t localcloud-aws:dev .

# The eks image (eks/cmd/eks): the processes kind-aws runs in and beside a
# cluster. localcloud-aws-eks:dev is what a development build of the eks
# provider and the e2e tests use.
image-eks:
	docker build --target eks --build-arg VERSION=$(VERSION) -t $(EKS_IMAGE) -t localcloud-aws-eks:dev .

# Both modules. The SDK tests in internal/gateway drive every service with the
# real AWS SDK for Go.
test:
	@for m in $(MODULES); do (cd $$m && go test -race ./...) || exit 1; done

# The eks module against real kind and k3s clusters, made and deleted: needs
# docker, kind and make image-eks. They skip unless LOCALCLOUD_EKS_E2E=1.
e2e-eks: image image-eks
	cd eks && LOCALCLOUD_EKS_E2E=1 go test -count=1 -v -timeout 90m ./e2e ./provider -run 'TestClusterAddon|TestS3OnPlainKind|TestConformance'

# The three plugins end to end on scratch kind clusters (scratch-lca-e2e*),
# made and deleted through cluster-providers' runtime: CI's E2E (kind) job.
e2e-plugins: image image-eks plugins
	cd eks && LOCALCLOUD_EKS_E2E=1 LOCALCLOUD_PLUGINS_E2E_DIR=$(CURDIR)/$(DIST_DIR)/plugins \
		go test -count=1 -v -timeout 80m ./e2e -run '^TestPluginsOnKind$$'

# The pack against localcloud's conformance suite, in process and dialed, on
# this machine's docker with the image `make image` built. CI's Pack
# conformance job runs it.
conformance: image
	LOCALCLOUD_AWS_CONFORMANCE_IMAGE=localcloud-aws:dev go test -race -count=1 $(GOTESTFLAGS) -run 'TestConformance$$' ./awspack/

fmt:
	go tool gofumpt -w . 2>/dev/null || gofmt -w .

vet:
	@for m in $(MODULES); do (cd $$m && go vet ./...) || exit 1; done

tidy:
	@for m in $(MODULES); do (cd $$m && go mod tidy) || exit 1; done

clean:
	rm -rf $(DIST_DIR) coverage.out

check: vet test
