#!/usr/bin/env python3
"""Exercise the real API with disposable fresh and migrated SQLite databases.

Build first: CGO_ENABLED=0 go build -o /tmp/tunetrail-validation ./cmd/api
Run: python3 scripts/validate_multiuser.py --binary /tmp/tunetrail-validation
An optional --example-db is opened read-only and copied before any mutations.
No player or external music service is contacted. Credentials are never printed.
"""
import argparse
import concurrent.futures
import contextlib
import hashlib
import http.cookiejar
import json
import os
from pathlib import Path
import admin_actions as actions
import re
import signal
import socket
import sqlite3
import subprocess
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid

ROOT = Path(__file__).resolve().parents[1]
WEB = "/apis/tunetrail/v1"
LBZ = "/apis/listenbrainz/1"
PASSWORD = "validation-password"
LATEST_SCHEMA_VERSION = max(int(p.name.split("_", 1)[0])
                            for p in (ROOT / "db/migrations_sqlite").glob("[0-9]*_*.sql"))


def snapshot(database):
    """Hash the preserved legacy data without disclosing any credential."""
    with sqlite3.connect(f"{database.resolve().as_uri()}?mode=ro", uri=True) as conn:
        tables = [row[0] for row in conn.execute(
            "SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' AND name!='goose_db_version' ORDER BY name")]
        preserved = {}
        for table in tables:
            # These tables gain fields during migration; hash the legacy columns.
            columns = {"listens": "track_id,listened_at,user_id,client",
                       "users": "id,username,role,password",
                       "api_keys": "id,key,user_id,created_at,label"}.get(table, "*")
            values = sorted(repr(row) for row in conn.execute(f'SELECT {columns} FROM "{table}"'))
            preserved[table] = hashlib.sha256("\n".join(values).encode()).hexdigest()
        return preserved


class Server:
    def __init__(self, binary, directory, *, environment=None, port=None, legacy_env=False):
        self.binary, self.directory = binary, directory
        self.extra_environment = environment or {}
        self.fixed_port = port
        # legacy_env=True verifies that deprecated KOITO_* names still work.
        self.legacy_env = legacy_env
        self.process = None
        self.cookies = http.cookiejar.CookieJar()
        self.admin = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(self.cookies))
        self.public = urllib.request.build_opener()
        # Every credential this server sees is remembered, so stop() can prove
        # none of them reached the log (ISSUE-112, central mechanism for the
        # e2e secret scan).
        self.log_secrets = {}

    def _add_secret(self, label, value):
        value = str(value)
        if len(value) >= 4:
            self.log_secrets[value] = label

    def _collect_body_secrets(self, body):
        if not isinstance(body, dict):
            return
        for key, value in body.items():
            if isinstance(value, dict):
                self._collect_body_secrets(value)
            elif key in ('token', 'password', 'key', 't', 's', 'p', 'u'):
                self._add_secret('credential sent as ' + key, value)

    def start(self):
        self.directory.mkdir(parents=True, exist_ok=True)
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
        port = self.fixed_port or port
        self.origin = f"http://127.0.0.1:{port}"
        self.env = clean_environment()
        settings = dict(TUNETRAIL_WEB_DIR=str(ROOT / "assets"), TUNETRAIL_LANGS_DIR=str(ROOT / "langs"), TUNETRAIL_CONFIG_DIR=str(self.directory), TUNETRAIL_BIND_ADDR="127.0.0.1",
                        TUNETRAIL_LISTEN_PORT=str(port), TUNETRAIL_DEFAULT_USERNAME="default",
                        TUNETRAIL_DEFAULT_PASSWORD=PASSWORD, TUNETRAIL_DISABLE_MUSICBRAINZ="true",
                        TUNETRAIL_DISABLE_DEEZER="true", TUNETRAIL_DISABLE_COVER_ART_ARCHIVE="true",
                        TUNETRAIL_SKIP_IMPORT="true", TUNETRAIL_DISABLE_RATE_LIMIT="true", TUNETRAIL_LOG_LEVEL="warn")
        settings.update(self.extra_environment)
        if self.legacy_env:
            settings = {k.replace("TUNETRAIL_", "KOITO_", 1) if k.startswith("TUNETRAIL_") and k not in ("TUNETRAIL_WEB_DIR", "TUNETRAIL_LANGS_DIR") else k: v for k, v in settings.items()}
        self.env.update(settings)
        self.env.setdefault("TUNETRAIL_CHECK_UPDATES", "false")  # no KOITO_ alias; never contact GitHub
        for prefix in ('TUNETRAIL_', 'KOITO_'):
            password = settings.get(prefix + 'DEFAULT_PASSWORD')
            if password:
                self._add_secret('default password', password)
            params = settings.get(prefix + 'SUBSONIC_PARAMS')
            if params:
                self._add_secret('Subsonic parameters', params)
                for values in urllib.parse.parse_qs(params).values():
                    for value in values:
                        self._add_secret('Subsonic parameter value', value)
        self.log = open(self.directory / "server.log", "ab")
        os.chmod(self.directory / "server.log", 0o600)
        self.process = subprocess.Popen([str(self.binary)], cwd=ROOT, env=self.env,
                                        stdout=self.log, stderr=self.log)
        for _ in range(300):
            if self.process.poll() is not None:
                raise RuntimeError(f"Validation API exited; see {self.directory / 'server.log'}")
            try:
                self.request("GET", WEB + "/health")
                return
            except (AssertionError, OSError):
                time.sleep(0.1)
        raise RuntimeError("Validation API did not become ready")

    def wait_listens(self, path, count):
        """Wait for durable admission to become visible, verifying the exact total."""
        until = time.monotonic() + 30
        while True:
            actual = self.request("GET", path + "/stats")["listen_count"]
            if actual >= count or time.monotonic() >= until:
                assert actual == count, f"expected {count} resolved listens, got {actual}"
                return
            time.sleep(.05)

    def stop(self):
        if self.process and self.process.poll() is None:
            self.process.send_signal(signal.SIGINT)
            try:
                self.process.wait(timeout=10)
            except subprocess.TimeoutExpired:
                self.process.kill()
                self.process.wait()
        if hasattr(self, "log"):
            self.log.close()
        self.check_log_secrets()

    def check_log_secrets(self):
        """Fail if any credential this server saw reached its log (ISSUE-112)."""
        try:
            text = (self.directory / 'server.log').read_text(errors='replace')
        except OSError:
            return
        for secret, label in self.log_secrets.items():
            if secret in text:
                raise AssertionError(f'{label} leaked into the server log (secret length {len(secret)})')

    def request(self, method, path, body=None, *, admin=False, token=None, expected=200, headers=None):
        request_headers = {"Origin": self.origin}
        self._collect_body_secrets(body)
        if body is not None and not isinstance(body, bytes):
            body = json.dumps(body).encode()
            request_headers["Content-Type"] = "application/json"
        if token:
            self._add_secret('API key', token)
            self._add_secret('Authorization header', 'Token ' + token)
            request_headers["Authorization"] = "Token " + token
        for name, value in (headers or {}).items():
            if name.lower() == 'authorization':
                self._add_secret('Authorization header', value)
        request_headers.update(headers or {})
        req = urllib.request.Request(self.origin + path, body, request_headers, method=method)
        try:
            response = (self.admin if admin else self.public).open(req, timeout=30)
        except urllib.error.HTTPError as error:
            response = error
        with response:
            content = response.read()
            # Do not include bodies in failures: an administrative response may contain tokens.
            assert response.status == expected, f"{method} {path}: expected {expected}, got {response.status}"
            if not content:
                return None
            if "json" in response.headers.get("Content-Type", ""):
                return json.loads(content)
            return content

    def admin_username(self):
        # ISSUE-275: a fresh server bootstraps "default"; legacy fixtures keep their own administrator.
        with sqlite3.connect(self.directory / "tunetrail.db") as conn:
            row = conn.execute("SELECT username FROM users WHERE role='admin' LIMIT 1").fetchone()
        return row[0] if row else "default"

    def login(self, username=None, password=PASSWORD, expected=303):
        """Sign in using the HTML preauth cookie and CSRF token."""
        from validate_admin_webui import Forms
        # A validation can sign in again after a server restart with a still-valid cookie.
        for cookie in list(self.cookies):
            if cookie.name == 'tunetrail_session':
                self.cookies.clear(cookie.domain, cookie.path, cookie.name)
        f = Forms(self)
        return f.request('POST', '/admin/login', {'csrf_token': f.token('/login'),
                         'username': username or self.admin_username(), 'password': password}, expected=expected)

    def upload(self, slug, format_name, data):
        """Import through the confirmed administration upload form."""
        import admin_actions
        return admin_actions.upload(self, slug, format_name, data)


def scrobble(timestamp, kind="single"):
    return {"listen_type": kind, "payload": [{"listened_at": timestamp,
            "track_metadata": {"artist_name": "Validation Artist", "release_name": "Validation Album",
                               "track_name": "Shared validation song", "additional_info": {"duration": 180}}}]}


def validate_journey(server):
    """Check local administration and ListenBrainz reads without legacy read routes."""
    with sqlite3.connect(server.directory / "tunetrail.db") as conn:
        assert conn.execute("SELECT MAX(version_id) FROM goose_db_version WHERE is_applied=1").fetchone()[0] == LATEST_SCHEMA_VERSION
    server.login()
    before = server.request("GET", WEB + "/profiles")
    originals = {p["id"]: server.request("GET", WEB + f'/profiles/{p["slug"]}/stats')["listen_count"] for p in before}
    profiles, keys = [], []
    for slug in ["validation-alpha", "validation-beta"]:
        p = actions.create_profile(server, {"display_name": slug, "slug": slug, "icon": "headphones"})
        profiles.append(p)
        k = actions.keys(server, slug)
        assert len(k) == 1 and k[0]["profile_id"] == p["id"]
        keys.append(k[0])
    alpha, beta = [WEB + f'/profiles/{p["slug"]}' for p in profiles]
    second_key = actions.create_key(server, "validation-alpha", "Phone")
    timestamp = int(time.time()) - 3600
    # Identical song and timestamp from different players must produce two rows.
    with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
        list(pool.map(lambda k: server.request("POST", LBZ + "/submit-listens", scrobble(timestamp), token=k["key"]), keys))
    payload = scrobble(timestamp + 10)
    payload["profile_id"] = profiles[1]["id"]
    payload["payload"][0]["profile_id"] = profiles[1]["id"]
    # The upstream listen envelope rejects per-event authority fields before admission.
    server.request("POST", LBZ + "/submit-listens", payload, token=second_key["key"], expected=400)
    del payload["payload"][0]["profile_id"]
    server.request("POST", LBZ + "/submit-listens", payload, token=second_key["key"])
    server.wait_listens(alpha, 2)
    server.wait_listens(beta, 1)
    for prefix, count in [(alpha, 2), (beta, 1)]:
        slug = prefix.rsplit('/', 1)[1]
        history = server.request("GET", LBZ + f"/user/{slug}/listens")["payload"]
        assert len(history["listens"]) == count
        assert server.request("GET", LBZ + f"/user/{slug}/listen-count")["payload"]["count"] == count
        for group in ("artists", "recordings", "releases"):
            ranking = server.request("GET", LBZ + f"/stats/user/{slug}/{group}?range=all_time")["payload"]
            assert len(ranking[group]) == 1
            assert ranking[group][0]["listen_count"] == count
        activity = server.request("GET", LBZ + f"/stats/user/{slug}/listening-activity?range=all_time")["payload"]
        assert sum(day["listen_count"] for day in activity["listening_activity"]) == count
        assert b"Shared validation" in server.request("GET", f"/{slug}/search?q=Shared%20validation")
        assert history["oldest_listen_ts"] == timestamp
        server.request("GET", f"/{slug}/rewind")
    server.request("GET", "/apis/tunetrail/v1/stats", expected=409)
    # Check direct navigation in the selected UI instead of assuming an SPA.
    page = server.request("GET", "/")
    assert b"<!doctype html" in page.lower()
    assert server.request("GET", WEB + "/config")["web_ui"] == "go"
    assert b'data-assets="/web-assets"' in page
    for path in ["/validation-alpha", "/validation-beta/chart/top/artists?period=all_time"]:
        assert b'data-assets="/web-assets"' in server.request("GET", path)
    assert b'data-admin-ui="go"' in server.request("GET", "/admin")
    server.request("GET", "/theme-helper", expected=404)
    assert server.request("GET", alpha + "/stats?period=all_time")["listen_count"] == 2
    assert server.request("GET", beta + "/stats?period=all_time")["listen_count"] == 1
    server.request("POST", LBZ + "/submit-listens", scrobble(0, "playing_now"), token=keys[1]["key"])
    assert server.request("GET", LBZ + "/user/" + beta.rsplit("/", 1)[1] + "/playing-now")["payload"]["count"] == 1
    assert server.request("GET", LBZ + "/user/" + alpha.rsplit("/", 1)[1] + "/playing-now")["payload"]["count"] == 0
    # Ingestion keys never stand in for an administrator's session.
    for path in [f'/admin/profile/{profiles[0]["id"]}/export', f'/admin/profile/{profiles[0]["id"]}/keys/create', '/admin/profile/create']:
        server.request('GET' if path.endswith('/export') else 'POST', path, token=keys[0]['key'], expected=401)
    actions.save_profile(server, 'validation-alpha', {'display_name':'Stolen'}, expected=403,
                         headers={'Origin':'http://external.invalid'})
    metadata = json.dumps(server.request("GET", WEB + "/profiles"))
    assert all(k["key"] not in metadata for k in keys + [second_key])
    exported = server.request("GET", alpha + "/export", admin=True)
    assert len(exported["listens"]) == 2
    # The current archive includes optional profile feedback (ISSUE-310).
    assert exported["version"] == "4"
    for _ in range(2):
        server.upload("validation-beta", "tunetrail", json.dumps(exported).encode())
        assert server.request("GET", beta + "/stats")["listen_count"] == 3
    renamed = actions.save_profile(server, "validation-alpha", {"display_name": "Alpha renamed", "slug": "validation-renamed"})
    assert renamed["id"] == profiles[0]["id"]
    server.request("GET", alpha + "/stats", expected=404)
    alpha = WEB + "/profiles/validation-renamed"
    assert server.request("GET", LBZ + "/validate-token", token=keys[0]["key"])["user_name"] == "validation-renamed"
    actions.revoke_key(server, "validation-renamed", keys[0]["id"])
    server.request("POST", LBZ + "/submit-listens", scrobble(timestamp + 2), token=keys[0]["key"], expected=401)
    assert server.request("GET", alpha + "/stats")["listen_count"] == 2
    server.request("POST", LBZ + "/submit-listens", scrobble(timestamp + 20), token=second_key["key"])
    server.wait_listens(alpha, 3)
    actions.delete_profile(server, "validation-beta", {"display_name": profiles[1]["display_name"], "listen_count": 3})
    server.request("GET", beta + "/stats", expected=404)
    assert server.request("GET", alpha + "/stats")["listen_count"] == 3
    for p in before:
        assert server.request("GET", WEB + f'/profiles/{p["slug"]}/stats')["listen_count"] == originals[p["id"]]
    # Account updates are separate from the public profile's display name and slug.
    actions.save_profile(server, next(p["slug"] for p in before if p["id"]==1), {"slug":"validation-renamed-admin"})
    actions.action(server, "/account", "/admin/account/password", {"current_password":PASSWORD, "password":"validation-new-password", "confirm_password":"validation-new-password"})
    server.login("validation-renamed-admin", "validation-new-password")
    assert server.request("GET", alpha)["display_name"] == "Alpha renamed"
    server.request("POST", LBZ + "/submit-listens", scrobble(0, "playing_now"), token=second_key["key"])
    assert server.request("GET", LBZ + "/user/" + alpha.rsplit("/", 1)[1] + "/playing-now")["payload"]["count"] == 1
    server.stop()
    server.start()
    server.login("validation-renamed-admin", "validation-new-password")
    assert server.request("GET", alpha + "/stats")["listen_count"] == 3
    assert server.request("GET", LBZ + "/validate-token", token=second_key["key"])["valid"] is True
    assert server.request("GET", LBZ + "/user/" + alpha.rsplit("/", 1)[1] + "/playing-now")["payload"]["count"] == 0
    with sqlite3.connect(server.directory / "tunetrail.db") as conn:
        assert conn.execute("PRAGMA integrity_check").fetchall() == [("ok",)]
        assert conn.execute("PRAGMA foreign_key_check").fetchall() == []
        assert conn.execute("SELECT COUNT(*) FROM listens l LEFT JOIN listening_profiles p ON p.id=l.profile_id WHERE p.id IS NULL").fetchone()[0] == 0
        assert conn.execute("SELECT COUNT(*) FROM api_keys k LEFT JOIN listening_profiles p ON p.id=k.profile_id WHERE p.id IS NULL").fetchone()[0] == 0
    print(f"PASS {server.directory.name}: administration → keys → concurrent ingestion → public reads → import/export → revocation/deletion → restart; SQLite integrity OK")


def clean_environment():
    """Copy os.environ without configuration in either prefix (ISSUE-111).

    The Makefile exports .env, so a developer's KOITO_* or TUNETRAIL_* settings
    must never reach a fixture server. TUNETRAIL_LANGS_DIR (catalog location)
    and TUNETRAIL_TEST_* (test control) are not configuration and are kept.
    """
    def is_config(name):
        if name.startswith("KOITO_"):
            return True
        return name.startswith("TUNETRAIL_") and name != "TUNETRAIL_LANGS_DIR" and not name.startswith("TUNETRAIL_TEST_")
    return {k: v for k, v in os.environ.items() if not is_config(k)}


def create_legacy(database, password_hash):
    with sqlite3.connect(database) as conn:
        for migration in ["001_initial_schema.sql", "002_unique_mbid.sql"]:
            text = (ROOT / "db/migrations_sqlite" / migration).read_text().split("-- +goose Down")[0]
            conn.executescript(text)
        conn.executescript("""CREATE TABLE goose_db_version(id INTEGER PRIMARY KEY AUTOINCREMENT, version_id INTEGER NOT NULL, is_applied BOOLEAN NOT NULL, tstamp TIMESTAMP DEFAULT CURRENT_TIMESTAMP);
          INSERT INTO goose_db_version(version_id,is_applied) VALUES (0,1),(1,1),(2,1);
          INSERT INTO artists(id) VALUES(1);
          INSERT INTO artist_aliases VALUES(1,'Legacy artist','validation',1);
          INSERT INTO releases(id) VALUES(1);
          INSERT INTO release_aliases VALUES(1,'Legacy album','validation',1);
          INSERT INTO artist_releases VALUES(1,1,1);
          INSERT INTO tracks(id,release_id,duration) VALUES(1,1,180);
          INSERT INTO track_aliases VALUES(1,'Legacy track','validation',1);
          INSERT INTO artist_tracks VALUES(1,1,1);""")
        conn.execute("INSERT INTO users(id,username,role,password) VALUES(1,'validation-admin','admin',?)", (password_hash,))
        conn.execute("INSERT INTO api_keys(key,user_id,created_at,label) VALUES('legacy-validation-token',1,1700000000,'Legacy player')")
        conn.execute("INSERT INTO listens(track_id,listened_at,user_id,client) VALUES(1,1700000000,1,'legacy-player')")


def run(binary, root, example=None):
    fresh = Server(binary, root / "fresh")
    with contextlib.ExitStack() as stack:
        stack.callback(fresh.stop)
        fresh.start()
        with sqlite3.connect(fresh.directory / "tunetrail.db") as conn:
            password_hash = conn.execute("SELECT password FROM users WHERE role='admin'").fetchone()[0]
        validate_journey(fresh)
        fresh.stop()
        legacy_dir = root / "migrated-v2"
        legacy_dir.mkdir()
        create_legacy(legacy_dir / "koito.db", password_hash)
        legacy_before = snapshot(legacy_dir / "koito.db")
        migrated = Server(binary, legacy_dir)
        stack.callback(migrated.stop)
        migrated.start()
        after = snapshot(legacy_dir / "tunetrail.db")
        assert all(after[table] == digest for table, digest in legacy_before.items())
        assert list(legacy_dir.glob("koito.db.pre-tunetrail-*.bak"))
        assert migrated.request("GET", WEB + "/profiles/default/stats")["listen_count"] == 1
        assert migrated.request("GET", LBZ + "/validate-token", token="legacy-validation-token")["valid"] is True
        validate_journey(migrated)
        migrated.stop()
        if example:
            original = snapshot(example)
            sample_dir = root / "example-copy"
            sample_dir.mkdir()
            sample_db = sample_dir / "koito.db"
            with sqlite3.connect(f"{example.resolve().as_uri()}?mode=ro", uri=True) as source, sqlite3.connect(sample_db) as target:
                source.backup(target)
            sample = Server(binary, sample_dir)
            stack.callback(sample.stop)
            sample.start()
            current = snapshot(sample_dir / "tunetrail.db")
            assert all(current[table] == digest for table, digest in original.items())
            with sqlite3.connect(sample_dir / "tunetrail.db") as conn:
                assert conn.execute("PRAGMA integrity_check").fetchone()[0] == "ok"
                assert not conn.execute("PRAGMA foreign_key_check").fetchall()
            sample.stop()
            # Select the copied administrator before resetting, then log in as that same account.
            with sqlite3.connect(sample_dir / "tunetrail.db") as conn:
                username = conn.execute("SELECT username FROM users WHERE role='admin' LIMIT 1").fetchone()[0]
            # Only the disposable copy gets a temporary known password for the journey.
            reset_env = {**sample.env, "TUNETRAIL_LOG_LEVEL": "info"}
            reset = subprocess.run([str(binary), "reset-password", username], cwd=ROOT, env=reset_env,
                                   capture_output=True, text=True, check=True)
            password = re.search(r"New password: ([A-Za-z0-9]+)", reset.stdout)
            assert password, "No temporary password returned for example copy"
            sample.start()
            sample.login(username, password.group(1))
            # Normalize only the copied admin credentials so the same journey is reusable.
            actions.save_profile(sample, next(p["slug"] for p in sample.request("GET",WEB+"/profiles") if p["id"]==1), {"slug":"validation-admin"})
            actions.action(sample, "/account", "/admin/account/password", {"current_password":password.group(1), "password":PASSWORD, "confirm_password":PASSWORD})
            validate_journey(sample)
            sample.stop()
            assert snapshot(example) == original, "Example source changed during validation"
            print("PASS example source: profiles, listens, passwords, tokens and catalog preserved (read-only source)")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", required=True, type=Path)
    parser.add_argument("--example-db", type=Path)
    parser.add_argument("--work-dir", type=Path, help="Create a new directory and retain disposable databases/logs for inspection")
    args = parser.parse_args()
    binary = args.binary.resolve()
    assert binary.is_file(), "Build the API binary first"
    if args.work_dir:
        root = args.work_dir.resolve()
        root.mkdir(parents=True, exist_ok=False)
        os.chmod(root, 0o700)
        run(binary, root, args.example_db)
    else:
        with tempfile.TemporaryDirectory(prefix="koito-multiuser-") as directory:
            run(binary, Path(directory), args.example_db)


if __name__ == "__main__":
    main()
