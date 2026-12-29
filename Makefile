DIST_DIR := dist
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
LDFLAGS := -ldflags "-s -w -X main.Version=$(VERSION)"
IMAGE ?= localcloud-aws:$(VERSION)

.PHONY: all build image test fmt vet tidy clean check run ui ui-dev ui-test conformance

all: build

# dist/gateway (the server the image runs) and dist/pack (the plugin localcloud
# launches).
build:
	@mkdir -p $(DIST_DIR)
	go build $(LDFLAGS) -o $(DIST_DIR)/gateway ./cmd/gateway
	go build $(LDFLAGS) -o $(DIST_DIR)/pack ./cmd/pack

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

# The SDK tests in internal/gateway drive every service with the real AWS SDK for Go.
test:
	go test -race ./...

# The pack against localcloud's conformance suite, in process and dialed, on
# this machine's docker with the image `make image` built. CI's Pack
# conformance job runs it.
conformance: image
	LOCALCLOUD_AWS_CONFORMANCE_IMAGE=localcloud-aws:dev go test -race -count=1 $(GOTESTFLAGS) -run 'TestConformance$$' ./awspack/

fmt:
	go tool gofumpt -w . 2>/dev/null || gofmt -w .

vet:
	go vet ./...

tidy:
	go mod tidy

clean:
	rm -rf $(DIST_DIR) coverage.out

check: vet test
