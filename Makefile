GO ?= go
VERSION ?= dev
COMMIT ?= $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
INSTALL_DIR ?=
APPROVAL_ACCOUNT_ID ?=
PROJECT_DIR ?=
ENABLE ?=
LDFLAGS = -X main.version=$(VERSION) -X main.commit=$(COMMIT)
BIN = bin/sower-factory
PROFILE_ARGS = $(if $(INSTALL_DIR),--profile "$(INSTALL_DIR)",)
INSTALL_ARGS = $(if $(APPROVAL_ACCOUNT_ID),--account-id "$(APPROVAL_ACCOUNT_ID)",) $(if $(PROJECT_DIR),--project-dir "$(PROJECT_DIR)",) $(if $(filter 1 true,$(ENABLE)),--enable,)

.PHONY: build test vet install check bundle clean
build:
	mkdir -p bin
	$(GO) build -ldflags '$(LDFLAGS)' -o $(BIN) ./cmd/sower-factory
test:
	$(GO) test ./...
vet:
	$(GO) vet ./...
# Install/check never start or activate a service.
install: build
	$(BIN) install $(PROFILE_ARGS) $(INSTALL_ARGS)
check: build
	$(BIN) check $(PROFILE_ARGS)
bundle:
	sh scripts/build-release.sh dist "$(COMMIT)"
clean:
	rm -rf bin
