"""Guard the arithmetic and the parsing of the idle CPU check without starting a TuneTrail server."""
import json
import tempfile
import threading
import time
import unittest
import urllib.error
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from unittest.mock import patch

import idle_cpu


class CounterTests(unittest.TestCase):
    def test_linux_counters_survive_a_command_with_spaces_and_parentheses(self):
        # After the command: state, 10 fields, utime=150, stime=50, 4 fields, threads=7.
        stat = "4242 (tune trail) (x)) S 1 2 3 4 5 6 7 8 9 10 150 50 0 0 20 0 7 0 100"
        status = "Name:\ttunetrail\nvoluntary_ctxt_switches:\t900\nnonvoluntary_ctxt_switches:\t30\n"
        io = "rchar: 1\nsyscr: 400\nsyscw: 25\n"
        self.assertEqual(idle_cpu.linux_counters(stat, status, io, 100),
                         {"cpu_ns": 2_000_000_000, "wakeups": 900, "syscalls": 425, "switches": 930, "threads": 7})
        # An unreadable io file only loses the system calls.
        self.assertEqual(idle_cpu.linux_counters(stat, status, "", 100)["syscalls"], 0)

    def test_rates_are_per_elapsed_second_of_the_two_samples(self):
        before = {"at": 100.0, "cpu_ns": 5_000_000_000, "wakeups": 1000, "syscalls": 2000, "switches": 3000, "threads": 9}
        after = {"at": 160.0, "cpu_ns": 5_600_000_000, "wakeups": 2200, "syscalls": 2600, "switches": 3030, "threads": 11}
        self.assertEqual(idle_cpu.rates(before, after),
                         {"seconds": 60.0, "cpu_ms": 600.0, "cpu_percent": 1.0, "wakeups_per_s": 20.0, "syscalls_per_s": 10.0,
                          "switches_per_s": 0.5, "threads": 11})

    def test_this_process_can_be_read_and_its_time_only_grows(self):
        first = idle_cpu.counters(idle_cpu.os.getpid())
        sum(range(200_000))
        second = idle_cpu.counters(idle_cpu.os.getpid())
        self.assertGreaterEqual(second["cpu_ns"], first["cpu_ns"])
        self.assertGreater(second["at"], first["at"])
        self.assertGreaterEqual(second["threads"], 1)

    def test_verdict_uses_the_median_and_includes_the_target(self):
        self.assertEqual(idle_cpu.verdict([0.2, 0.3, 4.0], 1.0), "ok")
        self.assertEqual(idle_cpu.verdict([0.2, 1.5, 4.0], 1.0), "above target")
        self.assertEqual(idle_cpu.verdict([1.0], 1.0), "ok")


class ParsingTests(unittest.TestCase):
    def test_health_metrics_reads_totals_sources_and_backlogs(self):
        document = """<a><span>Pending reviews: 3</span></a><a><span>Pending Outbox deliveries: 12</span></a>
            <dl class="ingestion-enrichment-metrics"> <dt>Completed</dt><dd>400 / 420</dd> <dt>Pending</dt><dd>5</dd>
            <dt>Waiting for provider limit</dt><dd>0</dd> <dt>Failed</dt><dd>15</dd> </dl>
            <ul> <li>Navidrome — Unavailable ; Failures: 0</li><li>MusicBrainz — Available; Failures: <b>15</b></li></ul>"""
        self.assertEqual(idle_cpu.health_metrics(document), {
            "enrichment": {"Completed": "400 / 420", "Pending": "5", "Waiting for provider limit": "0", "Failed": "15"},
            "sources": ["Navidrome — Unavailable ; Failures: 0", "MusicBrainz — Available; Failures: 15"],
            "pending_reviews": 3, "pending_deliveries": 12})
        self.assertEqual(idle_cpu.health_metrics("<p>signed out</p>"), {})

    def test_unfinished_adds_what_the_queue_still_has_to_work(self):
        health = {"enrichment": {"Completed": "6496 / 12243", "Pending": "5240", "Processing": "0", "Waiting for provider limit": "1", "Failed": "506"}}
        self.assertEqual(idle_cpu.unfinished(health), 5241)
        self.assertEqual(idle_cpu.unfinished({"enrichment": {"Completed": "400 / 400", "Pending": "0", "Failed": "79"}}), 0)
        self.assertEqual(idle_cpu.unfinished(None), 0)

    def test_page_version_drops_the_asset_generation(self):
        self.assertEqual(idle_cpu.page_version(f'<body data-ui-generation="0.1.11-{"ab" * 32}">'), "0.1.11")
        self.assertIsNone(idle_cpu.page_version("<body>"))

    def test_other_clients_skips_the_server_and_this_script(self):
        fields = "p80980\ncapi\np22370\ncGoogle\np555\ncPython\np22370\ncGoogle\n"
        self.assertEqual(idle_cpu.other_clients(fields, {80980, 555}), ["Google(22370)"])
        self.assertEqual(idle_cpu.other_clients("", {1}), [])

    def test_log_counts_start_at_the_offset_and_ignore_colours(self):
        with tempfile.TemporaryDirectory() as directory:
            log = Path(directory) / "server.log"
            old = b"\x1b[32mINF\x1b[0m > Received GET /apis/tunetrail/v1/health - Responded with 200\n"
            log.write_bytes(old + old
                            + b"\x1b[90mnow\x1b[0m \x1b[33mWRN\x1b[0m > Enrichment work could not be stored\n"
                            + b"now INF > Received GET /default?period=all_time - Responded with 200\n")
            self.assertEqual(idle_cpu.log_counts(log, 0), {"probes_logged": 2, "warnings": 1})
            self.assertEqual(idle_cpu.log_counts(log, len(old)), {"probes_logged": 1, "warnings": 1})

    def test_worker_counts_only_use_complete_debug_buckets_in_the_window(self):
        with tempfile.TemporaryDirectory() as directory:
            log = Path(directory) / "server.log"
            one = {"steps": 2, "found": 1, "signal": 1, "due": 1, "ceiling": 1, "statements": 6}
            event = {"message": "worker_activity", "interval_seconds": 60, "workers": {"outbox": one}}
            bucket = json.dumps(event).encode() + b"\n"
            unrelated = b'{"message":"request_sql"}\n'
            log.write_bytes(bucket + unrelated + bucket * 3)
            start, end = len(bucket), len(bucket) * 4 + len(unrelated) - 1
            self.assertEqual(idle_cpu.worker_counts(log, start, end),
                             {"worker_interval_s": 120, "workers": {"outbox": {key: 2 * value for key, value in one.items()}}})
            self.assertEqual(idle_cpu.worker_counts(log, 0, len(bucket) - 1), {})
            self.assertEqual(idle_cpu.worker_counts(log, start, 0), {})


class FixtureTests(unittest.TestCase):
    def fixture(self, name, listens=10):
        fixture = idle_cpu.Fixture.__new__(idle_cpu.Fixture)  # no server and no source are started
        fixture.name, fixture.listens = name, listens
        return fixture

    def test_ready_waits_for_admission_and_for_the_state_itself(self):
        queue = lambda listens, **jobs: {"listens": listens, "jobs": jobs, "next_retry_s": None}
        self.assertFalse(self.fixture("drained").ready(queue(9, absent=9)))
        self.assertFalse(self.fixture("drained").ready(queue(10, absent=9, working=1)))
        self.assertTrue(self.fixture("drained").ready(queue(10, absent=10)))
        self.assertFalse(self.fixture("drained").ready(queue(10, absent=9, failed=1)))
        self.assertTrue(self.fixture("failed").ready(queue(10, failed=10)))
        self.assertFalse(self.fixture("failed").ready(queue(10, absent=10)))
        self.assertTrue(self.fixture("active").ready(queue(10, absent=2, pending=8)))
        self.assertFalse(self.fixture("active").ready(queue(10, absent=10)))

    def test_describe_reports_a_window_that_left_its_state(self):
        with tempfile.TemporaryDirectory() as directory:
            (Path(directory) / "server.log").write_bytes(b"")
            context = lambda requests, retry=None, wal=1, **jobs: {
                "queue": {"listens": 10, "jobs": jobs, "next_retry_s": retry}, "source_requests": requests, "log": 0, "wal": wal}

            def problem(name, before, after):
                fixture = self.fixture(name)
                fixture.server = type("Server", (), {"directory": Path(directory)})()
                return fixture.describe(before, after)

            self.assertIsNone(problem("active", context(5, pending=9), context(65, pending=3))["problem"])
            self.assertEqual(problem("active", context(5, pending=9), context(5, pending=9))["problem"], "the queue stopped being worked")
            self.assertEqual(problem("active", context(5, pending=1), context(6, absent=10))["problem"], "the queue stopped being worked")
            self.assertIsNone(problem("drained", context(5, absent=10), context(5, absent=10))["problem"])
            self.assertEqual(problem("drained", context(5, absent=10), context(5, absent=9, pending=1))["problem"], "work appeared in an idle queue")
            waiting = problem("failed", context(9, retry=7000, failed=10), context(9, retry=6940, wal=2, failed=10))
            self.assertEqual((waiting["problem"], waiting["source_requests"], waiting["db_written"], waiting["queue"]), (None, 0, True, {"failed": 10}))
            self.assertEqual(problem("failed", context(9, retry=30, failed=10), context(9, retry=-30, failed=10))["problem"], "a retry came due")

    def test_listens_spread_over_artists_and_albums(self):
        first, other = idle_cpu.listen(1700000000, 0), idle_cpu.listen(1700000000, 41, "Wake")
        self.assertEqual(first["track_metadata"]["track_name"], "Idle Song 0")
        self.assertEqual((other["track_metadata"]["artist_name"], other["track_metadata"]["release_name"], other["track_metadata"]["track_name"]),
                         ("Idle Artist 1", "Idle Album 5", "Wake"))


class Target:
    """A measured process whose counters advance by a fixed step on every read."""

    def __init__(self, name, cpu_ms, pid=1):
        self.name, self.cpu_ms, self.number, self.probes, self.reads = name, cpu_ms, pid, 0, 0

    def pid(self):
        return self.number

    def probe(self):
        self.probes += 1

    def context(self):
        return {}

    def describe(self, before, after):
        return {"problem": None}


class MeasureTests(unittest.TestCase):
    def measure(self, targets, windows, seconds, probe_every):
        def counters(pid):
            target = next(target for target in targets if target.number == pid)
            target.reads += 1
            return target.cpu_ms is not None and {"at": float(target.reads), "cpu_ns": target.reads * target.cpu_ms * 1_000_000, "wakeups": 0, "syscalls": 0,
                                                 "switches": 0, "threads": 1}
        with patch.object(idle_cpu, "counters", counters):
            return idle_cpu.measure(targets, "none", windows, seconds, probe_every, lambda _: None)

    def test_every_target_gets_every_window_and_the_probes(self):
        busy, quiet = Target("failed", 50, pid=1), Target("drained", 2, pid=2)
        rows = self.measure([busy, quiet], 2, 0.2, 0.1)
        self.assertEqual([(row["state"], row["window"]) for row in rows], [("failed", 1), ("drained", 1), ("failed", 2), ("drained", 2)])
        # The fake clock moves one second per read, so the step is the use of one second.
        self.assertEqual({row["cpu_percent"] for row in rows if row["state"] == "failed"}, {5.0})
        self.assertEqual({row["cpu_percent"] for row in rows if row["state"] == "drained"}, {0.2})
        self.assertEqual([row["probes"] for row in rows], [2, 2, 2, 2])
        self.assertEqual((busy.probes, quiet.probes), (4, 4))
        summary = idle_cpu.summarize(rows, 1.0)
        self.assertEqual([(entry["state"], entry["verdict"], entry["median"]) for entry in summary], [("failed", "above target", 5.0), ("drained", "ok", 0.2)])

    def test_no_probe_is_sent_when_the_interval_is_zero_and_a_lost_process_is_reported(self):
        gone = Target("running", None)
        rows = self.measure([gone], 1, 0.05, 0)
        self.assertEqual((gone.probes, rows[0]["probes"], rows[0]["problem"]), (0, 0, "the process could not be read"))
        summary = idle_cpu.summarize(rows, 1.0)
        self.assertEqual((summary[0]["windows"], summary[0]["problems"]), (0, ["the process could not be read"]))
        self.assertIn("no data; the process could not be read", idle_cpu.markdown({"summary": summary}))

    def test_the_active_state_is_never_judged(self):
        rows = self.measure([Target("active", 300)], 1, 0.05, 0)
        self.assertEqual(idle_cpu.summarize(rows, 1.0)[0]["verdict"], "not judged")


class LoopbackTests(unittest.TestCase):
    def test_sources_answer_no_match_or_fail_and_remember_the_request(self):
        for fail, status in ((False, 200), (True, 500)):
            sources = idle_cpu.Sources(fail=fail)
            began = time.time()
            try:
                with urllib.request.urlopen(sources.url + "/ws/2/recording?query=recording%3A%22Wake+Song%22") as response:
                    answered, body = response.status, response.read()
            except urllib.error.HTTPError as error:
                with error:
                    answered, body = error.code, error.read()
            finally:
                sources.close()
            self.assertEqual((answered, body), (status, b'{"count":0,"recordings":[]}'))
            self.assertEqual(sources.count(), 1)
            self.assertIsNotNone(sources.first('recording:"Wake Song"', began))
            self.assertIsNone(sources.first("Other", began))
            self.assertIsNone(sources.first("Wake Song", time.time() + 60))

    def test_quiet_page_reads_the_document_once_and_keeps_the_stream_open(self):
        requests, release = [], threading.Event()

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                requests.append((self.path, self.headers.get("Cookie")))
                self.send_response(200)
                self.end_headers()
                if self.path.endswith("/events"):
                    self.wfile.write(b"retry: 5000\n\nevent: now-playing\ndata: idle\n\n: ping\n\n")
                    self.wfile.flush()
                    release.wait(10)  # a stream stays open until the tab goes away
                else:
                    self.wfile.write(b'<body data-ui-generation="9.9.9-' + b"0" * 64 + b'">')

            def log_message(self, *_):
                pass

        server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        page = idle_cpu.QuietPage(f"http://127.0.0.1:{server.server_port}", "ana")
        try:
            page.start()
            deadline = time.monotonic() + 10
            while not page.pings and time.monotonic() < deadline:
                time.sleep(0.01)
            began = time.monotonic()
            page.close()
            self.assertLess(time.monotonic() - began, 4, "closing must not wait for the stream to end")
        finally:
            release.set()
            server.shutdown()
            server.server_close()
        self.assertEqual((page.status, page.version, page.streams, page.events, page.pings), (200, "9.9.9", 1, 1, 1))
        self.assertEqual([path for path, _ in requests], ["/ana?period=all_time", "/ana/events"])
        self.assertFalse(page.is_alive())


if __name__ == "__main__":
    unittest.main()
