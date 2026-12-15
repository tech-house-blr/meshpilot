"""Sign-in throttle that survives restarts.

Failed attempts are stored (SQLite, next to the session store) per client key. After MAX_FAILS failures within
WINDOW seconds that client is refused until the oldest of them ages out. The key is the real client address
(see app.client_ip), so one person guessing passwords cannot lock everyone else out.
"""
import os, sqlite3, threading, time

MAX_FAILS = 5
WINDOW = 300


class LoginThrottle:
    def __init__(self, path, max_fails=MAX_FAILS, window=WINDOW):
        self.path, self.max, self.window = path, max_fails, window
        self._lock = threading.Lock()
        os.close(os.open(path, os.O_RDWR | os.O_CREAT, 0o600))
        with self._db() as db:
            db.execute("CREATE TABLE IF NOT EXISTS fails (key TEXT NOT NULL, ts REAL NOT NULL)")
            db.execute("CREATE INDEX IF NOT EXISTS fails_key ON fails (key, ts)")

    def _db(self):
        return sqlite3.connect(self.path, timeout=10)

    def retry_after(self, key, now=None):
        """Seconds until this client may try again, or 0 when it may try now."""
        now = time.time() if now is None else now
        with self._lock, self._db() as db:
            db.execute("DELETE FROM fails WHERE ts < ?", (now - self.window,))
            rows = [r[0] for r in db.execute("SELECT ts FROM fails WHERE key = ? ORDER BY ts DESC LIMIT ?", (key, self.max))]
        if len(rows) < self.max:
            return 0
        return max(0, int(rows[-1] + self.window - now) + 1)

    def fail(self, key, now=None):
        with self._lock, self._db() as db:
            db.execute("INSERT INTO fails VALUES (?, ?)", (key, time.time() if now is None else now))

    def reset(self, key):
        with self._lock, self._db() as db:
            db.execute("DELETE FROM fails WHERE key = ?", (key,))

    def clear(self):
        with self._lock, self._db() as db:
            db.execute("DELETE FROM fails")
