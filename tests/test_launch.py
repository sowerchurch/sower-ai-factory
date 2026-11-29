import importlib.util
import os
from pathlib import Path
import tempfile
import unittest
from unittest import mock


SCRIPT = Path(__file__).resolve().parents[1] / "scripts" / "launch.py"
spec = importlib.util.spec_from_file_location("launcher", SCRIPT)
launcher = importlib.util.module_from_spec(spec)
spec.loader.exec_module(launcher)


class LaunchTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.root = Path(self.temp.name)
        self.project = self.root / "project"
        self.project.mkdir()
        self.profile = self.root / "profile"
        config = self.profile / "opencode"
        config.mkdir(parents=True)
        for name in launcher.REQUIRED_FILES:
            (config / name).write_text("profile\n")
        self.env = {"PATH": "/bin"}
        self.calls = []

    def tearDown(self):
        self.temp.cleanup()

    def runner(self, cmd, **kwargs):
        self.calls.append((cmd, kwargs))
        if cmd[-1] == "--version":
            return mock.Mock(returncode=0, stdout="2.2.2\n")
        return mock.Mock(returncode=0, stdout=str(self.profile / "opencode") + "\n")

    def exec(self, executable, argv, env):
        self.exec_call = executable, argv, env

    def invoke(self, profile_override=None, **kwargs):
        defaults = dict(environ=self.env, which=lambda name, path=None: "/usr/bin/" + name,
                        run=self.runner, execvpe=self.exec, geteuid=lambda: 1000,
                        chdir=lambda path: setattr(self, "changed_to", path))
        defaults.update(kwargs)
        return launcher.launch(self.project, profile_override or self.profile, **defaults)

    def test_command_environment_and_paths(self):
        self.invoke()
        self.assertEqual(self.calls[0][0], ["/usr/bin/opencode", "--version"])
        self.assertEqual(self.calls[1][0], ["/usr/bin/opencode", "debug", "paths", "config"])
        self.assertEqual(self.calls[1][1]["cwd"], str(self.project))
        self.assertEqual(self.exec_call[1], ["/usr/bin/opencode", "--standalone"])
        self.assertEqual(self.changed_to, str(self.project))
        self.assertEqual(self.exec_call[2]["XDG_CONFIG_HOME"], str(self.profile))
        self.assertEqual(self.exec_call[2]["OPENCODE_CONFIG_DIR"], str(self.profile / "opencode"))
        self.assertEqual(self.exec_call[2]["SOWER_FACTORY_GUARDRAILS"],
                         str(self.profile / "opencode/guardrails.txt"))
        self.assertEqual(self.exec_call[2]["SOWER_COMPANION_HOME"], str(self.profile / "companion/home"))
        self.assertEqual(self.exec_call[2]["SOWER_COMPANION_CONFIG"], str(self.profile / "companion/config.yaml"))
        self.assertEqual(self.exec_call[2]["SOWER_COMPANION_BIN"], "/usr/bin/companion")

    def test_version_gate_and_debug_lookup_gate(self):
        with self.assertRaises(launcher.LaunchError):
            self.invoke(run=lambda *a, **k: mock.Mock(returncode=0, stdout="2.3.0"))
        with self.assertRaises(launcher.LaunchError):
            self.invoke(run=lambda *a, **k: mock.Mock(returncode=0, stdout="12.2.2"))
        def wrong_path(cmd, **kwargs):
            if cmd[-1] == "--version":
                return mock.Mock(returncode=0, stdout="2.2.2")
            return mock.Mock(returncode=0, stdout="/personal/config")
        with self.assertRaises(launcher.LaunchError):
            self.invoke(run=wrong_path)

    def test_reject_root_and_config_overrides(self):
        with self.assertRaises(launcher.LaunchError):
            self.invoke(geteuid=lambda: 0)
        for key in ("OPENCODE_CONFIG", "OPENCODE_CONFIG_CONTENT", "OPENCODE_CLI_CONFIG_CONTENT"):
            with self.subTest(key=key), self.assertRaises(launcher.LaunchError):
                self.invoke(environ={**self.env, key: "injected"})

    def test_missing_project_and_profile_files(self):
        with self.assertRaises(launcher.LaunchError):
            launcher.launch(self.root / "missing", self.profile, environ=self.env,
                            geteuid=lambda: 1000)
        with self.assertRaises(launcher.LaunchError):
            launcher.launch("", self.profile, environ=self.env, geteuid=lambda: 1000)
        (self.profile / "opencode" / "guardrails.txt").unlink()
        with self.assertRaises(launcher.LaunchError):
            self.invoke()

    def test_relative_profile_root_made_absolute_before_launch(self):
        prior = Path.cwd()
        try:
            os.chdir(self.root)
            self.invoke("profile")
            self.assertEqual(self.exec_call[2]["OPENCODE_CONFIG_DIR"],
                             str(self.profile / "opencode"))
        finally:
            os.chdir(prior)

    def test_reject_symlinked_profile_ancestor(self):
        alias = self.root / "alias"
        alias.symlink_to(self.root, target_is_directory=True)
        with self.assertRaises(launcher.LaunchError):
            launcher.launch(self.project, alias / "profile", environ=self.env,
                            geteuid=lambda: 1000)


if __name__ == "__main__":
    unittest.main()
