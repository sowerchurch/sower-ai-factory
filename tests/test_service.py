import importlib.util
from pathlib import Path
import tempfile
import unittest
import shutil
import subprocess
from unittest import mock

SCRIPT = Path(__file__).resolve().parents[1] / "scripts/service.py"
spec = importlib.util.spec_from_file_location("service", SCRIPT)
service = importlib.util.module_from_spec(spec); spec.loader.exec_module(service)


class ServiceTests(unittest.TestCase):
    def test_unit_escaping_and_policy(self):
        text = service.render_unit("/tmp/a b%", python="/usr/bin/python3", home="/home/u")
        self.assertIn('WorkingDirectory=/tmp/a\\x20b%%/lib', text)
        self.assertIn('ExecStart="/usr/bin/python3" -m sower_factory --config "/tmp/a b%%/factory/runtime.json" serve', text)
        for token in ("Type=simple", "UMask=0077", "Restart=on-failure", "RestartSec=15", "KillMode=control-group", "TimeoutStopSec=30", "StartLimitBurst=3"):
            self.assertIn(token, text)
        self.assertNotIn("sudo", text)
        self.assertIn('Environment="PYTHONPATH=/tmp/a b%%/lib"', text)
        analyzer = shutil.which("systemd-analyze")
        if analyzer:
            with tempfile.TemporaryDirectory() as t:
                unit = Path(t) / "test.service"
                unit.write_text(text)
                result = subprocess.run([analyzer, "--user", "verify", str(unit)],
                                        capture_output=True, text=True)
                self.assertEqual(result.returncode, 0, result.stderr)

    def test_install_daemon_reload_only_and_conflict(self):
        with tempfile.TemporaryDirectory() as t:
            root = Path(t); env = {"XDG_CONFIG_HOME": str(root / "config")}
            calls = []
            service.manage("install", root / "profile", environ=env,
                           run=lambda cmd, **kw: calls.append(cmd), geteuid=lambda: 1000)
            self.assertEqual(calls[-1][-1], "daemon-reload")
            self.assertEqual(len(calls), 1)
            path = root / "config/systemd/user/sower-ai-factory.service"
            original = path.read_text(); path.write_text("operator unit")
            with self.assertRaises(service.ServiceError):
                service.manage("install", root / "profile", environ=env, run=lambda *a, **k: None, geteuid=lambda: 1000)
            self.assertEqual(path.read_text(), "operator unit")

    def test_explicit_start_only(self):
        calls = []
        with tempfile.TemporaryDirectory() as t:
            service.manage("start", t, environ={"PATH":"/bin"}, run=lambda cmd, **kw: calls.append(cmd), geteuid=lambda: 1000)
        self.assertTrue(any("enable" in c for c in calls))


if __name__ == "__main__": unittest.main()
