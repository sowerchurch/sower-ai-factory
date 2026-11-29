#!/usr/bin/env python3
"""Render and manage an explicitly user-operated systemd service."""
import argparse
import os
from pathlib import Path
import stat
import shutil
import subprocess
import sys


class ServiceError(Exception):
    pass


def render_unit(profile, python=None, home=None):
    profile = Path(profile).expanduser().absolute()
    home = Path(home or Path.home()).expanduser().absolute()
    python = str(Path(python or sys.executable).absolute())
    lib = profile / "lib"
    config = profile / "factory" / "runtime.json"
    paths = [home / ".opencode/bin", home / ".local/bin", home / "go/bin", Path("/usr/local/bin"), Path("/usr/bin"), Path("/bin")]
    path = ":".join(map(str, paths))
    def quote(value):
        value = str(value)
        if any(ord(c) < 32 or ord(c) == 127 for c in value):
            raise ServiceError("unit paths cannot contain control characters")
        return '"' + value.replace("%", "%%").replace("$", "$$").replace("\\", "\\\\").replace('"', '\\"') + '"'
    def path_value(value):
        value = quote(value)[1:-1]
        return value.replace(" ", "\\x20").replace("\t", "\\x09")
    return """[Unit]
Description=Sower AI Factory user service
StartLimitIntervalSec=300
StartLimitBurst=3

[Service]
Type=simple
UMask=0077
WorkingDirectory={working}
Environment={pythonpath}
Environment={pathenv}
EnvironmentFile=-{credentials}
ExecStart={python} -m sower_factory --config {config} serve
Restart=on-failure
RestartSec=15
KillMode=control-group
TimeoutStopSec=30

[Install]
WantedBy=default.target
""".format(lib=quote(lib), working=path_value(lib), pythonpath=quote("PYTHONPATH=" + str(lib)), pathenv=quote("PATH=" + path), credentials=quote(profile / "factory" / "credentials.env"),
           python=quote(python), config=quote(config))


def manage(action, profile, *, environ=None, run=subprocess.run, geteuid=os.geteuid):
    if geteuid() == 0:
        raise ServiceError("refusing systemd user service management as root")
    env = dict(os.environ if environ is None else environ)
    config_home = Path(env.get("XDG_CONFIG_HOME", Path.home() / ".config")).expanduser().absolute()
    unit_path = config_home / "systemd/user/sower-ai-factory.service"
    for path in (config_home, config_home / "systemd", config_home / "systemd/user", unit_path):
        _reject_symlinks(path)
    systemctl = shutil.which("systemctl", path=env.get("PATH")) or "systemctl"
    def call(args):
        try:
            run([systemctl, "--user", *args], check=True)
        except (OSError, subprocess.CalledProcessError) as exc:
            raise ServiceError("systemctl --user " + " ".join(args) + " failed") from exc
    if action == "install":
        unit_path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
        content = render_unit(profile)
        if unit_path.exists():
            if not unit_path.is_file() or unit_path.read_text() != content:
                raise ServiceError("existing service unit conflicts; refusing to overwrite")
        else:
            fd = os.open(unit_path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
            with os.fdopen(fd, "w") as f:
                f.write(content)
        call(["daemon-reload"])
    elif action == "start": call(["enable", "--now", "sower-ai-factory.service"])
    elif action == "stop": call(["disable", "--now", "sower-ai-factory.service"])
    elif action == "status": call(["status", "sower-ai-factory.service"])


def _reject_symlinks(path):
    path = Path(os.path.abspath(path))
    current = Path(path.anchor)
    for part in path.parts[1:]:
        current /= part
        try:
            mode = current.lstat().st_mode
        except FileNotFoundError:
            continue
        if stat.S_ISLNK(mode):
            raise ServiceError("refusing symlink in service path: " + str(current))


def main(argv=None):
    p = argparse.ArgumentParser(description="Manage the user systemd service; credentials.env is optional and must be created privately by the operator.")
    p.add_argument("action", choices=("install", "start", "stop", "status"))
    p.add_argument("--profile", required=True)
    args = p.parse_args(argv)
    try: manage(args.action, args.profile)
    except (ServiceError, OSError) as exc:
        print("service: " + str(exc), file=sys.stderr); return 1
    return 0


if __name__ == "__main__": raise SystemExit(main())
