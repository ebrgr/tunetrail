import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';
import test from 'node:test';

const script = readFileSync(new URL('../../assets/js/media-dialog.js', import.meta.url), 'utf8');

// Load the dialog script over a minimal page and return what a click on a task link needs.
function page(responses) {
  const listeners = {};
  const element = extra => ({dataset: {}, style: {}, textContent: '', attributes: new Set(), listeners: {},
    classList: {names: new Set(), toggle(name, on) { this.names[on ? 'add' : 'delete'](name); }},
    addEventListener(type, fn) { this.listeners[type] = fn; }, focus() {}, append() {}, replaceChildren(...nodes) { this.children = nodes; },
    setAttribute(name) { this.attributes.add(name); }, removeAttribute(name) { this.attributes.delete(name); },
    hasAttribute(name) { return this.attributes.has(name); }, contains: () => false, querySelector: () => null, querySelectorAll: () => [], ...extra});
  const status = element();
  const content = element();
  const parts = {'[data-task-content]': content, '[data-task-status]': status};
  const dialog = element({showModal() { this.open = true; }, close() { this.open = false; }, querySelector: selector => parts[selector] ??= element()});
  dialog.dataset = {loading: 'Loading', error: 'Failed', refreshError: 'Reload'};
  // A fragment is plain text here: the message that the task shows, or none.
  const createElement = () => {
    const created = element();
    created.content = {childElementCount: 1, get firstElementChild() {
      return element({id: 'task', matches: () => true,
        querySelector: selector => selector === '[data-section-message]' && created.innerHTML ? {textContent: created.innerHTML} : null});
    }};
    return created;
  };
  const document = {body: element(), documentElement: element(), getElementById: () => dialog, querySelector: () => null, querySelectorAll: () => [],
    createElement, addEventListener(type, fn) { (listeners[type] ??= []).push(fn); }};
  const window = {TuneTrailEnhance: {install() {}}, addEventListener() {}};
  vm.runInNewContext(script, {window, document, URL, URLSearchParams, AbortController, setTimeout, clearTimeout, addEventListener() {},
    location: {href: 'http://tune.test/ana/artist/1', origin: 'http://tune.test', pathname: '/ana/artist/1'}, history: {}, performance: {getEntriesByType: () => []},
    HTMLInputElement: class {}, HTMLElement: class {}, FormData: class {},
    fetch: async () => {
      const body = responses.shift();
      if (body === undefined) throw Error('offline');
      return {ok: true, status: 200, headers: {get: name => name === 'X-TuneTrail-Fragment' ? 'task' : null}, text: async () => body};
    }});
  const link = element({pathname: '/ana/manage/artist/1/image', href: 'http://tune.test/ana/manage/artist/1/image', title: 'Replace image',
    hasAttribute: () => false, getAttribute: () => null});
  const open = async () => {
    const event = {target: {closest: selector => selector === 'a[data-media-task]' ? link : null}, button: 0, preventDefault() {}};
    listeners.click.forEach(listener => listener(event));
    const loading = {text: status.textContent, visible: !status.classList.names.has('sr-only')};
    await new Promise(resolve => setTimeout(resolve, 5));
    return loading;
  };
  return {status, open};
}

test('a message shown by the task is only spoken by the status line', async () => {
  const {status, open} = page(['Image saved for Ana.']);
  // Loading has no other place on the screen, so it stays visible.
  assert.deepEqual(await open(), {text: 'Loading', visible: true});
  assert.equal(status.textContent, 'Image saved for Ana.');
  assert.ok(status.classList.names.has('sr-only'));
});

test('the status line is visible again for a later failure', async () => {
  const {status, open} = page(['Image saved for Ana.']);
  await open();
  await open();
  assert.equal(status.textContent, 'Failed');
  assert.ok(!status.classList.names.has('sr-only'));
});
