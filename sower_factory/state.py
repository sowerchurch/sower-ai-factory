"""Durable invocation checkpoints backed by one local SQLite database."""
import json
import os
from pathlib import Path
import sqlite3
import time


class Checkpoints:
    def __init__(self, state_dir):
        self.path = Path(state_dir) / "factory.sqlite3"

    def _connect(self):
        if self.path.is_symlink():
            raise ValueError("checkpoint database may not be a symlink")
        db = sqlite3.connect(self.path, timeout=5)
        if self.path.is_symlink():
            db.close()
            raise ValueError("checkpoint database may not be a symlink")
        os.chmod(self.path, 0o600)
        db.execute("PRAGMA foreign_keys=ON")
        db.execute("PRAGMA synchronous=FULL")
        db.execute("""CREATE TABLE IF NOT EXISTS runs (
            run_id TEXT PRIMARY KEY,
            state TEXT NOT NULL,
            payload TEXT NOT NULL,
            started REAL,
            updated REAL NOT NULL
        )""")
        return db

    def latest(self):
        if not self.path.exists():
            return {}
        with self._connect() as db:
            row = db.execute(
                "SELECT payload FROM runs ORDER BY updated DESC, rowid DESC LIMIT 1"
            ).fetchone()
        return json.loads(row[0]) if row else {}

    def save(self, data):
        run_id = data.get("run_id")
        if not isinstance(run_id, str) or not run_id:
            run_id = "legacy-" + str(time.time_ns())
            data = {**data, "run_id": run_id}
        payload = json.dumps(data, separators=(",", ":"))
        now = time.time()
        with self._connect() as db:
            db.execute("BEGIN IMMEDIATE")
            db.execute(
                """INSERT INTO runs(run_id,state,payload,started,updated)
                   VALUES(?,?,?,?,?)
                   ON CONFLICT(run_id) DO UPDATE SET
                     state=excluded.state,payload=excluded.payload,updated=excluded.updated""",
                (run_id, str(data.get("state", "unknown")), payload, data.get("started"), now),
            )
        return data
