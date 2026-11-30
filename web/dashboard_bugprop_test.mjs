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
