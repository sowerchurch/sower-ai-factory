import json
import os
from pathlib import Path
import stat
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "scripts"))
import activate


ACCOUNT = "verified-human-account"


class ActivateTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.profile = Path(self.tmp.name) / "profile"
        (self.profile / "factory").mkdir(parents=True)
        (self.profile / "lib/sower_factory").mkdir(parents=True)
        for source in (ROOT / "sower_factory").glob("*.py"):
            (self.profile / "lib/sower_factory" / source.name).write_bytes(source.read_bytes())
        self.project = Path(self.tmp.name) / "project"
        self.project.mkdir()
        self.state = Path(self.tmp.name) / "state"
        self.path = self.profile / "factory/runtime.json"
        self.original = {"version": 1, "enabled": False, "auto_approve": False,
                         "project_dir": str(self.project), "state_dir": str(self.state),
                         "authorized_account_ids": [], "jira_project": "SOW",
                         "task_type_id": "10003", "allow_push": False,
                         "custom": {"credential_ref": "keep"}}
        self.write(self.original)

    def tearDown(self):
        self.tmp.cleanup()

    def write(self, data):
        self.path.write_text(json.dumps(data))
        self.path.chmod(0o600)

    def test_activation_is_private_idempotent_and_preserves_unrelated_values(self):
        activate.activate(self.profile, ACCOUNT)
        result = json.loads(self.path.read_text())
        self.assertEqual(result["authorized_account_ids"], [ACCOUNT])
        self.assertTrue(result["enabled"])
        self.assertTrue(result["auto_approve"])
        self.assertEqual(result["custom"], self.original["custom"])
        self.assertEqual(result["allow_push"], False)
        self.assertEqual(stat.S_IMODE(self.path.stat().st_mode), 0o600)
        activate.activate(self.profile, "another")
        self.assertEqual(json.loads(self.path.read_text())["authorized_account_ids"], [ACCOUNT])

    def test_existing_allowlist_preserved(self):
        self.original["authorized_account_ids"] = ["human-a", "human-b"]
        self.write(self.original)
        activate.activate(self.profile, ACCOUNT)
        self.assertEqual(json.loads(self.path.read_text())["authorized_account_ids"], ["human-a", "human-b"])

    def test_empty_account_without_existing_allowlist_fails_actionably_without_mutation(self):
        before = self.path.read_bytes()
        with self.assertRaisesRegex(ValueError, "Atlassian-connected.*make install APPROVAL_ACCOUNT_ID"):
            activate.activate(self.profile, "")
        self.assertEqual(self.path.read_bytes(), before)

    def test_empty_account_preserves_existing_allowlist_and_activates(self):
        self.original["authorized_account_ids"] = ["human-a", "human-b"]
        self.write(self.original)
        activate.activate(self.profile, "")
        result = json.loads(self.path.read_text())
        self.assertEqual(result["authorized_account_ids"], ["human-a", "human-b"])
        self.assertTrue(result["enabled"])

    def test_bad_config_prerequisite_and_recovery_fail_without_mutation(self):
        for invalid in ("not json", json.dumps({"enabled": False, "jira_project": "bad key"})):
            self.path.write_text(invalid)
            before = self.path.read_bytes()
            with self.assertRaises(ValueError):
                activate.activate(self.profile, ACCOUNT)
            self.assertEqual(self.path.read_bytes(), before)
        self.write(self.original)
        self.state.mkdir()
        checkpoint = self.state / "checkpoint.json"
        checkpoint.write_text(json.dumps({"state": "recovery_required"}))
        before = self.path.read_bytes()
        with self.assertRaises(ValueError):
            activate.activate(self.profile, ACCOUNT)
        self.assertEqual(self.path.read_bytes(), before)

    def test_symlink_rejected(self):
        real = self.profile / "factory/real.json"
        real.write_bytes(self.path.read_bytes())
        self.path.unlink()
        self.path.symlink_to(real)
        with self.assertRaises(ValueError):
            activate.activate(self.profile, ACCOUNT)


class MakeInstallSequenceTests(unittest.TestCase):
    def test_install_order_and_doctor_failure_stops_start(self):
        with tempfile.TemporaryDirectory() as tmp:
            log = Path(tmp) / "calls"
            fake_python = Path(tmp) / "python"
            fake_python.write_text("#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$CALL_LOG\"\ncase \"$*\" in *'doctor'*) exit \"${DOCTOR_FAIL:-0}\";; esac\n")
            fake_python.chmod(0o700)
            env = dict(os.environ, CALL_LOG=str(log), PYTHON=str(fake_python), PROFILE="/tmp/profile")
            result = subprocess.run(["make", "-f", str(ROOT / "Makefile"), "install"],
                                    cwd=ROOT, env=env, capture_output=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            calls = log.read_text().splitlines()
            ordered = ("install.py install", "service.py install", "activate.py",
                       "install.py check", " doctor", "service.py start")
            positions = [next(i for i, call in enumerate(calls) if token in call) for token in ordered]
            self.assertEqual(positions, sorted(positions))
            log.unlink()
            env["DOCTOR_FAIL"] = "1"
            result = subprocess.run(["make", "-f", str(ROOT / "Makefile"), "install"],
                                    cwd=ROOT, env=env, capture_output=True)
            self.assertNotEqual(result.returncode, 0)
            calls = log.read_text().splitlines()
            self.assertLess(next(i for i, c in enumerate(calls) if "activate.py" in c),
                            next(i for i, c in enumerate(calls) if " doctor" in c))
            self.assertFalse(any("service.py start" in c for c in calls))

    def test_makefile_exposes_only_install_and_check(self):
        result = subprocess.run(["make", "-f", str(ROOT / "Makefile"), "-qp"],
                                cwd=ROOT, capture_output=True, text=True)
        phony = next(line for line in result.stdout.splitlines() if line.startswith(".PHONY:"))
        self.assertEqual(phony, ".PHONY: install check")


if __name__ == "__main__":
    unittest.main()
