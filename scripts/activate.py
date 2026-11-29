#!/usr/bin/env python3
"""Explicitly activate the installed runtime without replacing operator config."""
import argparse
import json
import os
from pathlib import Path
import sqlite3
import stat
import sys
import tempfile


def reject_symlinks(path):
    path = Path(os.path.abspath(path))
    current = Path(path.anchor)
    for part in path.parts[1:]:
        current /= part
        try:
            if stat.S_ISLNK(current.lstat().st_mode):
                raise ValueError("runtime path must not contain symlinks")
        except FileNotFoundError:
            pass


def activate(profile, account_id):
    profile = Path(profile).expanduser().absolute()
    path = profile / "factory/runtime.json"
    reject_symlinks(path)
    try:
        raw = json.loads(path.read_text())
    except (OSError, ValueError, UnicodeError) as exc:
        raise ValueError("runtime configuration is missing or malformed") from exc
    if not isinstance(raw, dict):
        raise ValueError("runtime configuration must be an object")
    if not stat.S_ISREG(path.lstat().st_mode):
        raise ValueError("runtime configuration must be a regular file")
    data = dict(raw)
    ids = data.get("authorized_account_ids", [])
    if not isinstance(ids, list) or any(not isinstance(item, str) or not item.strip() for item in ids):
        raise ValueError("authorized_account_ids must be a list of non-empty strings")
    if not ids:
        if not account_id.strip():
            raise ValueError(
                "no authorized approver account ID is configured; ask your Atlassian-connected "
                "agent to resolve and verify the approver account ID, then rerun "
                "make install APPROVAL_ACCOUNT_ID=<verified-account-id>"
            )
        data["authorized_account_ids"] = [account_id]
    data["enabled"] = True
    data["auto_approve"] = True

    # Load and validate the proposed config via the installed runtime package
    # before publishing any mutation.
    sys.path.insert(0, str(profile / "lib"))
    from sower_factory import config
    config.validate(config.load(path), active=False)
    # Validate proposed values including active prerequisites before commit.
    effective = dict(config.DEFAULTS, **raw)
    effective.update(data)
    effective["task_type_id"] = effective.get("task_type_id") or config.DEFAULTS["task_type_id"]
    base = path.parent.parent
    effective["profile_dir"] = str(Path(effective.get("profile_dir") or base).expanduser().resolve())
    effective["project_dir"] = str(Path(effective.get("project_dir") or config.DEFAULTS["project_dir"]).expanduser().absolute())
    effective["state_dir"] = str(Path(effective.get("state_dir") or base / "state").expanduser().absolute())
    config.validate(effective, active=True)

    state = Path(effective["state_dir"])
    reject_symlinks(state)
    checkpoint = state / "checkpoint.json"
    reject_symlinks(checkpoint)
    if checkpoint.exists():
        previous = json.loads(checkpoint.read_text())
        if not isinstance(previous, dict) or previous.get("state") in ("running", "recovery_required"):
            raise ValueError("interrupted run requires human investigation and recovery")
    if (state / "cancel-request.json").exists():
        raise ValueError("pending cancellation requires investigation and recovery")
    legacy = state / "runs.sqlite3"
    if legacy.exists():
        reject_symlinks(legacy)
        with sqlite3.connect(f"file:{legacy}?mode=ro", uri=True) as db:
            if db.execute("SELECT name FROM sqlite_master WHERE name='runs'").fetchone():
                for (payload,) in db.execute("SELECT payload FROM runs"):
                    if json.loads(payload).get("phase") not in ("ABANDONED", "CANCELED", "COMPLETED"):
                        raise ValueError("unfinished legacy runs require human reconciliation")

    fd, tmp = tempfile.mkstemp(prefix=".runtime-", dir=path.parent)
    try:
        os.fchmod(fd, 0o600)
        with os.fdopen(fd, "w") as stream:
            json.dump(data, stream, indent=2)
            stream.write("\n")
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(tmp, path)
    finally:
        if os.path.exists(tmp):
            os.unlink(tmp)


def main(argv=None):
    parser = argparse.ArgumentParser()
    parser.add_argument("--profile", required=True)
    parser.add_argument("--account-id", required=True)
    args = parser.parse_args(argv)
    try:
        activate(args.profile, args.account_id)
    except (OSError, ValueError, sqlite3.Error) as exc:
        print("activate: " + str(exc), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
