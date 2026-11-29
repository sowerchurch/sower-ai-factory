#!/usr/bin/env python3
"""Render and manage the explicitly user-operated factory timer."""
import argparse
import os
from pathlib import Path
import stat
import shutil
import subprocess
import sys
import tempfile


class ServiceError(Exception):
    pass


SERVICE = "sower-ai-factory.service"
TIMER = "sower-ai-factory.timer"
LEGACY_TIMER = "[Unit]\nDescription=Sower AI Factory periodic run\n\n[Timer]\nOnBootSec=60\nOnUnitInactiveSec=60\nPersistent=false\nUnit=sower-ai-factory.service\n\n[Install]\nWantedBy=timers.target\n"
def render_unit(profile, python=None, home=None):
    profile = Path(profile).expanduser().absolute()
    home = Path(home or Path.home()).expanduser().absolute()
    python = str(Path(python or sys.executable).absolute())
    lib = profile / "lib"
    config = profile / "factory" / "runtime.json"
    xdg = Path(os.environ.get("XDG_CONFIG_HOME", home / ".config")).expanduser().absolute()
    search_path = ":".join(str(p) for p in (home / ".opencode/bin", home / ".local/bin", home / "go/bin", Path("/usr/local/bin"), Path("/usr/bin"), Path("/bin")))
    def quote(value):
        value = str(value)
        if any(ord(c) < 32 or ord(c) == 127 for c in value):
            raise ServiceError("unit paths cannot contain control characters")
        return '"' + value.replace("%", "%%").replace("$", "$$").replace("\\", "\\\\").replace('"', '\\"') + '"'
    def path_value(value):
        value = quote(value)[1:-1]
        return value.replace(" ", "\\x20").replace("\t", "\\x09")
    return ("[Unit]\nDescription=Sower AI Factory one-shot run\n\n[Service]\nType=oneshot\n"
            "UMask=0077\nWorkingDirectory={working}\nEnvironment={pythonpath}\nEnvironment={pathenv}\nEnvironment={xdg}\n"
            "ExecStart={python} -m sower_factory --config {config} once\n"
            "KillMode=control-group\nTimeoutStartSec=infinity\nTimeoutStopSec=30\n".format(
                working=path_value(lib), pythonpath=quote("PYTHONPATH=" + str(lib)),
                pathenv=quote("PATH=" + search_path), xdg=quote("XDG_CONFIG_HOME=" + str(xdg)),
                python=quote(python), config=quote(config)))


def render_timer():
    return "[Unit]\nDescription=Sower AI Factory periodic run\n\n[Timer]\nOnBootSec=300\nOnUnitInactiveSec=300\nPersistent=false\nUnit=sower-ai-factory.service\n\n[Install]\nWantedBy=timers.target\n"


def legacy_render_unit(profile, python=None, home=None):
    """Exact prior renderer output, retained solely for ownership recognition."""
    profile = Path(profile).expanduser().absolute()
    home = Path(home or Path.home()).expanduser().absolute()
    python = str(Path(python or sys.executable).absolute())
    lib, config = profile / "lib", profile / "factory/runtime.json"
    paths = [home / ".opencode/bin", home / ".local/bin", home / "go/bin", Path("/usr/local/bin"), Path("/usr/bin"), Path("/bin")]
    def quote(value):
        value = str(value)
        if any(ord(c) < 32 or ord(c) == 127 for c in value): raise ServiceError("unit paths cannot contain control characters")
        return '"' + value.replace("%", "%%").replace("$", "$$").replace("\\", "\\\\").replace('"', '\\"') + '"'
    def path_value(value): return quote(value)[1:-1].replace(" ", "\\x20").replace("\t", "\\x09")
    return ("[Unit]\nDescription=Sower AI Factory user service\nStartLimitIntervalSec=300\nStartLimitBurst=3\n\n"
            "[Service]\nType=simple\nUMask=0077\nWorkingDirectory={working}\nEnvironment={pythonpath}\nEnvironment={pathenv}\n"
            "EnvironmentFile=-{credentials}\nExecStart={python} -m sower_factory --config {config} serve\n"
            "Restart=on-failure\nRestartSec=15\nKillMode=control-group\nTimeoutStopSec=30\n\n[Install]\nWantedBy=default.target\n".format(
                working=path_value(lib), pythonpath=quote("PYTHONPATH=" + str(lib)), pathenv=quote("PATH=" + ":".join(map(str, paths))),
                credentials=quote(profile / "factory/credentials.env"), python=quote(python), config=quote(config)))


def manage(action, profile, *, environ=None, run=subprocess.run, geteuid=os.geteuid):
    if geteuid() == 0:
        raise ServiceError("refusing systemd user service management as root")
    env = dict(os.environ if environ is None else environ)
    config_home = Path(env.get("XDG_CONFIG_HOME", Path.home() / ".config")).expanduser().absolute()
    unit_dir = config_home / "systemd/user"
    paths = {SERVICE: unit_dir / SERVICE, TIMER: unit_dir / TIMER}
    for path in (config_home, config_home / "systemd", unit_dir, *paths.values()):
        _reject_symlinks(path)
    systemctl = shutil.which("systemctl", path=env.get("PATH")) or "systemctl"
    def call(args):
        try: run([systemctl, "--user", *args], check=True)
        except (OSError, subprocess.CalledProcessError) as exc:
            raise ServiceError("systemctl --user " + " ".join(args) + " failed") from exc
    if action == "install":
        unit_dir.mkdir(mode=0o700, parents=True, exist_ok=True)
        content = render_unit(profile)
        for name, data in ((SERVICE, content), (TIMER, render_timer())):
            path = paths[name]
            if path.exists():
                existing = path.read_text()
                if existing != data and not (name == SERVICE and existing == legacy_render_unit(profile)) and not (name == TIMER and existing == LEGACY_TIMER):
                    raise ServiceError("existing unit conflicts; refusing to overwrite")
        # Disable/stop only known rendered predecessor, and only when active/enabled.
        old = paths[SERVICE].read_text() if paths[SERVICE].exists() else ""
        if old == legacy_render_unit(profile):
            call(["disable", "--now", SERVICE])
        for name, data in ((SERVICE, content), (TIMER, render_timer())):
            if paths[name].exists() and paths[name].read_text() == data:
                continue
            fd, tmp = tempfile.mkstemp(prefix=".sower-unit-", dir=unit_dir)
            try:
                os.fchmod(fd, 0o600)
                with os.fdopen(fd, "w") as stream: stream.write(data)
                os.replace(tmp, paths[name])
            finally:
                if os.path.exists(tmp): os.unlink(tmp)
        call(["daemon-reload"])
    elif action == "start": call(["enable", "--now", TIMER])
    elif action == "stop":
        call(["disable", "--now", TIMER]); call(["stop", SERVICE])
    elif action == "status":
        for name in (TIMER, SERVICE):
            try: run([systemctl, "--user", "status", name], check=False)
            except OSError as exc: raise ServiceError("systemctl --user status " + name + " failed") from exc


def _reject_symlinks(path):
    path = Path(os.path.abspath(path)); current = Path(path.anchor)
    for part in path.parts[1:]:
        current /= part
        try: mode = current.lstat().st_mode
        except FileNotFoundError: continue
        if stat.S_ISLNK(mode): raise ServiceError("refusing symlink in service path: " + str(current))


def main(argv=None):
    p = argparse.ArgumentParser(description="Manage the user systemd factory timer")
    p.add_argument("action", choices=("install", "start", "stop", "status")); p.add_argument("--profile", required=True)
    args = p.parse_args(argv)
    try: manage(args.action, args.profile)
    except (ServiceError, OSError) as exc: print("service: " + str(exc), file=sys.stderr); return 1
    return 0


if __name__ == "__main__": raise SystemExit(main())
