import hashlib
import importlib.util
import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest import mock


SCRIPT = Path(__file__).resolve().parents[1] / "scripts" / "install.py"
spec = importlib.util.spec_from_file_location("installer_upgrade", SCRIPT)
installer = importlib.util.module_from_spec(spec)
spec.loader.exec_module(installer)


class InstallUpgradeTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.source = self.root / "templates"
        self.dest = self.root / "dest"
        self.source.mkdir()
        self.source_file = self.source / "opencode" / "guardrails.txt"
        self.source_file.parent.mkdir()
        self.source_file.write_bytes(b"new managed content\n")

    def tearDown(self):
        self.tmp.cleanup()

    def install(self):
        installer.run("install", self.source, self.dest, allow_root=True)

    def manifest(self):
        return self.dest / installer.MANIFEST_NAME

    def test_fresh_install_and_manifest(self):
        self.install()
        self.assertEqual((self.dest / "opencode/guardrails.txt").read_bytes(), self.source_file.read_bytes())
        value = json.loads(self.manifest().read_text())
        self.assertEqual(value["version"], 1)
        self.assertEqual(value["files"]["opencode/guardrails.txt"], hashlib.sha256(self.source_file.read_bytes()).hexdigest())

    def test_upgrade_from_manifest_hash(self):
        self.install()
        target = self.dest / "opencode/guardrails.txt"
        target.write_bytes(b"later factory version\n")
        # Simulate the prior bundle's recorded payload.
        data = json.loads(self.manifest().read_text())
        data["files"]["opencode/guardrails.txt"] = hashlib.sha256(target.read_bytes()).hexdigest()
        self.manifest().write_text(json.dumps(data))
        self.source_file.write_bytes(b"next version\n")
        self.install()
        self.assertEqual(target.read_bytes(), b"next version\n")

    def test_legacy_hash_without_manifest(self):
        target = self.dest / "opencode/guardrails.txt"
        target.parent.mkdir(parents=True)
        target.write_bytes(b"old shipped version")
        old = hashlib.sha256(target.read_bytes()).hexdigest()
        with mock.patch.dict(installer.LEGACY_HASHES, {"opencode/guardrails.txt": [old]}):
            self.install()
        self.assertEqual(target.read_bytes(), self.source_file.read_bytes())

    def test_local_conflict_is_preflight_and_named(self):
        self.dest.mkdir()
        changed = self.dest / "opencode/guardrails.txt"
        changed.parent.mkdir()
        changed.write_bytes(b"operator edit")
        other = self.dest / "untouched"
        other.write_bytes(b"keep")
        with self.assertRaises(installer.InstallError) as caught:
            self.install()
        self.assertIn("opencode/guardrails.txt", str(caught.exception))
        self.assertEqual(other.read_bytes(), b"keep")
        self.assertEqual(changed.read_bytes(), b"operator edit")

    def test_mutable_runtime_preserved_and_idempotent_manifest(self):
        runtime = self.source / "factory/runtime.json"
        runtime.parent.mkdir()
        runtime.write_text('{"enabled": false}\n')
        self.install()
        target = self.dest / "factory/runtime.json"
        target.write_text('{"enabled": true, "local": 1}\n')
        before = self.manifest().stat().st_mtime_ns
        self.install()
        self.assertIn('"local": 1', target.read_text())
        self.assertEqual(self.manifest().stat().st_mtime_ns, before)

    def test_manifest_symlink_rejected(self):
        self.dest.mkdir()
        outside = self.root / "outside"
        outside.write_text("{}")
        self.manifest().symlink_to(outside)
        with self.assertRaises(installer.InstallError):
            self.install()

    def test_replace_failure_rolls_back(self):
        self.install()
        target = self.dest / "opencode/guardrails.txt"
        target.write_bytes(b"old managed version")
        data = json.loads(self.manifest().read_text())
        data["files"]["opencode/guardrails.txt"] = hashlib.sha256(target.read_bytes()).hexdigest()
        self.manifest().write_text(json.dumps(data))
        prior_manifest = self.manifest().read_bytes()
        self.source_file.write_bytes(b"replacement")
        replace = os.replace
        calls = 0

        def fail_once(*args, **kwargs):
            nonlocal calls
            calls += 1
            if calls == 2:
                raise OSError("injected replace failure")
            return replace(*args, **kwargs)

        with mock.patch.object(installer.os, "replace", side_effect=fail_once):
            with self.assertRaises(OSError):
                self.install()
        self.assertEqual(target.read_bytes(), b"old managed version")
        self.assertEqual(self.manifest().read_bytes(), prior_manifest)

    def test_stale_managed_package_removed_on_upgrade(self):
        package = self.root / "package"
        package.mkdir()
        obsolete = package / "worker.py"
        obsolete.write_text("old module")
        installer.run("install", self.source, self.dest, allow_root=True, package_source=package)
        obsolete.unlink()
        (package / "__init__.py").write_text("# current")
        installer.run("install", self.source, self.dest, allow_root=True, package_source=package)
        self.assertFalse((self.dest / "lib/sower_factory/worker.py").exists())

    def test_modified_stale_package_conflict_is_preflight(self):
        package = self.root / "package"
        package.mkdir()
        obsolete = package / "worker.py"
        obsolete.write_text("old module")
        installer.run("install", self.source, self.dest, allow_root=True, package_source=package)
        installed = self.dest / "lib/sower_factory/worker.py"
        installed.write_text("operator edit")
        obsolete.unlink()
        with self.assertRaises(installer.InstallError):
            installer.run("install", self.source, self.dest, allow_root=True, package_source=package)
        self.assertEqual(installed.read_text(), "operator edit")

    def test_retry_after_partial_publication_with_old_manifest(self):
        self.install()
        old_manifest = self.manifest().read_bytes()
        self.source_file.write_bytes(b'next release')
        # A killed installer already replaced this payload, but not its manifest.
        (self.dest / 'opencode/guardrails.txt').write_bytes(self.source_file.read_bytes())
        self.assertEqual(self.manifest().read_bytes(), old_manifest)
        self.install()
        installer.run('check', self.source, self.dest, allow_root=True)
        self.assertNotEqual(self.manifest().read_bytes(), old_manifest)

    def test_stale_manifest_cannot_escape_package_directory(self):
        self.install()
        package = self.root / 'package'
        package.mkdir()
        (package / '__init__.py').write_text('# current')
        value = json.loads(self.manifest().read_text())
        value['files']['lib/sower_factory/../../../outside.py'] = '0' * 64
        self.manifest().write_text(json.dumps(value))
        with self.assertRaises(installer.InstallError):
            installer.run('install', self.source, self.dest, allow_root=True, package_source=package)


if __name__ == "__main__":
    unittest.main()
