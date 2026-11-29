#!/usr/bin/env python3
"""Explicitly launch the manually supervised OpenCode profile (never starts runner)."""
import argparse
import os
from pathlib import Path
import shutil
import stat
import subprocess
import sys


SUPPORTED_VERSION = "2.2.2"
REQUIRED_FILES = ("opencode.json", "oh-my-opencode-slim.json", "guardrails.txt")


class LaunchError(Exception):
    pass


def _reject_symlink_path(path):
    path = Path(os.path.abspath(path))
    current = Path(path.anchor)
    for part in path.parts[1:]:
        current /= part
        try:
            mode = current.lstat().st_mode
        except FileNotFoundError:
            continue
        if stat.S_ISLNK(mode):
            raise LaunchError("profile path or ancestor is a symlink")


def _profile_root(override, environ):
    if override:
        return Path(override).expanduser()
    return Path(environ.get("XDG_CONFIG_HOME", Path.home() / ".config")) / "sower-ai-factory"


def _check_profile(root):
    _reject_symlink_path(root)
    config_dir = root / "opencode"
    for name in REQUIRED_FILES:
        item = config_dir / name
        _reject_symlink_path(item)
        try:
            mode = item.lstat().st_mode
        except FileNotFoundError:
            raise LaunchError("required profile file is missing: " + str(item))
        if not stat.S_ISREG(mode):
            raise LaunchError("required profile file is not regular: " + str(item))
    return config_dir


def launch(project_dir, profile_override=None, *, environ=None, which=shutil.which,
           run=subprocess.run, execvpe=os.execvpe, geteuid=os.geteuid, chdir=os.chdir):
    env = dict(os.environ if environ is None else environ)
    if geteuid() == 0:
        raise LaunchError("refusing to launch as root")
    for key in env:
        if ((key.startswith("OPENCODE_CONFIG") and key != "OPENCODE_CONFIG_DIR")
                or key.startswith("OPENCODE_CLI_CONFIG")):
            raise LaunchError("remove inherited OpenCode config override: " + key)
    if not str(project_dir).strip():
        raise LaunchError("PROJECT_DIR is required")
    project = Path(project_dir).expanduser()
    if not project.is_dir():
        raise LaunchError("PROJECT_DIR must be an existing directory")
    project = project.resolve()
    profile = Path(os.path.abspath(_profile_root(profile_override, env)))
    config_dir = _check_profile(profile)
    executable = which("opencode", path=env.get("PATH"))
    if not executable:
        raise LaunchError("opencode executable not found on PATH")

    version = run([executable, "--version"], cwd=str(project), env=env,
                  capture_output=True, text=True, check=False)
    reported = (version.stdout or "").strip()
    if version.returncode or reported not in (SUPPORTED_VERSION, "v" + SUPPORTED_VERSION,
                                               "opencode v" + SUPPORTED_VERSION):
        raise LaunchError("OpenCode version must be exactly " + SUPPORTED_VERSION)

    env["XDG_CONFIG_HOME"] = str(profile)
    env["OPENCODE_CONFIG_DIR"] = str(config_dir)
    env["SOWER_FACTORY_GUARDRAILS"] = str(config_dir / "guardrails.txt")
    companion_root = profile / "companion"
    env["SOWER_COMPANION_HOME"] = str(companion_root / "home")
    env["SOWER_COMPANION_CONFIG"] = str(companion_root / "config.yaml")
    local_companion = companion_root / "bin" / "companion"
    env["SOWER_COMPANION_BIN"] = str(local_companion if local_companion.is_file()
                                      else (which("companion", path=env.get("PATH")) or "companion"))
    paths = run([executable, "debug", "paths", "config"], cwd=str(project), env=env,
                capture_output=True, text=True, check=False)
    if paths.returncode:
        raise LaunchError("could not verify OpenCode config lookup path")
    resolved_profile = config_dir.resolve()
    if not any(line.strip().strip('"') == str(resolved_profile)
               for line in (paths.stdout or "").splitlines()):
        raise LaunchError("OpenCode config lookup does not resolve to the selected profile")

    print("Manual supervised profile; project/system config and credentials may still apply. "
          "First launch may download pinned plugin. This command does not start the Jira runner.", file=sys.stderr, flush=True)
    argv = [executable, "--standalone"]
    chdir(str(project))
    execvpe(executable, argv, env)


def main(argv=None):
    parser = argparse.ArgumentParser(description="Launch the manual supervised OpenCode profile")
    parser.add_argument("--project-dir", required=True)
    parser.add_argument("--profile-root")
    args = parser.parse_args(argv)
    try:
        launch(args.project_dir, args.profile_root)
    except (LaunchError, OSError) as exc:
        print("launch: " + (str(exc) or "operation failed"), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
