"""Configuration loading and fail-closed runtime validation."""
import json
import os
from pathlib import Path
from urllib.parse import urlsplit

DEFAULTS = {
    "version": 1, "enabled": False,
    "jira_base_url": "https://sowerchurch.atlassian.net", "jira_project": "SOW",
    "task_type_id": "", "authorized_account_ids": [], "bot_account_id": "",
    "project_dir": "", "role_file": "~/.claude/agents/church-orchestrator.md",
    "profile_dir": "", "state_dir": "",
    "allowed_paths": ["apps/api-v2", "apps/web"], "poll_seconds": 60,
    "max_runtime_seconds": 3600, "max_attempts": 3, "opencode_bin": "opencode",
    "implementation_agent": "orchestrator", "validator_agent": "fixer",
    "auto_approve": False, "allow_push": False,
    "github_repo": "sowerchurch/sower-monorepo",
    "statuses": {"ready": "Tarefas pendentes", "in_progress": "Em andamento",
                 "blocked": "Bloqueado", "review": "Em análise",
                 "done": ["Concluído"], "canceled": ["Cancelado"]},
}

def load(path):
    path = Path(path).expanduser().resolve()
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except FileNotFoundError:
        data = {}
    if not isinstance(data, dict):
        raise ValueError("configuration must be a JSON object")
    cfg = {**DEFAULTS, **data}
    cfg["statuses"] = {**DEFAULTS["statuses"], **data.get("statuses", {})}
    base = path.parent.parent
    for key, default in (("project_dir", ""), ("role_file", DEFAULTS["role_file"]),
                         ("profile_dir", str(base)), ("state_dir", str(base / "state"))):
        value = cfg.get(key) or default
        if value:
            expanded = Path(value).expanduser()
            cfg[key] = str((path.parent / expanded).resolve() if not expanded.is_absolute() else expanded.resolve())
        else:
            cfg[key] = ""
    return cfg

def validate(config, *, active=False):
    c = config
    if c.get("version") != 1: raise ValueError("unsupported configuration version")
    u = urlsplit(str(c.get("jira_base_url", "")))
    if u.scheme != "https" or not u.hostname or u.username or u.password or u.query or u.fragment:
        raise ValueError("Jira URL must be a safe HTTPS origin")
    if u.path not in ("", "/"): raise ValueError("Jira URL must be an origin")
    if not isinstance(c.get("allowed_paths"), list) or not c["allowed_paths"] or any(
        not isinstance(p, str) or not p or p == "." or p.startswith("/") or ".." in Path(p).parts or
        "." in Path(p).parts or any(not part for part in p.split("/")) for p in c["allowed_paths"]):
        raise ValueError("allowed_paths must be a restricted nonempty relative-path list")
    for key in ("enabled", "auto_approve", "allow_push"):
        if type(c.get(key)) is not bool:
            raise ValueError(f"{key} must be a boolean")
    bounds = (("poll_seconds", 1, 86400), ("max_runtime_seconds", 1, 86400), ("max_attempts", 1, 10))
    if any(type(c.get(key)) is not int or not low <= c[key] <= high for key, low, high in bounds):
        raise ValueError("runtime bounds are invalid")
    if not isinstance(c.get("jira_project"), str) or not c["jira_project"].isalnum():
        raise ValueError("jira_project must be an alphanumeric project key")
    if not isinstance(c.get("authorized_account_ids"), list) or any(not isinstance(x, str) or not x for x in c["authorized_account_ids"]):
        raise ValueError("authorized_account_ids must be a list of account IDs")
    if len(set(c["authorized_account_ids"])) != len(c["authorized_account_ids"]):
        raise ValueError("authorized_account_ids must be distinct")
    if c.get("implementation_agent") == c.get("validator_agent"):
        raise ValueError("implementation and validator agents must differ")
    if active:
        required = ("enabled", "auto_approve", "jira_project", "task_type_id", "authorized_account_ids",
                    "bot_account_id", "project_dir", "role_file", "profile_dir", "state_dir")
        if not c.get("enabled") or not c.get("auto_approve"): raise ValueError("active headless runtime requires enabled and auto_approve")
        for key in required[2:]:
            if not c.get(key): raise ValueError(f"missing required setting: {key}")
        if c["bot_account_id"] in c["authorized_account_ids"]: raise ValueError("bot cannot be an authorized human")
        for env in ("JIRA_EMAIL", "JIRA_API_TOKEN"):
            if not os.environ.get(env): raise ValueError(f"missing environment variable: {env}")
        for key in ("project_dir", "role_file", "profile_dir"):
            path = Path(c[key])
            if not path.exists() or (key == "role_file" and not path.is_file()) or (key != "role_file" and not path.is_dir()):
                raise ValueError(f"configured path is missing or has wrong type: {key}")
