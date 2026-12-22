import {readFileSync} from 'node:fs';
import {runInNewContext} from 'node:vm';
import test from 'node:test';
import assert from 'node:assert/strict';

const source = readFileSync(new URL('../../assets/js/live.js', import.meta.url), 'utf8');

// Run the entire shipped script: separate closures must share navigation ownership.
function visit({jar = {}, blocked = false, timezone = 'UTC', rendered = 'UTC', first = 0,
  week = '0', search = '', saved = null, forced = false} = {}) {
  const events = {}, navigation = [], streams = [], writes = [];
  const listen = (name, fn) => (events[name] ||= []).push(fn);
  const document = {
    body: {dataset: {timezone: rendered, weekStart: week, forceTimezone: String(forced),
      section: 'home', profileId: '1', profileSlug: 'ana'}},
    documentElement: {lang: 'en'}, hidden: false,
    get cookie() { return Object.entries(jar).map(([k,v]) => `${k}=${encodeURIComponent(v)}`).join('; '); },
    set cookie(value) { writes.push(value); if (!blocked) { const [k,v] = value.split(';')[0].split('='); jar[k] = decodeURIComponent(v); } },
    addEventListener: listen,
    querySelector: selector => selector === '[data-now-playing]' ? {dataset: {nowPlaying: '1'}} : null,
  };
  class EventSource {
    static CLOSED = 2;
    constructor() { this.readyState = 1; streams.push(this); }
    addEventListener() {}
    close() { this.readyState = 2; }
  }
  runInNewContext(source, {
    document, window: {EventSource}, EventSource, URL, URLSearchParams, AbortController,
    Intl: {DateTimeFormat: () => ({resolvedOptions: () => ({timeZone: timezone})}),
      Locale: class { getWeekInfo() { return {firstDay: first || 7}; } }},
    navigator: {language: 'en-US'}, localStorage: {getItem: () => saved},
    location: {search, pathname: '/ana', reload: () => navigation.push('reload'),
      replace: url => navigation.push(url)},
    performance: {getEntriesByType: () => []}, addEventListener: listen, setTimeout, clearTimeout,
  });
  return {jar, navigation, streams, writes, document, fire: name => events[name]?.forEach(fn => fn({persisted: true}))};
}

test('fresh matching defaults set cookies with one document and one stream', () => {
  const page = visit();
  assert.deepEqual(page.jar, {tz: 'UTC', 'tunetrail-weekstart': '0'});
  assert.deepEqual(page.navigation, []);
  assert.equal(page.streams.length, 1);
});
test('returning browser keeps its cookie timezone even on another browser timezone', () => {
  const page = visit({jar: {tz: 'Asia/Tokyo', 'tunetrail-weekstart': '1'}, rendered: 'Asia/Tokyo', week: '1', first: 1});
  assert.deepEqual(page.navigation, []);
  assert.equal(page.jar.tz, 'Asia/Tokyo');
  assert.equal(page.streams.length, 1);
});
test('different timezone at a date boundary navigates once without opening the old stream', () => {
  const now = new Date('2026-12-22T00:30:00Z');
  assert.notEqual(now.toLocaleDateString('en-US', {timeZone: 'UTC'}), now.toLocaleDateString('en-US', {timeZone: 'America/Los_Angeles'}));
  const page = visit({timezone: 'America/Los_Angeles'});
  assert.deepEqual(page.navigation, ['reload']);
  assert.ok(page.writes.includes('tz=America/Los_Angeles; Path=/; Max-Age=31536000; SameSite=Lax'));
  assert.equal(page.streams.length, 0);
  const next = visit({jar: page.jar, rendered: 'America/Los_Angeles', timezone: 'America/Los_Angeles'});
  assert.deepEqual(next.navigation, []);
  assert.equal(next.streams.length, 1);
});
test('explicit and forced timezone never reload for the detected timezone', () => {
  for (const options of [{search: '?tz=Asia%2FTokyo'}, {forced: true}]) {
    const page = visit({...options, rendered: 'Asia/Tokyo'});
    assert.deepEqual(page.navigation, []);
    assert.equal(page.streams.length, 1);
  }
});
test('week start changes reload only when persisted and different from rendered', () => {
  const page = visit({first: 1});
  assert.deepEqual(page.navigation, ['reload']);
  assert.equal(page.streams.length, 0);
  const next = visit({jar: page.jar, first: 1, week: '1'});
  assert.deepEqual(next.navigation, []);
  assert.equal(next.streams.length, 1);
  assert.deepEqual(visit({first: 1, week: '1'}).navigation, []);
});
test('saved periods coalesce preference navigation and skip the default all-time period', () => {
  assert.deepEqual(visit({saved: 'all_time'}).navigation, []);
  const page = visit({saved: 'week', first: 1});
  assert.deepEqual(page.navigation, ['/ana?period=week']);
  assert.equal(page.streams.length, 0);
  const next = visit({jar: page.jar, saved: 'week', first: 1, week: '1', search: '?period=week'});
  assert.deepEqual(next.navigation, []);
  assert.deepEqual(visit({saved: 'day', search: '?period=month'}).navigation, []);
});
test('disabled cookies cannot cause a reload loop with any preference or saved period', () => {
  for (const timezone of ['UTC', 'Asia/Tokyo']) for (const first of [0, 1]) {
    for (const saved of [null, 'all_time', 'week']) for (const forced of [false, true]) {
      const page = visit({blocked: true, timezone, first, saved, forced});
      assert.equal(page.navigation.length, saved === 'week' ? 1 : 0);
      const next = visit({blocked: true, timezone, first, saved, forced, search: '?period=week'});
      assert.deepEqual(next.navigation, []);
      assert.deepEqual(next.jar, {});
    }
  }
});
test('one active stream across visibility and page restoration', () => {
  const page = visit();
  const count = () => page.streams.filter(s => s.readyState !== 2).length;
  assert.equal(count(), 1);
  page.fire('visibilitychange');
  assert.equal(count(), 1);
  page.document.hidden = true; page.fire('visibilitychange');
  assert.equal(count(), 0);
  page.document.hidden = false; page.fire('visibilitychange');
  assert.equal(count(), 1);
  page.fire('pagehide'); assert.equal(count(), 0);
  page.fire('pageshow'); assert.equal(count(), 1);
});
test('saved navigation preserves explicit filters and invalid saved periods are ignored', () => {
  assert.deepEqual(visit({saved: 'week', search: '?tz=UTC&year=2025'}).navigation,
    ['/ana?tz=UTC&year=2025&period=week']);
  assert.deepEqual(visit({saved: 'invalid'}).navigation, []);
});
