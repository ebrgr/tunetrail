"""Guard the generator, the route discovery and the verdicts of the scale audit without starting a TuneTrail server."""
import hashlib
import json
import random
import sqlite3
import tempfile
import unittest
from contextlib import closing
from pathlib import Path
from unittest.mock import Mock, patch

import scale_audit
from roadmap05_fixture import apply_migrations

NOW = 1797854400  # 2026-12-21T12:00:00Z


def seeded():
    """A database at the current schema holding what the server writes for two admitted listens,
    one of an import and one sent alone."""
    conn = sqlite3.connect(":memory:")
    apply_migrations(conn)
    conn.executescript("""
        INSERT INTO users(id,username,role,password) VALUES(1,'ana','admin',X'00');
        INSERT INTO listening_profiles(id,user_id,slug,display_name,created_at) VALUES(1,1,'ana','ana',1700000000);
        INSERT INTO api_keys(id,key,user_id,profile_id,created_at,label) VALUES(1,'seed-key',1,1,1700000000,'Default');
        INSERT INTO integrations(id,profile_id,source_type,created_at) VALUES('listenbrainz:1',1,'listenbrainz',1700000000);
        INSERT INTO artists(id) VALUES(1);
        INSERT INTO artist_aliases VALUES(1,'Seed Artist 0','Canonical',1);
        INSERT INTO releases(id) VALUES(1);
        INSERT INTO release_aliases VALUES(1,'Seed Album 0','Canonical',1);
        INSERT INTO artist_releases VALUES(1,1,1);
        INSERT INTO tracks(id,release_id,duration) VALUES(1,1,180),(2,1,180);
        INSERT INTO track_aliases VALUES(1,'Seed Song 0','Canonical',1),(2,'Seed Song 1','Canonical',1);
        INSERT INTO artist_tracks VALUES(1,1,1),(1,2,1);
        INSERT INTO listens(profile_id,track_id,listened_at,client,event_id,origin) VALUES
          (1,1,1700000100,'Player A','event-1','listenbrainz_api'),(1,2,1700000200,'Player B','event-2','listenbrainz_api');
    """)
    for number, operation in ((1, "import"), (2, "single")):
        snapshot = json.dumps({"client": "Player A", "media_player": "Player A", "artist": "Seed Artist 0", "title": f"Seed Song {number - 1}",
                               "release": "Seed Album 0", "duration_ms": 180000, "original_time": str(1700000000 + number * 100)}, separators=(",", ":"))
        conn.execute("""INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,batch_id,item_ordinal,
            operation,received_at,listened_at,original_time,time_precision,time_semantics,original_snapshot,snapshot_digest,digest_version,state,identity_status,
            duplicate_decision,resolution_version,resolved_at,event_id,occurrence_id,recording_id,attempt_count,work_version,api_key_id)
            VALUES(?,1,'listenbrainz:1',1,'listenbrainz','1',?,0,?,1700000300,?,?,'second','unknown',?,?,'sha256-json-v5','accepted','resolved',
            'different',1,1700000301,?,?,?,1,1,1)""", (f"receipt-{number}", f"batch-{number}", operation, 1700000000 + number * 100, str(1700000000 + number * 100),
                                                      snapshot, hashlib.sha256(snapshot.encode()).hexdigest(), f"event-{number}", number, number))
    conn.commit()
    return conn


class HistoryTests(unittest.TestCase):
    def test_the_history_has_the_asked_size_in_two_profiles_with_one_pending_job_per_listen(self):
        conn = seeded()
        found = scale_audit.generate(conn, 300, 60, NOW, random.Random(1))
        self.assertEqual(found["listens"], {"ana": 202, "bruno": 100})
        self.assertEqual((found["tracks"], found["tracks_heard"], found["receipts"]), (62, 62, 302))
        self.assertEqual(found["jobs"], {"pending": 302})
        self.assertGreater(found["metadata"], 100)
        self.assertEqual(conn.execute("PRAGMA foreign_key_check").fetchall(), [])
        # Every listen is in the past, inside the six years, and tied to its receipt and its profile's key.
        self.assertEqual(conn.execute("SELECT count(*) FROM listens WHERE listened_at>=? OR listened_at<?", (NOW, NOW - 2101 * 86400)).fetchone()[0], 0)
        self.assertEqual(conn.execute("""SELECT count(*) FROM ingest_events r JOIN listens l ON (l.profile_id,l.event_id)=(r.profile_id,r.event_id)
            JOIN api_keys k ON k.id=r.api_key_id AND k.profile_id=r.profile_id WHERE r.occurrence_id=l.track_id AND r.listened_at=l.listened_at""").fetchone()[0], 302)
        self.assertEqual(dict(conn.execute("SELECT operation,count(*) FROM ingest_events WHERE profile_id=2 GROUP BY 1")), {"import": 100})

    def test_stored_feedback_names_heard_recordings_by_both_identifiers(self):
        conn, other = seeded(), seeded()
        self.addCleanup(conn.close)
        self.addCleanup(other.close)
        found = scale_audit.generate(conn, 300, 60, NOW, random.Random(1), 40)
        self.assertEqual(found["feedback"]["ana"], 40)
        self.assertGreater(found["feedback"]["bruno"], 10)
        count = lambda where: conn.execute(f"SELECT count(*) FROM recording_feedback f WHERE {where}").fetchone()[0]
        heard = "EXISTS (SELECT 1 FROM listens l JOIN occurrences o ON o.id=l.track_id JOIN recordings r ON r.id=o.recording_id WHERE l.profile_id=f.profile_id AND r.musicbrainz_id=f.recording_mbid)"
        self.assertEqual(count("profile_id=2 AND recording_msid<>''"), 0)
        for where in ("recording_msid<>''", "score=-1", "score=1", heard, f"recording_mbid<>'' AND NOT {heard}"):
            self.assertGreater(count(f"profile_id=1 AND {where}"), 0, where)
        # The amount of feedback changes nothing else in the history.
        self.assertEqual(scale_audit.generate(other, 300, 60, NOW, random.Random(1), 0)["feedback"], {})
        history = "SELECT profile_id,track_id,listened_at FROM listens ORDER BY 1,2,3"
        self.assertEqual(conn.execute(history).fetchall(), other.execute(history).fetchall())

    def test_the_msid_of_a_generated_track_is_the_one_the_server_derives(self):
        # The first value is frozen by TestRecordingMSIDV1 in internal/listenbrainz/msid_test.go.
        self.assertEqual(scale_audit.recording_msid("Fictional Track", "Fictional Artist", None, None), "920e978b-2de3-5e5d-a2a1-f710290edb58")
        self.assertNotEqual(scale_audit.recording_msid("Fictional Track", "Fictional Artist", "Album", 180), scale_audit.recording_msid("Fictional Track", "Fictional Artist", "Album", 181))

    def test_a_generated_receipt_copies_the_one_the_server_wrote(self):
        conn = seeded()
        scale_audit.generate(conn, 40, 10, NOW, random.Random(2))
        columns = scale_audit.storable(conn, "ingest_events")
        self.assertNotIn("inbox_key", columns)  # a generated column cannot be written
        model = scale_audit.written(conn, "ingest_events", "receipt_id='receipt-2'")
        copy = scale_audit.written(conn, "ingest_events", "operation='single' AND receipt_id NOT LIKE 'receipt-%'")
        changed = {name for name in columns if model[name] != copy[name]}
        self.assertEqual(changed, {"receipt_id", "batch_id", "received_at", "listened_at", "original_time", "original_snapshot", "snapshot_digest",
                                   "resolved_at", "event_id", "occurrence_id", "recording_id"})
        snapshot = json.loads(copy["original_snapshot"])
        self.assertEqual(list(snapshot), ["client", "media_player", "artist", "title", "release", "duration_ms", "original_time"])
        self.assertTrue(snapshot["title"].startswith("Scale Song "))
        self.assertEqual(copy["snapshot_digest"], hashlib.sha256(copy["original_snapshot"].encode()).hexdigest())
        # The daily inbox counters come from the schema's own triggers.
        self.assertEqual(conn.execute("SELECT sum(total) FROM ingest_inbox_daily").fetchone()[0], 42)

    def test_generation_stops_without_a_row_to_copy(self):
        conn = seeded()
        conn.execute("DELETE FROM ingest_events WHERE operation='single'")
        with self.assertRaisesRegex(RuntimeError, "nothing to copy from"):
            scale_audit.generate(conn, 40, 10, NOW, random.Random(3))

    def test_generation_stops_when_a_row_fills_other_columns_than_the_server_did(self):
        conn = seeded()
        self.assertEqual(scale_audit.empty_columns(conn, "artists"), {("id",)})
        written = scale_audit.written
        # A model row with an image stands for a generator that drifted from what the server writes.
        drifted = lambda conn, table, where="1=1": {**written(conn, table, where), **({"image": "11111111-1111-4111-8111-111111111111"} if table == "artists" else {})}
        with patch.object(scale_audit, "written", drifted), self.assertRaisesRegex(RuntimeError, "fill other columns.*artists.*image"):
            scale_audit.generate(conn, 40, 10, NOW, random.Random(4))


ROUTES = '''
func bindRoutes(r *chi.Mux) {
	// r.Get("/commented", gone)
	r.With(limit).
		Get("/image/{image_id}/{filename}", image)
	r.Route("/apis/tunetrail/v1", func(r chi.Router) {
		r.Group(func(r chi.Router) {
			r.Get("/config", config)
			r.Route("/profiles/{slug}", func(r chi.Router) {
				r.Get("/", profile)
				r.With(export).Get("/export", exportAll)
				if admin { r.With(only).Put("/relay/permissions", relay) }
			})
			r.Get("/health", func(w http.ResponseWriter, r *http.Request) { w.Header().Get("X-Nothing") })
		})
		r.With(history).Get("/listens", listens)
	})
	r.Route("/apis/listenbrainz/1", func(r chi.Router) {
		for _, path := range []string{"/submit-listens", "/user/{user}/listens"} {
			r.Options(path, ok)
		}
		r.With(limit).Post("/submit-listens", submit)
		r.With(limit).Get("/user/{user}/listens", userListens)
	})
	r.Handle("/web-assets/*", assets)
	r.Get("/*", serve)
}
func publicServer(r chi.Router, path string) {
	r.Get(path+"*", static)
}
'''

ALLOWLIST = '''
var Sections = [...]struct{ ID, Title string }{
	{"general", "General"}, {"rules", "Metadata rules"},
}

func IsPage(path string) bool {
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return false
	}
	switch suffix {
	case "milestones", "rewind/share", "rewind/card.png", "chart/top/artists",
		"obsessions": // ISSUE-367
		return true
	}
	return path == "/admin/health" || len(parts) == 3 && parts[1] == "artist"
}

func Other() bool { return path == "/never" }
'''


class RouteTests(unittest.TestCase):
    def test_registered_reads_carry_the_prefix_of_their_route_blocks(self):
        self.assertEqual(scale_audit.registered_reads(ROUTES), [
            "/image/{image_id}/{filename}", "/apis/tunetrail/v1/config", "/apis/tunetrail/v1/profiles/{slug}", "/apis/tunetrail/v1/profiles/{slug}/export",
            "/apis/tunetrail/v1/health", "/apis/tunetrail/v1/listens", "/apis/listenbrainz/1/user/{user}/listens", "/web-assets/*", "/*", 'path+"*"'])

    def test_the_routes_of_the_checkout_are_read(self):
        found = scale_audit.registered_reads((scale_audit.ROOT / "engine/routes.go").read_text())
        for pattern in ("/apis/tunetrail/v1/stats", "/apis/listenbrainz/1/stats/user/{user}/genre-activity", "/apis/tunetrail/v1/profiles/{slug}/stats", "/*"):
            self.assertIn(pattern, found)
        self.assertFalse([pattern for pattern in found if "submit-listens" in pattern or "relay" in pattern])  # nothing that writes
        self.assertEqual([pattern for pattern in found if not pattern.startswith("/")], list(scale_audit.UNREAD))
        words = scale_audit.route_words((scale_audit.ROOT / "internal/webui/routing.go").read_text(), ["IsPage"])
        self.assertTrue({"milestones", "listens", "rewind/card.png", "chart/top/decades", "artist", "album", "track"} <= set(words))

    def test_route_words_are_the_path_literals_of_the_named_functions_only(self):
        self.assertEqual(scale_audit.route_words(ALLOWLIST, ["IsPage", "Sections"]),
                         ["milestones", "rewind/share", "rewind/card.png", "chart/top/artists", "obsessions", "/admin/health", "artist", "general", "rules"])
        with self.assertRaisesRegex(RuntimeError, "Missing is gone"):
            scale_audit.route_words(ALLOWLIST, ["Missing"])

    def test_links_are_the_local_addresses_of_a_document(self):
        document = '<a href="/ana/listens?period=week&amp;view=covers">x</a><a href="https://example.org/">y</a><a href="//evil.example/z">z</a>' \
                   '<link href="/web-assets/a.css"><a href="/ana/listens?period=week&amp;view=covers#top">again</a><a href="#top">top</a>'
        self.assertEqual(scale_audit.links(document), ["/ana/listens?period=week&view=covers", "/web-assets/a.css"])

    def test_a_shape_keeps_the_view_and_forgets_which_row(self):
        shape = scale_audit.shape
        self.assertEqual(shape("/ana/artist/731"), "/ana/artist/{id}")
        self.assertEqual(shape("/ana/artist/731"), shape("/ana/artist/9"))
        self.assertEqual(shape("/ana/listens?view=covers&page=7&tz=UTC&artist_id=3"), "/ana/listens?artist_id=…&page=…&view=covers")
        self.assertNotEqual(shape("/ana/listens?view=covers"), shape("/ana/listens?view=sessions"))
        self.assertNotEqual(shape("/ana/listens"), shape("/bruno/listens"))
        # A short period is one shape per page; the whole history keeps every view.
        self.assertEqual(shape("/ana/listens?period=week&view=covers&page=2"), "/ana/listens?period=week")
        self.assertEqual(shape("/ana/listens?period=all_time&view=covers"), "/ana/listens?period=all_time&view=covers")
        self.assertEqual(shape("/apis/listenbrainz/1/validate-token"), "/apis/listenbrainz/1/validate-token")

    def test_page_types_name_a_budget(self):
        expected = {"/": "directory", "/ana": "home", "/ana/chart/top/genres": "ranking", "/ana/obsessions": "ranking", "/ana/listens": "history",
                    "/ana/track/12": "item", "/ana/search": "search", "/ana/rewind": "rewind", "/ana/rewind/share": "rewind", "/ana/rewind/card.png": "card",
                    "/ana/milestones": "awards", "/ana/manage/track/12/edit": "management", "/admin/health": "administration", "/account/keys": "account",
                    "/login": "account", "/admin/profile/1/export": "export", "/apis/tunetrail/v1/profiles/ana/export": "export",
                    "/apis/listenbrainz/1/user/ana/listens": "json"}
        self.assertEqual({path: scale_audit.page_type(path) for path in expected}, expected)
        self.assertTrue(set(scale_audit.TYPES.values()) <= set(scale_audit.BUDGETS))

    def test_a_registered_read_is_filled_for_each_profile_or_reported(self):
        fill, slugs = scale_audit.fill, ("ana", "bruno")
        self.assertEqual(fill("/apis/tunetrail/v1/config", slugs), ["/apis/tunetrail/v1/config"])
        self.assertEqual(fill("/apis/tunetrail/v1/profiles/{slug}/stats", slugs), ["/apis/tunetrail/v1/profiles/ana/stats", "/apis/tunetrail/v1/profiles/bruno/stats"])
        self.assertEqual(fill("/apis/tunetrail/v1/display", slugs), ["/apis/tunetrail/v1/display?user=ana", "/apis/tunetrail/v1/display?user=bruno"])
        self.assertEqual(len(fill("/apis/listenbrainz/1/stats/user/{user}/artists", slugs)), 4)
        self.assertIsNone(fill("/apis/tunetrail/v1/things/{thing_id}", slugs))

    def test_what_the_router_knows_must_be_requested_or_excluded(self):
        registrations = ["/apis/tunetrail/v1/config", "/apis/tunetrail/v1/profiles/{slug}/stats", "/apis/tunetrail/v1/display/events", "/web-assets/*", "/*", 'path+"*"']
        words = ["milestones", "rewind/card.png", "/admin/health", "events", "apis"]
        requested = ["/apis/tunetrail/v1/config", "/apis/tunetrail/v1/profiles/ana/stats?x=1", "/ana/milestones", "/ana/rewind/card.png?year=2026", "/admin/health?tab=inbox"]
        self.assertEqual(scale_audit.uncovered(registrations, words, requested), [])
        missing = scale_audit.uncovered(registrations + ["/apis/tunetrail/v1/new"], words + ["badges"], requested[1:])
        self.assertEqual([name for name, _ in missing], ["/apis/tunetrail/v1/config", "/apis/tunetrail/v1/new", "badges"])
        self.assertEqual(scale_audit.excluded("/ana/events"), scale_audit.excluded("/apis/tunetrail/v1/display/events"))
        self.assertIsNone(scale_audit.excluded("/ana/listens"))


class Pages:
    """A site of four pages and one link to an absent one."""

    name = "visitor"
    site = {"/": '<a href="/ana">a</a><a href="/ana/artist/1">1</a><a href="/ana/artist/2">2</a>', "/ana": '<a href="/ana/gone">gone</a><a href="/">up</a>',
            "/ana/artist/1": "one", "/ana/artist/2": "two"}

    def __init__(self):
        self.asked = []

    def get(self, url):
        self.asked.append(url)
        return (200, "text/html", self.site[url].encode(), .001) if url in self.site else (404, "text/html", b"", .001)


class RequestTests(unittest.TestCase):
    def test_discovery_asks_one_address_per_shape_and_reports_the_broken_link(self):
        client = Pages()
        found, broken = scale_audit.discover(client, ["/", "/guess"], 100)
        self.assertEqual(found, {"/": "/", "/ana": "/ana", "/ana/artist/{id}": "/ana/artist/1"})
        self.assertEqual(client.asked, ["/", "/guess", "/ana", "/ana/artist/1", "/ana/gone"])
        # The guessed address is dropped in silence; the linked one is a finding.
        self.assertEqual(broken, [{"url": "/ana/gone", "status": 404, "identity": "visitor", "linked_from": "/ana"}])

    def test_the_repeated_time_is_the_median_and_a_changed_status_is_shown(self):
        times = iter([.9, .2, .1, .3])
        client = type("Client", (), {"name": "visitor", "get": lambda self, url: (200, "text/html", b"12345", next(times))})()
        row, = scale_audit.measure(client, {"/ana": "/ana"}, 3, 2000, lambda _: None)
        self.assertEqual((row["cold_ms"], row["repeated_ms"], row["bytes"], row["type"], row["status"]), (900.0, 200.0, 5, "home", 200))

    def test_an_address_that_only_answers_slowly_is_repeated_once(self):
        asked = []
        client = type("Client", (), {"name": "visitor", "get": lambda self, url: asked.append(url) or (200, "", b"", 3.0 if url == "/ana/artist/1" else .01)})()
        slow, quick = scale_audit.measure(client, {"/ana/artist/{id}": "/ana/artist/1", "/ana": "/ana"}, 3, 2000, lambda _: None)
        self.assertEqual((slow["repeated"], slow["repeated_ms"], len(quick["repeated"])), ([3000.0], 3000.0, 3))
        self.assertEqual(asked.count("/ana/artist/1"), 2)

    def test_the_administrator_requests_what_the_visitor_was_refused_and_one_address_per_page(self):
        plan = {key: key for key in ("/ana", "/ana?period=week", "/ana/listens", "/admin/health", "/admin/health?tab=inbox",
                                     "/apis/listenbrainz/1/user/ana/listens?count=…", "/apis/tunetrail/v1/stats")}
        visitor = [{"route": key, "status": 303 if key.startswith("/admin") else 409 if key.endswith("/stats") else 200} for key in plan]
        self.assertEqual(list(scale_audit.signed_in(plan, visitor)), ["/ana", "/ana/listens", "/admin/health", "/admin/health?tab=inbox",
                                                                     "/apis/listenbrainz/1/user/ana/listens?count=…", "/apis/tunetrail/v1/stats"])

    def test_a_row_is_judged_against_the_budget_of_its_type(self):
        row = {"type": "home", "status": 200, "cold_ms": 1000.0, "repeated_ms": 300.0}
        self.assertIsNone(scale_audit.judge(row))
        self.assertEqual(scale_audit.judge({**row, "cold_ms": 1000.4, "repeated_ms": 301.0}), "cold 1000 ms > 1000, repeated 301 ms > 300")
        self.assertEqual(scale_audit.judge({**row, "type": "json", "cold_ms": 400.0, "repeated_ms": 151.0}), "repeated 151 ms > 150")
        self.assertIsNone(scale_audit.judge({**row, "type": "export", "cold_ms": 4000.0, "repeated_ms": 4000.0}))
        # A redirect is an answer; an error was not timed and is listed apart.
        self.assertEqual(scale_audit.judge({**row, "status": 303, "cold_ms": 2000.0}), "cold 2000 ms > 1000")
        self.assertIsNone(scale_audit.judge({**row, "status": 500, "cold_ms": 9000.0}))
        self.assertIsNone(scale_audit.judge({**row, "status": "timeout", "cold_ms": 120000.0}))

    def test_trace_replay_matches_request_id_and_explains_only_budget_misses(self):
        with tempfile.TemporaryDirectory() as directory:
            database = Path(directory) / "db.sqlite"
            with closing(sqlite3.connect(database)) as conn, closing(seeded()) as fixture:
                fixture.backup(conn)
            log = Path(directory) / "server.log"
            wanted = {"message": "request_sql", "request_id": "matching", "statement_count": 3, "omitted": 1,
                      "statements": [{"sql": "SELECT username FROM users WHERE id=?", "total_ns": 2000000, "count": 2}]}
            log.write_text(json.dumps({**wanted, "statements": []}) + "\n")
            client = Mock()

            def replay(url):
                self.assertIn("/stats/user/", url)
                with log.open("a") as stream:
                    stream.write(json.dumps({**wanted, "request_id": "different"}) + "\n")
                return 200, "application/json", b"{}", 0.002, "matching"

            client.get_with_request_id.side_effect = replay
            slow = {"type": "json", "status": 200, "cold_ms": 2, "repeated_ms": None,
                    "identity": "administrator", "url": "/apis/listenbrainz/1/stats/user/ana/artists"}
            fast = {**slow, "cold_ms": 0.1, "url": "/other"}
            with patch.dict(scale_audit.BUDGETS, {"json": (1, 1)}):
                over = [row for row in (slow, fast) if scale_audit.judge(row)]
            def flush_log(_):
                with log.open("a") as stream:
                    stream.write(json.dumps(wanted) + "\n")

            with patch.object(scale_audit.time, "sleep", side_effect=flush_log):
                scale_audit.diagnose(client, over, database, log)
            client.get_with_request_id.assert_called_once_with(slow["url"])
            report = scale_audit.sql_report(over)
            self.assertIn("2.000 ms total", report)
            self.assertIn("1 omitted", report)
            self.assertIn("SELECT username FROM users WHERE id=?", report)
            self.assertIn("SEARCH users USING INTEGER PRIMARY KEY", report)
            self.assertNotIn("/other", report)

    def test_explain_never_runs_a_write_and_surfaces_missing_tables(self):
        with closing(seeded()) as conn:
            self.assertIn("plan", scale_audit.explain(conn, "UPDATE users SET username=? WHERE id=?"))
            self.assertEqual([("ana",)], conn.execute("SELECT username FROM users WHERE id=1").fetchall())
            self.assertIn("plan_error", scale_audit.explain(conn, "SELECT * FROM missing"))

    def test_a_path_that_only_answered_errors_is_not_measured(self):
        rows = [{"route": "/ana/rewind?year=…", "status": 400}, {"route": "/ana/rewind", "status": 200}, {"route": "/admin", "status": 303},
                {"route": "/apis/x", "status": 409}, {"route": "/apis/x", "status": "timeout"}]
        self.assertEqual(scale_audit.unmeasured(rows), {"/apis/x": ["409", "timeout"]})

    def test_the_tables_put_the_slowest_first_and_summarize_each_type(self):
        rows = [{"route": "/ana", "identity": "visitor", "type": "home", "status": 200, "cold_ms": 40.0, "repeated_ms": 20.0, "bytes": 10, "over": None},
                {"route": "/ana?period=week", "identity": "visitor", "type": "home", "status": 200, "cold_ms": 60.0, "repeated_ms": 500.0, "bytes": 10,
                 "over": "repeated 500 ms > 300"},
                {"route": "/admin", "identity": "visitor", "type": "administration", "status": 500, "cold_ms": 900.0, "repeated_ms": 900.0, "bytes": 0, "over": None}]
        self.assertEqual([row["route"] for row in scale_audit.slowest_first(rows)], ["/admin", "/ana?period=week", "/ana"])
        self.assertIn("| home | 2 | 1000 / 300 | 50 | 260 | 60 | 500 | 1 |", scale_audit.by_type(rows))
        self.assertNotIn("administration", scale_audit.by_type(rows))  # the error is not a timing
        self.assertIn("| `/ana?period=week` | visitor | home | 200 | 60.0 | 500.0 | 10 | repeated 500 ms > 300 |", scale_audit.table(rows))
        rows[1]["url"] = "/ana?period=week"
        self.assertEqual(scale_audit.over_by_path(rows).splitlines()[2:], ["| `/ana` | home | 1000 / 300 | 60 | 500 | 1 | `/ana?period=week` |"])


if __name__ == "__main__":
    unittest.main()
