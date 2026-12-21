const test = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { testDOM } = require('./test-dom.cjs');

test('audit filters show the destination and confirmation clears operational history', async t => {
  const { window: w } = testDOM('<div id="root"></div>', {
    url: 'https://localhost/', runScripts: 'outside-only',
  });
  t.after(() => w.close());
  w.IS_REACT_ACT_ENVIRONMENT = true;
  w.ResizeObserver = class { observe() {} disconnect() {} };
  w.MessageChannel = class { port1 = {}; port2 = { postMessage: () => setImmediate(this.port1.onmessage) }; };
  w.HTMLDialogElement.prototype.showModal = function () { this.open = true; };
  w.HTMLDialogElement.prototype.close = function () { this.open = false; };
  w.eval(`(${initialize.toString()})()`);
  w.eval(buildSync({
    stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
      import { act } from 'react';
      window.act = act;
      window.renderApp = () => require('../src/main');
    ` },
    bundle: true, write: false, jsx: 'automatic',
    loader: { '.css': 'empty', '.webp': 'dataurl', '.svg': 'dataurl', '.png': 'dataurl', '.woff2': 'dataurl' },
  }).outputFiles[0].text);
  const act = fn => w.act(async () => { fn(); });
  const find = selector => w.document.querySelector(selector);
  const click = selector => act(() => {
    const button = find(selector);
    assert.ok(button, selector);
    button.click();
  });
  const fill = (label, value) => act(() => {
    const input = [...w.document.querySelectorAll('.audit-filters label')]
      .find(node => node.textContent.trim() === label).querySelector('input');
    Object.getOwnPropertyDescriptor(w.HTMLInputElement.prototype, 'value').set.call(input, value);
    input.dispatchEvent(new w.Event('input', { bubbles: true }));
  });

  await act(() => w.renderApp());
  await act(() => {
    const nav = [...w.document.querySelectorAll('.sidebar-link')].find(node => node.textContent.includes('日志'));
    assert.ok(nav);
    nav.click();
  });
  await click('#logs-audit-tab');
  assert.match(find('#logs-audit-panel').textContent, /放行/);
  assert.match(find('#logs-audit-panel').textContent, /模型请求.*本机模型/);
  for (const [label, value] of [['任务', 'fixture-1'], ['调用方', 'external'], ['目标', 'workspace-a'], ['日期', '2026-12-18']]) {
    await fill(label, value);
  }
  assert.equal(w.document.querySelectorAll('#logs-audit-panel tbody tr').length, 1);
  assert.match(find('#logs-audit-panel tbody tr').textContent, /拒绝.*外部客户端/);
  await click('.audit-actions button:last-child');
  await click('dialog .modal-footer button:first-child');
  assert.equal(w.document.querySelectorAll('#logs-audit-panel tbody tr').length, 1);
  await click('.audit-actions button:last-child');
  await click('dialog .modal-footer button:last-child');
  assert.match(find('#logs-audit-panel').textContent, /暂无操作记录/);
  await click('#logs-execution-tab');
  assert.doesNotMatch(find('#logs-execution-panel').textContent, /execution fixture/);
});

function initialize() {
  localStorage.setItem('termferry.language', 'zh-CN');
  let audit = [
    { caller: 'TermFerry', taskId: 'fixture-3', target: 'fixture · localhost', result: 'success', destination: 'local_model', day: '18' },
    { caller: 'external', taskId: 'fixture-1', target: 'workspace-a', result: 'denied', destination: 'mcp', day: '18' },
    { caller: 'external', taskId: 'fixture-1', target: 'workspace-b', result: 'failure', destination: 'mcp', day: '18' },
    { caller: 'local', taskId: 'fixture-1', target: 'workspace-a', result: 'allowed', destination: 'agent', day: '18' },
    { caller: 'external', taskId: 'fixture-2', target: 'workspace-a', result: 'canceled', destination: 'mcp', day: '18' },
    { caller: 'external', taskId: 'fixture-1', target: 'workspace-a', result: 'canceled', destination: 'mcp', day: '17' },
  ].map(({ result, day, ...detail }, i) => ({
    id: i + 1, time: `2026-12-${day}T12:00:00`, action: detail.destination === 'local_model' ? 'model_request' : 'tool_call', result,
    message: '', detail: JSON.stringify(detail),
  }));
  let logs = [{ id: 1, time: '2026-12-18T12:00:00', level: 'info', message: 'execution fixture' }];
  window.runtime = new Proxy({ EventsOnMultiple: () => () => {} }, { get: (obj, key) => obj[key] || (() => {}) });
  const app = {
    GetAppInfo: () => ({ version: 'test' }),
    RecentAudit: () => audit,
    RecentLogs: () => logs,
    ClearHistory: () => { audit = []; logs = []; },
  };
  window.go = { main: { App: new Proxy(app, { get: (obj, key) => async (...args) => obj[key]?.(...args) ?? [] }) } };
}
