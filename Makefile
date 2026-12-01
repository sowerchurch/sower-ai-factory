GO ?= go
VERSION ?= dev
COMMIT ?= $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
INSTALL_DIR ?= $(HOME)/.local/bin
PROJECT_DIR ?= .
LISTEN ?= 127.0.0.1:8787
LDFLAGS = -X main.version=$(VERSION) -X main.commit=$(COMMIT)
BIN = bin/sower-factory
.PHONY: build test vet web install check bundle clean
build:
	mkdir -p bin
	$(GO) build -ldflags '$(LDFLAGS)' -o $(BIN) ./cmd/sower-factory
test:
	$(GO) test ./...
vet:
	$(GO) vet ./...
web: build
	$(BIN) web --project-dir "$(PROJECT_DIR)" --listen "$(LISTEN)"
# Installing the executable never launches a server or a workflow.
install: build
	mkdir -p "$(INSTALL_DIR)"
	install -m 755 $(BIN) "$(INSTALL_DIR)/sower-factory"
check: test vet
bundle:
	sh scripts/build-release.sh dist "$(COMMIT)"
clean:
	rm -rf bin
