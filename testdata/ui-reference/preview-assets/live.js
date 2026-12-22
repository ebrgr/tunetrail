(() => {
  const body = document.body;
  const query = new URLSearchParams(location.search);
  const cookies = () => Object.fromEntries(document.cookie.split(';').map(part => part.trim().split('=').map(decodeURIComponent)));
  // Compare persisted preferences with the rendered context before replacing the document.
  let changed = false;
  try {
    const stored = cookies();
    const tz = Intl.DateTimeFormat().resolvedOptions().timeZone;
    if (!stored.tz && tz) {
      // IANA zone names are cookie-safe; Go reads this value without URL decoding.
      document.cookie = `tz=${tz}; Path=/; Max-Age=31536000; SameSite=Lax`;
      changed = cookies().tz === tz && !query.has('tz') && body.dataset.forceTimezone !== 'true' && tz !== body.dataset.timezone;
    }
    let first = 0;
    try { first = new Intl.Locale(navigator.language).getWeekInfo().firstDay % 7; } catch {}
    // Renamed from koito-weekstart in ISSUE-111 (no fallback, user decision).
    if (stored['tunetrail-weekstart'] !== String(first)) {
      document.cookie = `tunetrail-weekstart=${first}; Path=/; Max-Age=31536000; SameSite=Lax`;
      changed ||= cookies()['tunetrail-weekstart'] === String(first) && String(first) !== body.dataset.weekStart;
    }
    if (body.dataset.section === 'home' && !query.has('period')) {
      const cached = localStorage.getItem(`period_selection_${body.dataset.profileId}:home`);
      if (['day','week','month','year'].includes(cached)) {query.set('period',cached);location.replace(location.pathname+'?'+query);return;}
    }
  } catch {}
  if (changed) {location.reload();return;}
  // Delegation survives a history snapshot refresh after deleting a listen.
  document.addEventListener('click', event => {
    const link = event.target.closest('.period-selector a');
    if (!link || body.dataset.section !== 'home') return;
    try {localStorage.setItem(`period_selection_${body.dataset.profileId}:home`,new URL(link.href).searchParams.get('period'));} catch {}
  });
  // Apply the selected display option using the existing GET form.
  const rewindForm = document.querySelector('[data-rewind-time-form]');
  rewindForm?.querySelector('input[name=show_time]')?.addEventListener('change', () => rewindForm.requestSubmit());
  // Cards are drawn on the server: pass on the theme chosen in this browser (ISSUE-099).
  document.addEventListener('click', event => {
    const link = event.target.closest('a[data-card-theme]');
    if (!link) return;
    const url = new URL(link.href);
    url.searchParams.set('theme', document.documentElement.dataset.theme);
    link.href = url;
  });
  const shareForm = document.querySelector('[data-share-name-form]');
  shareForm?.querySelector('input[name=name]')?.addEventListener('change', () => shareForm.requestSubmit());
  // Each activation owns its requests; suspended documents must not retain authority.
  let active = null;

  // Bound request lifetimes, including body reads and sibling fetches, to one activation.
  async function requestScope(parent, operation) {
    const request = new AbortController();
    const abort = () => request.abort();
    if (parent.signal.aborted) request.abort();
    parent.signal.addEventListener('abort', abort, {once: true});
    const timeout = setTimeout(abort, 10000);
    try { return await operation(request.signal); }
    finally {
      request.abort(); // Cancel sibling work when an activation batch rejects early.
      clearTimeout(timeout);
      parent.signal.removeEventListener('abort', abort);
    }
  }

  // The server marks administrator sessions with data-admin (ISSUE-109); no role fetch is needed.
  const admin = 'admin' in body.dataset;
  const signedIn = 'signedIn' in body.dataset;
  const manageListening = 'manageListening' in body.dataset;

  // Restore authority and compare server-resolved context without trusting preference cookies.
  async function activate(restored) {
    active?.abort();
    const controller = new AbortController();
    active = controller;
    window.TuneTrailTheme?.refresh();
    if (!restored) return;
    try {
      await requestScope(controller, async signal => {
        const head = await fetch(location.href, {signal, cache: 'no-store', credentials: 'same-origin', method: 'HEAD'});
        if (signal.aborted || active !== controller) return;
        const language = head.headers.get('Content-Language');
        const generation = head.headers.get('X-TuneTrail-UI-Generation');
        const timezone = head.headers.get('X-TuneTrail-Timezone');
        const week = head.headers.get('X-TuneTrail-Week-Start');
        const session = head.headers.get('X-TuneTrail-Admin');
        // A login, logout or expiry while suspended reloads instead of showing a stale badge.
        if (head.redirected || head.status === 404 || head.status === 410 ||
            (language && language !== document.documentElement.lang) ||
            (generation && generation !== body.dataset.uiGeneration) ||
            (timezone && body.dataset.timezone && timezone !== body.dataset.timezone) ||
            (week && body.dataset.weekStart && week !== body.dataset.weekStart) ||
            (session && session !== String(admin)) ||
            head.headers.get('X-TuneTrail-Signed-In') !== String(signedIn) ||
            head.headers.get('X-TuneTrail-Manage-Listening') !== String(manageListening)) {
          location.reload(); return;
        }
      });
    } catch {
      // The dialog controller owns sensitive controls and its independent session revalidation.
    }
  }

  addEventListener('pagehide', () => {
    active?.abort();
    active = null;
  });
  addEventListener('pageshow', event => { if (event.persisted) activate(true); });

  // A history navigation may rebuild the page from the HTTP cache without the bfcache;
  // revalidate it like a restore so a stale badge or controls never survive a logout.
  activate(performance.getEntriesByType('navigation')[0]?.type === 'back_forward');

/* Live "now playing" (ISSUE-084). The stream only announces a new state; the element
   is then fetched from this same page. It stays closed while the tab is hidden, and
   without this script the page simply shows the state it was loaded with. */
  // Preference navigation returns before this document can open an event stream.
  const current = () => document.querySelector('[data-now-playing]');
  const slug = document.body.dataset.profileSlug;
  if (!current() || !slug || !window.EventSource) return;
  let source = null;
  let request = null;

  async function update(token) {
    request?.abort();
    if (current().dataset.nowPlaying === token) return;
    const controller = request = new AbortController();
    const url = new URL(location.href);
    url.searchParams.set('partial', 'playing');
    try {
      const response = await fetch(url, {signal: controller.signal, cache: 'no-store',
        credentials: 'same-origin', redirect: 'error', headers: {'X-TuneTrail-Partial': '1'}});
      if (!response.ok) return;
      const template = document.createElement('template');
      template.innerHTML = (await response.text()).trim();
      const next = template.content.firstElementChild;
      if (next?.matches('[data-now-playing]') && !controller.signal.aborted) swap(current(), next);
    } catch {
      // The next reconnection announces the state again.
    }
  }

  // ISSUE-366: the new block starts with the old cover colours and moves to its own on
  // the next frame, so the registered properties fade instead of jumping.
  function swap(old, next) {
    const paint = () => window.TuneTrailAccent?.paint(next);
    const fade = old.hasAttribute('data-accent') && next.hasAttribute('data-accent-colors');
    if (fade) {
      next.setAttribute('data-accent', '');
      next.setAttribute('style', old.getAttribute('style'));
    }
    old.replaceWith(next);
    if (fade) requestAnimationFrame(() => requestAnimationFrame(paint));
    else paint();
  }

  function close() {
    source?.close();
    source = null;
    request?.abort();
  }
  function open() {
    if (document.hidden) {close();return;}
    // A refused stream (for example after a sign-out) stays closed until the tab returns.
    if (source && source.readyState !== EventSource.CLOSED) return;
    source = new EventSource(`/${encodeURIComponent(slug)}/events`);
    source.addEventListener('now-playing', event => update(event.data));
  }

  document.addEventListener('visibilitychange', open);
  addEventListener('pagehide', close);
  addEventListener('pageshow', event => { if (event.persisted) open(); });
  open();
})();
