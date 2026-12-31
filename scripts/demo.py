#!/usr/bin/env python3
"""Disposable demo server for visual review (ISSUE-363): `make demo` / `make demo.stop`.

Everything lives in one temporary folder: a fresh SQLite database filled with invented
profiles, artists, albums, tracks and listens, generated covers, and a server bound to
127.0.0.1. It never reads .env, .local/tunetrail or the real conf.toml, and every external
source (MusicBrainz, Deezer, Cover Art Archive, enrichment, backfill, news) is switched off.
"""

import argparse
import json
import os
import random
import shutil
import signal
import socket
import sqlite3
import subprocess
import sys
import tempfile
import time
import urllib.request
import uuid
from contextlib import closing
from pathlib import Path

from roadmap05_fixture import FIXTURE_PASSWORD_HASH, ROOT, apply_migrations
from validate_multiuser import WEB, clean_environment

# Fixed, documented demo credentials; the bcrypt hash in the fixture matches this password.
USERNAME = "ana"  # same as the first profile slug, so the account page shows no name/address mismatch
PASSWORD = "validation-password"
DEFAULT_PORT = 14180  # Never 4110 (the real server) nor 14111 (ui-preview).
MARKER = ".tunetrail-demo"  # stop only deletes folders carrying this marker.
NAMESPACE = uuid.UUID("36300000-0000-4000-8000-000000000363")

ARTISTS = ["Lua de Cobre", "Os Vagalumes Tristes", "Marta Quasar", "Rio Sem Mapa", "Neon Jabuticaba",
           "Quarteto Ferrugem", "Aurora Paralela", "Dona Tempestade", "Bruno Meridiano", "Coral das Marés",
           "Fábrica de Nuvens", "Estação Coruja", "Violeta Sintética", "Trio Pedra Mole"]
WORDS = ["Janela", "Maré", "Cobre", "Farol", "Verão", "Atlas", "Cinza", "Orvalho", "Neblina", "Pêndulo",
         "Horizonte", "Vidro", "Sereno", "Brasa", "Carrossel", "Meridiano", "Algodão", "Faísca", "Aquário", "Tempo"]
SUFFIXES = ["da Tarde", "de Papel", "sem Fim", "Azul", "no Escuro", "em Câmera Lenta", "Parte II", "(ao vivo)", "de Novo", "Elétrico"]
PROFILES = [  # slug, display name, avatar color, share of the listens
    ("ana", "Ana Demo", "#3b82f6", 0.60), ("bruno", "Bruno Demo", "#f59e0b", 0.30), ("carla", "Carla Demo", "#10b981", 0.10)]
DAY = 86400


def demo_dir():
    """The single fixed location, so `stop` finds it without extra state."""
    return Path(tempfile.gettempdir()) / "tunetrail-demo"


def cover_id(kind, number):
    """Deterministic fictional cover id for an artist or release."""
    return str(uuid.uuid5(NAMESPACE, f"{kind}-{number}"))


def seed(conn, now=None, total=2000):
    """Fill a new database with invented data; returns the cover ids to generate and the counts."""
    now = int(now or time.time())
    rng = random.Random(363)
    apply_migrations(conn)
    conn.execute("INSERT INTO users(id,username,role,password) VALUES(1,?,'admin',?)", (USERNAME, FIXTURE_PASSWORD_HASH.encode("ascii")))
    covers = []
    for index, (slug, name, color, _) in enumerate(PROFILES, start=1):
        if index > 1:  # only the demo account can sign in; the others are plain public profiles
            conn.execute("INSERT INTO users(id,username,role,password,status) VALUES(?,?,'user',X'','pending')", (index, slug))
        conn.execute("INSERT INTO listening_profiles(id,user_id,slug,display_name,avatar_color,created_at) VALUES(?,?,?,?,?,?)",
                     (index, index, slug, name, color, now - 400 * DAY))
    track_id = release_id = 0
    tracks = []  # (track id, weight) so some tracks dominate the charts
    for artist_id, artist in enumerate(ARTISTS, start=1):
        image = cover_id("artist", artist_id) if artist_id % 5 else None  # every 5th artist keeps the placeholder
        covers += [image] if image else []
        conn.execute("INSERT INTO artists(id,image) VALUES(?,?)", (artist_id, image))
        conn.execute("INSERT INTO artist_aliases VALUES(?,?,'demo',1)", (artist_id, artist))
        for _ in range(rng.randint(1, 2)):
            release_id += 1
            image = cover_id("release", release_id) if release_id % 6 else None
            covers += [image] if image else []
            conn.execute("INSERT INTO releases(id,image) VALUES(?,?)", (release_id, image))
            conn.execute("INSERT INTO release_aliases VALUES(?,?,'demo',1)", (release_id, f"{rng.choice(WORDS)} {rng.choice(WORDS)}"))
            conn.execute("INSERT INTO artist_releases VALUES(?,?,1)", (artist_id, release_id))
            for _ in range(rng.randint(5, 9)):
                track_id += 1
                conn.execute("INSERT INTO tracks(id,release_id,duration) VALUES(?,?,?)", (track_id, release_id, rng.randint(120, 320)))
                conn.execute("INSERT INTO track_aliases VALUES(?,?,'demo',1)", (track_id, f"{rng.choice(WORDS)} {rng.choice(SUFFIXES)} {track_id}"))
                conn.execute("INSERT INTO artist_tracks VALUES(?,?,1)", (artist_id, track_id))
                tracks.append((track_id, 1 / (1 + rng.random() * 8)))
    ids, weights = zip(*tracks)
    for index, (_, _, _, share) in enumerate(PROFILES, start=1):
        count = int(total * share)
        # Every profile listens across ~13 months, denser in the last weeks, so Home and charts have shape.
        moments = sorted(now - int(DAY * 400 * rng.random() ** 2.2) - rng.randint(0, 600) for _ in range(count))
        conn.executemany("INSERT INTO listens(profile_id,track_id,listened_at,client) VALUES(?,?,?,'demo')",
                         ((index, track, moment) for track, moment in zip(rng.choices(ids, weights, k=count), moments)))
        conn.execute("INSERT INTO api_keys(key,profile_id,created_at,label) VALUES(?,?,?,'demo')", (f"demo-{PROFILES[index - 1][0]}-key", index, now))
    conn.commit()
    counts = dict(conn.execute("SELECT p.slug,count(l.track_id) FROM listening_profiles p LEFT JOIN listens l ON l.profile_id=p.id GROUP BY p.id"))
    return covers, counts


def build(root, now=None):
    """Create the folder layout, database and covers inside a new, marked directory."""
    root.mkdir(mode=0o700)
    (root / MARKER).write_text("disposable TuneTrail demo data; `make demo.stop` deletes this folder\n")
    with closing(sqlite3.connect(root / "tunetrail.db")) as conn:
        covers, counts = seed(conn, now)
    if covers:
        env = {**os.environ, "CGO_ENABLED": "0"}
        subprocess.run(["go", "run", "./cmd/demo-covers", str(root / "image_cache"), *covers], cwd=ROOT, env=env, check=True)
    return counts


def free_port(preferred):
    """The preferred port when free, otherwise any free loopback port (never an occupied one)."""
    for candidate in (preferred, 0):
        with socket.socket() as sock:
            # SO_REUSEADDR: a port just released by a stopped demo is still in TIME_WAIT, not in use.
            sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            try:
                sock.bind(("127.0.0.1", candidate))
            except OSError:
                continue
            return sock.getsockname()[1]
    raise RuntimeError("no free loopback port")


def alive(pid):
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    return True


def read_state(root):
    try:
        return json.loads((root / "demo.json").read_text())
    except (OSError, ValueError):
        return None


def report(state):
    """The lines an operator needs: address, login, profile and theme switching."""
    print(f"Demo TuneTrail: {state['origin']}/{state['profile']}  (fictional data; nothing external is contacted)")
    print(f"  Admin login : {state['origin']}/admin  user '{USERNAME}' / password '{PASSWORD}'")
    print(f"  Profiles    : {', '.join(slug for slug, *_ in PROFILES)} - click the avatar (top left) to choose; /<slug> opens one directly")
    print("  Theme       : 'Theme and language' button (palette icon) in the navigation bar")
    print(f"  Log         : {state['root']}/server.log")
    print("  Stop + wipe : make demo.stop")


def start(args):
    root = demo_dir()
    state = read_state(root)
    if state and alive(state["pid"]):
        print("The demo is already running.")
        return report(state)
    if root.exists():
        stop(quiet=True)  # leftovers of a demo that died: wipe before building a new one
    binary = Path(args.binary).resolve(strict=True)
    port = free_port(args.port)
    counts = build(root)
    env = clean_environment()  # drops every TUNETRAIL_/KOITO_ variable the developer's .env exported
    env.update(TUNETRAIL_WEB_DIR=str(ROOT / "assets"), TUNETRAIL_LANGS_DIR=str(ROOT / "langs"), TUNETRAIL_CONFIG_DIR=str(root),
               TUNETRAIL_BIND_ADDR="127.0.0.1", TUNETRAIL_LISTEN_PORT=str(port), TUNETRAIL_FORCE_TZ="America/Sao_Paulo",
               TUNETRAIL_LOG_LEVEL="warn",
               # No outbound traffic: sources, enrichment, startup backfill, news and imports stay off.
               TUNETRAIL_DISABLE_MUSICBRAINZ="true", TUNETRAIL_DISABLE_DEEZER="true", TUNETRAIL_DISABLE_COVER_ART_ARCHIVE="true",
               TUNETRAIL_ENRICHMENT_ENABLED="false", TUNETRAIL_ENRICHMENT_HISTORY_ENABLED="false",
               TUNETRAIL_BACKFILL_MEDIA_ON_STARTUP="false", TUNETRAIL_SHOW_NEWS="false", TUNETRAIL_CHECK_UPDATES="false", TUNETRAIL_SKIP_IMPORT="true",
               TUNETRAIL_DISABLE_RATE_LIMIT="true")
    with open(root / "server.log", "ab") as log:
        os.chmod(root / "server.log", 0o600)
        process = subprocess.Popen([str(binary)], cwd=root, env=env, stdout=log, stderr=log, start_new_session=True)
    origin = f"http://127.0.0.1:{port}"
    state = {"pid": process.pid, "port": port, "origin": origin, "root": str(root), "profile": PROFILES[0][0], "counts": counts}
    (root / "demo.json").write_text(json.dumps(state))
    for _ in range(300):
        if process.poll() is not None:
            tail = (root / "server.log").read_text()[-800:]
            stop(quiet=True)
            sys.exit(f"The demo server exited at startup:\n{tail}")
        try:
            urllib.request.urlopen(origin + WEB + "/health", timeout=1).read()
            break
        except OSError:
            time.sleep(0.1)
    else:
        stop(quiet=True)
        sys.exit("The demo server did not become ready")
    report(state)


def stop(quiet=False):
    """Terminate the demo server (if any) and delete its folder, only when it carries the marker."""
    root = demo_dir()
    if not root.exists():
        return None if quiet else print("No demo to stop.")
    if not (root / MARKER).is_file() or root.is_symlink():
        sys.exit(f"Refusing to delete {root}: it is not a TuneTrail demo folder.")
    state = read_state(root)
    if state and alive(state["pid"]):
        os.kill(state["pid"], signal.SIGTERM)
        for _ in range(100):
            if not alive(state["pid"]):
                break
            time.sleep(0.1)
        else:
            os.kill(state["pid"], signal.SIGKILL)
    shutil.rmtree(root)
    if not quiet:
        print("Demo stopped and its temporary data deleted.")


def status():
    state = read_state(demo_dir())
    if state and alive(state["pid"]):
        return report(state)
    print("The demo is not running.")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)
    begin = sub.add_parser("start", help="build the fictional data and start the server in the background")
    begin.add_argument("--binary", required=True, type=Path)
    begin.add_argument("--port", type=int, default=int(os.environ.get("DEMO_PORT") or DEFAULT_PORT))
    sub.add_parser("stop", help="stop the server and delete the temporary folder")
    sub.add_parser("status", help="show the address and login of a running demo")
    args = parser.parse_args()
    {"start": lambda: start(args), "stop": stop, "status": status}[args.command]()


if __name__ == "__main__":
    main()
