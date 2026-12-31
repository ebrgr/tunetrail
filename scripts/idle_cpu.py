#!/usr/bin/env python3
"""Measure the idle CPU of the server (#58): process CPU time per elapsed time, in repeated windows.

run     builds the binary and starts three disposable servers on loopback, one per queue state:
          active   enrichment working through a queue at the default pace
          drained  every lookup finished and no retry scheduled
          failed   every lookup failed, with the retries hours away
        Each one receives fictional listens through the ListenBrainz API. The only source left enabled
        is MusicBrainz, pointed at a stand-in inside this script, so nothing leaves the machine and
        neither .env nor .local/tunetrail is read. The three run side by side, first without a client
        and then with one quiet all-time profile page that keeps its event stream open. At the end a
        new listen is sent to the idle ones to time how fast the workers wake.
attach  measures a server that is already running, found by its listening port. It signs in, reads the
        health page, opens the profile page and signs out; it never submits or changes anything else.
receipts measures a generated Spotify file import and live ListenBrainz acknowledgments during it.

The report includes operating system process counters and, when structured debug logs are
available, SQL executions, steps and wakeups by worker. Minute buckets are attributed to the
measurement window in which they were emitted.

Usage: python3 scripts/idle_cpu.py run [--windows N] [--output report.json]
       IDLE_CPU_PASSWORD=... python3 scripts/idle_cpu.py attach --port 4110 --user NAME
Not part of `make check`: a run takes a few minutes and needs a quiet machine.
"""
import argparse
from concurrent.futures import ThreadPoolExecutor
import ctypes
import getpass
import http.client
import http.cookiejar
import json
import math
import os
import platform
import re
import socket
import sqlite3
import statistics
import subprocess
import sys
import tempfile
import threading
import time
import urllib.parse
import urllib.request
from contextlib import closing
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import validate_multiuser as validation

ROOT = validation.ROOT
HEALTH = validation.WEB + "/health"
STATES = ("active", "drained", "failed")
IDLE_STATES = ("drained", "failed", "running")  # the target applies to these; "active" is the contrast
# The pace that only prepares a state; every measured process runs with the default settings.
FAST = {"TUNETRAIL_MUSICBRAINZ_RATE_LIMIT": "100", "TUNETRAIL_ENRICHMENT_MUSICBRAINZ_RATE": "100",
        "TUNETRAIL_ENRICHMENT_MUSICBRAINZ_PER_MINUTE": "6000"}
# The server admits about this many imported listens per second, which bounds the preparation.
ADMISSION_PER_SECOND = 32


# --- process counters -------------------------------------------------------------------------

def linux_counters(stat, status, io, ticks):
    """Parse /proc/<pid>/stat, status and io. Linux does not count wakeups, so the voluntary context
    switches stand in for them, and only read and write calls are counted as system calls."""
    fields = stat.rsplit(")", 1)[1].split()  # the command name may contain spaces and parentheses
    numbers = {}
    for line in (status + "\n" + io).splitlines():
        key, _, value = line.partition(":")
        if value.split()[:1] and value.split()[0].isdigit():
            numbers[key.strip()] = int(value.split()[0])
    voluntary = numbers.get("voluntary_ctxt_switches", 0)
    return {"cpu_ns": (int(fields[11]) + int(fields[12])) * 1_000_000_000 // ticks, "wakeups": voluntary,
            "syscalls": numbers.get("syscr", 0) + numbers.get("syscw", 0),
            "switches": voluntary + numbers.get("nonvoluntary_ctxt_switches", 0), "threads": int(fields[17])}


class _RUsage(ctypes.Structure):  # rusage_info_v2 of <sys/resource.h>
    _fields_ = [("uuid", ctypes.c_uint8 * 16)] + [(name, ctypes.c_uint64) for name in (
        "user_time", "system_time", "pkg_idle_wkups", "interrupt_wkups", "pageins", "wired_size", "resident_size",
        "phys_footprint", "proc_start_abstime", "proc_exit_abstime", "child_user_time", "child_system_time",
        "child_pkg_idle_wkups", "child_interrupt_wkups", "child_pageins", "child_elapsed_abstime",
        "diskio_bytesread", "diskio_byteswritten")]


class _TaskInfo(ctypes.Structure):  # proc_taskinfo of <sys/proc_info.h>
    _fields_ = [(name, ctypes.c_uint64) for name in ("virtual_size", "resident_size", "total_user", "total_system",
                                                     "threads_user", "threads_system")] + \
               [(name, ctypes.c_int32) for name in ("policy", "faults", "pageins", "cow_faults", "messages_sent",
                                                    "messages_received", "syscalls_mach", "syscalls_unix", "csw",
                                                    "threadnum", "numrunning", "priority")]


class _Timebase(ctypes.Structure):
    _fields_ = [("numer", ctypes.c_uint32), ("denom", ctypes.c_uint32)]


def darwin_counters(pid):
    """Read libproc. The times come in Mach time units, which are not nanoseconds on Apple silicon."""
    lib = ctypes.CDLL("/usr/lib/libproc.dylib")
    base, usage, task = _Timebase(), _RUsage(), _TaskInfo()
    ctypes.CDLL("/usr/lib/libSystem.dylib").mach_timebase_info(ctypes.byref(base))
    if lib.proc_pid_rusage(pid, 2, ctypes.byref(usage)) != 0:
        return None
    if lib.proc_pidinfo(pid, 4, ctypes.c_uint64(0), ctypes.byref(task), ctypes.sizeof(task)) != ctypes.sizeof(task):
        return None
    return {"cpu_ns": (usage.user_time + usage.system_time) * base.numer // base.denom,
            "wakeups": usage.pkg_idle_wkups + usage.interrupt_wkups, "syscalls": task.syscalls_unix + task.syscalls_mach,
            "switches": task.csw, "threads": task.threadnum}


def counters(pid):
    """Cumulative counters of one process with the moment they were read, or None when it is gone."""
    if sys.platform == "darwin":
        values = darwin_counters(pid)
    else:
        try:
            proc = Path("/proc") / str(pid)
            try:
                io = (proc / "io").read_text()
            except OSError:
                io = ""  # needs the same user and no hardening; the rest still works
            values = linux_counters((proc / "stat").read_text(), (proc / "status").read_text(), io, os.sysconf("SC_CLK_TCK"))
        except OSError:
            values = None
    return values and {**values, "at": time.monotonic()}


def rates(before, after):
    """The figures of one window from two cumulative samples."""
    seconds = after["at"] - before["at"]
    cpu = after["cpu_ns"] - before["cpu_ns"]
    per_second = lambda name: round((after[name] - before[name]) / seconds, 2)
    return {"seconds": round(seconds, 1), "cpu_ms": round(cpu / 1e6, 1), "cpu_percent": round(100 * cpu / (seconds * 1e9), 3),
            "wakeups_per_s": per_second("wakeups"), "syscalls_per_s": per_second("syscalls"),
            "switches_per_s": per_second("switches"), "threads": after["threads"]}


def verdict(percents, target):
    """Sustained use is judged on the median, so one busy window among several does not decide alone."""
    return "ok" if statistics.median(percents) <= target else "above target"


# --- fixtures seen from outside ---------------------------------------------------------------

class Sources:
    """Loopback stand-in for MusicBrainz: every search finds nothing, or every request fails."""

    def __init__(self, fail=False):
        self.hits, self.lock, self.fail = [], threading.Lock(), fail
        owner = self

        class Handler(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def do_GET(self):
                with owner.lock:
                    owner.hits.append((time.time(), urllib.parse.unquote_plus(self.path)))
                body = b'{"count":0,"recordings":[]}'
                self.send_response(500 if owner.fail else 200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *_):
                pass

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.server.handle_error = lambda *_: None  # a server that stops resets its idle connections
        self.url = f"http://127.0.0.1:{self.server.server_port}"
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def count(self):
        with self.lock:
            return len(self.hits)

    def first(self, text, after):
        """When the first request mentioning text arrived after the given moment, or None."""
        with self.lock:
            return next((at for at, path in self.hits if at >= after and text in path), None)

    def close(self):
        self.server.shutdown()
        self.server.server_close()


class QuietPage(threading.Thread):
    """One browser tab left on a profile page: the document once, then its event stream, reopened
    after the server ends it, as assets/js/live.js does. Nothing is playing, so no fragment is asked."""

    def __init__(self, origin, slug, cookies=None):
        super().__init__(daemon=True)
        self.origin, self.slug, self.cookies = origin, slug, cookies if cookies is not None else http.cookiejar.CookieJar()
        self.stopped, self.connection, self.socket = threading.Event(), None, None
        self.status = self.version = None
        self.streams = self.events = self.pings = 0

    def run(self):
        opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(self.cookies))
        try:
            with opener.open(f"{self.origin}/{self.slug}?period=all_time", timeout=120) as page:
                self.status, self.version = page.status, page_version(page.read().decode("utf-8", "replace"))
        except OSError as error:
            self.status = getattr(error, "code", str(error))
            return
        address = urllib.parse.urlsplit(self.origin)
        cookie = "; ".join(f"{c.name}={c.value}" for c in self.cookies)
        while not self.stopped.is_set():
            try:
                # The server pings every 25 s; a silent minute means the stream is gone.
                # The socket is kept here because the connection drops its own reference when the
                # answer has no declared length, and close() must still be able to interrupt the read.
                self.socket = socket.create_connection((address.hostname, address.port), timeout=60)
                self.connection = http.client.HTTPConnection(address.hostname, address.port)
                self.connection.sock = self.socket
                self.connection.request("GET", f"/{self.slug}/events", headers={"Accept": "text/event-stream", "Cookie": cookie})
                response = self.connection.getresponse()
                if response.status == 200:
                    self.streams += 1
                    for line in response:
                        self.events += line.startswith(b"event:")
                        self.pings += line.startswith(b": ping")
            except (OSError, http.client.HTTPException):
                pass
            self.stopped.wait(5)  # the stream tells the browser to wait five seconds before reopening

    def close(self):
        self.stopped.set()
        try:
            self.socket.shutdown(socket.SHUT_RDWR)
        except (AttributeError, OSError):
            pass
        self.join(timeout=5)


def page_version(document):
    """The version a page states about its server."""
    match = re.search(r'data-ui-generation="(.+?)-[0-9a-f]{16,}"', document)
    return match[1] if match else None


def health_metrics(document):
    """The queue numbers of the administrative health page: enrichment totals, sources and backlogs."""
    text = lambda fragment: re.sub(r"\s+", " ", re.sub(r"<[^>]+>", "", fragment)).strip()
    found = {}
    block = re.search(r'<dl class="ingestion-enrichment-metrics">(.*?)</dl>\s*(<ul>.*?</ul>)?', document, re.S)
    if block:
        found["enrichment"] = {text(k): text(v) for k, v in re.findall(r"<dt>(.*?)</dt>\s*<dd>(.*?)</dd>", block[1], re.S)}
        found["sources"] = [text(item) for item in re.findall(r"<li>(.*?)</li>", block[2] or "", re.S)]
    for key, label in (("pending_reviews", "Pending reviews"), ("pending_deliveries", "Pending Outbox deliveries")):
        match = re.search(label + r":\s*(\d+)", document)
        if match:
            found[key] = int(match[1])
    return found


def unfinished(health):
    """How many tracks the health page still shows as pending, in progress or waiting for a source.
    The labels are the English ones, which is what the page answers to a client that asks no language."""
    numbers = (health or {}).get("enrichment", {})
    return sum(int(numbers[key]) for key in ("Pending", "Processing", "Waiting for provider limit") if numbers.get(key, "").isdigit())


def structured_events(path, offset, message, end=None):
    """Read complete structured events appended to a server log between two offsets."""
    with open(path, "rb") as log:
        log.seek(offset)
        while end is None or log.tell() < end:
            line = log.readline() if end is None else log.readline(end - log.tell())
            if not line.endswith(b"\n"):
                break
            if message.encode() not in line:
                continue
            try:
                event = json.loads(line)
            except (ValueError, UnicodeError):
                continue
            if isinstance(event, dict) and event.get("message") == message:
                yield event


def worker_counts(path, start, end=None):
    """Sum the server's minute buckets ending during the sample, with their coverage."""
    totals, seconds = {}, 0
    if end is not None and end < start:
        return {}
    for event in structured_events(path, start, "worker_activity", end):
        seconds += event["interval_seconds"]
        for name, counts in event["workers"].items():
            total = totals.setdefault(name, {})
            for field, value in counts.items():
                total[field] = total.get(field, 0) + value
    return {"workers": totals, "worker_interval_s": seconds} if seconds else {}


def log_counts(path, offset, end=None):
    """Count health responses and warnings in console or structured logs after offset."""
    with open(path, "rb") as log:
        log.seek(offset)
        chunk = log.read() if end is None else log.read(max(0, end - offset))
    lines = [re.sub(rb"\x1b\[[0-9;]*m", b"", line) for line in chunk.splitlines()]
    return {"probes_logged": sum(b"Received GET " + HEALTH.encode() in line for line in lines),
            "warnings": sum(any(marker in line for marker in (b" WRN ", b" ERR ", b'"level":"warn"', b'"level":"error"')) for line in lines)}


def hardware():
    def sysctl(name):
        try:
            return subprocess.run(["sysctl", "-n", name], capture_output=True, text=True).stdout.strip()
        except OSError:
            return ""
    cpu = sysctl("machdep.cpu.brand_string") if sys.platform == "darwin" else ""
    if not cpu and Path("/proc/cpuinfo").exists():
        cpu = next((line.split(":", 1)[1].strip() for line in Path("/proc/cpuinfo").read_text().splitlines()
                    if line.startswith("model name")), "")
    return {"cpu": cpu or platform.processor(), "cores": os.cpu_count(), "machine": platform.machine(),
            "system": f"{platform.system()} {platform.release()}", "python": platform.python_version()}


# --- what is measured ------------------------------------------------------------------------

class Fixture:
    """One disposable server in one queue state, with its own stand-in source."""

    def __init__(self, name, binary, root, listens, tracks):
        self.name, self.listens, self.tracks = name, listens, tracks
        self.sources = Sources(fail=name == "failed")
        self.settings = {"TUNETRAIL_DISABLE_MUSICBRAINZ": "false", "TUNETRAIL_MUSICBRAINZ_URL": self.sources.url,
                         "TUNETRAIL_ENRICHMENT_ENABLED": "true", "TUNETRAIL_ENRICHMENT_HISTORY_ENABLED": "true",
                         "TUNETRAIL_BACKFILL_MEDIA_ON_STARTUP": "false", "TUNETRAIL_SHOW_NEWS": "false", "TUNETRAIL_CHECK_UPDATES": "false",
                         "TUNETRAIL_LOG_LEVEL": "debug", "TUNETRAIL_ENABLE_STRUCTURED_LOGGING": "true", "TUNETRAIL_FORCE_TZ": "UTC"}
        # The active queue must last, so it keeps the default pace from the start.
        self.server = validation.Server(binary, root / name, environment={**self.settings, **({} if name == "active" else FAST)})
        self.database = root / name / "tunetrail.db"
        self.slug = "default"

    def rows(self, query):
        with closing(sqlite3.connect(f"file:{self.database}?mode=ro", uri=True, timeout=10)) as conn:
            return conn.execute(query).fetchall()

    def start(self):
        self.server.start()
        self.key = self.rows("SELECT key FROM api_keys ORDER BY id LIMIT 1")[0][0]
        now, step = int(time.time()) - 3600, max(1, 365 * 86400 // self.listens)
        for first in range(0, self.listens, 500):
            payload = [listen(now - index * step, index % self.tracks) for index in range(first, min(self.listens, first + 500))]
            self.server.request("POST", validation.LBZ + "/submit-listens", {"listen_type": "import", "payload": payload}, token=self.key)

    def queue(self):
        jobs = dict(self.rows("SELECT state,count(*) FROM enrichment_jobs GROUP BY state"))
        # The same rule as the server: the wait after a failed pass grows with the passes spent.
        retry = self.rows("""SELECT min(r.finished_at+CASE WHEN j.attempts<=1 THEN 60 WHEN j.attempts=2 THEN 300 WHEN j.attempts=3 THEN 1800
            WHEN j.attempts=4 THEN 7200 ELSE 43200 END)-unixepoch() FROM enrichment_provider_runs r JOIN enrichment_jobs j USING(receipt_id)
            WHERE r.state='failed' AND j.state IN ('failed','found') AND j.attempts<6""")[0][0]
        return {"listens": self.rows("SELECT count(*) FROM listens")[0][0], "jobs": jobs, "next_retry_s": retry}

    def ready(self, queue):
        """Whether the preparation reached the state this fixture stands for."""
        jobs, moving = queue["jobs"], queue["jobs"].get("pending", 0) + queue["jobs"].get("working", 0)
        if queue["listens"] < self.listens:
            return False
        if self.name == "active":
            return moving > 0
        return moving == 0 and (jobs.get("failed", 0) > 0) == (self.name == "failed")

    def settle(self):
        """Restart an idle fixture as a fresh process with the default settings, on the prepared data."""
        if self.name == "active":
            return
        self.server.stop()
        if self.name == "failed":
            # Four failed passes put the next one two hours away. The server writes this same value by
            # itself, but only after 37 minutes of retries, so the disposable database is set directly.
            with closing(sqlite3.connect(self.database, timeout=10)) as conn:
                conn.execute("UPDATE enrichment_jobs SET attempts=4 WHERE state='failed'")
                conn.commit()
        self.server.extra_environment = self.settings
        self.server.start()

    def pid(self):
        return self.server.process.pid

    def probe(self):
        self.server.request("GET", HEALTH)

    def context(self):
        wal = Path(str(self.database) + "-wal")
        return {"queue": self.queue(), "source_requests": self.sources.count(), "log": (self.server.directory / "server.log").stat().st_size,
                "wal": wal.stat().st_mtime_ns if wal.exists() else 0}

    def describe(self, before, after):
        """What happened around the server between two contexts."""
        problem = None
        queue, moving = after["queue"], after["queue"]["jobs"].get("pending", 0) + after["queue"]["jobs"].get("working", 0)
        if self.name == "active" and (moving == 0 or after["source_requests"] == before["source_requests"]):
            problem = "the queue stopped being worked"
        if self.name != "active" and moving:
            problem = "work appeared in an idle queue"
        if self.name == "failed" and (queue["next_retry_s"] or 0) <= 0:
            problem = "a retry came due"
        return {"queue": queue["jobs"], "next_retry_s": queue["next_retry_s"], "source_requests": after["source_requests"] - before["source_requests"],
                "db_written": after["wal"] != before["wal"], **log_counts(self.server.directory / "server.log", before["log"], after["log"]),
                **worker_counts(self.server.directory / "server.log", before["log"], after["log"]), "problem": problem}

    def page(self):
        return QuietPage(self.server.origin, self.slug)

    def wake(self, limit):
        """Send one new listen and time the first request the workers make for it."""
        title, began = f"Wake {self.name} {time.time_ns()}", time.time()
        self.server.request("POST", validation.LBZ + "/submit-listens", {"listen_type": "single", "payload": [listen(int(began), 0, title)]}, token=self.key)
        while time.time() < began + limit:
            at = self.sources.first(title, began)
            if at:
                return round(at - began, 2)
            time.sleep(0.02)
        return None

    def stop(self):
        self.server.stop()
        self.sources.close()


def listen(moment, number, title=None):
    """One fictional listen in the ListenBrainz format."""
    return {"listened_at": moment, "track_metadata": {
        "artist_name": f"Idle Artist {number % 40}", "release_name": f"Idle Album {number // 8}",
        "track_name": title or f"Idle Song {number}", "additional_info": {"duration": 180}}}


class Running:
    """A server somebody else started. Only its port is known; the process may be replaced at any time."""

    name = "running"

    def __init__(self, origin, port, slug, cookies, log=None):
        self.origin, self.port, self.slug, self.cookies = origin, port, slug, cookies
        self.log = log

    def pid(self):
        """The process listening on the port now."""
        found = subprocess.run(["lsof", "-nP", "-t", f"-iTCP:{self.port}", "-sTCP:LISTEN"], capture_output=True, text=True).stdout.split()
        return int(found[0]) if found else None

    def probe(self):
        urllib.request.urlopen(self.origin + HEALTH, timeout=5).read()

    def clients(self):
        """Other processes with a connection open to the port, as "command(pid)"."""
        output = subprocess.run(["lsof", "-nP", f"-iTCP:{self.port}", "-sTCP:ESTABLISHED", "-Fpc"], capture_output=True, text=True).stdout
        return other_clients(output, {os.getpid(), self.pid()})

    def context(self):
        return {"pid": self.pid(), "clients": self.clients(), "log": self.log.stat().st_size if self.log else None}

    def describe(self, before, after):
        restarted = before["pid"] != after["pid"]
        activity = worker_counts(self.log, before["log"], after["log"]) if self.log and not restarted else {}
        return {**activity, "other_clients": sorted(set(before["clients"]) | set(after["clients"])), "pid": after["pid"],
                "problem": "the server was restarted during the window" if restarted else None}

    def page(self):
        return QuietPage(self.origin, self.slug, self.cookies)


def other_clients(lsof_fields, ignore):
    """Parse `lsof -Fpc`: a "p<pid>" line followed by the "c<command>" of that process."""
    clients, pid = set(), None
    for line in lsof_fields.splitlines():
        if line.startswith("p"):
            pid = int(line[1:])
        elif line.startswith("c") and pid not in ignore:
            clients.add(f"{line[1:]}({pid})")
    return sorted(clients)


def measure(targets, client, windows, seconds, probe_every, emit):
    """Measure every target over the same windows. Contexts are read outside the samples, so reading
    the queue or the connections is never charged to a window."""
    rows = []
    for number in range(1, windows + 1):
        contexts = [target.context() for target in targets]
        load, began = os.getloadavg(), time.monotonic()
        before = [counters(target.pid()) for target in targets]
        probes, next_probe = 0, began + probe_every / 2
        while (left := began + seconds - time.monotonic()) > 0:
            if probe_every and time.monotonic() >= next_probe:
                for target in targets:
                    target.probe()
                probes, next_probe = probes + 1, next_probe + probe_every
            time.sleep(max(0, min(left, next_probe - time.monotonic()) if probe_every else left))
        after = [counters(target.pid()) for target in targets]
        end_load = os.getloadavg()
        for target, context, first, last in zip(targets, contexts, before, after):
            row = {"state": target.name, "client": client, "window": number, "probes": probes,
                   "load_start": round(load[0], 2), "load_end": round(end_load[0], 2), **target.describe(context, target.context())}
            if first and last:
                row.update(rates(first, last))
            else:
                row["problem"] = "the process could not be read"
            rows.append(row)
            emit(format_row(row))
    return rows


def format_row(row):
    extra = [f"{key}={row[key]}" for key in ("source_requests", "probes_logged", "db_written", "next_retry_s", "other_clients", "problem")
             if row.get(key) not in (None, [], 0, False)]
    queue = " ".join(f"{state}={count}" for state, count in sorted(row.get("queue", {}).items()))
    return (f"{row['state']:8} {row['client']:5} #{row['window']}  cpu {row.get('cpu_percent', float('nan')):7.3f}%  "
            f"{row.get('cpu_ms', 0):8.1f} ms/{row.get('seconds', 0):.0f}s  wakeups {row.get('wakeups_per_s', 0):7.1f}/s  "
            f"syscalls {row.get('syscalls_per_s', 0):8.1f}/s  load {row['load_start']:.2f}>{row['load_end']:.2f}  {queue} {' '.join(extra)}")


def summarize(rows, target):
    """One line per state and client, with the verdict for the idle states."""
    summary = []
    for state, client in dict.fromkeys((row["state"], row["client"]) for row in rows):
        cell = [row for row in rows if (row["state"], row["client"]) == (state, client) and "cpu_percent" in row]
        percents = [row["cpu_percent"] for row in cell]
        problems = sorted({row["problem"] for row in rows if (row["state"], row["client"]) == (state, client) and row.get("problem")})
        entry = {"state": state, "client": client, "windows": len(percents), "problems": problems}
        if percents:
            entry.update(median=round(statistics.median(percents), 3), min=min(percents), max=max(percents),
                         wakeups_per_s=round(statistics.median(row["wakeups_per_s"] for row in cell), 1),
                         syscalls_per_s=round(statistics.median(row["syscalls_per_s"] for row in cell), 1))
            entry["verdict"] = verdict(percents, target) if state in IDLE_STATES else "not judged"
        summary.append(entry)
    return summary


def markdown(report):
    lines = ["| State | Client | Windows | CPU % median | min | max | Wakeups/s | Syscalls/s | Verdict |", "| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | --- |"]
    for entry in report["summary"]:
        note = entry.get("verdict", "no data") + "".join(f"; {problem}" for problem in entry["problems"])
        lines.append(f"| {entry['state']} | {entry['client']} | {entry['windows']} | {entry.get('median', '')} | {entry.get('min', '')} | "
                     f"{entry.get('max', '')} | {entry.get('wakeups_per_s', '')} | {entry.get('syscalls_per_s', '')} | {note} |")
    return "\n".join(lines)


def finish(report, args):
    """Print the summary, store the report and fail when an idle state stayed above the target."""
    report["summary"] = summarize(report["rows"], args.target)
    print("\n" + markdown(report))
    print("\nWorker activity from debug buckets ending during each window")
    for row in report["rows"]:
        label = f"{row['state']} {row['client']} #{row['window']}"
        if "workers" not in row:
            print(f"{label}: no worker sample")
            continue
        print(f"{label}: {row['worker_interval_s']} s of counters")
        for name, counts in sorted(row["workers"].items()):
            print(f"  {name}: {counts['statements']} SQL, {counts['steps']} steps ({counts['found']} found work), "
                  f"wakeups {counts['signal']} signal / {counts['due']} due / {counts['ceiling']} ceiling")
    for name, seconds in report.get("wake", {}).items():
        print(f"wake {name}: " + (f"{seconds} s from the listen to the first source request" if seconds is not None else f"no source request within {args.wake_limit} s"))
    if report.get("note"):
        print("note: " + report["note"])
    if args.output:
        args.output.write_text(json.dumps(report, indent=2) + "\n")
        print(f"report: {args.output}")
    failed = [entry for entry in report["summary"] if entry.get("verdict") == "above target" or entry["problems"] or not entry["windows"]]
    slow = [name for name, seconds in report.get("wake", {}).items() if seconds is None]
    if failed or slow:
        sys.exit(f"idle_cpu: {len(failed)} state(s) above {args.target}% of one core or invalid, {len(slow)} slow wake(s)")


def say(text):
    print(f"[{time.strftime('%H:%M:%S')}] {text}", flush=True)


def with_pages(targets, settle):
    """Open one quiet page per target and wait for the render and the first stream event to pass."""
    pages = [target.page() for target in targets]
    for page in pages:
        page.start()
    time.sleep(settle)
    for target, page in zip(targets, pages):
        if page.status != 200 or not page.streams:
            raise RuntimeError(f"{target.name}: the page answered {page.status} and opened {page.streams} stream(s)")
    return pages


def run(args):
    if args.seconds < 60:
        say("windows under 60 s are for trying the script only; the issue asks for at least 60")
    states = [state for state in STATES if state in args.states]
    measured = args.warmup + 2 * args.windows * args.seconds + args.settle
    with tempfile.TemporaryDirectory(prefix="tunetrail-idle-") as temporary:
        root = Path(temporary)
        binary = args.binary and args.binary.resolve(strict=True)
        if not binary:
            say("building the server")
            binary = root / "tunetrail"
            subprocess.run(["go", "build", "-ldflags=-s -w", "-o", str(binary), "./cmd/api/main.go"], cwd=ROOT, env={**os.environ, "CGO_ENABLED": "0"}, check=True)
        # One distinct track per second of work, with room for the preparation of the other states.
        lasting = math.ceil(1.5 * measured + args.listens / ADMISSION_PER_SECOND) + 180
        fixtures = [Fixture(state, binary, root, lasting if state == "active" else args.listens, lasting if state == "active" else args.tracks) for state in states]
        report = {"mode": "run", "target_percent": args.target, "hardware": hardware(), "started": time.strftime("%Y-%m-%dT%H:%M:%S%z"),
                  "revision": subprocess.run(["git", "describe", "--always", "--dirty"], cwd=ROOT, capture_output=True, text=True).stdout.strip(),
                  "settings": {"listens": args.listens, "tracks": args.tracks, "active_tracks": lasting, "window_s": args.seconds, "warmup_s": args.warmup,
                               "settle_s": args.settle, "probe_interval_s": args.probe_interval, "log_level": "debug"}, "rows": [], "wake": {}}
        try:
            for fixture in fixtures:
                fixture.start()
            say(f"admitting {args.listens} listens per idle state (about {ADMISSION_PER_SECOND} per second)")
            waiting, deadline = list(fixtures), time.monotonic() + args.listens / ADMISSION_PER_SECOND * 3 + 300
            while waiting:
                waiting = [fixture for fixture in waiting if not fixture.ready(fixture.queue())]
                if waiting and time.monotonic() > deadline:
                    raise RuntimeError("not prepared in time: " + ", ".join(f"{fixture.name} {fixture.queue()}" for fixture in waiting))
                time.sleep(1)
            for fixture in fixtures:
                fixture.settle()
            say(f"prepared; warming up for {args.warmup} s")
            time.sleep(args.warmup)
            report["rows"] += measure(fixtures, "none", args.windows, args.seconds, args.probe_interval, say)
            pages = with_pages(fixtures, args.settle)
            report["version"] = pages[0].version
            report["rows"] += measure(fixtures, "page", args.windows, args.seconds, args.probe_interval, say)
            report["pages"] = {fixture.name: {"streams": page.streams, "events": page.events, "pings": page.pings} for fixture, page in zip(fixtures, pages)}
            for page in pages:
                page.close()
            # The stream is closed first, so the wake is timed from a server with no client at all.
            report["wake"] = {fixture.name: fixture.wake(args.wake_limit) for fixture in fixtures if fixture.name != "active"}
        finally:
            for fixture in fixtures:
                fixture.stop()
    finish(report, args)


def receipts(args):
    """Measure the remaining drain after file admission and probe it over loopback (#101)."""
    with tempfile.TemporaryDirectory(prefix="tunetrail-receipts-") as temporary:
        directory = Path(temporary)
        source = directory / "import" / "1" / "Streaming_History_Audio.json"
        source.parent.mkdir(parents=True)
        source.write_text(json.dumps([
            {"ts": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(1700000000 + i * 300)),
             "master_metadata_track_name": f"Import Track {i % 32}",
             "master_metadata_album_artist_name": "Import Artist", "reason_end": "trackdone"}
            for i in range(args.listens)
        ]))
        server = validation.Server(args.binary.resolve(strict=True), directory, environment={
            "TUNETRAIL_SKIP_IMPORT": "false", "TUNETRAIL_FORCE_TZ": "UTC",
            "TUNETRAIL_ENRICHMENT_ENABLED": "false", "TUNETRAIL_BACKFILL_MEDIA_ON_STARTUP": "false",
        })
        try:
            server.start()
            database = directory / "tunetrail.db"
            with closing(sqlite3.connect(f"file:{database}?mode=ro", uri=True)) as conn:
                def counts():
                    return conn.execute("""SELECT count(*), count(CASE WHEN state='accepted' THEN 1 END)
                        FROM ingest_events WHERE file_format='spotify'""").fetchone()

                key, = conn.execute("SELECT key FROM api_keys ORDER BY id LIMIT 1").fetchone()
                deadline = time.monotonic() + 60
                while True:
                    admitted, resolved = counts()
                    if admitted == args.listens:
                        break
                    if time.monotonic() >= deadline:
                        raise RuntimeError(f"only {admitted} of {args.listens} receipts admitted")
                    time.sleep(0.01)
                start = time.monotonic()
                remaining = args.listens - resolved
                drained = threading.Event()

                def probe():
                    latencies = []
                    while not drained.is_set():
                        began = time.monotonic()
                        number = len(latencies)
                        server.request("POST", validation.LBZ + "/submit-listens", {
                            "listen_type": "single", "payload": [listen(int(time.time()) - number, number)],
                        }, token=key)
                        duration = time.monotonic() - began
                        latencies.append(duration)
                        drained.wait(max(0, 0.02 - duration))
                    return latencies

                with ThreadPoolExecutor(max_workers=1) as pool:
                    live = pool.submit(probe)
                    try:
                        while resolved < args.listens and time.monotonic() < deadline and not live.done():
                            time.sleep(0.01)
                            _, resolved = counts()
                        elapsed = time.monotonic() - start
                    finally:
                        drained.set()
                    latencies = live.result()
                if resolved != args.listens or not latencies:
                    raise RuntimeError(f"incomplete measurement: {resolved} resolved, {len(latencies)} samples")
                print(json.dumps({
                    "receipts": remaining, "seconds": round(elapsed, 3),
                    "receipts_per_second": round(remaining / elapsed, 2),
                    "live_samples": len(latencies), "live_median_ms": round(1000 * statistics.median(latencies), 2),
                    "live_worst_ms": round(1000 * max(latencies), 2),
                }))
        finally:
            server.stop()


def attach(args):
    origin, cookies = f"http://127.0.0.1:{args.port}", http.cookiejar.CookieJar()
    target = Running(origin, args.port, args.profile or args.user, cookies, args.log)
    if not target.pid():
        sys.exit(f"idle_cpu: nothing listens on port {args.port}")
    report = {"mode": "attach", "target_percent": args.target, "hardware": hardware(), "started": time.strftime("%Y-%m-%dT%H:%M:%S%z"),
              "settings": {"port": args.port, "window_s": args.seconds, "settle_s": args.settle, "probe_interval_s": args.probe_interval}, "rows": []}
    session = forms = None
    if args.user:
        from validate_admin_webui import Forms
        # The password stays in memory, and so does the session cookie: nothing is written to disk.
        password = os.environ.get("IDLE_CPU_PASSWORD") or getpass.getpass(f"Password of {args.user}: ")
        session = type("Session", (), {"origin": origin, "cookies": cookies})()
        forms = Forms(session)
        forms.request("POST", "/admin/login", {"csrf_token": forms.token("/login"), "username": args.user, "password": password}, expected=303)
    read_health = lambda: health_metrics(forms.request("GET", "/admin/health")[0].decode("utf-8", "replace")) if forms else None
    try:
        report["health_before"] = read_health()
        say(f"pid {target.pid()}, other clients {target.clients() or 'none'}, queue {report['health_before']}")
        time.sleep(args.settle)  # let the sign-in and the health page fall outside the first window
        report["rows"] += measure([target], "none", args.windows, args.seconds, args.probe_interval, say)
        pages = with_pages([target], args.settle)
        report["version"] = pages[0].version
        report["rows"] += measure([target], "page", args.windows, args.seconds, args.probe_interval, say)
        report["pages"] = {"running": {"streams": pages[0].streams, "events": pages[0].events, "pings": pages[0].pings}}
        pages[0].close()
        report["health_after"] = read_health()
        # A server that is still enriching is measured all the same, but the reading must not pass for idle.
        moving = max(unfinished(report["health_before"]), unfinished(report["health_after"]))
        if moving:
            report["note"] = f"enrichment still had {moving} track(s) to work during the measurement: this is not an idle reading"
    finally:
        if forms:
            # Signing out removes the session row that signing in created. The form carries its own
            # single-use ticket, which must be sent back with the protection token.
            fields = dict(re.findall(r'name="(csrf_token|submission_token)" value="([^"]+)"', forms.request("GET", "/admin/sign-out")[0].decode()))
            forms.request("POST", "/admin/logout", fields, expected=303)
    finish(report, args)


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="command", required=True)
    for name, windows, probe in (("run", 1, 30.0), ("attach", 3, 0.0)):
        command = sub.add_parser(name)
        command.add_argument("--windows", type=int, default=windows, help=f"windows per state and client (default: {windows})")
        command.add_argument("--seconds", type=float, default=60, help="length of one window (default: 60, the minimum of the issue)")
        command.add_argument("--settle", type=float, default=15, help="wait after opening the page, so its render is not measured")
        command.add_argument("--probe-interval", type=float, default=probe, help=f"seconds between health probes, 0 for none (default: {probe:g}; containers probe every 30)")
        command.add_argument("--target", type=float, default=1.0, help="percent of one core allowed when idle (default: 1)")
        command.add_argument("--wake-limit", type=float, default=10, help="seconds allowed from a new listen to the first source request")
        command.add_argument("--output", type=Path, help="write the full report as JSON")
    generated, running = sub.choices["run"], sub.choices["attach"]
    generated.add_argument("--binary", type=Path, help="measure this binary instead of building the checkout")
    generated.add_argument("--states", nargs="+", choices=STATES, default=list(STATES))
    generated.add_argument("--warmup", type=float, default=30, help="wait between the preparation and the first window")
    generated.add_argument("--listens", type=int, default=1500, help="history of each idle state (default: 1500)")
    generated.add_argument("--tracks", type=int, default=400, help="distinct tracks in that history (default: 400)")
    running.add_argument("--port", type=int, required=True, help="loopback port of the running server")
    running.add_argument("--user", help="account to sign in with; the password comes from IDLE_CPU_PASSWORD or a prompt")
    running.add_argument("--log", type=Path, help="read worker counters from this structured server log")
    running.add_argument("--profile", help="profile address to open (default: the account name)")
    receipt_run = sub.add_parser("receipts")
    receipt_run.add_argument("--binary", type=Path, required=True, help="server binary to measure")
    receipt_run.add_argument("--listens", type=int, default=1024, help="generated file size (default: 1024)")
    args = parser.parse_args()
    if args.command == "receipts":
        if args.listens < 1:
            parser.error("--listens must be positive")
        receipts(args)
        return
    if args.windows < 1 or args.seconds <= 0:
        parser.error("--windows and --seconds must be positive")
    {"run": run, "attach": attach}[args.command](args)


if __name__ == "__main__":
    main()
