import { readFileSync } from 'node:fs';
import { runInNewContext } from 'node:vm';
import test from 'node:test';
import assert from 'node:assert/strict';

const source = readFileSync(new URL('../../assets/js/news.js', import.meta.url), 'utf8');
const settle = () => new Promise(resolve => setImmediate(resolve));
const payload = {
  Current: '0.0.144',
  Versions: [
    { Version: '0.0.144', Visible: true }, { Version: '0.0.143', Visible: false },
    { Version: '0.142', Visible: true }, { Version: '0.111', Visible: true },
  ],
  Entries: ['0.0.144', '0.142', '0.111'].map(Version => ({ Version, Text: '## [' + Version + ']\n\n### Added\n\n- Use `?version=2` <img src=x onerror=alert(1)> (ISSUE-289)\n\n', Truncated: false })),
};

// Minimal DOM boundary: release content can be appended only as text, never HTML.
function element(tagName) {
  return {
    tagName, hidden: false,
    set innerHTML(_) { throw Error('Raw HTML forbidden'); },
  };
}
function visit(seen, { blocked = false, otherModal = false, automatic = true, respond, data = payload } = {}) {
  const listeners = {};
  const entries = element('div'), empty = element('p'), limit = element('p');
  let marker = seen;
  const calls = [], navigation = [];
  const dialog = {
    dataset: { newsCurrent: '0.0.144', newsAutomatic: String(automatic) }, open: false,
    querySelector: selector => ({ '[data-news-entries]': entries, '[data-news-empty]': empty, '[data-news-limit]': limit })[selector],
    addEventListener: (type, fn) => { listeners[type] = fn; },
    showModal() { this.open = true; },
    close() { this.open = false; listeners.close(); },
  };
  const more = { open: true };
  const trigger = {
    href: 'https://github.com/ebrgr/tunetrail', isConnected: true,
    addEventListener: (_, fn) => { listeners.open = fn; },
    closest: () => more, focus() { trigger.focused = true; },
  };
  const other = { addEventListener: (_, fn) => { listeners.otherClose = fn; } };
  const document = {
    body: {}, activeElement: null, documentElement: { lang: 'pt-BR' },
    currentScript: { src: 'https://tunetrail.test/web-assets/news.js?v=hash' },
    getElementById: () => dialog,
    querySelector: () => otherModal || dialog.open,
    querySelectorAll: selector => selector === '[data-news-open]' ? [trigger] : [dialog, other],
  };
  runInNewContext(source, {
    document, URL, URLSearchParams, AbortSignal,
    window: { location: { assign: href => navigation.push(href) } },
    fetch: async (url, options) => {
      calls.push({ url: String(url), options });
      return respond ? respond(calls.length) : { ok: true, json: async () => data };
    },
    localStorage: {
      getItem() { if (blocked) throw Error('blocked'); return marker; },
      setItem(_, v) { if (blocked) throw Error('blocked'); marker = v; },
    },
  });
  return {
    dialog, entries, empty, limit, calls, navigation, trigger, more, marker: () => marker,
    async reopen(modifiers = {}) {
      let prevented = false;
      listeners.open({ button: 0, preventDefault() { prevented = true; }, ...modifiers });
      await settle(); return prevented;
    },
    showOther() { otherModal = true; },
    async dismissOther() { otherModal = false; listeners.otherClose(); await settle(); },
  };
}

test('first visit and current release never fetch history', async () => {
  const first = visit(null), current = visit('0.0.144');
  await settle();
  assert.equal(first.dialog.open, false);
  assert.equal(first.marker(), '0.0.144');
  assert.equal(first.calls.length + current.calls.length, 0);
});
test('upgrade fetches on demand across numbering schemes; close and reload do not repeat', async () => {
  const page = visit('0.142');
  assert.equal(page.dialog.open, false);
  assert.equal(page.marker(), '0.142');
  await settle();
  assert.equal(page.calls.length, 1);
  assert.match(page.calls[0].url, /release-notes.json\?v=0.0.144&lang=pt-BR$/);
  assert.equal(page.calls[0].options.credentials, 'omit');
  assert.equal(page.dialog.open, true);
  assert.equal(page.entries.textContent, payload.Entries[0].Text);
  assert.equal(page.entries.hidden, false);
  page.dialog.close();
  assert.equal(visit(page.marker()).calls.length, 0);
  await page.reopen();
  assert.equal(page.entries.textContent, payload.Entries.map(entry => entry.Text).join(''));
  assert.equal(page.calls.length, 1);
  page.more.open = false;
  page.dialog.close();
  assert.equal(page.trigger.focused, true);
  assert.equal(page.more.open, true);
});
test('no visible changes are acknowledged silently; unknown/newer markers are preserved', async () => {
  const data = { ...payload, Versions: payload.Versions.map(v => ({ ...v, Visible: false })) };
  const empty = visit('0.142', { data });
  const unknown = visit('0.0.999');
  await settle();
  assert.equal(empty.dialog.open, false);
  assert.equal(empty.marker(), '0.0.144');
  assert.equal(unknown.dialog.open, false);
  assert.equal(unknown.marker(), '0.0.999');
});
test('storage blocked still allows About; modified clicks retain native navigation', async () => {
  const page = visit(null, { blocked: true });
  assert.equal(page.calls.length, 0);
  assert.equal(await page.reopen({ ctrlKey: true }), false);
  assert.equal(page.calls.length, 0);
  await page.reopen();
  assert.equal(page.dialog.open, true);
});
test('failure leaves no empty modal or acknowledgement and manual navigation stays useful', async () => {
  for (const respond of [
    async () => ({ ok: false }),
    async () => { throw Error('timeout'); },
    async () => ({ ok: true, json: async () => { throw Error('invalid JSON'); } }),
    async () => ({ ok: true, json: async () => ({ ...payload, Current: 'wrong' }) }),
    async () => ({ ok: true, json: async () => ({ ...payload, Entries: [{ Version: '0.0.144', Blocks: [] }] }) }),
  ]) {
    const page = visit('0.142', { respond });
    await settle();
    assert.equal(page.dialog.open, false);
    assert.equal(page.marker(), '0.142');
    await page.reopen();
    assert.deepEqual(page.navigation, ['https://github.com/ebrgr/tunetrail']);
    assert.equal(page.marker(), '0.142');
  }
});
test('failed fetch can retry successfully from About', async () => {
  const page = visit('0.142', { respond: async count => ({ ok: count > 1, json: async () => payload }) });
  await settle();
  await page.reopen();
  assert.equal(page.dialog.open, true);
  assert.equal(page.calls.length, 2);
});
test('waits for another modal before fetching, and again if one opens during fetch', async () => {
  const page = visit('0.142', { otherModal: true });
  assert.equal(page.calls.length, 0);
  await page.dismissOther();
  assert.equal(page.dialog.open, true);
  page.dialog.close();
  await page.dismissOther();
  assert.equal(page.dialog.open, false);
  let finish;
  const pending = visit('0.142', { respond: () => new Promise(resolve => { finish = resolve; }) });
  pending.showOther();
  finish({ ok: true, json: async () => payload });
  await settle();
  assert.equal(pending.dialog.open, false);
  assert.equal(pending.marker(), '0.142');
  await pending.dismissOther();
  assert.equal(pending.dialog.open, true);
  assert.equal(pending.calls.length, 1);
});
test('omitted releases or truncated text keep the full-history notice visible', async () => {
  const page = visit(null, { data: { ...payload, Entries: [{ ...payload.Entries[0], Truncated: true }] } });
  await page.reopen();
  assert.equal(page.limit.hidden, false);
  assert.equal(page.entries.textContent, payload.Entries[0].Text);
});

// A delayed request reproduces the coordinator's double-click navigation regression.
test('second About click while fetching is consumed without navigation or another request', async () => {
  let finish;
  const page = visit(null, { respond: () => new Promise(resolve => { finish = resolve; }) });
  assert.equal(await page.reopen(), true);
  assert.equal(page.dialog.open, false);
  assert.equal(await page.reopen(), true);
  assert.equal(page.calls.length, 1);
  assert.deepEqual(page.navigation, []);
  finish({ ok: true, json: async () => payload });
  await settle();
  assert.equal(page.dialog.open, true);
  assert.equal(page.entries.textContent, payload.Entries.map(entry => entry.Text).join(''));
});

// Disabled servers must advance the baseline without fetching, but keep About usable.
test('server switch disables automatic work and prevents replay after re-enabling', async () => {
  const disabled = visit('0.142', { automatic: false });
  await settle();
  assert.equal(disabled.calls.length, 0);
  assert.equal(disabled.dialog.open, false);
  assert.equal(disabled.marker(), '0.0.144');
  assert.equal(visit(disabled.marker()).calls.length, 0);
  await disabled.reopen();
  assert.equal(disabled.dialog.open, true);
  assert.equal(disabled.calls.length, 1);
});
