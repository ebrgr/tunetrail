#!/usr/bin/env python3
"""Assert TuneTrail never writes secrets to its logs and every line has the minimum fields.

Runs disposable servers with structured (JSON) debug logging and drives login, API key
generation, listen submission with an Authorization header, a failing now-playing relay
and a Subsonic-enabled startup, then scans every log line for the fictional secrets and
for the minimum structured fields (type, component; profile and request_id when
applicable). Song, album and artist titles must appear only at debug level. The
reset-password subcommand is exercised against the same database: the new password must
reach the command output as plain text and never a log line, whatever the log level.
"""
import argparse
import json
import re
import socket
import subprocess
import tempfile
import threading
import time
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
import admin_actions as actions

from validate_admin_webui import NoRedirect
from validate_multiuser import LBZ, WEB, PASSWORD, Server, clean_environment, scrobble

ROOT = Path(__file__).resolve().parents[1]
SUBSONIC_USER = 'fictional-subsonic-user'
SUBSONIC_TOKEN = 'fictional-subsonic-token-marker'
SUBSONIC_SALT = 'fictional-subsonic-salt-marker'
SUBSONIC_KEY = 'fictional-subsonic-api-key-marker'
RELAY_TOKEN = 'fictional-relay-token-marker'
TITLES = ('Validation Artist', 'Shared validation song', 'Validation Album')


def open_log(path):
    return path.read_text(errors='replace') if path.exists() else ''


def json_lines(text, failures, label):
    """Parse every log line; a structured log must contain only JSON lines."""
    parsed = []
    for number, line in enumerate(text.splitlines(), 1):
        if not line.strip():
            continue
        try:
            parsed.append((number, json.loads(line)))
        except ValueError:
            failures.append(f'{label} line {number} is not JSON in a structured log: {line[:120]!r}')
    return parsed


def check_minimum_fields(parsed, failures, label):
    for number, line in parsed:
        if line.get('type') not in ('access', 'app', 'error', 'audit'):
            failures.append(f'{label} line {number}: missing or invalid type: {line!r}')
        if not line.get('component'):
            failures.append(f'{label} line {number}: missing component: {line!r}')
        request_id = line.get('request_id')
        if request_id is not None and not re.fullmatch(r'[0-9A-Za-z]{8}', str(request_id)):
            failures.append(f'{label} line {number}: malformed request_id {request_id!r}')


def check_secrets(text, secrets, failures, label):
    for name, value in secrets.items():
        if value and value in text:
            failures.append(f'{label}: secret {name} leaked into the logs')


def check_titles_only_at_debug(parsed, failures, label):
    for number, line in parsed:
        if line.get('level') == 'debug':
            continue
        if any(title in str(line) for title in TITLES):
            failures.append(f'{label} line {number}: song/album/artist title logged above debug: {line!r}')


def submit_playing_now(server, key):
    """Submit a playing_now listen and return the response X-Request-ID."""
    payload = scrobble(int(time.time()), 'playing_now')
    opener = urllib.request.build_opener(NoRedirect())
    request = urllib.request.Request(
        server.origin + LBZ + '/submit-listens',
        data=json.dumps(payload).encode(),
        headers={'Content-Type': 'application/json', 'Authorization': 'Token ' + key},
        method='POST')
    with opener.open(request, timeout=30) as response:
        body = response.read()
        assert response.status == 200, f'submit-listens returned {response.status}: {body[:200]!r}'
        request_id = response.headers.get('X-Request-ID')
    assert request_id, 'submit-listens response carries no X-Request-ID'
    return request_id


def wait_for(log_path, marker, timeout):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        for line in open_log(log_path).splitlines():
            if marker in line:
                return line
        time.sleep(0.2)
    return None


def run_reset_password(binary, config_dir, level, failures):
    # The disposable server bootstraps the default account; reset it explicitly.
    env = clean_environment()
    env.update({'TUNETRAIL_CONFIG_DIR': str(config_dir),
                'TUNETRAIL_ENABLE_STRUCTURED_LOGGING': 'true',
                'TUNETRAIL_LOG_LEVEL': level})
    proc = subprocess.run([str(binary), 'reset-password', 'default'], capture_output=True, text=True,
                          env=env, cwd=ROOT, timeout=120)
    label = f'reset-password (log level {level})'
    if proc.returncode != 0:
        failures.append(f'{label} failed: {proc.stderr[-300:]!r}')
        return
    plain = [line for line in proc.stdout.splitlines() if 'New password:' in line and not line.lstrip().startswith('{')]
    if len(plain) != 1:
        failures.append(f'{label}: expected exactly one plain command-output line with the new password, got {plain!r}')
        return
    match = re.search(r'New password: (\S+)', plain[0])
    if not match:
        failures.append(f'{label}: plain line carries no password: {plain[0]!r}')
        return
    password = match.group(1)
    # Every other output line is a logger line and must not mention the password.
    rest = proc.stdout.replace(plain[0], '', 1)
    if password in rest:
        failures.append(f'{label}: the new password reached a log line')
    if 'New password' in rest:
        failures.append(f'{label}: the reset message reached a log line')


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--binary', type=Path, required=True)
    args = parser.parse_args()
    binary = args.binary.resolve()
    failures = []

    with tempfile.TemporaryDirectory(prefix='tunetrail-log-redaction-') as temp:
        root = Path(temp)
        # One structured server drives the request journeys, at trace so the logged SQL is checked too (#65).
        server = Server(binary, root / 'server', environment={
            'TUNETRAIL_LOG_LEVEL': 'trace', 'TUNETRAIL_ENABLE_STRUCTURED_LOGGING': 'true'})
        server.start()
        try:
            server.login()
            actions.create_profile(server, {'display_name': 'log-check', 'slug': 'log-check',
                                                       'icon': 'headphones'})
            key = actions.keys(server, 'log-check')[0]['key']
            with socket.socket() as sock:
                sock.bind(('127.0.0.1', 0))
                dead_port = sock.getsockname()[1]
            actions.relay(server, 'log-check', 'save',
                          {'url': f'http://127.0.0.1:{dead_port}/fixture', 'token': RELAY_TOKEN})
            request_id = submit_playing_now(server, key)
            log_path = server.directory / 'server.log'
            relay_line = wait_for(log_path, 'ListenBrainz relay submission failed', 20)
        finally:
            server.stop()
        text = open_log(log_path)
        label = 'request server'
        parsed = json_lines(text, failures, label)
        check_minimum_fields(parsed, failures, label)
        check_titles_only_at_debug(parsed, failures, label)
        # Standard-log lines (goose migrations) must name their origin as the component.
        goose_lines = [line for _, line in parsed
                       if str(line.get('message', '')).startswith(('OK   00', 'goose: successfully migrated'))]
        if not goose_lines:
            failures.append('request server: no goose migration lines found')
        for line in goose_lines:
            if line.get('component') != 'goose/v3':
                failures.append(f'request server: goose line component = {line.get("component")!r}, want goose/v3: {line!r}')
            if line.get('level') != 'info':
                failures.append(f'request server: goose line level = {line.get("level")!r}, want info: {line!r}')
        check_secrets(text, {'admin password': PASSWORD, 'API key': key,
                             'relay token': RELAY_TOKEN, 'Authorization header': 'Token ' + key},
                      failures, label)
        if not any(line.get('message') == 'request_sql' and line.get('level') == 'trace' for _, line in parsed):
            failures.append('request server: no request_sql line at trace')
        if relay_line is None:
            failures.append('request server: the failing relay never logged a line')
        else:
            relay = json.loads(relay_line)
            if relay.get('request_id') != request_id:
                failures.append(f"request server: relay line lost the request_id: got {relay.get('request_id')!r}, want {request_id!r}")
            if relay.get('profile') != 'log-check':
                failures.append(f"request server: relay line lacks the profile slug: {relay_line!r}")
        access_ids = [line.get('request_id') for _, line in parsed
                      if line.get('type') == 'access' and 'submit-listens' in str(line.get('message'))]
        if request_id not in access_ids:
            failures.append(f'request server: no access line for the submit request {request_id!r}')

        # Subsonic-enabled servers: the startup probe must not leak the parameters of either method (#97).
        class SubsonicHandler(BaseHTTPRequestHandler):
            def do_GET(self):
                self.send_response(200)
                self.send_header('Content-Type', 'application/json')
                self.end_headers()
                self.wfile.write(b'{"subsonic-response":{"status":"ok"}}')

            def log_message(self, *_):
                pass

        for name, subsonic_params in (
                ('subsonic', f'u={SUBSONIC_USER}&t={SUBSONIC_TOKEN}&s={SUBSONIC_SALT}'),
                ('subsonic-key', f'apiKey={SUBSONIC_KEY}')):
            subsonic = ThreadingHTTPServer(('127.0.0.1', 0), SubsonicHandler)
            runner = threading.Thread(target=subsonic.serve_forever, daemon=True)
            runner.start()
            try:
                subsonic_server = Server(binary, root / name, environment={
                    'TUNETRAIL_LOG_LEVEL': 'debug', 'TUNETRAIL_ENABLE_STRUCTURED_LOGGING': 'true',
                    'TUNETRAIL_SUBSONIC_URL': f'http://127.0.0.1:{subsonic.server_port}',
                    'TUNETRAIL_SUBSONIC_PARAMS': subsonic_params})
                subsonic_server.start()
                subsonic_server.stop()
            finally:
                subsonic.shutdown()
                subsonic.server_close()
            text = open_log(root / name / 'server.log')
            label = f'{name} server'
            parsed = json_lines(text, failures, label)
            check_minimum_fields(parsed, failures, label)
            check_secrets(text, {'subsonic user': SUBSONIC_USER, 'subsonic token': SUBSONIC_TOKEN,
                                 'subsonic salt': SUBSONIC_SALT, 'subsonic API key': SUBSONIC_KEY,
                                 'admin password': PASSWORD}, failures, label)

        # A console-format server: the same hook must keep secrets out.
        console = Server(binary, root / 'console', environment={'TUNETRAIL_LOG_LEVEL': 'debug'})
        console.start()
        console.login()
        console.stop()
        check_secrets(open_log(root / 'console' / 'server.log'), {'admin password': PASSWORD},
                      failures, 'console server')

        # reset-password: the password belongs to the command output at any level.
        for level in ('info', 'error'):
            run_reset_password(binary, server.directory, level, failures)

    if failures:
        print('\n'.join('FAIL: ' + message for message in failures))
        raise SystemExit(1)
    print('log hygiene: secrets, minimum fields, titles at debug and request_id propagation verified')


if __name__ == '__main__':
    main()
