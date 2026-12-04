GO ?= go
VERSION ?= dev
COMMIT ?= $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
INSTALL_DIR ?= $(HOME)/.local/bin
LDFLAGS = -X main.version=$(VERSION) -X main.commit=$(COMMIT)
BIN = bin/sower-factory
.PHONY: build test vet install check bundle clean
build:
	mkdir -p bin
	$(GO) build -ldflags '$(LDFLAGS)' -o $(BIN) ./cmd/sower-factory
test:
	$(GO) test ./...
vet:
	$(GO) vet ./...
# Installing the executable never starts synchronization.
install: build
	mkdir -p "$(INSTALL_DIR)"
	install -m 755 $(BIN) "$(INSTALL_DIR)/sower-factory"
check: test vet
bundle:
	sh scripts/build-release.sh dist "$(COMMIT)"
clean:
	rm -rf bin
