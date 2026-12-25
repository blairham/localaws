BINARY_NAME := localaws
DIST_DIR := dist
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
INSTALL_DIR ?= $(shell go env GOPATH)/bin
LDFLAGS := -ldflags "-s -w -X main.Version=$(VERSION)"
IMAGE ?= localaws:$(VERSION)

.PHONY: all build install image test fmt vet tidy clean check run

all: build

build:
	@mkdir -p $(DIST_DIR)
	go build $(LDFLAGS) -o $(DIST_DIR)/$(BINARY_NAME) ./cmd/localaws

install:
	GOBIN=$(INSTALL_DIR) go install $(LDFLAGS) ./cmd/localaws

run: build
	./$(DIST_DIR)/$(BINARY_NAME) serve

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
