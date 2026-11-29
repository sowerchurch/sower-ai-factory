"""Configuration for the local OpenCode/Jira-MCP adapter."""
import json
import re
from pathlib import Path

DEFAULTS = {
    "version": 1, "enabled": False, "jira_base_url": "https://sowerchurch.atlassian.net",
    "jira_project": "SOW", "task_type_id": "10003", "authorized_account_ids": [],
    "project_dir": "~/projetos/sower-monorepo", "profile_dir": "", "state_dir": "", "poll_seconds": 60,
    "max_runtime_seconds": 3600, "opencode_bin": "opencode", "auto_approve": False,
}

def load(path):
    path = Path(path).expanduser().absolute()
    if any(p.is_symlink() for p in (path, *path.parents)):
        raise ValueError('runtime configuration must not contain symlinks')
    data = json.loads(path.read_text()) if path.exists() else {}
    if not isinstance(data, dict):
        raise ValueError("configuration must be a JSON object")
    cfg = {**DEFAULTS, **data}
    cfg["task_type_id"] = cfg.get("task_type_id") or DEFAULTS["task_type_id"]
    cfg.pop("bot_account_id", None)
    base = path.parent.parent
    cfg["profile_dir"] = str(Path(cfg.get("profile_dir") or base).expanduser().resolve())
    for key in ("project_dir", "state_dir"):
        default = str(base / "state") if key == "state_dir" else DEFAULTS[key]
        p = Path(cfg.get(key) or default).expanduser()
        cfg[key] = str(p.absolute())
    if cfg["version"] != 1:
        raise ValueError("unsupported runtime configuration version")
    return cfg

def validate(c, active=False):
    if not isinstance(c.get("enabled"), bool) or not isinstance(c.get("auto_approve"), bool):
        raise ValueError("enabled and auto_approve must be booleans")
    if not isinstance(c.get("authorized_account_ids"), list) or any(not isinstance(x, str) or not x.strip() for x in c["authorized_account_ids"]):
        raise ValueError("authorized_account_ids must be a list of strings")
    if type(c.get('max_runtime_seconds')) is not int or not 1 <= c['max_runtime_seconds'] <= 86400:
        raise ValueError('max_runtime_seconds must be an integer from 1 to 86400')
    if not isinstance(c.get('jira_project'), str) or not re.fullmatch(r'[A-Z][A-Z0-9_]*', c['jira_project']):
        raise ValueError('invalid Jira project key')
    if not isinstance(c.get('task_type_id'), str) or not c['task_type_id'].isdigit():
        raise ValueError('task_type_id must be a numeric string')
    if not isinstance(c.get('opencode_bin'), str) or not c['opencode_bin'].strip():
        raise ValueError('opencode_bin must be configured')
    if active and not c["authorized_account_ids"]:
        raise ValueError("authorized_account_ids must contain explicitly approved human accounts")
    if active and (not c["enabled"] or not c["auto_approve"]):
        raise ValueError("active runtime requires enabled and explicit auto_approve")
    if active and (not Path(c["project_dir"]).is_dir()):
        raise ValueError("configured project_dir must exist")
