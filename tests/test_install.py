import importlib.util
import os
from pathlib import Path
import tempfile
import unittest
from unittest import mock


SCRIPT = Path(__file__).resolve().parents[1] / "scripts" / "install.py"
spec = importlib.util.spec_from_file_location("installer", SCRIPT)
installer = importlib.util.module_from_spec(spec)
spec.loader.exec_module(installer)


class InstallerTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.root = Path(self.temp.name)
        self.source = self.root / "templates"
        self.dest = self.root / "config" / "bundle"
        self.source.mkdir()

    def tearDown(self):
        self.temp.cleanup()

    def put(self, rel="settings.conf", data=b"safe config\n"):
        path = self.source / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(data)
        return path

    def install(self):
        installer.run("install", self.source, self.dest, allow_root=True)

    def test_fresh_nested_and_private_modes(self):
        self.put("nested/settings.conf")
        self.install()
        target = self.dest / "nested/settings.conf"
        self.assertEqual(target.read_bytes(), b"safe config\n")
        self.assertEqual(target.stat().st_mode & 0o777, 0o600)
        self.assertEqual(self.dest.stat().st_mode & 0o777, 0o700)

    def test_idempotent(self):
        self.put()
        self.install()
        self.install()

    def test_conflict_has_no_partial_write(self):
        self.put("a")
        self.put("z", b"new")
        self.dest.mkdir(parents=True)
        (self.dest / "z").write_bytes(b"conflict")
        with self.assertRaises(installer.InstallError):
            self.install()
        self.assertFalse((self.dest / "a").exists())

    def test_missing_empty_and_check_missing(self):
        with self.assertRaises(installer.InstallError):
            installer.run("install", self.root / "missing", self.dest, allow_root=True)
        with self.assertRaises(installer.InstallError):
            installer.run("install", self.source, self.dest, allow_root=True)
        self.put()
        with self.assertRaises(installer.InstallError):
            installer.run("check", self.source, self.dest, allow_root=True)

    def test_check_installed(self):
        self.put()
        self.install()
        installer.run("check", self.source, self.dest, allow_root=True)

    def test_check_detects_drift(self):
        self.put()
        self.install()
        (self.dest / "settings.conf").write_bytes(b"changed")
        with self.assertRaises(installer.InstallError):
            installer.run("check", self.source, self.dest, allow_root=True)

    def test_root_cli_rejected(self):
        self.put()
        with mock.patch.object(installer.os, "geteuid", return_value=0):
            with self.assertRaises(installer.InstallError):
                installer.run("install", self.source, self.dest)

    def test_source_inner_symlink_and_nonregular_rejected(self):
        self.put()
        (self.source / "alias").symlink_to(self.source / "settings.conf")
        with self.assertRaises(installer.InstallError):
            self.install()
        (self.source / "alias").unlink()
        fifo = self.source / "pipe"
        os.mkfifo(fifo)
        with self.assertRaises(installer.InstallError):
            self.install()

    def test_publication_failure_rolls_back(self):
        self.put("a")
        self.put("b")
        original_link = os.link
        calls = 0

        def fail_second(*args, **kwargs):
            nonlocal calls
            calls += 1
            if calls == 2:
                raise OSError("injected publication failure")
            return original_link(*args, **kwargs)

        with mock.patch.object(installer.os, "link", side_effect=fail_second):
            with self.assertRaises(OSError):
                self.install()
        self.assertFalse(self.dest.exists())

    @unittest.skipUnless(hasattr(os, "symlink"), "symlinks unavailable")
    def test_reject_source_destination_and_ancestor_symlinks(self):
        self.put()
        linked = self.root / "linked"
        linked.symlink_to(self.source, target_is_directory=True)
        with self.assertRaises(installer.InstallError):
            installer.run("install", linked, self.dest, allow_root=True)
        self.dest.parent.mkdir(parents=True)
        self.dest.symlink_to(self.root, target_is_directory=True)
        with self.assertRaises(installer.InstallError):
            self.install()

    @unittest.skipUnless(hasattr(os, "symlink"), "symlinks unavailable")
    def test_reject_source_ancestor_symlink(self):
        self.put()
        real_parent = self.root / "real"
        real_parent.mkdir()
        moved = real_parent / "templates"
        self.source.rename(moved)
        alias = self.root / "source-link"
        alias.symlink_to(real_parent, target_is_directory=True)
        with self.assertRaises(installer.InstallError):
            installer.run("install", alias / "templates", self.dest, allow_root=True)

    def test_reject_target_symlink(self):
        self.put()
        self.dest.mkdir(parents=True)
        (self.dest / "settings.conf").symlink_to(self.root / "elsewhere")
        with self.assertRaises(installer.InstallError):
            self.install()


if __name__ == "__main__":
    unittest.main()
