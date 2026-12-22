"""Agent enrolment and device identity.

The server has an identity key (Ed25519, server_identity.key, mode 0600). An agent joins with a one-time
enrolment code that an admin creates: the agent makes its own key pair, sends only the public half, and
gets back its device ID and the server's public key to pin. Codes are stored hashed, expire after
CODE_TTL seconds and work once. A device can be revoked at any moment. A revoked entry stays listed until an admin removes it.
"""
import base64, hashlib, json, os, re, secrets, sqlite3, tempfile, threading, time

from cryptography.hazmat.primitives import serialization
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey

CODE_TTL = 10 * 60
GRANT_TTL = 60
GRANT_DOMAIN = b"meshpilot-grant-v1\n"   # must match agent/grant.go
MAX_OPEN_CODES = 5
ALPHABET = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"      # no 0/O/1/I
_NAME = re.compile(r"[^\w .@:/-]")


def _h(s):
    return hashlib.sha256(s.encode()).hexdigest()


def fingerprint(raw_pub):
    """Short human-checkable fingerprint of a public key (raw bytes)."""
    d = hashlib.sha256(raw_pub).hexdigest()[:16]
    return ":".join(d[i:i + 4] for i in range(0, 16, 4))


class ServerIdentity:
    """The server's long-lived signing key. The public half is handed to agents at enrolment."""
    def __init__(self, path):
        self.path = path
        if os.path.exists(path):
            self._key = serialization.load_pem_private_key(open(path, "rb").read(), None)
        else:
            self._key = Ed25519PrivateKey.generate()
            pem = self._key.private_bytes(serialization.Encoding.PEM, serialization.PrivateFormat.PKCS8,
                                          serialization.NoEncryption())
            fd, tmp = tempfile.mkstemp(dir=os.path.dirname(os.path.abspath(path)))
            with os.fdopen(fd, "wb") as f:
                f.write(pem)
            os.chmod(tmp, 0o600)
            os.replace(tmp, path)

    @property
    def public_raw(self):
        return self._key.public_key().public_bytes(serialization.Encoding.Raw, serialization.PublicFormat.Raw)

    @property
    def public_b64(self):
        return base64.b64encode(self.public_raw).decode()

    @property
    def fingerprint(self):
        return fingerprint(self.public_raw)

    def sign(self, data):
        return self._key.sign(data)

    def grant(self, device_id, subject, ttl=GRANT_TTL, now=None, aud="screen"):
        """A short-lived, single-use permission for `subject` to use `device_id`: open its screen (aud "screen"),
        ask its version ("info") or make it update to the latest signed release ("update").
        Format MPG1.<payload>.<signature>, checked by the agent against the server key it pinned."""
        now = int(time.time() if now is None else now)
        payload = json.dumps({"v": 1, "dev": device_id, "sub": subject, "aud": aud, "jti": secrets.token_hex(12),
                              "iat": now, "exp": now + int(ttl)}, separators=(",", ":")).encode()
        b = lambda x: base64.urlsafe_b64encode(x).rstrip(b"=").decode()
        return "MPG1." + b(payload) + "." + b(self.sign(GRANT_DOMAIN + payload))


class DeviceStore:
    def __init__(self, path):
        self.path = path
        self._lock = threading.Lock()
        os.close(os.open(path, os.O_RDWR | os.O_CREAT, 0o600))
        with self._db() as db:
            db.execute("CREATE TABLE IF NOT EXISTS codes (hash TEXT PRIMARY KEY, created REAL NOT NULL, expires REAL NOT NULL, used INTEGER NOT NULL DEFAULT 0)")
            db.execute("CREATE TABLE IF NOT EXISTS devices (id TEXT PRIMARY KEY, name TEXT NOT NULL, os TEXT NOT NULL, pubkey TEXT NOT NULL UNIQUE, "
                       "addr TEXT NOT NULL, enrolled REAL NOT NULL, enrolled_from TEXT, last_seen REAL, revoked REAL)")

    def _db(self):
        return sqlite3.connect(self.path, timeout=10)

    # ---- codes ----
    def create_code(self, now=None):
        """Returns the code once. Only its hash is kept. None when too many unused codes are already open."""
        now = time.time() if now is None else now
        with self._lock, self._db() as db:
            db.execute("DELETE FROM codes WHERE expires < ? OR used = 1", (now - 3600,))
            open_codes = db.execute("SELECT COUNT(*) FROM codes WHERE used = 0 AND expires > ?", (now,)).fetchone()[0]
            if open_codes >= MAX_OPEN_CODES:
                return None
            raw = "".join(secrets.choice(ALPHABET) for _ in range(12))
            code = "-".join(raw[i:i + 4] for i in range(0, 12, 4))
            db.execute("INSERT INTO codes VALUES (?, ?, ?, 0)", (_h(raw), now, now + CODE_TTL))
        return code

    def redeem(self, code, pubkey_b64, name, os_name, addr, ip=None, now=None):
        """Turn a valid code into a device. Returns the device dict, or None when the code or key is not acceptable."""
        now = time.time() if now is None else now
        raw = re.sub(r"[^A-Z0-9]", "", (code or "").upper())
        try:
            pub = base64.b64decode(pubkey_b64 or "", validate=True)
        except ValueError:
            return None
        if len(raw) != 12 or len(pub) != 32:
            return None
        name = _NAME.sub("", str(name or "")).strip()[:64] or "agent"
        os_name = _NAME.sub("", str(os_name or "unknown")).strip()[:32] or "unknown"
        addr = _NAME.sub("", str(addr or "")).strip()[:80]
        with self._lock, self._db() as db:
            cur = db.execute("UPDATE codes SET used = 1 WHERE hash = ? AND used = 0 AND expires > ?", (_h(raw), now))
            if cur.rowcount != 1:
                return None
            did = "dev_" + secrets.token_hex(6)
            try:
                db.execute("INSERT INTO devices VALUES (?, ?, ?, ?, ?, ?, ?, NULL, NULL)",
                           (did, name, os_name, pubkey_b64, addr, now, ip))
            except sqlite3.IntegrityError:
                return None     # the same key cannot enrol twice; the spent code is not given back
        return self.get(did)

    # ---- devices ----
    @staticmethod
    def _row(r):
        pub = base64.b64decode(r[3])
        return {"id": r[0], "name": r[1], "os": r[2], "pubkey": r[3], "fingerprint": fingerprint(pub), "addr": r[4],
                "enrolled": r[5], "enrolled_from": r[6], "last_seen": r[7], "revoked": r[8], "active": r[8] is None}

    def get(self, did):
        with self._db() as db:
            r = db.execute("SELECT * FROM devices WHERE id = ?", (str(did),)).fetchone()
        return self._row(r) if r else None

    def listing(self):
        with self._db() as db:
            rows = db.execute("SELECT * FROM devices ORDER BY enrolled DESC").fetchall()
        return [self._row(r) for r in rows]

    def revoke(self, did, now=None):
        with self._lock, self._db() as db:
            cur = db.execute("UPDATE devices SET revoked = ? WHERE id = ? AND revoked IS NULL", (time.time() if now is None else now, str(did)))
            return cur.rowcount == 1

    def remove(self, did):
        """Delete a revoked device's entry. An active one is never deleted: revoke it first."""
        with self._lock, self._db() as db:
            cur = db.execute("DELETE FROM devices WHERE id = ? AND revoked IS NOT NULL", (str(did),))
            return cur.rowcount == 1

    def is_active(self, did):
        d = self.get(did)
        return bool(d and d["active"])

    def touch(self, did, now=None):
        with self._lock, self._db() as db:
            db.execute("UPDATE devices SET last_seen = ? WHERE id = ?", (time.time() if now is None else now, str(did)))
