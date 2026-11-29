#!/usr/bin/env python3
"""Safely install or compare the portable factory configuration bundle."""
import argparse
import os
from pathlib import Path
import stat
import sys
import tempfile


class InstallError(Exception):
    pass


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


def run(action, source, destination, *, allow_root=False):
    if action == "install" and os.geteuid() == 0 and not allow_root:
        raise InstallError("refusing to install as root; run as the intended user")
    sources = _source_files(Path(source))
    dest = Path(destination)
    _reject_symlink_components(dest)
    planned = [(item, dest / item.relative_to(source)) for item in sources]

    # Validate every target before making any filesystem changes.
    for src, target in planned:
        _reject_symlink_components(target)
        if target.exists():
            if not stat.S_ISREG(target.lstat().st_mode):
                raise InstallError("destination contains a non-regular file")
            if src.read_bytes() != target.read_bytes():
                raise InstallError("destination conflict; no files were changed")
        elif action == "check":
            raise InstallError("bundle is not installed or is incomplete; run make install")

    if action == "check":
        return

    created_dirs, published = [], []
    try:
        needed = {dest}
        for _, target in planned:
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

        for src, target in planned:
            _reject_symlink_components(target)
            if target.exists():
                if not stat.S_ISREG(target.lstat().st_mode) or src.read_bytes() != target.read_bytes():
                    raise InstallError("destination conflict; no files were changed")
                continue
            fd, temp_name = tempfile.mkstemp(prefix=".sower-install-", dir=target.parent)
            try:
                os.fchmod(fd, 0o600)
                with os.fdopen(fd, "wb") as stream:
                    stream.write(src.read_bytes())
                # Hard-link publication is atomic and refuses to replace a competing file.
                os.link(temp_name, target)
                published.append(target)
            finally:
                try:
                    os.unlink(temp_name)
                except FileNotFoundError:
                    pass
    except Exception:
        for path in reversed(published):
            try:
                path.unlink()
            except OSError:
                pass
        for path in reversed(created_dirs):
            try:
                path.rmdir()
            except OSError:
                pass
        raise


def main(argv=None):
    parser = argparse.ArgumentParser(description="Install or check the setup-only factory bundle")
    parser.add_argument("action", choices=("install", "check"))
    parser.add_argument("--destination", "--install-dir", dest="destination")
    args = parser.parse_args(argv)
    root = Path(__file__).resolve().parent.parent
    try:
        run(args.action, root / "templates", _destination(args.destination))
    except (InstallError, OSError) as exc:
        print("install: " + (str(exc) or "operation failed"), file=sys.stderr)
        return 1
    verb = "Installed setup-only bundle at " if args.action == "install" else "Checked bundle at "
    print(verb + str(_destination(args.destination)) +
          ("; no services or credentials configured" if args.action == "install" else ""))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
