const { assertAnchoredPopup } = require('./anchored-popup.cjs');
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { chromium, webkit } = require('playwright');

const { outputFiles } = buildSync({
    stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
      import { createRoot } from 'react-dom/client';
      import { useCallback, useState } from 'react';
      import '../src/style.css';
      import InspectionCenter from '../src/components/InspectionCenter';
      import { ToastProvider } from '../src/components/Toast';
      import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
      import { applyLanguage } from '../src/i18n';
      applyLanguage('zh-CN');
      const servers = Array.from({length: 24}, (_, i) => ({ id: 's' + i, alias: '隔离主机 ' + i }));
      const sample = { at: new Date().toISOString(), status: 'alarm', detail: 'disk_percent', value: 90 };
      const rule = { id: 'existing', kind: 'disk', serverId: 's0', target: '/', threshold: 85, intervalMinutes: 5 };
      const event = { id: 'alarm', rule, kind: 'alarm', sample, ignored: false };
      const state = { autoRepair: false, checks: [{ rule, samples: [sample], open: event }], events: [event] };
      let worker = { installed: false, enabled: false, running: false };
      window.workerActions = [];
      window.go = { main: { App: {
        GetInspectionBackground: async () => ({ ...worker }),
        ConfigureInspectionBackground: async action => {
          window.workerActions.push(action);
          worker = { installed: action !== 'uninstall', enabled: action === 'enable', running: action === 'enable' };
        },
        GetInspections: async () => JSON.parse(JSON.stringify(state)),
        ListSavedDatabaseProfiles: async () => [],
        AddInspection: async draft => { window.saved = draft; },
        DiagnoseInspection: async () => ({ ...sample, value: 92 }),
        IgnoreInspectionEvent: async () => { event.ignored = true; },
      } } };
      function Harness() {
        const [active, setActive] = useState(true);
        const open = useCallback(() => setActive(true), []);
        return <ToastProvider><ConfirmationProvider>
          <button type="button" onClick={() => setActive(false)}>返回其他页面</button>
          <InspectionCenter servers={servers} active={active} onOpen={open} />
        </ConfirmationProvider></ToastProvider>;
      }
      createRoot(document.getElementById('fixture')).render(<Harness />);
    ` },
    bundle: true, write: false, outdir: 'out', jsx: 'automatic',
});

test('inspection dropdowns float without changing layout and alerts support diagnosis and suppression', async t => {
  const browser = await (process.env.TERMFERRY_LAYOUT === 'webkit' ? webkit : chromium).launch();
  t.after(() => browser.close());
  for (const [width, height] of [[1024, 760], [360, 650], [420, 375]]) {
    const page = await browser.newPage({ viewport: { width, height } });
    page.setDefaultTimeout(6000);
    try {
      await page.setContent('<!doctype html><div id="fixture"></div>');
      if (height < 400) {
        await page.evaluate(() => {
          const dialog = document.body.appendChild(document.createElement('dialog'));
          dialog.style.cssText = 'width: 96vw; max-height: 88vh; padding: 4px; overflow: auto';
          dialog.appendChild(document.querySelector('#fixture'));
          dialog.showModal();
        });
      }
      await page.addStyleTag({ content: outputFiles.find(file => file.path.endsWith('.css')).text });
      await page.addScriptTag({ content: outputFiles.find(file => file.path.endsWith('.js')).text });
      const button = name => page.getByRole('button', { name, exact: true });
      const options = page.getByRole('listbox');
      await button('筛选').click();
      for (const [label, option] of [['筛选服务器', '隔离主机 0'], ['筛选巡检类型', '磁盘用量']]) {
        const trigger = page.getByRole('combobox', { name: label });
        await trigger.scrollIntoViewIfNeeded();
        const card = page.locator('.inspection-check').first();
        const before = await card.boundingBox();
        await trigger.click();
        await assertAnchoredPopup(trigger, options, card, before);
        await options.getByRole('option', { name: option, exact: true }).click();
      }
      await button('重置筛选').click();
      assert.equal(await page.getByRole('combobox', { name: '筛选服务器' }).innerText(), '全部服务器');
      await button('添加巡检').click();
      await page.getByRole('combobox', { name: '巡检类型', exact: true }).click();
      assert.equal(await options.getByRole('option').count(), 7);
      await options.getByRole('option', { name: '资源增长' }).click();
      const server = page.getByRole('combobox', { name: '服务器', exact: true });
      const target = page.getByRole('textbox', { name: '挂载点或 memory' });
      await server.scrollIntoViewIfNeeded();
      const before = await target.boundingBox();
      await server.click();
      await assertAnchoredPopup(server, options, target, before);
      assert.ok(await options.evaluate(el => el.scrollHeight > el.clientHeight));
      assert.ok(await page.locator('.inspection-body').evaluate(el => el.scrollWidth <= el.clientWidth + 1));
      await options.getByRole('option', { name: '隔离主机 23', exact: true }).click();
      await button('保存巡检').click();
      assert.equal(await page.evaluate(() => window.saved.serverId), 's23');
      const card = page.getByRole('region', { name: '巡检项目' });
      await card.getByRole('button', { name: '立即复测' }).click();
      await card.getByRole('status').filter({ hasText: '92' }).waitFor();
      await card.getByRole('button', { name: '详情' }).click();
      await card.getByRole('button', { name: '忽略当前通知' }).click();
      await page.getByRole('button', { name: /^通知记录/ }).click();
      await page.getByRole('region', { name: '通知记录' }).getByText(/已忽略/).waitFor();
      console.log(`Verified inspection controls at ${width} × ${height}`);
    } finally {
      await page.close();
    }
  }
});

test('inspection controls save a rule, run a read-only diagnosis and dismiss the notice', async t => {
  const { testDOM } = require('./test-dom.cjs');
  const { window } = testDOM('<div id="fixture"></div>', {
    url: 'https://fixture.invalid/',
    runScripts: 'outside-only',
    pretendToBeVisual: true,
    beforeParse(window) {
      window.HTMLDialogElement.prototype.showModal = function () { this.open = true; };
      window.HTMLDialogElement.prototype.close = function () { this.open = false; };
      window.HTMLElement.prototype.scrollIntoView = function () {};
    },
  });
  t.after(() => window.close());
  window.eval(outputFiles.find(file => file.path.endsWith('.js')).text);
  async function until(read) {
    for (let i = 0; i < 100; i++) {
      const value = read();
      if (value) return value;
      await new Promise(resolve => setTimeout(resolve, 10));
    }
    assert.fail('inspection interface did not update');
  }
  const query = selector => window.document.querySelector(selector);
  const matching = (selector, pattern) => [...window.document.querySelectorAll(selector)].find(el => pattern.test(el.textContent));
  async function click(selector, pattern) {
    const control = await until(() => {
      const el = matching(selector, pattern);
      return el && !el.matches(':disabled, [aria-disabled="true"]') && el;
    });
    control.click();
  }
  await click('button', /^巡检设置$/);
  await until(() => matching('[role=status]', /^仅桌面巡检$/));
  await click('button', /^启用后台巡检$/);
  await click('.app-confirmation button', /^取消$/);
  assert.equal(window.workerActions.length, 0);
  await click('button', /^启用后台巡检$/);
  await click('.app-confirmation button', /^启用$/);
  await until(() => matching('[role=status]', /^后台巡检已启用$/));
  await click('button', /^停用后台巡检$/);
  await until(() => matching('[role=status]', /^后台巡检已停用$/));
  await click('button', /^卸载后台巡检$/);
  await click('.app-confirmation button', /^卸载$/);
  await until(() => matching('[role=status]', /^仅桌面巡检$/));
  assert.deepEqual([...window.workerActions], ['enable', 'disable', 'uninstall']);
  assert.equal(query('.inspection-toggle input').checked, false);
  await click('button', /^添加巡检$/);
  await click('[role=combobox]', /^磁盘用量$/);
  assert.equal(query('[role=listbox]').children.length, 7);
  await click('[role=option]', /^资源增长$/);
  await click('[role=combobox]', /^请选择服务器$/);
  await click('[role=option]', /^隔离主机 23$/);
  // Capturing the draft precedes the refresh that re-enables card actions.
  const save = Promise.withResolvers();
  const app = window.go.main.App;
  const addInspection = app.AddInspection;
  app.AddInspection = async draft => {
    await addInspection(draft);
    await save.promise;
  };
  await click('button', /^保存巡检$/);
  assert.equal((await until(() => window.saved)).serverId, 's23');
  assert.equal(window.saved.target, 'memory');
  await until(() => matching('button', /^立即复测$/)?.disabled);
  save.resolve();
  await click('button', /^立即复测$/);
  await until(() => matching('[role=status]', /只读复测.*92/));
  await click('button', /^详情$/);
  await click('button', /^忽略当前通知$/);
  await until(() => !matching('button', /^忽略当前通知$/));
  await click('button', /^通知记录/);
  await until(() => matching('.inspection-card', /已忽略/));
});

test('native inspection clicks only focus history and denied delivery stays visible', async t => {
  const { testDOM } = require('./test-dom.cjs');
  const { window } = testDOM('<div id="fixture"></div>', {
    url: 'https://fixture.invalid/', runScripts: 'outside-only', pretendToBeVisual: true,
  });
  t.after(() => window.close());
  let refresh, scrolled, requests = 0;
  const delivery = { permission: 'denied', eventId: 'alarm', sequence: 1 };
  window.runtime = { EventsOnMultiple(name, handler) {
    if (name === 'inspection:changed') refresh = handler;
    return () => {};
  } };
  window.HTMLDialogElement.prototype.showModal = function () { this.open = true; };
  window.HTMLDialogElement.prototype.close = function () { this.open = false; };
  window.HTMLElement.prototype.scrollIntoView = function () { scrolled = this; };
  window.eval(outputFiles.find(file => file.path.endsWith('.js')).text);
  const app = window.go.main.App;
  const get = app.GetInspections;
  const extra = [];
  app.GetInspections = async () => {
    const state = await get();
    state.events.push({ ...state.events[0], kind: 'repair_failed', id: 'failed' });
    for (const kind of extra) state.events.push({ ...state.events[0], kind, id: kind });
    return state;
  };
  app.GetInspectionNotificationStatus = async () => ({ ...delivery });
  app.RequestInspectionNotifications = async () => { requests++; delivery.permission = 'denied'; };
  const calls = [];
  for (const action of ['DiagnoseInspection', 'IgnoreInspectionEvent', 'AuthorizeInspectionStart',
    'SetInspectionAutoRepair', 'RevokeInspectionStart', 'RemoveInspection', 'AddInspection']) {
    app[action] = async () => calls.push(action);
  }
  const query = selector => window.document.querySelector(selector);
  async function until(check) {
    for (let i = 0; i < 100; i++) {
      if (check()) return;
      await new Promise(resolve => setTimeout(resolve, 10));
    }
    assert.fail('notification state did not update');
  }
  const selected = () => query('article[aria-current=true]');
  await until(() => selected() && scrolled === selected());
  assert.match(selected().textContent, /巡检异常/);
  assert.equal(window.document.activeElement, selected());
  assert.match(query('.inspection-delivery').textContent, /系统已拒绝通知.*仅在应用内显示/);
  assert.equal(window.document.querySelectorAll('section[aria-label="通知记录"] article').length, 2);
  extra.push('data_resumed');
  refresh();
  await until(() => query('.toast-message')?.textContent.includes('采样已恢复'));
  assert.equal(window.document.querySelectorAll('section[aria-label="通知记录"] article').length, 3);
  const readStatus = app.GetInspectionNotificationStatus;
  app.GetInspectionNotificationStatus = async () => {
    // A new recovery is committed while the OS permission query is pending.
    extra.push('recovered', 'repair_succeeded');
    Object.assign(delivery, { eventId: 'recovered', sequence: 2 });
    app.GetInspectionNotificationStatus = readStatus;
    return readStatus();
  };
  refresh();
  await until(() => selected()?.textContent.includes('已恢复') && scrolled === selected());
  assert.equal(window.document.activeElement, selected());
  assert.match(query('.toast:last-child .toast-message').textContent, /^已恢复/);
  assert.equal(window.document.querySelectorAll('section[aria-label="通知记录"] article').length, 5);
  [...window.document.querySelectorAll('button')].find(button => button.textContent === '返回其他页面').click();
  await until(() => query('.inspection-page').hidden);
  refresh();
  await new Promise(resolve => setTimeout(resolve, 30));
  assert.equal(query('.inspection-page').hidden, true);
  Object.assign(delivery, { eventId: 'failed', sequence: 3, permission: 'allowed' });
  refresh();
  await until(() => selected()?.textContent.includes('处置失败') && scrolled === selected());
  assert.match([...window.document.querySelectorAll('section[aria-label="通知记录"] article')]
    .find(article => article.textContent.includes('处置失败'))?.textContent ?? '', /处置失败/);
  assert.match(query('.inspection-delivery').textContent, /已启用系统通知/);
  Object.assign(delivery, { eventId: 'expired', sequence: 4, permission: 'prompt' });
  refresh();
  await until(() => scrolled?.textContent.includes('不在巡检记录中'));
  assert.equal(selected(), null);
  assert.equal(requests, 0);
  query('.inspection-delivery button').click();
  await until(() => query('.inspection-delivery').dataset.permission === 'denied');
  assert.equal(requests, 1);
  assert.deepEqual(calls, []);
});
