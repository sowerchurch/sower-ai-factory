#!/usr/bin/env python3
"""Safely install or compare the portable factory bundle and isolated Companion."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import stat
import shutil
import subprocess
import sys
import tempfile


class InstallError(Exception):
    pass


def _validate_runtime_config(path):
    try:
        data = json.loads(path.read_text())
        if not isinstance(data, dict) or not isinstance(data.get("enabled"), bool):
            raise ValueError("expected object with boolean enabled")
    except (OSError, ValueError, UnicodeError) as exc:
        raise InstallError("runtime config is malformed: " + str(path)) from exc


GUARDRAILS_URL = "https://github.com/sowerchurch/sower-ai-guardrails.git"
COMPANION_URL = GUARDRAILS_URL
COMPANION_VERSION = "v0.2.0"
MANIFEST_NAME = ".install-manifest.json"
LEGACY_HASHES = json.loads(Path(__file__).with_name("legacy-install-hashes.json").read_text())


def bootstrap(destination, factory_root, *, which=shutil.which, run=subprocess.run,
              environ=None):
    """Initialize the pinned guardrails and an isolated Companion store."""
    env = dict(os.environ if environ is None else environ)
    guardrails = Path(factory_root) / "guardrails"
    try:
        if (guardrails / ".git").exists():
            status = run(["git", "-C", str(guardrails), "status", "--porcelain"],
                         check=False, capture_output=True, text=True)
            if status.returncode:
                raise InstallError("could not inspect guardrails submodule status")
            if status.stdout.strip():
                raise InstallError("guardrails submodule is dirty; refusing to overwrite")
        run(["git", "submodule", "update", "--init", "--", "guardrails"],
            cwd=str(factory_root), check=True, capture_output=True, text=True)
    except (OSError, subprocess.CalledProcessError) as exc:
        raise InstallError("could not initialize guardrails submodule") from exc
    profile = Path(destination).expanduser().absolute()
    companion = profile / "companion"
    home, config = companion / "home", companion / "config.yaml"
    binary_dir, local_binary = companion / "bin", companion / "bin" / "companion"
    for path in (companion, home, config, binary_dir, local_binary):
        _reject_symlink_components(path)
    if config.exists() and not stat.S_ISREG(config.lstat().st_mode):
        raise InstallError("Companion config is not a regular file")
    if local_binary.exists() and not stat.S_ISREG(local_binary.lstat().st_mode):
        raise InstallError("Companion binary is not a regular file")
    if config.exists():
        executable = str(local_binary) if local_binary.is_file() else which("companion", path=env.get("PATH"))
        if not executable:
            raise InstallError("Companion executable is required to verify existing config")
        try:
            remote = run([executable, "--home", str(home), "--config", str(config),
                          "config", "get", "remote"], check=True, capture_output=True, text=True)
        except (OSError, subprocess.CalledProcessError) as exc:
            raise InstallError("could not verify existing Companion remote") from exc
        if (remote.stdout or "").strip() != COMPANION_URL:
            raise InstallError("Companion config exists for a different store; refusing to repoint")
    elif home.exists() and any(home.iterdir()):
        raise InstallError("Companion home is nonempty without config; refusing to reuse unknown store")
    companion.mkdir(mode=0o700, parents=True, exist_ok=True)
    home.mkdir(mode=0o700, exist_ok=True)
    executable = str(local_binary) if local_binary.is_file() else which("companion", path=env.get("PATH"))
    if not executable:
        if local_binary.exists():
            raise InstallError("Companion binary already exists; refusing to overwrite")
        binary_dir.mkdir(mode=0o700, parents=True, exist_ok=True)
        install_env = dict(env, GOBIN=str(binary_dir))
        try:
            run(["go", "install", "github.com/repocompanion/companion/cmd/companion@" +
                 COMPANION_VERSION], env=install_env, check=True)
        except (OSError, subprocess.CalledProcessError) as exc:
            raise InstallError("Companion install failed (Go 1.27.3+ required)") from exc
        executable = str(local_binary)
    if not config.exists():
        try:
            run([executable, "--home", str(home), "--config", str(config), "init",
                 "--remote", COMPANION_URL], check=True)
        except (OSError, subprocess.CalledProcessError) as exc:
            raise InstallError("could not initialize isolated Companion store") from exc


def _reject_symlink_components(path):
    path = Path(os.path.abspath(path))
    current = Path(path.anchor)
    for part in path.parts[1:]:
        current = current / part
        try:
            mode = current.lstat().st_mode
        except FileNotFoundError:
            continue
        if stat.S_ISLNK(mode):
            raise InstallError("symlink path is not allowed")


def _source_files(source):
    _reject_symlink_components(source)
    try:
        source_mode = source.lstat().st_mode
    except FileNotFoundError:
        source_mode = 0
    if not stat.S_ISDIR(source_mode):
        raise InstallError("templates directory is missing or invalid")
    files = []
    for base, dirs, names in os.walk(source, followlinks=False):
        base_path = Path(base)
        for name in dirs:
            item = base_path / name
            if not stat.S_ISDIR(item.lstat().st_mode):
                raise InstallError("templates contain an unsupported entry")
        for name in names:
            item = base_path / name
            if not stat.S_ISREG(item.lstat().st_mode):
                raise InstallError("templates contain an unsupported entry")
            files.append(item)
    if not files:
        raise InstallError("templates directory is empty; add bundle files first")
    return sorted(files)


def _destination(destination):
    if destination is None:
        config_home = Path(os.environ.get("XDG_CONFIG_HOME", Path.home() / ".config"))
        return config_home / "sower-ai-factory"
    return Path(destination).expanduser()


def _digest(data):
    return hashlib.sha256(data).hexdigest()


def _existing(path):
    _reject_symlink_components(path)
    if not path.exists():
        return None, None
    if not stat.S_ISREG(path.lstat().st_mode):
        raise InstallError("destination contains a non-regular file: " + str(path))
    return path.read_bytes(), stat.S_IMODE(path.stat().st_mode)


def _publish(path, data, *, replace=False, mode=0o600):
    fd, temp_name = tempfile.mkstemp(prefix=".sower-install-", dir=path.parent)
    try:
        os.fchmod(fd, mode)
        with os.fdopen(fd, "wb") as stream:
            stream.write(data)
            stream.flush()
            os.fsync(stream.fileno())
        if replace:
            os.replace(temp_name, path)
        else:
            os.link(temp_name, path)
    finally:
        if os.path.exists(temp_name):
            os.unlink(temp_name)


def run(action, source, destination, *, allow_root=False, package_source=None):
    if action == "install" and os.geteuid() == 0 and not allow_root:
        raise InstallError("refusing to install as root; run as the intended user")
    sources = _source_files(Path(source))
    dest = Path(destination)
    _reject_symlink_components(dest)
    planned = [(item, dest / item.relative_to(source)) for item in sources]
    mutable = {dest / "factory" / "runtime.json"}
    if package_source is not None:
        pkg = Path(package_source)
        if not pkg.is_dir():
            raise InstallError("runtime package directory is missing")
        for item in sorted(pkg.glob("*.py")):
            if item.is_file() and not item.is_symlink():
                planned.append((item, dest / "lib" / "sower_factory" / item.name))
        if not any(target.parent.name == "sower_factory" for _, target in planned):
            raise InstallError("runtime package contains no Python files")

    manifest_path = dest / MANIFEST_NAME
    manifest_bytes, manifest_mode = _existing(manifest_path)
    previous = {}
    if manifest_bytes is not None:
        try:
            manifest = json.loads(manifest_bytes)
            previous = manifest["files"]
            if manifest.get("version") != 1 or not isinstance(previous, dict) or any(
                    not isinstance(k, str) or not isinstance(v, str) or len(v) != 64 or
                    any(c not in "0123456789abcdef" for c in v) for k, v in previous.items()):
                raise ValueError("invalid manifest schema")
        except (ValueError, KeyError, TypeError, AttributeError) as exc:
            raise InstallError("install manifest is malformed; no files were changed") from exc

    # Stale package modules are removed only when their previous managed hash
    # (or an explicitly catalogued legacy hash) proves ownership.
    stale = []
    current_names = {target.relative_to(dest).as_posix() for _, target in planned}
    package_prefix = "lib/sower_factory/"
    stale_candidates = {name for name in LEGACY_HASHES if name.startswith(package_prefix)} | set(previous)
    for relative in stale_candidates:
        if package_source is None or not relative.startswith(package_prefix) or relative in current_names:
            continue
        basename = relative[len(package_prefix):]
        if '/' in basename or '\\' in basename or not basename.endswith('.py') or basename in ('.py', '..py'):
            raise InstallError('invalid managed runtime path in manifest; no files were changed')
        target = dest / relative
        old, mode = _existing(target)
        if old is None:
            continue
        if _digest(old) != previous.get(relative) and _digest(old) not in LEGACY_HASHES.get(relative, []):
            raise InstallError("local destination conflict: " + relative + "; no files were changed; preserve or reconcile your local edits")
        stale.append((target, old, mode))

    # Snapshot all targets and prove ownership before any publication.
    changes, hashes = [], {}
    for src, target in planned:
        data = src.read_bytes()
        old, mode = _existing(target)
        relative = target.relative_to(dest).as_posix()
        if target in mutable and old is not None:
            _validate_runtime_config(target)
            continue
        if target not in mutable:
            hashes[relative] = _digest(data)
        if old == data:
            continue
        if action == "check":
            raise InstallError("installed file is missing or differs: " + relative + "; run make install")
        if old is not None and _digest(old) not in (
                [previous.get(relative)] + LEGACY_HASHES.get(relative, [])):
            raise InstallError("local destination conflict: " + relative + "; no files were changed; preserve or reconcile your local edits")
        changes.append((target, data, old, mode))
    if action == "check":
        if stale:
            raise InstallError('obsolete runtime modules remain; run make install')
        return
    new_manifest = (json.dumps({"version": 1, "files": hashes}, sort_keys=True, indent=2) + "\n").encode()
    if new_manifest != manifest_bytes:
        changes.append((manifest_path, new_manifest, manifest_bytes, manifest_mode))
    for target, old, mode in stale:
        changes.append((target, None, old, mode))

    created_dirs, published = [], []
    try:
        needed = {dest}
        for target, _, _, _ in changes:
            parent = target.parent
            while parent != parent.parent and not parent.exists():
                needed.add(parent)
                parent = parent.parent
        for directory in sorted(needed, key=lambda p: len(p.parts)):
            try:
                directory.mkdir(mode=0o700)
                created_dirs.append(directory)
            except FileExistsError:
                if directory.is_symlink() or not directory.is_dir():
                    raise InstallError("destination path is not a directory")

        for target, data, old, mode in changes:
            current, _ = _existing(target)
            if current != old:
                raise InstallError("destination changed during installation: " + str(target))
            if data is None:
                target.unlink()
            else:
                _publish(target, data, replace=old is not None)
            published.append((target, data, old, mode))
    except Exception:
        for target, data, old, mode in reversed(published):
            try:
                current, _ = _existing(target)
                if current != data:
                    continue  # Do not overwrite a competing user edit during rollback.
                if old is None:
                    target.unlink()
                else:
                    _publish(target, old, replace=True, mode=mode)
            except OSError:
                pass
        for path in reversed(created_dirs):
            try:
                path.rmdir()
            except OSError:
                pass
        raise


def main(argv=None):
    parser = argparse.ArgumentParser(description="Install or check the factory bundle")
    parser.add_argument("action", choices=("install", "check"))
    parser.add_argument("--destination", "--install-dir", dest="destination")
    args = parser.parse_args(argv)
    root = Path(__file__).resolve().parent.parent
    try:
        run(args.action, root / "templates", _destination(args.destination),
            package_source=root / "sower_factory")
        if args.action == "install":
            bootstrap(_destination(args.destination), root)
    except (InstallError, OSError) as exc:
        print("install: " + (str(exc) or "operation failed"), file=sys.stderr)
        return 1
    verb = "Installed factory bundle at " if args.action == "install" else "Checked bundle at "
    print(verb + str(_destination(args.destination)) +
          ("; no services or credentials configured" if args.action == "install" else ""))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
