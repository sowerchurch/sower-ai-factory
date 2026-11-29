from pathlib import Path
import sqlite3
import tempfile
import unittest

from sower_factory.state import Checkpoints


class CheckpointTests(unittest.TestCase):
    def test_persists_and_updates_one_run(self):
        with tempfile.TemporaryDirectory() as tmp:
            store = Checkpoints(tmp)
            store.save({"run_id": "run-1", "state": "running", "started": 1})
            store.save({"run_id": "run-1", "state": "completed"})
            self.assertEqual(store.latest()["state"], "completed")
            with sqlite3.connect(store.path) as db:
                self.assertEqual(db.execute("SELECT count(*) FROM runs").fetchone()[0], 1)
            self.assertEqual(store.path.stat().st_mode & 0o777, 0o600)

    def test_keeps_prior_runs_and_latest_checkpoint(self):
        with tempfile.TemporaryDirectory() as tmp:
            store = Checkpoints(tmp)
            store.save({"run_id": "run-1", "state": "completed"})
            store.save({"run_id": "run-2", "state": "running"})
            self.assertEqual(store.latest()["run_id"], "run-2")
            with sqlite3.connect(store.path) as db:
                self.assertEqual(db.execute("SELECT count(*) FROM runs").fetchone()[0], 2)

    def test_assigns_id_to_legacy_checkpoint(self):
        with tempfile.TemporaryDirectory() as tmp:
            value = Checkpoints(tmp).save({"state": "recovery_required"})
            self.assertTrue(value["run_id"].startswith("legacy-"))

    def test_rejects_database_symlink(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            target = root / "other.sqlite3"
            target.touch()
            (root / "factory.sqlite3").symlink_to(target)
            with self.assertRaisesRegex(ValueError, "symlink"):
                Checkpoints(root).latest()
