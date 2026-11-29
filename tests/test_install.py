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

    def test_mutable_runtime_config_and_selected_package(self):
        factory = self.source / "factory"
        factory.mkdir()
        (factory / "runtime.json").write_text('{"enabled": false, "operator": 1}')
        package = self.root / "sower_factory"
        package.mkdir()
        (package / "__init__.py").write_text("# package\n")
        (package / "__main__.py").write_text("# cli\n")
        (package / "ignored.pyc").write_bytes(b"not copied")
        installer.run("install", self.source, self.dest, package_source=package, allow_root=True)
        config = self.dest / "factory/runtime.json"
        config.write_text('{"enabled": true, "edited": true}')
        installer.run("install", self.source, self.dest, package_source=package, allow_root=True)
        installer.run("check", self.source, self.dest, package_source=package, allow_root=True)
        self.assertIn('"edited": true', config.read_text())
        self.assertTrue((self.dest / "lib/sower_factory/__main__.py").exists())
        self.assertFalse((self.dest / "lib/sower_factory/ignored.pyc").exists())
        config.write_text("not json")
        with self.assertRaises(installer.InstallError):
            installer.run("check", self.source, self.dest, package_source=package, allow_root=True)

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

    def test_bootstrap_isolated_companion_repeated_and_conflict(self):
        calls, gobins = [], []
        def fake_run(cmd, **kwargs):
            calls.append(cmd)
            if cmd[:3] == ["git", "-C", str(self.root / "factory" / "guardrails")]:
                return mock.Mock(returncode=0, stdout="dirty" if dirty[0] else "")
            if cmd[:3] == ["git", "submodule", "update"]:
                return mock.Mock(returncode=0, stdout="")
            if cmd[:2] == ["go", "install"]:
                gobins.append(kwargs["env"]["GOBIN"])
                binary = Path(kwargs["env"]["GOBIN"]) / "companion"
                binary.write_text("mock")
                return mock.Mock(returncode=0, stdout="")
            if "config" in cmd and "get" in cmd:
                return mock.Mock(returncode=0, stdout=remote[0])
            elif "init" in cmd:
                Path(cmd[cmd.index("--config") + 1]).write_text("remote: " + installer.COMPANION_URL)
                remote[0] = installer.COMPANION_URL
            return mock.Mock(returncode=0, stdout="")
        factory = self.root / "factory"
        factory.mkdir()
        (factory / "guardrails" / ".git").parent.mkdir(parents=True)
        (factory / "guardrails" / ".git").write_text("gitdir: ../.git/modules/guardrails")
        dest = self.root / "profile"
        dirty, remote = [False], [""]
        installer.bootstrap(dest, factory, which=lambda *a, **k: None, run=fake_run, environ={})
        self.assertIn(["go", "install", "github.com/repocompanion/companion/cmd/companion@v0.2.0"], calls)
        self.assertEqual(gobins, [str(dest / "companion/bin")])
        self.assertEqual((dest / "companion/config.yaml").read_text(), "remote: " + installer.COMPANION_URL)
        self.assertIn("--remote", calls[-1])
        self.assertEqual(calls[-1][-2:], ["--remote", installer.COMPANION_URL])
        self.assertEqual(calls[-1][1:5], ["--home", str(dest / "companion/home"), "--config",
                                         str(dest / "companion/config.yaml")])
        installer.bootstrap(dest, factory, which=lambda *a, **k: None, run=fake_run, environ={})
        self.assertEqual(sum("init" in c for c in calls), 1)
        self.assertTrue((dest / "companion/home").is_dir())
        remote[0] = "# " + installer.COMPANION_URL + "\nhttps://example.com/other.git"
        with self.assertRaises(installer.InstallError):
            installer.bootstrap(dest, factory, which=lambda *a, **k: None, run=fake_run, environ={})
        remote[0] = installer.COMPANION_URL
        dirty[0] = True
        updates_before = sum(c[:3] == ["git", "submodule", "update"] for c in calls)
        with self.assertRaises(installer.InstallError):
            installer.bootstrap(dest, factory, which=lambda *a, **k: None, run=fake_run, environ={})
        self.assertEqual(sum(c[:3] == ["git", "submodule", "update"] for c in calls), updates_before)

    def test_bootstrap_reuses_path_and_rejects_symlink_and_unknown_home(self):
        factory = self.root / "factory"
        factory.mkdir()
        dest = self.root / "profile"
        home = dest / "companion" / "home"
        home.mkdir(parents=True)
        (home / "unknown").write_text("keep")
        with self.assertRaises(installer.InstallError):
            installer.bootstrap(dest, factory, which=lambda *a, **k: "/usr/bin/companion",
                                run=lambda *a, **k: mock.Mock(returncode=0, stdout=""), environ={})
        (home / "unknown").unlink()
        calls = []
        def run(cmd, **kwargs):
            calls.append((cmd, kwargs))
            if cmd[:3] == ["git", "-C", str(factory / "guardrails")]:
                return mock.Mock(returncode=0, stdout="")
            if "init" in cmd:
                Path(cmd[cmd.index("--config") + 1]).write_text("created")
            return mock.Mock(returncode=0, stdout="" if "init" in cmd else installer.COMPANION_URL)
        installer.bootstrap(dest, factory, which=lambda *a, **k: "/usr/bin/companion", run=run, environ={})
        init_call = next(cmd for cmd, _ in calls if "init" in cmd)
        self.assertEqual(init_call[0], "/usr/bin/companion")
        linked = dest / "companion" / "linkhome"
        linked.symlink_to(home, target_is_directory=True)
        (dest / "companion" / "home").rename(dest / "companion" / "original")
        linked.rename(dest / "companion" / "home")
        with self.assertRaises(installer.InstallError):
            installer.bootstrap(dest, factory, which=lambda *a, **k: "/usr/bin/companion", run=run, environ={})

    def test_empty_guardrails_does_not_check_parent_status(self):
        factory = self.root / "factory"
        factory.mkdir()
        (factory / "guardrails").mkdir()
        commands = []
        def run(cmd, **kwargs):
            commands.append(cmd)
            if "init" in cmd:
                Path(cmd[cmd.index("--config") + 1]).write_text("initialized")
            return mock.Mock(returncode=0, stdout="")
        installer.bootstrap(self.root / "profile", factory, which=lambda *a, **k: "/usr/bin/companion",
                            run=run, environ={})
        self.assertFalse(any("status" in command for command in commands))
        self.assertIn(["git", "submodule", "update", "--init", "--", "guardrails"], commands)


if __name__ == "__main__":
    unittest.main()
