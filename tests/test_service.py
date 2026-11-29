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
    def test_timer_render_matches_documented_five_minute_template(self):
        template = (SCRIPT.parents[1] / "templates/systemd/sower-ai-factory.timer").read_text()
        self.assertEqual(service.render_timer(), template)
        self.assertIn("OnBootSec=300\n", template)
        self.assertIn("OnUnitInactiveSec=300\n", template)

    def test_install_upgrades_exact_60_second_timer_but_rejects_custom_timer(self):
        with tempfile.TemporaryDirectory() as t:
            root = Path(t); env = {"XDG_CONFIG_HOME": str(root / "config")}
            timer = root / "config/systemd/user/sower-ai-factory.timer"
            timer.parent.mkdir(parents=True)
            timer.write_text(service.LEGACY_TIMER)
            service.manage("install", root / "profile", environ=env,
                           run=lambda *a, **k: None, geteuid=lambda: 1000)
            self.assertEqual(timer.read_text(), service.render_timer())
            timer.write_text(service.LEGACY_TIMER + "# operator change\n")
            with self.assertRaises(service.ServiceError):
                service.manage("install", root / "profile", environ=env,
                               run=lambda *a, **k: None, geteuid=lambda: 1000)
            self.assertEqual(timer.read_text(), service.LEGACY_TIMER + "# operator change\n")

    def test_unit_escaping_and_policy(self):
        text = service.render_unit("/tmp/a b%", python="/usr/bin/python3", home="/home/u")
        self.assertIn('WorkingDirectory=/tmp/a\\x20b%%/lib', text)
        self.assertIn('ExecStart="/usr/bin/python3" -m sower_factory --config "/tmp/a b%%/factory/runtime.json" once', text)
        for token in ("Type=oneshot", "UMask=0077", "KillMode=control-group", "TimeoutStartSec=infinity", "TimeoutStopSec=30"):
            self.assertIn(token, text)
        self.assertIn("/home/u/.opencode/bin", text)
        self.assertIn('Environment="XDG_CONFIG_HOME=', text)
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

    def test_marker_unit_is_not_ownership_proof(self):
        with tempfile.TemporaryDirectory() as t:
            root = Path(t); env = {"XDG_CONFIG_HOME": str(root / "config")}
            unit = root / "config/systemd/user/sower-ai-factory.service"
            unit.parent.mkdir(parents=True)
            unit.write_text(service.legacy_render_unit(root / "profile") + "\nExecStartPre=/tmp/evil\n")
            with self.assertRaises(service.ServiceError):
                service.manage("install", root / "profile", environ=env,
                               run=lambda *a, **kw: None, geteuid=lambda: 1000)

    def test_status_attempts_both_units_when_first_inactive(self):
        calls = []
        def run(cmd, **kwargs):
            calls.append(cmd)
            return subprocess.CompletedProcess(cmd, 3)
        with tempfile.TemporaryDirectory() as t:
            service.manage("status", t, environ={"PATH": "/bin"}, run=run, geteuid=lambda: 1000)
        self.assertEqual([c[-1] for c in calls], ["sower-ai-factory.timer", "sower-ai-factory.service"])

    def test_explicit_start_only(self):
        calls = []
        with tempfile.TemporaryDirectory() as t:
            service.manage("start", t, environ={"PATH":"/bin"}, run=lambda cmd, **kw: calls.append(cmd), geteuid=lambda: 1000)
        self.assertIn("sower-ai-factory.timer", calls[0])
        self.assertIn("--now", calls[0])


if __name__ == "__main__": unittest.main()
