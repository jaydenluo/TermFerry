// Optional panel regression with jsdom on NODE_PATH. Engine checks run in Go.
const test = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('../node_modules/esbuild');
const { testDOM } = require('./test-dom.cjs');

test('space ranking, drill-down, missing values and cancelled requests', async (t) => {
  const bundle = buildSync({
    stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
      import { createRoot } from 'react-dom/client';
      import { act } from 'react';
      import Panel from '../src/workspace/database/DatabaseSpacePanel';
      window.IS_REACT_ACT_ENVIRONMENT = true;
      window.flush = act;
      const root = createRoot(document.getElementById('root'));
      window.renderPanel = () => act(async () => root.render(
        <Panel workspaceId="ws" profileId="one" database="sales" engine="postgres" />));
    ` },
    bundle: true, write: false, jsx: 'automatic', loader: { '.css': 'empty' },
  }).outputFiles[0].text;
  const { window } = testDOM('<div id="root"></div>', { url: 'https://localhost/', runScripts: 'outside-only' });
  t.after(() => window.close());
  window.MessageChannel = class { port1 = {}; port2 = { postMessage: () => setImmediate(this.port1.onmessage) }; };
  window.HTMLCanvasElement.prototype.getContext = () => null;
  window.localStorage.setItem('termferry.language', 'en');
  const calls = [];
  window.go = { main: { App: {
    CancelDatabaseRequest: async () => {},
    ReadDatabaseSpace: (workspace, profile, input) => new Promise((resolve, reject) => {
      calls.push({ workspace, profile, input, resolve, reject });
    }),
  } } };
  window.eval(bundle);
  await window.renderPanel();
  const doc = window.document;
  const act = fn => window.flush(async () => { fn(); });
  const click = selector => act(() => doc.querySelector(selector).click());
  const submit = 'button[type=submit]';
  await click(submit);
  await click('.db-space-actions button[type=button]');
  await click(submit);
  const time = '2026-12-17T10:00:00Z';
  const row = (table, growthBytes, growthRate) => ({ database: 'sales', schema: 's.x', table, time, growthBytes, growthRate });
  const data = {
    ...calls[1].input, engine: 'postgres', collectedAt: time, source: 'pg_table_size', visibleCount: 4,
    daily: [{ day: '2026-12-15', time: '2026-12-15T15:00:00Z', totalBytes: 100 }, { day: '2026-12-17', time, totalBytes: 90 }],
    tables: [row('big', 100, 5), row('small', 40, 25), row('down', -8, -10), { ...row('new', null, null), firstSeen: true }],
    databases: [{ ...row('', 3, 15), schema: '', database: 'other' }, { ...row('', 5, 10), schema: '' }],
  };
  await act(() => calls[1].resolve(data));
  await act(() => calls[0].resolve({ ...data, database: 'stale' }));
  const ranking = doc.querySelector('.db-space-growth');
  assert.match(doc.querySelector('.db-space-context').textContent, /sales/);
  assert.ok(doc.querySelector('.db-space-trend canvas'));
  const names = () => Array.from(ranking.querySelectorAll('tbody button'), node => node.textContent);
  assert.deepEqual(names(), ['s.x.big', 's.x.small', 's.x.down', 's.x.new']);
  assert.match(ranking.textContent, /−8 B/);
  assert.match(ranking.textContent, /Newly visibleUnavailable/);
  const rate = '.db-space-growth th:nth-child(3) button';
  await click(rate);
  assert.deepEqual(names(), ['s.x.small', 's.x.big', 's.x.down', 's.x.new']);
  await click(rate);
  assert.deepEqual(names(), ['s.x.down', 's.x.big', 's.x.small', 's.x.new']);
  await click('.db-space-growth [aria-pressed=false]');
  assert.deepEqual(names(), ['sales', 'other']);
  await click(rate);
  assert.deepEqual(names(), ['other', 'sales']);
  await click('.db-space-growth [aria-pressed=false]');
  await click('.db-space-growth tbody button');
  assert.deepEqual({ ...calls[2].input }, { database: 'sales', schema: 's.x', table: 'small' });
  await act(() => calls[2].reject('read failed'));
  assert.ok(doc.querySelector('[role=alert]'));
  assert.equal(doc.querySelector('.db-space-growth'), null);
});
