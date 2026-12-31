import { readFileSync } from 'node:fs';
import { runInNewContext } from 'node:vm';
import test from 'node:test';
import assert from 'node:assert/strict';

const source = readFileSync(new URL('../../assets/js/ui.js', import.meta.url), 'utf8');

// Only the last block of ui.js runs here; the others need a full document.
const block = source.slice(source.indexOf('// #141'));
function visit(store, version, blocked = false) {
  const on = {};
  const button = { addEventListener: (_, fn) => { on.click = fn; } };
  const bar = { hidden: true, dataset: { updateVersion: version }, querySelector: () => button };
  runInNewContext(block, {
    document: { querySelector: () => bar },
    window: { addEventListener: (type, fn) => { on[type] = fn; } },
    localStorage: {
      getItem(key) { if (blocked) throw Error('blocked'); return store.get(key) ?? null; },
      setItem(key, value) { if (blocked) throw Error('blocked'); store.set(key, value); },
    },
  });
  return { bar, on };
}

test('a dismissed version stays hidden and a later one appears', () => {
  const store = new Map();
  const first = visit(store, '0.3.0'), other = visit(store, '0.3.0');
  assert.equal(first.bar.hidden, false);
  first.on.click();
  assert.equal(first.bar.hidden, true);
  other.on.pageshow(); // restored by Back after the dismissal
  assert.equal(other.bar.hidden, true);
  assert.equal(visit(store, '0.3.0').bar.hidden, true);
  assert.equal(visit(store, '0.4.0').bar.hidden, false);
});

test('blocked storage still shows and hides the bar', () => {
  const page = visit(new Map(), '0.3.0', true);
  assert.equal(page.bar.hidden, false);
  page.on.click();
  assert.equal(page.bar.hidden, true);
});
