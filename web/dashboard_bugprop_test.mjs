// After npm ci --ignore-scripts, run node --test dashboard_bugprop_test.mjs.
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { test } from 'node:test';

import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { createServer } from 'vite';

const root = fileURLToPath(new URL('.', import.meta.url));
const fixtureModule = 'virtual:dashboard-poll-fixture';
const from = new Date('2026-10-25T00:00:00Z');
const range = { from, to: new Date('2026-10-25T01:00:00Z'), bucket: 'hour', name: '24h' };
const requestCounts = [1, 0, ...Array.from({ length: 39 }, (_, i) => i + 2)];
const onUnauthorized = () => assert.fail('fixture should never need authentication');

test('dashboard request counts', async (t) => {
  // The pages render their actual components. Supply the admin response
  // directly to the polling hook so this runs without a browser or gateway.
  const vite = await createServer({
    root,
    server: { middlewareMode: true, ws: false },
    plugins: [{
      name: 'dashboard-test-poll',
      enforce: 'pre',
      resolveId(id, importer) {
        if (id === fixtureModule || (id === '../hooks' && /\/(Overview|Sessions)\.tsx$/.test(importer ?? ''))) {
          return '\0' + fixtureModule;
        }
      },
      load(id) {
        if (id !== '\0' + fixtureModule) return;
        return `
          export * from '/src/hooks.ts';
          let data;
          export const setData = (value) => { data = value; };
          export const usePoll = () => ({ data, error: undefined, loading: false });
        `;
      },
    }],
  });
  t.after(() => vite.close());
  const { setData } = await vite.ssrLoadModule(fixtureModule);
  const { Overview } = await vite.ssrLoadModule('/src/pages/Overview.tsx');
  const { SessionDetail } = await vite.ssrLoadModule('/src/pages/Sessions.tsx');

  function overview(requests) {
    const group = {
      key: '2026-10-25T00:00:00Z', requests, rejected: 0, errors: 0, cost_micro_usd: 0,
    };
    setData({ total: { groups: [group] }, series: { groups: [group] }, routes: { groups: [] } });
    return renderToStaticMarkup(createElement(Overview, { range, tenant: '', onUnauthorized }));
  }

  await t.test('request chart tick labels are distinct whole numbers', () => {
    for (const requests of requestCounts) {
      const html = overview(requests);
      const chart = html.match(/Requests per hour[\s\S]*?(<svg[\s\S]*?<\/svg>)/)?.[1];
      assert.ok(chart, 'request chart should render');
      const labels = [...chart.matchAll(/<text[^>]+text-anchor="end"[^>]*>([^<]+)<\/text>/g)].map((m) => m[1]);
      assert.ok(labels.length >= 2, 'request chart should show at least two axis ticks');
      assert.ok(labels.every((label) => /^\d+$/.test(label)), `count ${requests}: ${labels}`);
      assert.equal(new Set(labels).size, labels.length, `count ${requests}: duplicate ticks ${labels}`);
    }
  });

  await t.test('overview and session spend tiles pluralize request counts', () => {
    for (const requests of requestCounts) {
      const overviewHTML = overview(requests);
      setData({
        session: { session_id: 'test', tenant_id: 'demo', first: from.toISOString(), last: from.toISOString(), requests, cost_micro_usd: 0 },
        events: [],
      });
      const sessionHTML = renderToStaticMarkup(createElement(SessionDetail, { tenant: 'demo', id: 'test', onUnauthorized }));
      const label = new RegExp(`>${requests} request${requests === 1 ? '' : 's'}<`);
      assert.match(overviewHTML, label, 'overview spend tile');
      assert.match(sessionHTML, label, 'session spend tile');
    }
  });
});

test('dashboard polling rules', async (t) => {
  const vite = await createServer({
    root,
    server: { middlewareMode: true, ws: false },
  });
  t.after(() => vite.close());
  const { Poller, refreshMs, readTimeoutMs } = await vite.ssrLoadModule('/src/poll.ts');
  const { get } = await vite.ssrLoadModule('/src/api.ts');

  const store = new Map();
  const previousStorage = globalThis.sessionStorage;
  globalThis.sessionStorage = {
    getItem: (key) => store.get(key) ?? null,
    setItem: (key, value) => store.set(key, String(value)),
    removeItem: (key) => store.delete(key),
  };
  const previousFetch = globalThis.fetch;
  t.after(() => {
    globalThis.fetch = previousFetch;
    if (previousStorage === undefined) delete globalThis.sessionStorage;
    else globalThis.sessionStorage = previousStorage;
  });

  function deferred() {
    let resolve;
    let reject;
    const promise = new Promise((res, rej) => {
      resolve = res;
      reject = rej;
    });
    return { promise, resolve, reject };
  }

  function fakeFetch() {
    const calls = [];
    globalThis.fetch = (url, init) => {
      const d = deferred();
      const call = { url, init, ...d };
      calls.push(call);
      const abort = () => d.reject(new DOMException('The operation was aborted.', 'AbortError'));
      if (init?.signal?.aborted) abort();
      else init?.signal?.addEventListener('abort', abort);
      return d.promise;
    };
    return calls;
  }

  function respond(call, body, status = 200) {
    call.resolve(new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } }));
  }

  async function flush() {
    for (let i = 0; i < 12; i++) await Promise.resolve();
  }

  async function tick(timers, clock, ms) {
    clock.value += ms;
    timers.tick(ms);
    await flush();
  }

  await t.test('runs one read at a time and waits 10 s after it ends', async (st) => {
    const timers = st.mock.timers;
    timers.enable({ apis: ['setTimeout'] });
    st.after(() => timers.reset());
    const calls = fakeFetch();
    const clock = { value: 100_000 };
    const states = [];
    const poller = new Poller(
      (signal) => get('/admin/v1/usage', {}, signal),
      'a',
      (state) => states.push(state),
      () => assert.fail('fixture should not be unauthorized'),
      () => true,
      () => clock.value,
    );
    poller.start();
    await flush();
    assert.equal(calls.length, 1);
    await tick(timers, clock, refreshMs);
    await tick(timers, clock, refreshMs);
    assert.equal(calls.length, 1, 'a timed read must not start while one runs');
    respond(calls[0], { n: 1 });
    await flush();
    assert.deepEqual(states.at(-1), { data: { n: 1 }, error: undefined, loading: false });
    await tick(timers, clock, refreshMs - 1);
    assert.equal(calls.length, 1);
    await tick(timers, clock, 1);
    assert.equal(calls.length, 2);
    poller.stop();
  });

  await t.test('a new key aborts the old read and ignores its late answer', async (st) => {
    const timers = st.mock.timers;
    timers.enable({ apis: ['setTimeout'] });
    st.after(() => timers.reset());
    const pending = [];
    const poller = new Poller(
      (signal) => {
        const d = deferred();
        pending.push({ ...d, signal });
        return d.promise;
      },
      'a',
      () => {},
      () => assert.fail('fixture should not be unauthorized'),
      () => true,
      () => 0,
    );
    poller.start();
    assert.equal(pending.length, 1);
    poller.setKey('b');
    assert.equal(pending[0].signal.aborted, true);
    assert.equal(pending.length, 2);
    pending[0].resolve('old');
    await flush();
    pending[1].resolve('new');
    await flush();
    const states = [];
    const poller2 = new Poller(
      (signal) => {
        const d = deferred();
        pending.push({ ...d, signal });
        return d.promise;
      },
      'c',
      (state) => states.push(state),
      () => assert.fail('fixture should not be unauthorized'),
      () => true,
      () => 0,
    );
    poller2.start();
    const first = pending.at(-1);
    poller2.setKey('d');
    const second = pending.at(-1);
    second.resolve('newer');
    await flush();
    first.resolve('older');
    await flush();
    assert.equal(states.at(-1).data, 'newer');
    poller.stop();
    poller2.stop();
  });

  await t.test('a hidden tab does not poll and catches up when visible', async (st) => {
    const timers = st.mock.timers;
    timers.enable({ apis: ['setTimeout'] });
    st.after(() => timers.reset());
    const calls = fakeFetch();
    const clock = { value: 1_000 };
    let visible = false;
    const poller = new Poller(
      (signal) => get('/admin/v1/sessions', {}, signal),
      'a',
      () => {},
      () => assert.fail('fixture should not be unauthorized'),
      () => visible,
      () => clock.value,
    );
    poller.start();
    await flush();
    assert.equal(calls.length, 0, 'a hidden tab must not read');
    await tick(timers, clock, 30_000);
    assert.equal(calls.length, 0);
    visible = true;
    poller.visibilityChanged();
    await flush();
    assert.equal(calls.length, 1, 'a visible tab without data reads at once');
    respond(calls[0], { sessions: [] });
    await flush();
    await tick(timers, clock, 5_000);
    visible = false;
    poller.visibilityChanged();
    await tick(timers, clock, 30_000);
    assert.equal(calls.length, 1, 'a hidden tab stops its timer');
    visible = true;
    poller.visibilityChanged();
    await flush();
    assert.equal(calls.length, 2, 'a visible tab reads at once when its data is older than 10 s');
    respond(calls[1], { sessions: [] });
    await flush();
    visible = false;
    poller.visibilityChanged();
    await tick(timers, clock, 2_000);
    visible = true;
    poller.visibilityChanged();
    await flush();
    assert.equal(calls.length, 2, 'a tab with data younger than 10 s waits');
    await tick(timers, clock, 7_999);
    assert.equal(calls.length, 2);
    await tick(timers, clock, 1);
    assert.equal(calls.length, 3);
    poller.stop();
  });

  await t.test('a hung read shows a timeout error, keeps data, and polling continues', async (st) => {
    const timers = st.mock.timers;
    timers.enable({ apis: ['setTimeout'] });
    st.after(() => timers.reset());
    const calls = fakeFetch();
    const clock = { value: 0 };
    const states = [];
    const poller = new Poller(
      (signal) => get('/admin/v1/info', {}, signal),
      'a',
      (state) => states.push(state),
      () => assert.fail('fixture should not be unauthorized'),
      () => true,
      () => clock.value,
    );
    poller.start();
    await flush();
    respond(calls[0], { n: 1 });
    await flush();
    assert.deepEqual(states.at(-1).data, { n: 1 });
    await tick(timers, clock, refreshMs);
    assert.equal(calls.length, 2);
    await tick(timers, clock, readTimeoutMs - 1);
    assert.equal(calls[1].init.signal.aborted, false);
    await tick(timers, clock, 1);
    assert.equal(calls[1].init.signal.aborted, true);
    assert.equal(states.at(-1).error.message, 'The admin API did not answer in 120 s. The dashboard tries again.');
    assert.equal(states.at(-1).loading, false);
    assert.deepEqual(states.at(-1).data, { n: 1 });
    await tick(timers, clock, refreshMs);
    assert.equal(calls.length, 3, 'polling must continue after a timeout');
    poller.stop();
  });

  await t.test('unmount aborts the read and shows no error', async (st) => {
    const timers = st.mock.timers;
    timers.enable({ apis: ['setTimeout'] });
    st.after(() => timers.reset());
    const calls = fakeFetch();
    const clock = { value: 0 };
    const states = [];
    const poller = new Poller(
      (signal) => get('/admin/v1/info', {}, signal),
      'a',
      (state) => states.push(state),
      () => assert.fail('fixture should not be unauthorized'),
      () => true,
      () => clock.value,
    );
    poller.start();
    await flush();
    assert.equal(calls.length, 1);
    poller.stop();
    await flush();
    assert.equal(calls[0].init.signal.aborted, true);
    assert.equal(states.some((state) => state.error !== undefined), false);
    await tick(timers, clock, refreshMs * 3);
    assert.equal(calls.length, 1);
  });

  await t.test('an unauthorized response calls the token handler', async (st) => {
    const timers = st.mock.timers;
    timers.enable({ apis: ['setTimeout'] });
    st.after(() => timers.reset());
    const calls = fakeFetch();
    const clock = { value: 0 };
    const states = [];
    let unauthorized = 0;
    const poller = new Poller(
      (signal) => get('/admin/v1/info', {}, signal),
      'a',
      (state) => states.push(state),
      () => {
        unauthorized++;
      },
      () => true,
      () => clock.value,
    );
    poller.start();
    await flush();
    respond(calls[0], { error: 'The admin token is missing or not correct.' }, 401);
    await flush();
    assert.equal(unauthorized, 1);
    assert.equal(states.at(-1).loading, false);
    assert.match(states.at(-1).error.message, /admin token/);
    poller.stop();
  });
});
