BIN := bin/mcpbridge
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/gbrlmza/mcpbridge/internal/mcpclient.Version=$(VERSION)
CONFIG_DIR ?= $(or $(MCPBRIDGE_HOME),$(HOME)/.config/mcpbridge)

.PHONY: build install config test lint fmt clean

build:
	go build -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/mcpbridge

install: config
	go install -ldflags "$(LDFLAGS)" ./cmd/mcpbridge

# Creates the config dir and seeds servers.json; never overwrites an existing one.
config:
	@mkdir -p "$(CONFIG_DIR)"
	@if [ -e "$(CONFIG_DIR)/servers.json" ]; then \
		echo "keeping existing $(CONFIG_DIR)/servers.json"; \
	else \
		cp servers.example.json "$(CONFIG_DIR)/servers.json"; \
		echo "created $(CONFIG_DIR)/servers.json from servers.example.json"; \
	fi

test:
	go test ./...

lint:
	go vet ./...
	@test -z "$$(gofmt -l .)" || (gofmt -l . && exit 1)

fmt:
	gofmt -w .

clean:
	rm -rf bin
