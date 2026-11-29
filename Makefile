PYTHON ?= python3
INSTALL_DIR ?=
PROFILE = $(if $(INSTALL_DIR),$(shell $(PYTHON) -c 'from pathlib import Path; print(Path("$(INSTALL_DIR)").expanduser())'),$(if $(XDG_CONFIG_HOME),$(XDG_CONFIG_HOME),$(HOME)/.config)/sower-ai-factory)
APPROVAL_ACCOUNT_ID ?=

.PHONY: install check

install:
	$(PYTHON) scripts/install.py install $(if $(INSTALL_DIR),--destination "$(INSTALL_DIR)",)
	$(PYTHON) scripts/service.py install --profile "$(PROFILE)"
	$(PYTHON) scripts/activate.py --profile "$(PROFILE)" --account-id "$(APPROVAL_ACCOUNT_ID)"
	$(MAKE) check
	PYTHONPATH="$(PROFILE)/lib" $(PYTHON) -P -m sower_factory --config "$(PROFILE)/factory/runtime.json" doctor
	$(PYTHON) scripts/service.py start --profile "$(PROFILE)"

check:
	$(PYTHON) scripts/install.py check $(if $(INSTALL_DIR),--destination "$(INSTALL_DIR)",)
