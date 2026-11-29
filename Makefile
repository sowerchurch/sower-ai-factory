PYTHON ?= python3
INSTALL_DIR ?=

.PHONY: help install check run test runtime-check doctor factory-once factory-status factory-cancel factory-recover service-install service-start service-stop service-status

help:
	@printf '%s\n' 'make install  Install bundle and isolated Companion/guardrails (does not run Jira/OpenCode)' 'make check    Compare installed files with templates (read-only; offline)' 'make run PROJECT_DIR=...  Manually launch supervised OpenCode profile' 'make runtime-check | doctor | factory-once | factory-status | factory-cancel ISSUE_KEY=... | factory-recover REASON=...' 'make service-install (daemon-reload only; never enables/starts)' 'make service-start (explicitly enables and starts TIMER)' 'make service-stop | service-status' 'Uses your existing user Atlassian MCP/OAuth configuration; no factory credentials file required. Worktrees provide isolation, not sandboxing.' 'make test     Run unit tests'
	@printf '%s\n' 'Setup README: README.md'

install:
	$(PYTHON) scripts/install.py install $(if $(INSTALL_DIR),--destination "$(INSTALL_DIR)",)
	$(PYTHON) scripts/service.py install --profile "$(PROFILE)"

check:
	$(PYTHON) scripts/install.py check $(if $(INSTALL_DIR),--destination "$(INSTALL_DIR)",)

run:
	@test -n "$(PROJECT_DIR)" || { echo 'PROJECT_DIR is required' >&2; exit 2; }
	$(PYTHON) scripts/launch.py --project-dir "$(PROJECT_DIR)" $(if $(INSTALL_DIR),--profile-root "$(INSTALL_DIR)",)

test:
	$(PYTHON) -m unittest discover -s tests

PROFILE = $(if $(INSTALL_DIR),$(shell $(PYTHON) -c 'from pathlib import Path; print(Path("$(INSTALL_DIR)").expanduser())'),$(if $(XDG_CONFIG_HOME),$(XDG_CONFIG_HOME),$(HOME)/.config)/sower-ai-factory)
RUNTIME = PYTHONPATH="$(PROFILE)/lib" $(PYTHON) -P -m sower_factory --config "$(PROFILE)/factory/runtime.json"
runtime-check:
	$(RUNTIME) doctor
doctor: runtime-check
factory-once:
	$(RUNTIME) once
factory-status:
	$(RUNTIME) status
factory-cancel:
	@test -n "$(ISSUE_KEY)" || { echo 'ISSUE_KEY is required' >&2; exit 2; }
	$(RUNTIME) cancel "$(ISSUE_KEY)"
factory-recover:
	@test -n "$(REASON)" || { echo 'REASON is required' >&2; exit 2; }
	$(RUNTIME) recover --reason "$(REASON)"
service-install:
	$(PYTHON) scripts/service.py install --profile "$(PROFILE)"
service-start:
	$(PYTHON) scripts/service.py start --profile "$(PROFILE)"
service-stop:
	$(PYTHON) scripts/service.py stop --profile "$(PROFILE)"
service-status:
	$(PYTHON) scripts/service.py status --profile "$(PROFILE)"
