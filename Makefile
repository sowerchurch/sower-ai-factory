PYTHON ?= python3
INSTALL_DIR ?=

.PHONY: help install check run test

help:
	@printf '%s\n' 'make install  Install bundle and isolated Companion/guardrails (does not run Jira/OpenCode)' 'make check    Compare installed files with templates (read-only; offline)' 'make run PROJECT_DIR=...  Manually launch supervised OpenCode profile' 'make test     Run unit tests'
	@printf '%s\n' 'Setup README: README.md'

install:
	$(PYTHON) scripts/install.py install $(if $(INSTALL_DIR),--destination "$(INSTALL_DIR)",)

check:
	$(PYTHON) scripts/install.py check $(if $(INSTALL_DIR),--destination "$(INSTALL_DIR)",)

run:
	@test -n "$(PROJECT_DIR)" || { echo 'PROJECT_DIR is required' >&2; exit 2; }
	$(PYTHON) scripts/launch.py --project-dir "$(PROJECT_DIR)" $(if $(INSTALL_DIR),--profile-root "$(INSTALL_DIR)",)

test:
	$(PYTHON) -m unittest discover -s tests
