/* Run against a disposable scripts/demo.py fixture; never changes application data. */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const {chromium} = require(process.env.PLAYWRIGHT_MODULE || 'playwright');
const [origin, mode = 'normal', baseline] = process.argv.slice(2);

// Count real network documents/streams and stream ownership in each rendered document.
(async () => {
  const browser = await chromium.launch({headless: true,
    executablePath: process.env.CHROME_PATH || '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'});
  try {
    for (const scenario of ['fresh', 'returning', 'timezone', 'boundary', 'explicit', 'week', 'saved', 'saved-all', 'blocked']) {
      const boundary = new Date().getUTCHours() >= 10 ? 'Pacific/Kiritimati' : 'America/Los_Angeles';
      const timezone = scenario === 'boundary' ? boundary : scenario === 'timezone' ? 'America/Los_Angeles' : 'UTC';
      if (scenario === 'boundary') assert.notEqual(new Date().toLocaleDateString('en-US', {timeZone: timezone}), new Date().toLocaleDateString('en-US', {timeZone: 'UTC'}));
      const context = await browser.newContext({timezoneId: timezone, locale: scenario === 'week' ? 'en-GB' : 'en-US'});
      await context.route('https://**/*', route => route.abort());
      if (baseline) await context.route('**/live.js?*', route => route.fulfill({contentType: 'text/javascript', body: fs.readFileSync(baseline, 'utf8')}));
      if (scenario === 'returning') await context.addCookies([
        {name: 'tz', value: 'Asia/Tokyo', url: origin}, {name: 'tunetrail-weekstart', value: '0', url: origin}]);
      await context.addInitScript(({scenario}) => {
        // Observe native streams without replacing their network behavior.
        const Native = window.EventSource;
        window.__streams = [];
        window.EventSource = class extends Native {
          constructor(...args) { super(...args); window.__streams.push(this); }
        };
        if (scenario === 'saved' || scenario === 'saved-all') localStorage.setItem('period_selection_1:home', scenario === 'saved' ? 'week' : 'all_time');
        if (scenario === 'blocked') Object.defineProperty(document, 'cookie', {get: () => '', set: () => {}});
      }, {scenario});
      const page = await context.newPage();
      const documents = [], streams = [];
      page.on('request', req => {
        if (req.resourceType() === 'document') documents.push(req.url());
        if (new URL(req.url()).pathname === '/ana/events') streams.push(req.url());
      });
      const path = '/ana' + (scenario === 'explicit' ? '?tz=Asia%2FTokyo' : '');
      await page.goto(origin + path).catch(e => {if (!e.message.includes('interrupted')) throw e;});
      await page.waitForTimeout(1200);
      const state = await page.evaluate(() => ({timezone: document.body.dataset.timezone,
        week: document.body.dataset.weekStart, active: window.__streams.filter(s => s.readyState !== 2).length}));
      console.log(JSON.stringify({mode, scenario, documents: documents.length, streams: streams.length, ...state}));
      if (!baseline) {
        const two = scenario === 'saved' || scenario === 'week' || (['timezone', 'boundary'].includes(scenario) && mode !== 'forced');
        assert.equal(documents.length, two ? 2 : 1, scenario);
        assert.equal(streams.length, 1, scenario);
        assert.equal(state.active, 1, scenario);
        if (scenario === 'returning' || scenario === 'explicit') assert.equal(state.timezone, mode === 'forced' ? 'UTC' : 'Asia/Tokyo');
        if (scenario === 'week') assert.equal(state.week, '1');
        if (['timezone', 'boundary'].includes(scenario)) assert.equal(state.timezone, mode === 'forced' ? 'UTC' : timezone);
      }
      // A manual revisit exercises persisted preferences without creating another stream in the old document.
      if (scenario === 'fresh' && !baseline) {
        const before = documents.length;
        await page.goto(origin + '/ana'); await page.waitForTimeout(300);
        assert.equal(documents.length - before, 1);
      }
      await context.close();
    }
  } finally { await browser.close(); }
})().catch(error => {console.error(error); process.exitCode = 1;});
