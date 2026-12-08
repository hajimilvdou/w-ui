.PHONY: all build build-web build-master build-agent build-arm64 build-all test tidy clean

BINARY_DIR := bin
VERSION ?=
BUILD_TIME := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w -X w-ui/pkg/version.BuildTime=$(BUILD_TIME)
ifneq ($(strip $(VERSION)),)
LDFLAGS += -X w-ui/pkg/version.Version=$(VERSION)
endif
GO_BUILD := CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)"

all: build-all

build-web:
	cd web && npm run typecheck && npm run build

build: build-master build-agent

build-master:
	@mkdir -p $(BINARY_DIR)
	$(GO_BUILD) -o $(BINARY_DIR)/w-ui-master ./cmd/w-ui-master

build-agent:
	@mkdir -p $(BINARY_DIR)
	$(GO_BUILD) -o $(BINARY_DIR)/w-ui-agent ./cmd/w-ui-agent

build-arm64:
	@mkdir -p $(BINARY_DIR)
	GOOS=linux GOARCH=arm64 $(GO_BUILD) -o $(BINARY_DIR)/w-ui-master-linux-arm64 ./cmd/w-ui-master
	GOOS=linux GOARCH=arm64 $(GO_BUILD) -o $(BINARY_DIR)/w-ui-agent-linux-arm64 ./cmd/w-ui-agent

build-all: build-web build build-arm64

test:
	CGO_ENABLED=0 go test -count=1 -v ./...

tidy:
	go mod tidy

clean:
	rm -rf $(BINARY_DIR)
