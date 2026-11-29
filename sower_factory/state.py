"""Durable single-dispatcher state store."""
import fcntl, json, os, sqlite3
from contextlib import contextmanager
from pathlib import Path

class Store:
    def __init__(self, db_path):
        self.path = Path(db_path).expanduser().resolve()
        self.path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
        os.chmod(self.path.parent, 0o700)
        self.db = sqlite3.connect(self.path, isolation_level=None)
        os.chmod(self.path, 0o600) if self.path.exists() else None
        self.db.execute("PRAGMA synchronous=FULL")
        self.db.execute("PRAGMA journal_mode=WAL")
        self.db.execute("CREATE TABLE IF NOT EXISTS runs (issue_key TEXT PRIMARY KEY, run_id TEXT UNIQUE NOT NULL, payload TEXT NOT NULL)")
        self.db.execute("CREATE TABLE IF NOT EXISTS consumed (run_id TEXT NOT NULL, comment_id TEXT NOT NULL, UNIQUE(run_id,comment_id))")
        os.chmod(self.path, 0o600)
    def get(self, issue_key):
        row=self.db.execute("SELECT payload FROM runs WHERE issue_key=?",(issue_key,)).fetchone()
        return json.loads(row[0]) if row else None
    def all(self): return [json.loads(r[0]) for r in self.db.execute("SELECT payload FROM runs ORDER BY issue_key")]
    def claim(self, issue_key, approval_id, payload):
        item=dict(payload); item.setdefault("run_id", __import__('uuid').uuid4().hex); item["issue_key"]=issue_key
        try:
            self.db.execute("INSERT INTO runs VALUES (?,?,?)",(issue_key,item["run_id"],json.dumps(item)))
        except sqlite3.IntegrityError: return None
        return item
    def save(self, run_dict):
        self.db.execute("UPDATE runs SET payload=? WHERE issue_key=?",(json.dumps(run_dict),run_dict["issue_key"]))
    def consume(self, run_id, comment_id):
        try: self.db.execute("INSERT INTO consumed VALUES (?,?)",(run_id,str(comment_id))); return True
        except sqlite3.IntegrityError: return False
    @contextmanager
    def lock(self):
        fd=os.open(self.path.parent / "dispatcher.lock",os.O_CREAT|os.O_RDWR,0o600)
        try:
            try: fcntl.flock(fd,fcntl.LOCK_EX|fcntl.LOCK_NB)
            except BlockingIOError as e: raise RuntimeError("duplicate dispatcher") from e
            yield
        finally: os.close(fd)
    def close(self): self.db.close()
