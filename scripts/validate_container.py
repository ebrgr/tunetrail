#!/usr/bin/env python3
"""Verify a local image with a disposable container and a new named volume."""
import argparse
import http.cookiejar
import json
import re
import urllib.parse
import sqlite3
import subprocess
import tempfile
import time
import urllib.request
import urllib.error
import uuid
from pathlib import Path

# The expected schema follows the migrations in the repository, so a new
# migration cannot leave this check behind. The image must be built from this tree.
LATEST_SCHEMA_VERSION = max(int(p.name.split('_', 1)[0])
                            for p in (Path(__file__).resolve().parents[1] / 'db/migrations_sqlite').glob('[0-9]*_*.sql'))


def docker(*args, check=True):
    """Run Docker without a shell and keep output out of user data paths."""
    return subprocess.run(['docker', *map(str, args)], check=check, text=True, capture_output=True)


def request_json(origin, path):
    """Wait for the host port forward as well as Docker's internal healthcheck."""
    for attempt in range(40):
        try:
            with urllib.request.urlopen(origin + path, timeout=3) as response:
                return response.status, response.read()
        except (OSError, urllib.error.URLError):
            if attempt == 39:
                raise
            time.sleep(.25)


def main():
    """Validate health, static runtime dependencies, persistent SQLite and SIGTERM."""
    parser = argparse.ArgumentParser()
    parser.add_argument('--image', required=True)
    parser.add_argument('--tls-probe', type=Path, help='optional static Go TLS probe compiled for the container architecture')
    args = parser.parse_args()
    suffix = uuid.uuid4().hex[:12]
    container, volume = 'koito034-' + suffix, 'koito034-' + suffix
    report = {}
    created_volume = created_container = False
    try:
        docker('volume', 'create', volume); created_volume = True
        docker('run', '-d', '--name', container, '--health-interval=2s', '--health-start-period=0s',
               '--health-retries=15', '-p', '127.0.0.1::4110', '-v', f'{volume}:/etc/tunetrail',
               '-e', 'TUNETRAIL_DEFAULT_USERNAME=default', '-e', 'TUNETRAIL_DEFAULT_PASSWORD=fictional-validation-password',
               '-e', 'TUNETRAIL_FORCE_TZ=America/Sao_Paulo', '-e', 'TUNETRAIL_SKIP_IMPORT=true',
               '-e', 'TUNETRAIL_DISABLE_MUSICBRAINZ=true', '-e', 'TUNETRAIL_DISABLE_DEEZER=true', '-e', 'TUNETRAIL_CHECK_UPDATES=false',
               '-e', 'TUNETRAIL_DISABLE_COVER_ART_ARCHIVE=true', '-e', 'TUNETRAIL_LOG_LEVEL=warn', args.image)
        created_container = True
        address = docker('port', container, '4110/tcp').stdout.strip().splitlines()[0]
        origin = 'http://' + address
        for _ in range(45):
            status = docker('inspect', '-f', '{{.State.Health.Status}}', container).stdout.strip()
            if status == 'healthy':
                break
            if status == 'unhealthy':
                raise RuntimeError('container became unhealthy')
            time.sleep(1)
        else:
            raise TimeoutError('container did not become healthy')
        status, _ = request_json(origin, '/apis/tunetrail/v1/health')
        if status != 200: raise RuntimeError('health endpoint failed')
        _, body = request_json(origin, '/apis/tunetrail/v1/profiles')
        profiles = json.loads(body)
        if len(profiles) != 1 or profiles[0]['slug'] != 'default':
            raise RuntimeError('unexpected profiles')
        # Persist an extra fictional profile so a recreated database cannot pass.
        client = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
        def post(page, path, payload):
            # Submit the live HTML form with its preauth/session tokens.
            with client.open(origin + page, timeout=5) as response:
                document = response.read()
            fields = dict(payload)
            for name in ('csrf_token', 'submission_token'):
                match = re.search(('name="'+name+'" value="([^"]+)"').encode(), document)
                if match: fields[name] = match[1].decode()
            req = urllib.request.Request(origin + path, data=urllib.parse.urlencode(fields).encode(), method='POST',
                                         headers={'Content-Type': 'application/x-www-form-urlencoded', 'Origin': origin})
            with client.open(req, timeout=5) as response:
                assert response.url != origin + path, 'HTML action did not redirect'
                return response.status, response.read()
        login_status, _ = post('/login', '/admin/login', {'username': 'default', 'password': 'fictional-validation-password'})
        if login_status != 200: raise AssertionError('login failed')
        create_status, _ = post('/admin', '/admin/profile/create', {'display_name': 'Persistence marker', 'slug': 'persistence-marker', 'icon': 'music'})
        if create_status != 200: raise AssertionError('profile creation failed')
        _, body = request_json(origin, '/apis/tunetrail/v1/profiles/persistence-marker')
        marker_id = json.loads(body)['id']
        # Alpine image (ISSUE-365): no dpkg and no zoneinfo files; time zones are embedded in the binary.
        docker('exec', container, 'sh', '-c', '! apk info -e vips >/dev/null 2>&1 && test -s /etc/ssl/certs/ca-certificates.crt')
        # The server only boots when TUNETRAIL_FORCE_TZ resolves, and the image has no zoneinfo
        # files, so reaching 'healthy' proves the embedded tzdata. The busybox `date` ignores TZ.
        zone = 'America/Sao_Paulo (embedded tzdata)'
        # No curl in the image: busybox wget covers the outbound HTTPS check.
        tls = docker('exec', container, 'wget', '-q', '-O', '/dev/null', '-T', '15', 'https://example.com/', check=False)
        if args.tls_probe:
            docker('cp', args.tls_probe, f'{container}:/tmp/koito-tls-probe')
            docker('exec', container, '/tmp/koito-tls-probe')
            report['go_https'] = 'ok'
        report.update(health='healthy', timezone=zone, libvips='absent', ca_bundle='present',
                      external_https='ok' if tls.returncode == 0 else 'unavailable', external_https_exit=tls.returncode)
        docker('stop', '--time', '20', container)
        code = int(docker('inspect', '-f', '{{.State.ExitCode}}', container).stdout.strip())
        if code != 0:
            raise RuntimeError(f'SIGTERM exit code {code}')
        with tempfile.TemporaryDirectory(prefix='koito034-sqlite-') as temporary:
            database = Path(temporary) / 'copy.db'
            docker('cp', f'{container}:/etc/tunetrail/tunetrail.db', database)
            with sqlite3.connect(database) as conn:
                if conn.execute('PRAGMA integrity_check').fetchall() != [('ok',)] or conn.execute('PRAGMA foreign_key_check').fetchall():
                    raise AssertionError('database integrity')
                version = conn.execute('SELECT max(version_id) FROM goose_db_version WHERE is_applied=1').fetchone()[0]
                if version != LATEST_SCHEMA_VERSION:
                    raise AssertionError(f'unexpected schema {version}, expected {LATEST_SCHEMA_VERSION}')
        docker('start', container)
        for _ in range(30):
            if docker('inspect', '-f', '{{.State.Health.Status}}', container).stdout.strip() == 'healthy':
                break
            time.sleep(1)
        else:
            raise TimeoutError('restart healthcheck')
        address = docker('port', container, '4110/tcp').stdout.strip().splitlines()[0]
        _, body = request_json('http://' + address, '/apis/tunetrail/v1/profiles')
        if not any(p['slug'] == 'persistence-marker' and p['id'] == marker_id for p in json.loads(body)):
            raise AssertionError('fictional marker did not survive restart')
        docker('stop', '--time', '20', container)
        report.update(sigterm_exit=code, sqlite=f'v{version} integrity ok', persistent_restart='ok')
        print(json.dumps(report, ensure_ascii=False, sort_keys=True))
    finally:
        if created_container:
            docker('rm', '-f', container, check=False)
        if created_volume:
            docker('volume', 'rm', volume, check=False)


if __name__ == '__main__':
    main()
