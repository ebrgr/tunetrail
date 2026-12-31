#!/usr/bin/env python3
"""Time every page and JSON read of the server on a large generated history (#30).

The script builds the binary and starts it on loopback with a disposable data directory. Every
external source is off except MusicBrainz, which points at a stand-in inside this script: the
enrichment queue only exists while one source is configured. Nothing leaves the machine and neither
.env nor .local/tunetrail is read.

history  The server creates the database with its own migrations and admits a few listens through
         the ListenBrainz API. It is then stopped and the rows it wrote are copied, with other
         names and times, straight into that database: by default 45,000 listens in two profiles,
         12,000 distinct tracks and one pending enrichment job per listen. The API admits only
         about 32 listens per second, which would take 23 minutes. Both profiles also get stored
         feedback (--feedback): the first one loves and dislikes recordings by MBID and by MSID, the
         second one by MBID only, because the two kinds of identifier are looked up differently (#67).
routes   The JSON reads come from the registrations in engine/routes.go. The documents sit behind
         one wildcard, so they are found by following the links of the pages as the administrator,
         who is shown every link a visitor is, starting from the route words of the page
         allowlists. Every route word and every registration must end up requested or excluded
         with a reason; otherwise the run fails, so a new route is not skipped in silence.
timing   A fresh process per identity. Each address is requested once (cold) and then --repeat
         times with the other addresses in between; the repeated figure is the median. The visitor
         requests everything. The administrator requests what the visitor was not served, the JSON
         reads with the API key, and one address of every other page. Only GET requests are sent,
         and signing in is the only form post.

The run fails when a route is over the budget of its page type (BUDGETS), was not measured, is not
covered, or when a page links to an address that answers an error. Requests over budget are
replayed with trace logging for statement timings and query plans.

Usage: python3 scripts/scale_audit.py [--output report.json] [--markdown routes.md] [--keep DIR]
Not part of `make check`: a run takes a few minutes and needs a quiet machine.
"""
import argparse
import hashlib
import html
import http.cookiejar
import itertools
import json
import os
import random
import re
import shutil
import sqlite3
import statistics
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid
from collections import deque
from contextlib import closing
from pathlib import Path

import idle_cpu
import validate_multiuser as validation
from roadmap05_fixture import register_functions

ROOT = validation.ROOT
DAY = 86400
PROFILES = ("ana", "bruno")  # the first one is the administrator the server creates
PLAYERS = ("Player A", "Player B", "Player C")
MSID_NAMESPACE = uuid.UUID("99cd567d-43e0-59da-81df-dfc0f6da557e")  # MSIDNamespaceV1 in internal/listenbrainz/msid.go
GENRES, COUNTRIES = [f"genre {number}" for number in range(60)], ["BR", "US", "GB", "JP", "FR", "AR", "PT", "DE"]
# The tables whose generated rows must leave empty the same columns as the rows the server wrote.
COPIED = ("listens", "ingest_events", "artists", "artist_aliases", "releases", "release_aliases", "artist_releases",
          "tracks", "track_aliases", "artist_tracks", "recordings", "occurrences")

# Budgets in milliseconds per page type: (first request of a fresh process, median of the repeated ones).
# A page a person navigates to must answer within one second to keep the flow of thought, which is
# also the target #6 set for the all-time Home, and a repeated visit must feel immediate now that the
# aggregates are cached (#56). Players and displays poll the JSON reads, so those get half the time.
# A download of the whole history and the drawing of a card are asked for once, on purpose.
BUDGETS = {"page": (1000, 300), "json": (500, 150), "download": (5000, 5000)}
TYPES = {"directory": "page", "home": "page", "ranking": "page", "history": "page", "item": "page", "search": "page",
         "rewind": "page", "awards": "page", "account": "page", "administration": "page", "management": "page",
         "json": "json", "export": "download", "card": "download"}

# Query values that select a different view; every other value only picks a row and is not followed twice.
VIEWS = ("period", "view", "order", "group_by", "section", "tab", "range")
# Query names the links carry along without changing what is read.
CARRIED = ("tz", "return", "next", "history_return")
# What is never requested, with the reason. Patterns are matched against the whole path.
EXCLUDED = (
    (r".*/events$", "event stream: it stays open until the server ends it"),
    (r"/(web-assets|public|preview-assets)(/.*)?$|/favicon\.(svg|ico)$|/apple-touch-icon\.png$", "static file: no database read"),
    (r"/image/.*", "image file: the generated catalog has no images"),
    (r"/apis/tunetrail/v1/health$", "readiness probe: no database read"),
    (r"/apis/tunetrail/v1/export$", "answers only while the server has a single profile; the export of each profile is requested"),
    (r"/apis/tunetrail/v1/display/cover$", "answers only while a listen is playing"),
)
# Registrations whose pattern is not a literal, and words of the allowlists that are not a page.
UNREAD = {'path+"*"': "static files under /public"}
NOT_PAGES = {"apis": "reserved name", "image": "reserved name", "assets": "reserved name", "public": "reserved name",
             "web-assets": "reserved name", "preview-assets": "reserved name", "theme-helper": "reserved name",
             "chart": "reserved name; the rankings are under chart/top", "events": "event stream"}
# Reads no page links to: the search has a form, and the fragments are asked by the page script.
SEARCHES = ("Scale Song 1", "Scale Artist 2")
FRAGMENTS = ("/{slug}/search?partial=1&q=Scale+Song+1", "/{slug}?partial=playing")
# Query strings of the JSON reads that need one. The key is the end of the registered pattern.
QUERIES = {
    "/display": ("?user={slug}",),
    "/get-feedback": ("", "?metadata=true", "?metadata=true&count=1000"),
    "/get-feedback-for-recordings": ("?recording_msids=11111111-1111-4111-8111-111111111111",),
    "/stats/user/{user}/artists": ("?range=all_time", "?range=week"),
    "/stats/user/{user}/recordings": ("?range=all_time", "?range=week"),
    "/stats/user/{user}/releases": ("?range=all_time", "?range=week"),
    "/stats/user/{user}/listening-activity": ("?range=all_time", "?range=week"),
    "/stats/user/{user}/artist-evolution-activity": ("?range=all_time",),
    "/stats/user/{user}/daily-activity": ("?range=all_time",),
    "/stats/user/{user}/genre-activity": ("?range=all_time",),
    "/user/{user}/listens": ("?count=100",),
    "/search/users": ("?search_term=an",),
}


# --- history ----------------------------------------------------------------------------------

def storable(conn, table):
    """The columns a row can be written with: generated columns are left out."""
    return [row[1] for row in conn.execute(f"PRAGMA table_xinfo({table})") if row[6] == 0]


def written(conn, table, where="1=1"):
    """One row the server wrote, as the model for the generated ones."""
    names = storable(conn, table)
    row = conn.execute(f"SELECT {','.join(names)} FROM {table} WHERE {where} LIMIT 1").fetchone()
    if row is None:
        raise RuntimeError(f"the server left no row in {table} where {where}: nothing to copy from")
    return dict(zip(names, row))


def write(conn, table, rows):
    rows = iter(rows)
    first = next(rows, None)
    if first is not None:
        names = list(first)
        conn.executemany(f"INSERT INTO {table}({','.join(names)}) VALUES({','.join('?' * len(names))})",
                         (tuple(row[name] for name in names) for row in itertools.chain([first], rows)))


def empty_columns(conn, table):
    """Every combination of empty columns found in a table, each as the tuple of its filled columns."""
    names = storable(conn, table)
    flags = ",".join(f"{name} IS NULL" for name in names)
    return {tuple(name for name, empty in zip(names, row) if not empty) for row in conn.execute(f"SELECT DISTINCT {flags} FROM {table}")}


def seed_listen(moment, number, player):
    """One fictional listen in the ListenBrainz format, sent through the API before generating."""
    return {"listened_at": moment, "track_metadata": {
        "artist_name": f"Seed Artist {number % 2}", "release_name": f"Seed Album {number}", "track_name": f"Seed Song {number}",
        "additional_info": {"duration": 180, "media_player": player}}}


def identifier(rng):
    return str(uuid.UUID(int=rng.getrandbits(128), version=4))


def recording_msid(title, artist, release, duration):
    """The recording MSID the server derives for a listen without a track number: the lowercase tuple
    of internal/listenbrainz/msid.go. Only for the ASCII names of the generated catalog."""
    values = [title.strip().lower(), artist.strip().lower(), release and release.strip().lower(), None, duration]
    return str(uuid.uuid5(MSID_NAMESPACE, json.dumps(values, separators=(",", ":"))))


def store_feedback(conn, owners, entries, msids, now, rng):
    """Give every other generated recording an MBID and store up to `entries` preferences per profile
    for what it heard: one in eight a dislike, one in ten of a recording nobody heard. The first
    profile names a recording without an MBID by its MSID; the last one stores MBIDs only."""
    recording = dict(conn.execute("SELECT id,recording_id FROM occurrences"))
    mbids = {track: identifier(rng) for track in sorted(msids)[::2]}
    conn.executemany("UPDATE recordings SET musicbrainz_id=?,mbid_source='validated' WHERE id=?", ((mbid, recording[track]) for track, mbid in mbids.items()))
    for owner in owners:
        heard = sorted(track for track, in conn.execute("SELECT DISTINCT track_id FROM listens WHERE profile_id=?", (owner,))
                       if track in mbids or track in msids and owner == owners[0])
        rows = []
        for number, track in enumerate(rng.sample(heard, min(entries, len(heard)))):
            mbid = identifier(rng) if number % 10 == 9 else mbids.get(track, "")
            rows.append((owner, mbid, "" if mbid else msids[track], -1 if number % 8 == 7 else 1, now - rng.randrange(2000 * DAY)))
        conn.executemany("INSERT INTO recording_feedback(profile_id,recording_mbid,recording_msid,score,created_at) VALUES(?,?,?,?,?)", rows)


def generate(conn, listens, tracks, now, rng, feedback=3000):
    """Write the history into a database the server created and seeded. The first profile scrobbled
    two thirds of the listens one by one over six years; the second imported the rest last month."""
    register_functions(conn)  # the receipt triggers call a function of the server; for these snapshots it returns nothing
    conn.execute("PRAGMA foreign_keys=ON")
    before = {table: empty_columns(conn, table) for table in COPIED}
    user, profile, key = written(conn, "users"), written(conn, "listening_profiles"), written(conn, "api_keys")
    integration = written(conn, "integrations", "source_type='listenbrainz'")
    second = profile["id"] + 1
    write(conn, "users", [{**user, "id": user["id"] + 1, "username": PROFILES[1], "role": "user"}])
    write(conn, "listening_profiles", [{**profile, "id": second, "slug": PROFILES[1], "display_name": PROFILES[1].title(), "user_id": user["id"] + 1}])
    write(conn, "api_keys", [{**key, "id": key["id"] + 1, "key": hashlib.sha256(rng.randbytes(32)).hexdigest()[:48], "user_id": user["id"] + 1, "profile_id": second}])
    write(conn, "integrations", [{**integration, "id": integration["id"].rsplit(":", 1)[0] + f":{second}", "profile_id": second}])
    keys = dict(conn.execute("SELECT profile_id,id FROM api_keys"))

    # Catalog: three tracks per album, and a few artists with many albums.
    artists, releases = max(1, tracks // 5), max(1, tracks // 3)
    first = {table: conn.execute(f"SELECT coalesce(max(id),0) FROM {table}").fetchone()[0] for table in ("artists", "releases", "tracks")}
    artist_of = {release: min(artists, int(rng.paretovariate(.7) * 20) % artists + 1) for release in range(1, releases + 1)}
    release_of = {track: (track - 1) % releases + 1 for track in range(1, tracks + 1)}
    for table, alias, owner, count, name in (("artists", "artist_aliases", "artist_id", artists, "Scale Artist"),
                                             ("releases", "release_aliases", "release_id", releases, "Scale Album")):
        row, named = written(conn, table), written(conn, alias)
        write(conn, table, ({**row, "id": first[table] + number} for number in range(1, count + 1)))
        write(conn, alias, ({**named, owner: first[table] + number, "alias": f"{name} {number}"} for number in range(1, count + 1)))
    link = written(conn, "artist_releases")
    write(conn, "artist_releases", ({**link, "artist_id": first["artists"] + artist, "release_id": first["releases"] + release} for release, artist in artist_of.items()))
    row, named, link = written(conn, "tracks"), written(conn, "track_aliases"), written(conn, "artist_tracks")
    duration = {track: rng.randint(120, 320) for track in range(1, tracks + 1)}
    # The insert of a track makes the server's trigger create its recording and its occurrence.
    write(conn, "tracks", ({**row, "id": first["tracks"] + track, "release_id": first["releases"] + release_of[track], "duration": duration[track]} for track in range(1, tracks + 1)))
    write(conn, "track_aliases", ({**named, "track_id": first["tracks"] + track, "alias": f"Scale Song {track}"} for track in range(1, tracks + 1)))
    write(conn, "artist_tracks", ({**link, "artist_id": first["artists"] + artist_of[release_of[track]], "track_id": first["tracks"] + track} for track in range(1, tracks + 1)))
    write(conn, "artist_tracks", ({**link, "artist_id": first["artists"] + artist_of[release_of[track]] % artists + 1, "track_id": first["tracks"] + track, "is_primary": 0}
                                  for track in range(1, tracks + 1, 5) if artists > 1))
    recording = dict(conn.execute("SELECT id,recording_id FROM occurrences"))

    # Every track is heard once, and the rest of the listens favor a few of them.
    weights = [1 / (1 + rng.random() * 300) for _ in range(tracks)]
    heard = rng.sample(range(1, tracks + 1), min(tracks, listens)) + rng.choices(range(1, tracks + 1), weights, k=max(0, listens - tracks))
    rng.shuffle(heard)
    split = listens * 2 // 3
    listen = written(conn, "listens")
    models = {operation: written(conn, "ingest_events", f"state='accepted' AND operation='{operation}'") for operation in ("single", "import")}
    imported, batch = now - 30 * DAY, None
    for owner, operation, chosen in ((profile["id"], "single", heard[:split]), (second, "import", heard[split:])):
        # More listens near today than six years ago, so the short periods are not empty.
        moments = sorted(now - 3600 - int(2100 * DAY * rng.random() ** 1.5) for _ in chosen)
        rows, receipts, taken = [], [], set()
        for ordinal, (track, moment) in enumerate(zip(chosen, moments)):
            while moment in taken:
                moment -= 1
            taken.add(moment)
            event, player = identifier(rng), rng.choice(PLAYERS)
            rows.append({**listen, "profile_id": owner, "track_id": first["tracks"] + track, "listened_at": moment, "client": player, "event_id": event, "export_sequence": None})
            model = models[operation]
            if operation == "single":
                batch, item, received = identifier(rng), 0, moment + duration[track]
            else:
                # The ListenBrainz API takes at most this many listens per request.
                item, received = ordinal % 500, imported + ordinal // 500 * 20
                batch = identifier(rng) if item == 0 else batch
            release = release_of[track]
            snapshot = json.loads(model["original_snapshot"])
            snapshot.update({name: value for name, value in (
                ("client", player), ("media_player", player), ("artist", f"Scale Artist {artist_of[release]}"), ("title", f"Scale Song {track}"),
                ("release", f"Scale Album {release}"), ("duration_ms", duration[track] * 1000), ("original_time", str(moment))) if name in snapshot})
            text = json.dumps(snapshot, separators=(",", ":"), ensure_ascii=False)
            receipts.append({**model, "receipt_id": identifier(rng), "profile_id": owner, "source_instance_id": integration["id"].rsplit(":", 1)[0] + f":{owner}",
                             "batch_id": batch, "item_ordinal": item, "received_at": received, "listened_at": moment, "original_time": str(moment),
                             "original_snapshot": text, "snapshot_digest": hashlib.sha256(text.encode()).hexdigest(), "resolved_at": received + 1, "event_id": event,
                             "occurrence_id": first["tracks"] + track, "recording_id": recording[first["tracks"] + track], "api_key_id": keys[owner]})
        write(conn, "listens", rows)
        write(conn, "ingest_events", receipts)
    # The same statement as the trigger that queues an admitted listen for enrichment.
    conn.execute("INSERT OR IGNORE INTO enrichment_jobs(receipt_id) SELECT receipt_id FROM ingest_events WHERE state IN ('accepted','duplicate') AND source_type='listenbrainz'")

    # Genres, decades and countries, which the metadata rankings and the Home panels read.
    source = conn.execute("INSERT INTO metadata_sources(source,instance) VALUES('fixture','scale-audit')").lastrowid
    metadata = []
    credits = conn.execute("SELECT artist_id,track_id FROM artist_tracks WHERE track_id>?", (first["tracks"],)).fetchall()
    for owner in (profile["id"], second):
        mine = {track for track, in conn.execute("SELECT DISTINCT track_id FROM listens WHERE profile_id=? AND track_id>?", (owner, first["tracks"]))}
        for artist in sorted({artist for artist, track in credits if track in mine}):
            metadata.append((owner, artist, None, None, "artist_origin_country", rng.choice(COUNTRIES)))
            metadata += [(owner, artist, None, None, "genre", genre) for genre in rng.sample(GENRES, 2)]
        metadata += [(owner, None, None, release, "first_release_date", str(rng.randint(1955, 2026))) for release in sorted({first["releases"] + release_of[track - first["tracks"]] for track in mine})]
        metadata += [(owner, None, track, None, "genre", rng.choice(GENRES)) for track in sorted(mine)]
    conn.executemany("INSERT INTO descriptive_metadata(profile_id,artist_id,occurrence_id,release_id,source_id,kind,value,observed_at) VALUES(?,?,?,?,?,?,?,'2026-01-01T00:00:00Z')",
                     ((owner, artist, track, release, source, kind, value) for owner, artist, track, release, kind, value in metadata))

    strange = {table: sorted(empty_columns(conn, table) - before[table]) for table in COPIED}
    strange = {table: shapes for table, shapes in strange.items() if shapes}
    if strange:
        raise RuntimeError(f"generated rows fill other columns than the rows the server wrote: {strange}")
    # After that check, because the listens of the server have no MBID. A generator of its own keeps
    # the history above the same for any amount of feedback.
    msids = {}
    for track in range(1, tracks + 1):
        artist = artist_of[release_of[track]]
        credit = f"Scale Artist {artist}" + (f", Scale Artist {artist % artists + 1}" if track % 5 == 1 and artists > 1 else "")
        msids[first["tracks"] + track] = recording_msid(f"Scale Song {track}", credit, f"Scale Album {release_of[track]}", duration[track])
    store_feedback(conn, (profile["id"], second), feedback, msids, now, random.Random(67))
    broken = conn.execute("PRAGMA foreign_key_check").fetchall()
    if broken:
        raise RuntimeError(f"generated rows break {len(broken)} reference(s), the first one in {broken[0][0]}")
    conn.commit()
    return summary(conn)


def summary(conn):
    count = lambda query: conn.execute(query).fetchone()[0]
    return {"listens": dict(conn.execute("SELECT p.slug,count(*) FROM listens l JOIN listening_profiles p ON p.id=l.profile_id GROUP BY 1")),
            "tracks_heard": count("SELECT count(DISTINCT track_id) FROM listens"), "tracks": count("SELECT count(*) FROM tracks"),
            "artists": count("SELECT count(*) FROM artists"), "albums": count("SELECT count(*) FROM releases"), "receipts": count("SELECT count(*) FROM ingest_events"),
            "jobs": dict(conn.execute("SELECT state,count(*) FROM enrichment_jobs GROUP BY 1")), "metadata": count("SELECT count(*) FROM descriptive_metadata"),
            "feedback": dict(conn.execute("SELECT p.slug,count(*) FROM recording_feedback f JOIN listening_profiles p ON p.id=f.profile_id GROUP BY 1"))}


# --- routes -----------------------------------------------------------------------------------

TOKEN = re.compile(r'"(?:\\.|[^"\\])*"|`[^`]*`|//[^\n]*|[{}]|\.\s*(Route|Get|Handle)\(')  # a call may continue on the next line


def registered_reads(source):
    """The patterns engine/routes.go registers for GET, each with the prefixes of the Route blocks
    around it. A pattern that is not a literal is returned as the expression written there."""
    found, prefixes, depth, pending = [], [], 0, None
    for match in TOKEN.finditer(source):
        token = match[0]
        if token == "{":
            depth += 1
            if pending is not None:
                prefixes.append((depth, pending))
                pending = None
        elif token == "}":
            if prefixes and prefixes[-1][0] == depth:
                prefixes.pop()
            depth -= 1
        elif match[1]:
            literal = re.match(r'\s*"((?:\\.|[^"\\])*)"', source[match.end():])
            if match[1] == "Route":
                pending = literal[1] if literal else ""
            elif literal is None:
                found.append(re.match(r"[^,]*", source[match.end():])[0].strip())
            elif literal[1].startswith("/"):  # a header or a query read has the same spelling
                found.append(("".join(prefix for _, prefix in prefixes) + literal[1]).rstrip("/") or "/")
    return list(dict.fromkeys(found))


def function_body(source, name):
    match = re.search(rf"^(?:func|var) {name}\b.*?^}}", source, re.S | re.M)
    if not match:
        raise RuntimeError(f"{name} is gone from the routing source: update scale_audit.py")
    return match[0]


def route_words(source, names):
    """The route words the named functions and tables compare a path with: every literal that is
    spelled like a path or a part of one."""
    words = []
    for name in names:
        body = re.sub(r"//[^\n]*", "", function_body(source, name).replace('"//"', ""))
        words += [word for word in re.findall(r'"([^"\\]*)"', body) if re.fullmatch(r"/?[a-z][a-z0-9.-]*(/[a-z0-9.-]+)*", word)]
    return list(dict.fromkeys(words))


def links(document):
    """The same-origin addresses a document links to."""
    found = (html.unescape(target) for target in re.findall(r'href="(/[^"#]*)', document))
    return list(dict.fromkeys(target for target in found if not target.startswith("//")))


def shape(url):
    """The kind of an address: numbers in the path become {id}, and a query keeps only the values
    that select a view. A short period is one shape per page, whatever else the address selects:
    every view is requested on the whole history, where it reads the most."""
    parts = urllib.parse.urlsplit(url)
    numbered = not parts.path.startswith("/apis/")
    path = "/".join("{id}" if piece.isdigit() and numbered else piece for piece in parts.path.split("/"))
    values = [(name, value) for name, value in urllib.parse.parse_qsl(parts.query, keep_blank_values=True) if name not in CARRIED]
    period = dict(values).get("period")
    if period not in (None, "all_time"):
        return f"{path}?period={period}"
    query = sorted({(name, value if name in VIEWS else "…") for name, value in values})
    return path + ("?" + "&".join(f"{name}={value}" for name, value in query) if query else "")


def excluded(path):
    return next((reason for pattern, reason in EXCLUDED if re.fullmatch(pattern, path)), None)


def skipped(pattern):
    """Why a registration is not requested by its pattern, or None."""
    if pattern == "/*":
        return "the documents behind the wildcard are found by their links"
    return UNREAD.get(pattern) or excluded(re.sub(r"\{[^/]*\}", "x", pattern).replace("*", "x"))


def page_type(path):
    """The page type of a path, which names its budget."""
    pieces = path.strip("/").split("/")
    if pieces[-1] == "export":
        return "export"
    if path.startswith("/apis/"):
        return "json"
    if pieces[0] == "admin":
        return "administration"
    if pieces[0] in ("account", "login"):
        return "account"
    if pieces == [""]:
        return "directory"
    rest = "/".join(pieces[1:])
    if rest == "":
        return "home"
    if rest.startswith("manage/"):
        return "management"
    if rest == "rewind/card.png":
        return "card"
    for prefix, kind in (("chart/top/", "ranking"), ("obsessions", "ranking"), ("listens", "history"), ("artist/", "item"), ("album/", "item"),
                         ("track/", "item"), ("search", "search"), ("rewind", "rewind"), ("milestones", "awards"), ("favorites", "awards")):
        if rest.startswith(prefix):
            return kind
    return "administration"


def fill(pattern, slugs):
    """The addresses of one registered read: one per profile when the pattern or its query names
    one. None when the pattern has a parameter this script cannot give a value to."""
    if re.search(r"\{(?!slug\}|user\})", pattern) or "*" in pattern:
        return None
    queries = next((values for end, values in QUERIES.items() if pattern.endswith(end)), ("",))
    found = [pattern.replace("{user}", "{slug}") + query for query in queries]
    return [url.replace("{slug}", slug) for url in found for slug in (slugs if "{slug}" in url else slugs[:1])]


def matches(pattern, path):
    expression = re.sub(r"\\\{[^/]*?\\\}", "[^/]+", re.escape(pattern)).replace(r"\*", ".*")
    return re.fullmatch(expression, path) is not None


def uncovered(registrations, words, requested):
    """What the router knows and the audit neither requested nor excluded, with the reason."""
    paths = [urllib.parse.urlsplit(url).path for url in requested]
    missing = [(pattern, "registered in engine/routes.go and never requested") for pattern in registrations
               if not skipped(pattern) and not any(matches(pattern, path) for path in paths)]
    for word in words:
        spelled = re.compile(r"(^|/)" + re.escape(word.strip("/")) + r"(/|$)")
        if word not in NOT_PAGES and not any(spelled.search(path) for path in paths):
            missing.append((word, "named by a page allowlist and never requested"))
    return missing


# --- requests ---------------------------------------------------------------------------------

class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *_):
        return None


class Client:
    """One identity. The visitor sends nothing; the administrator sends the session cookie and, to
    the JSON reads, the API key of the profile the address names."""

    def __init__(self, name, origin, cookies=None, keys=None, timeout=120):
        self.name, self.origin, self.keys, self.timeout = name, origin, keys or {}, timeout
        handlers = [NoRedirect()] + ([urllib.request.HTTPCookieProcessor(cookies)] if cookies is not None else [])
        self.opener = urllib.request.build_opener(*handlers)

    def get(self, url):
        """Request one address and read it whole: status, content type, body and seconds."""
        return self.get_with_request_id(url)[:4]

    def get_with_request_id(self, url):
        """Read the full response and retain its server-generated request ID for diagnostics."""
        headers = {}
        if self.keys and url.startswith("/apis/"):
            slug = next((slug for slug in self.keys if slug in url), next(iter(self.keys)))
            headers["Authorization"] = "Token " + self.keys[slug]
        if "partial=" in url:
            headers["X-TuneTrail-Partial"] = "1"  # what the page script sends for a fragment
        request = urllib.request.Request(self.origin + url, headers=headers)
        began = time.perf_counter()
        try:
            try:
                response = self.opener.open(request, timeout=self.timeout)
            except urllib.error.HTTPError as error:
                response = error
            with response:
                body = response.read()
                return response.status, response.headers.get("Content-Type", ""), body, time.perf_counter() - began, response.headers.get("X-Request-ID")
        except OSError as error:
            return "timeout" if "timed out" in str(error) else "failed", "", b"", time.perf_counter() - began, None


def discover(client, seeds, limit):
    """Follow the links breadth first, requesting one address per shape. Returns what answered, as
    shape and address, and the linked addresses that answered an error, with the page linking to
    them. A guessed address that is not a page is dropped."""
    queue, seen, found, broken = deque((url, None) for url in seeds), set(), {}, []
    while queue and len(seen) < limit:
        url, origin = queue.popleft()
        key = shape(url)
        if key in seen or excluded(urllib.parse.urlsplit(url).path):
            continue
        seen.add(key)
        status, kind, body, _ = client.get(url)
        if isinstance(status, int) and status < 400:
            found[key] = url
            if status == 200 and "html" in kind:
                queue.extend((target, url) for target in links(body.decode("utf-8", "replace")))
        elif origin is not None:
            broken.append({"url": url, "status": status, "identity": client.name, "linked_from": origin})
    return found, broken


def measure(client, plan, repeat, slow, emit):
    """The cold request of every address, then the repeated rounds with the other addresses in
    between. An address that has only answered above `slow` milliseconds is repeated once: more
    samples would not change its verdict, and they would take most of the run."""
    rows = {key: {"route": key, "url": url, "identity": client.name, "type": page_type(urllib.parse.urlsplit(url).path), "repeated": []} for key, url in plan.items()}
    for number in range(repeat + 1):
        for key, url in plan.items():
            row = rows[key]
            if number > 1 and min(row["cold_ms"], *row["repeated"]) > slow:
                continue
            status, _, body, seconds = client.get(url)
            if number == 0:
                row.update(status=status, bytes=len(body), cold_ms=round(seconds * 1000, 1))
            else:
                row["repeated"].append(round(seconds * 1000, 1))
                if status != row["status"]:
                    row["status"] = f"{row['status']}, then {status}"
        emit(f"{client.name}: {'cold requests' if number == 0 else f'repeated round {number}'} done")
    for row in rows.values():
        row["repeated_ms"] = statistics.median(row["repeated"]) if row["repeated"] else None
    return list(rows.values())


def signed_in(plan, visitor):
    """What the administrator requests: what the visitor was not served, every JSON read, where
    the API key is another way in, and the first address of every other page, which only gains
    the management links when signed in."""
    served, paths, chosen = {row["route"] for row in visitor if row["status"] == 200}, set(), {}
    for key, url in plan.items():
        path = urllib.parse.urlsplit(key).path
        if key not in served or path.startswith("/apis/") or path not in paths:
            chosen[key] = url
        paths.add(path)
    return chosen


def answered(status):
    return isinstance(status, int) and status < 400


def judge(row):
    """What a measured row is over, as text, or None. A request that answered an error is not judged."""
    if not answered(row["status"]):
        return None
    cold, repeated = BUDGETS[TYPES[row["type"]]]
    over = [f"cold {row['cold_ms']:.0f} ms > {cold}"] if row["cold_ms"] > cold else []
    if row["repeated_ms"] is not None and row["repeated_ms"] > repeated:
        over.append(f"repeated {row['repeated_ms']:.0f} ms > {repeated}")
    return ", ".join(over) or None


def unmeasured(rows):
    """Paths that answered an error to every identity, with what they answered: they were not timed."""
    answers = {}
    for row in rows:
        answers.setdefault(urllib.parse.urlsplit(row["route"]).path, []).append(row["status"])
    return {path: sorted(set(map(str, statuses))) for path, statuses in answers.items() if not any(answered(status) for status in statuses)}


# --- report -----------------------------------------------------------------------------------

def table(rows):
    lines = ["| Route | Identity | Type | Status | Cold ms | Repeated ms | Bytes | Over budget |", "| --- | --- | --- | --- | ---: | ---: | ---: | --- |"]
    for row in rows:
        repeated = "" if row["repeated_ms"] is None else f"{row['repeated_ms']:.1f}"
        lines.append(f"| `{row['route']}` | {row['identity']} | {row['type']} | {row['status']} | {row['cold_ms']:.1f} | {repeated} | {row['bytes']} | {row.get('over') or ''} |")
    return "\n".join(lines)


def by_type(rows):
    """Median cold and repeated time of the answered requests of each page type."""
    lines = ["| Page type | Requests | Budget cold / repeated ms | Median cold ms | Median repeated ms | Slowest cold ms | Slowest repeated ms | Over budget |",
             "| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: |"]
    for kind in TYPES:
        cell = [row for row in rows if row["type"] == kind and answered(row["status"])]
        if cell:
            cold, repeated = [row["cold_ms"] for row in cell], [row["repeated_ms"] for row in cell if row["repeated_ms"] is not None] or [0]
            budget = BUDGETS[TYPES[kind]]
            lines.append(f"| {kind} | {len(cell)} | {budget[0]} / {budget[1]} | {statistics.median(cold):.0f} | {statistics.median(repeated):.0f} | "
                         f"{max(cold):.0f} | {max(repeated):.0f} | {sum(1 for row in cell if row.get('over'))} |")
    return "\n".join(lines)


def slowest_first(rows):
    return sorted(rows, key=lambda row: -max(row["cold_ms"], row["repeated_ms"] or 0))


def over_by_path(rows):
    """One line per path over budget, slowest first: its worst times and one address to reproduce it."""
    lines = ["| Path | Type | Budget cold / repeated ms | Worst cold ms | Worst repeated ms | Requests over | Slowest address |", "| --- | --- | --- | ---: | ---: | ---: | --- |"]
    paths = {}
    for row in slowest_first(rows):
        if row.get("over"):
            paths.setdefault(urllib.parse.urlsplit(row["route"]).path, []).append(row)
    for path, cell in paths.items():
        budget = BUDGETS[TYPES[cell[0]["type"]]]
        lines.append(f"| `{path}` | {cell[0]['type']} | {budget[0]} / {budget[1]} | {max(row['cold_ms'] for row in cell):.0f} | "
                     f"{max(row['repeated_ms'] or 0 for row in cell):.0f} | {len(cell)} | `{cell[0]['url']}` |")
    return "\n".join(lines)


def explain(conn, sql):
    """Prepare a read-only query plan with neutral bindings; do not run the statement."""
    explain_sql = "EXPLAIN QUERY PLAN " + sql
    try:
        try:
            rows = conn.execute(explain_sql).fetchall()
        except sqlite3.ProgrammingError as error:
            parameters = re.search(r"statement uses (\d+)", str(error))
            if not parameters:
                raise
            rows = conn.execute(explain_sql, (1,) * int(parameters[1])).fetchall()
        return {"plan": [row[3] for row in rows]}
    except sqlite3.Error as error:
        return {"plan_error": str(error)}


def diagnose(client, rows, database, log):
    """Replay budget misses and join the trace event by response request ID."""
    requests = {}
    offset = log.stat().st_size
    for row in rows:
        status, _, _, _, request_id = client.get_with_request_id(row["url"])
        diagnostic = row["sql_diagnostics"] = {"replay_status": status, "request_id": request_id}
        if request_id:
            requests[request_id] = diagnostic

    with closing(sqlite3.connect(database.resolve().as_uri() + "?mode=ro", uri=True, timeout=10)) as conn:
        register_functions(conn)
        # The planner needs function signatures, and EXPLAIN never evaluates their row results.
        conn.create_function("tt_fold", 1, lambda value: value, deterministic=True)
        conn.create_function("tt_relay_canonical", 1, lambda value: value, deterministic=True)
        conn.create_function("instance_key", 1, lambda value: value, deterministic=True)
        # A handler can flush the body before its deferred access and SQL logs are written.
        deadline = time.monotonic() + 1
        while requests:
            for event in idle_cpu.structured_events(log, offset, "request_sql"):
                diagnostic = requests.pop(event.get("request_id"), None)
                if diagnostic is None:
                    continue
                diagnostic.update(statement_count=event["statement_count"], omitted=event["omitted"], statements=event["statements"])
                for statement in diagnostic["statements"]:
                    statement.update(explain(conn, statement["sql"]))
            if not requests or time.monotonic() >= deadline:
                break
            time.sleep(.02)


def sql_report(rows):
    """Render the statements and plans from each over-budget request's trace replay."""
    lines = ["### Slowest statements from trace replay"]
    for row in rows:
        diagnostic = row.get("sql_diagnostics", {})
        lines += ["", f"**{row['identity']} {row['url']}**"]
        if "statements" not in diagnostic:
            lines.append("- No matching trace event was recorded.")
            continue
        lines.append(f"- Request ID `{diagnostic['request_id']}`, HTTP {diagnostic['replay_status']}, "
                     f"{diagnostic['statement_count']} statements, {diagnostic['omitted']} omitted.")
        for statement in diagnostic["statements"]:
            lines.append(f"- {statement['total_ns'] / 1e6:.3f} ms total, {statement['count']} execution(s)")
            lines.extend(["", "```sql", statement["sql"].strip(), "```"])
            lines.extend(f"  - {detail}" for detail in statement.get("plan", []))
            if "plan_error" in statement:
                lines.append(f"  - Plan unavailable: {statement['plan_error']}")
    return "\n".join(lines)


def finish(report, args):
    """Print the report, store it and fail when something is over budget, unmeasured or not covered."""
    rows = slowest_first(report["rows"])
    over = [row for row in rows if row.get("over")]
    print(f"\n# Scale audit of {report.get('version') or report['revision']} on {report['hardware']['cpu']}, {report['hardware']['system']}\n")
    print(f"history: {report['history']}")
    for name, load in report["load"].items():
        print(f"{name}: {load['requests']} addresses in {load['seconds']} s, load average {load['start'][0]} at the start and {load['end'][0]} at the end, "
              f"server at {load['server_cpu_percent']}% of one core")
    print(f"\n## Over budget: {len(over)} request(s) in {len({urllib.parse.urlsplit(row['route']).path for row in over})} path(s)\n")
    if over:
        print(over_by_path(rows))
        print("\n" + sql_report(over))
    print(f"\n## Per page type\n\n{by_type(rows)}")
    print(f"\n## Slowest {min(args.top, len(rows))} of {len(rows)} requests\n\n{table(rows[:args.top])}")
    for title, items in (("Not measured (every request answered an error)", [f"`{route}`: {', '.join(statuses)}" for route, statuses in report["unmeasured"].items()]),
                         ("Links that answer an error", [f"`{link['url']}`: {link['status']}, linked from `{link['linked_from']}`" for link in report["broken"]]),
                         ("Not covered", [f"`{name}`: {reason}" for name, reason in report["uncovered"]])):
        if items:
            print(f"\n## {title}\n\n" + "\n".join("- " + item for item in items))
    if args.output:
        args.output.write_text(json.dumps(report, indent=2) + "\n")
        print(f"\nreport: {args.output}")
    if args.markdown:
        args.markdown.write_text(f"# Scale audit {report['started']} ({report.get('version')}, {report['revision']})\n\n{by_type(rows)}\n\n{over_by_path(rows)}\n\n{sql_report(over) if over else ''}\n\n{table(rows)}\n")
        print(f"table: {args.markdown}")
    problems = [f"{len(found)} {what}" for found, what in ((over, "request(s) over budget"), (report["unmeasured"], "route(s) not measured"),
                                                           (report["broken"], "link(s) that answer an error"), (report["uncovered"], "route(s) not covered")) if found]
    if problems:
        sys.stdout.flush()
        sys.exit("scale_audit: " + ", ".join(problems))


# --- run --------------------------------------------------------------------------------------

def sign_in(server):
    """The only form post of the audit. The session is stored in the database, so it survives the restarts."""
    from validate_admin_webui import Forms
    Forms(server).login()


def run(args):
    say, rng = idle_cpu.say, random.Random(30)
    root = args.keep or Path(tempfile.mkdtemp(prefix="tunetrail-scale-"))
    if args.keep and args.keep.exists():
        sys.exit(f"scale_audit: {args.keep} already exists; the audit only writes to a new directory")
    root.mkdir(parents=True, exist_ok=True)
    sources = idle_cpu.Sources()
    settings = {"TUNETRAIL_DEFAULT_USERNAME": PROFILES[0], "TUNETRAIL_DISABLE_MUSICBRAINZ": "false", "TUNETRAIL_MUSICBRAINZ_URL": sources.url,
                "TUNETRAIL_ENRICHMENT_ENABLED": "true", "TUNETRAIL_ENRICHMENT_HISTORY_ENABLED": "true", "TUNETRAIL_BACKFILL_MEDIA_ON_STARTUP": "false",
                "TUNETRAIL_SHOW_NEWS": "false", "TUNETRAIL_CHECK_UPDATES": "false", "TUNETRAIL_FORCE_TZ": "UTC", "TUNETRAIL_LOG_LEVEL": "warn"}
    report = {"started": time.strftime("%Y-%m-%dT%H:%M:%S%z"), "hardware": idle_cpu.hardware(),
              "revision": subprocess.run(["git", "describe", "--always", "--dirty"], cwd=ROOT, capture_output=True, text=True).stdout.strip(),
              "settings": {"listens": args.listens, "tracks": args.tracks, "feedback": args.feedback, "repeat": args.repeat, "slow_s": args.slow}, "budgets": BUDGETS, "types": TYPES, "load": {}}
    server = None
    try:
        binary = args.binary and args.binary.resolve(strict=True)
        if not binary:
            say("building the server")
            binary = root / "tunetrail"
            subprocess.run(["go", "build", "-ldflags=-s -w", "-o", str(binary), "./cmd/api/main.go"], cwd=ROOT, env={**os.environ, "CGO_ENABLED": "0"}, check=True)
        server = validation.Server(binary, root / "data", environment=settings)
        database = root / "data" / "tunetrail.db"

        def rows(query):
            with closing(sqlite3.connect(f"file:{database}?mode=ro", uri=True, timeout=10)) as conn:
                return conn.execute(query).fetchall()

        # The server creates the schema and admits a few listens, which become the model rows.
        server.start()
        key, now = rows("SELECT key FROM api_keys ORDER BY id LIMIT 1")[0][0], int(time.time())
        server.request("POST", validation.LBZ + "/submit-listens", {"listen_type": "import", "payload": [seed_listen(now - 3 * DAY - number * 600, number, PLAYERS[0]) for number in range(3)]}, token=key)
        for number in range(3, 6):
            server.request("POST", validation.LBZ + "/submit-listens", {"listen_type": "single", "payload": [seed_listen(now - 2 * DAY - number * 600, number, PLAYERS[1])]}, token=key)
        deadline = time.monotonic() + 60
        while rows("SELECT count(*) FROM listens")[0][0] < 6:
            if time.monotonic() > deadline:
                raise RuntimeError("the server did not admit the seed listens")
            time.sleep(.1)
        server.stop()
        say(f"generating {args.listens} listens and {args.tracks} tracks into the database the server created")
        with closing(sqlite3.connect(database, timeout=30)) as conn:
            report["history"] = generate(conn, args.listens, args.tracks, now, rng, args.feedback)
        say(f"history: {report['history']}")
        keys = dict(rows("SELECT p.slug,k.key FROM api_keys k JOIN listening_profiles p ON p.id=k.profile_id ORDER BY k.id"))

        # Discovery, in a process of its own so that it warms nothing of what is timed.
        server.start()
        sign_in(server)
        registrations = registered_reads((ROOT / "engine/routes.go").read_text())
        public = route_words((ROOT / "internal/webui/routing.go").read_text(), ["IsPage"])
        private = route_words("\n".join(path.read_text() for path in sorted((ROOT / "internal/httpx").glob("*.go"))),
                              ["IsAdminPage", "IsAccountPath", "SettingsTab", "ServerSettingsSections", "MediaTaskAllowed", "IsReconciliationContextPath"])
        # Every route word is tried where it can stand; what is not a page there answers an error and is dropped.
        seeds = ["/", "/admin"] + [word for word in private if word.startswith("/")] + [f"/account{word}" for word in private if word.startswith("/")]
        seeds += [f"/admin/settings/{word}" for word in private if not word.startswith("/")]
        for slug in PROFILES:
            seeds += [f"/{slug}"] + [f"/{slug}/{word}" for word in public] + [f"/{slug}/search?q={urllib.parse.quote(term)}" for term in SEARCHES]
            seeds += [fragment.replace("{slug}", slug) for fragment in FRAGMENTS]
        administrator = Client("administrator", server.origin, server.cookies, keys, args.timeout)
        report["version"] = idle_cpu.page_version(administrator.get("/")[2].decode("utf-8", "replace"))
        plan, report["broken"] = discover(administrator, seeds, args.limit)
        unfilled = []
        for pattern in registrations:
            urls = [] if skipped(pattern) else fill(pattern, PROFILES)
            if urls is None:
                unfilled.append((pattern, "registered in engine/routes.go with a parameter the audit has no value for"))
            plan.update({url: url for url in urls or []})
        if args.only:
            plan = {key: url for key, url in plan.items() if re.search(args.only, url)}
        report["uncovered"] = unfilled + ([] if args.only else uncovered(registrations, public + private, plan.values()))
        say(f"{len(plan)} addresses to time, {len(registrations)} registrations, {len(public + private)} route words, {len(report['broken'])} broken link(s)")

        report["rows"] = []
        for name in ("visitor", "administrator"):
            server.stop()
            server.start()
            time.sleep(args.settle)  # the workers start with the process; let that pass
            client = Client(name, server.origin, timeout=args.timeout) if name == "visitor" else Client(name, server.origin, server.cookies, keys, args.timeout)
            before, load = idle_cpu.counters(server.process.pid), os.getloadavg()
            report["rows"] += measure(client, plan if name == "visitor" else signed_in(plan, report["rows"]), args.repeat, args.slow * 1000, say)
            after = idle_cpu.counters(server.process.pid)
            report["load"][name] = {"requests": sum(1 for row in report["rows"] if row["identity"] == name),
                                    "start": [round(value, 2) for value in load], "end": [round(value, 2) for value in os.getloadavg()],
                                    "server_cpu_percent": idle_cpu.rates(before, after)["cpu_percent"] if before and after else None,
                                    "seconds": round(after["at"] - before["at"], 1) if before and after else None}
            say(f"{name}: load {report['load'][name]}")
        report["history_after"] = dict(rows("SELECT state,count(*) FROM enrichment_jobs GROUP BY 1"))
        for row in report["rows"]:
            row["over"] = judge(row)
        report["unmeasured"] = unmeasured(report["rows"])
        over = [row for row in slowest_first(report["rows"]) if row["over"]]
        if over:
            server.stop()
            server.extra_environment = {**settings, "TUNETRAIL_LOG_LEVEL": "trace", "TUNETRAIL_ENABLE_STRUCTURED_LOGGING": "true"}
            server.start()
            log = server.directory / "server.log"
            for name in ("visitor", "administrator"):
                client = Client(name, server.origin, timeout=args.timeout) if name == "visitor" else Client(name, server.origin, server.cookies, keys, args.timeout)
                diagnose(client, [row for row in over if row["identity"] == name], database, log)
    finally:
        if server and server.process and server.process.poll() is None:
            server.stop()
        sources.close()
        if args.keep:
            say(f"kept: {root}")
        else:
            shutil.rmtree(root, ignore_errors=True)
    finish(report, args)


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--listens", type=int, default=45000, help="listens of the two profiles together (default: 45000)")
    parser.add_argument("--tracks", type=int, default=12000, help="distinct tracks, each heard at least once (default: 12000)")
    parser.add_argument("--feedback", type=int, default=3000, help="most stored preferences per profile (default: 3000)")
    parser.add_argument("--repeat", type=int, default=3, help="repeated requests per address after the cold one (default: 3)")
    parser.add_argument("--slow", type=float, default=2, help="an address that only answered above this many seconds is repeated once (default: 2)")
    parser.add_argument("--settle", type=float, default=5, help="seconds between a server start and its first timed request (default: 5)")
    parser.add_argument("--timeout", type=float, default=120, help="seconds one request may take (default: 120)")
    parser.add_argument("--limit", type=int, default=1000, help="most addresses the discovery follows (default: 1000)")
    parser.add_argument("--top", type=int, default=40, help="rows of the slowest-first table printed (default: 40; --markdown has all)")
    parser.add_argument("--only", help="time only the addresses matching this expression; coverage is then not checked")
    parser.add_argument("--binary", type=Path, help="audit this binary instead of building the checkout")
    parser.add_argument("--keep", type=Path, help="create this directory for the data and keep it, to inspect the database afterwards")
    parser.add_argument("--output", type=Path, help="write the full report as JSON")
    parser.add_argument("--markdown", type=Path, help="write the table of every request as Markdown")
    args = parser.parse_args()
    if args.listens < 2 or args.tracks < 1 or args.repeat < 0 or args.feedback < 0:
        parser.error("--listens, --tracks, --feedback and --repeat must be positive")
    run(args)


if __name__ == "__main__":
    main()
