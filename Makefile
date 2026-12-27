BINARY_NAME := localaws
DIST_DIR := dist
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
INSTALL_DIR ?= $(shell go env GOPATH)/bin
LDFLAGS := -ldflags "-s -w -X main.Version=$(VERSION)"
IMAGE ?= localaws:$(VERSION)

.PHONY: all build install image test fmt vet tidy clean check run ui ui-dev ui-test

all: build

build:
	@mkdir -p $(DIST_DIR)
	go build $(LDFLAGS) -o $(DIST_DIR)/$(BINARY_NAME) ./cmd/localaws

install:
	GOBIN=$(INSTALL_DIR) go install $(LDFLAGS) ./cmd/localaws

run: build
	./$(DIST_DIR)/$(BINARY_NAME) serve

# The web console (web/, React and Cloudscape) builds into internal/console/dist,
# which the binary embeds: run `make ui build` for a binary with the console.
# Without it the console serves a page saying how to build it.
ui:
	cd web && npm ci && npm run build
	touch internal/console/dist/.keep

# The console's browser tests (web/e2e, Playwright) against a real localaws
# built from this tree on :4610. Locally, PLAYWRIGHT_CHANNEL=chrome uses the
# installed Chrome instead of downloading Playwright's browser.
ui-test: ui
	cd web && npx playwright test

# Serve the console from Vite, with hot reload, against a localaws on :4566.
ui-dev:
	cd web && npm ci && npm run dev

image:
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE) -t localaws:dev .

# The SDK tests in internal/gateway drive every service with the real AWS SDK for Go.
test:
	go test -race ./...

fmt:
	go tool gofumpt -w . 2>/dev/null || gofmt -w .

vet:
	go vet ./...

tidy:
	go mod tidy

clean:
	rm -rf $(DIST_DIR) coverage.out

check: vet test
