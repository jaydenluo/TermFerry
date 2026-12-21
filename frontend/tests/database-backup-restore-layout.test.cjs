// Set TERMFERRY_LAYOUT=chromium, webkit or firefox for real viewport geometry.
const test = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');

function buildPanel() {
  return buildSync({
    stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
      import { createRoot } from 'react-dom/client';
      import { act } from 'react';
      import '../src/style.css';
      import '../src/workspace/database/DatabaseWorkspace.css';
      import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
      import Panel from '../src/workspace/database/DatabaseBackupPanel';
      const engine = document.body.dataset.engine;
      const manifest = {
        engine, database: 'src', files: [{ name: 'db', size: 45, sha256: 'a'.repeat(64) }],
        objects: Array.from({ length: 50 }, (_, i) => ({
          schema: engine === 'postgres' ? 'public' : 'src', name: 'orders_' + i + '_' + 'x'.repeat(52), kind: 'TABLE',
        })),
      };
      window.go = { main: { App: {
        ListDatabaseBackupPresets: async () => [],
        PickLocalFolder: async () => '/test.tfbackup',
        VerifyDatabaseBackup: async () => manifest,
        PreviewDatabaseRestore: async (_, __, input) => ({
          manifest, database: input.database, ready: true, previewToken: 'ok', objects: input.selection.tables,
          warnings: ['orders_49 → orders_0（外键，随所选表恢复）'],
        }),
      } } };
      window.act = act;
      window.mount = () => createRoot(document.getElementById('panel')).render(<ConfirmationProvider><Panel active visible workspaceId="ws"
        profile={{id:'a',name:'fixture',engine}} connection={{profileId:'a',database:'src'}} /></ConfirmationProvider>);
      if (!window.IS_REACT_ACT_ENVIRONMENT) window.mount();
    ` },
    bundle: true, write: false, outdir: 'unused', jsx: 'automatic', loader: { '.svg': 'dataurl', '.png': 'dataurl', '.webp': 'dataurl' },
  }).outputFiles;
}

const viewports = [[1024, 780, false], [340, 520, false], [420, 420, true]];
function panelHTML(engine, modal) {
  const host = '<div id="panel" style="display:flex;height:' + (modal ? '310px' : '100vh') + '"></div>';
  return '<!doctype html><body data-engine="' + engine + '">' +
    (modal ? '<dialog style="width:90vw">' + host + '</dialog>' : host);
}

// jsdom covers interaction and DOM/CSS ordering only, not browser geometry.
test('archive picker expands before target fields and retains distant choices', async t => {
  const { testDOM } = require('./test-dom.cjs');
  const bundle = buildPanel();
  for (const [width, height, modal] of viewports) {
    for (const engine of ['postgres', 'mysql']) {
      const { window } = testDOM(panelHTML(engine, modal), { url: 'https://localhost/', runScripts: 'outside-only' });
      t.after(() => window.close());
      const doc = window.document;
      doc.querySelector('dialog')?.setAttribute('open', '');
      window.innerWidth = width;
      window.innerHeight = height;
      window.localStorage.setItem('termferry.language', 'zh-CN');
      window.IS_REACT_ACT_ENVIRONMENT = true;
      window.HTMLElement.prototype.scrollIntoView = function () { this.dataset.scrolled = 'true'; };
      window.HTMLDialogElement.prototype.showModal = function () { this.open = true; };
      window.HTMLDialogElement.prototype.close = function () { this.open = false; };
      doc.head.appendChild(doc.createElement('style')).textContent = bundle.find(f => f.path.endsWith('.css')).text;
      window.eval(bundle.find(f => f.path.endsWith('.js')).text);
      window.MessageChannel = class { port1 = {}; port2 = { postMessage: () => setImmediate(this.port1.onmessage) }; };
      const act = fn => window.act(async () => { fn(); });
      const click = text => act(() => [...doc.querySelectorAll('button')].find(el => el.textContent === text).click());
      await act(window.mount);
      await click('校验与恢复');
      await click('浏览');
      await click('校验备份文件');
      const scope = doc.querySelector('.db-restore-scope');
      await act(() => scope.querySelector('input').click());
      const list = scope.querySelector('[role=group]');
      const css = window.getComputedStyle(list);
      assert.equal(css.display, 'grid');
      assert.equal(css.overflow, 'auto');
      assert.ok(css.maxHeight && !['absolute', 'fixed'].includes(css.position));
      assert.equal(scope.dataset.scrolled, 'true');
      assert.ok(scope.nextElementSibling.querySelector('[placeholder="输入已有数据库名称"]'));
      const choices = list.querySelectorAll('input');
      assert.equal(choices.length, 50);
      await act(() => choices[0].click());
      await act(() => choices[49].click());
      assert.equal(list.querySelectorAll(':checked').length, 2);
      assert.match(scope.textContent, /已选 2\/50/);
      const input = scope.nextElementSibling.querySelector('input');
      await act(() => {
        Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value').set.call(input, 'dst');
        input.dispatchEvent(new window.Event('input', { bubbles: true }));
      });
      await click('预览恢复');
      const preview = doc.querySelector('.db-backup-preview');
      assert.equal(preview.dataset.scrolled, 'true');
      assert.match(preview.textContent, /orders_49 → orders_0/);
      await click('开始恢复');
      assert.match(doc.querySelector('.app-confirmation').textContent, /orders_0_.*orders_49_/s);
      await click('取消');
      assert.equal(doc.querySelector('.app-confirmation')?.textContent, undefined);
      assert.equal(list.querySelectorAll(':checked').length, 2);
    }
  }
});

test('archive picker remains in flow through preview and confirmation', {skip: !process.env.TERMFERRY_LAYOUT}, async t => {
  const bundle = buildPanel();
  const { chromium, webkit, firefox } = require('playwright');
  const browserType = { chromium, webkit, firefox }[process.env.TERMFERRY_LAYOUT];
  assert.ok(browserType, 'Choose chromium, webkit or firefox');
  const browser = await browserType.launch({
    executablePath: process.env.TERMFERRY_LAYOUT_EXECUTABLE,
  });
  t.after(() => browser.close());
  for (const [width, height, modal] of viewports) {
    for (const engine of ['postgres', 'mysql']) {
      const page = await browser.newPage({ viewport: { width, height }, locale: 'zh-CN' });
      page.setDefaultTimeout(5000);
      await page.route('http://localhost/', route => route.fulfill({
        contentType: 'text/html', body: panelHTML(engine, modal),
      }));
      await page.goto('http://localhost/');
      await page.evaluate(() => {
        localStorage.setItem('termferry.language', 'zh-CN');
        document.querySelector('dialog')?.showModal();
      });
      for (const file of bundle) {
        if (file.path.endsWith('.css')) await page.addStyleTag({ content: file.text });
        else await page.addScriptTag({ content: file.text });
      }
      const button = name => page.getByRole('button', { name, exact: true });
      await button('校验与恢复').click();
      await button('浏览').first().click();
      await button('校验备份文件').click();
      const toggle = page.getByLabel('仅恢复所选表');
      await toggle.evaluate(el => el.scrollIntoView({ block: 'end' }));
      await toggle.check();
      const list = page.getByRole('group', { name: '归档表' });
      await list.getByRole('checkbox').first().check();
      await list.getByRole('checkbox').last().check();
      await page.getByPlaceholder('输入已有数据库名称').fill('dst');
      const metrics = await list.evaluate(el => {
        const scope = el.closest('.db-restore-scope');
        const toggle = scope.querySelector('input').getBoundingClientRect();
        const target = scope.nextElementSibling.getBoundingClientRect();
        const box = el.getBoundingClientRect();
        const content = el.closest('.db-backup-content');
        return {
          height: box.height, gapAbove: box.top - toggle.bottom, gapBelow: target.top - box.bottom,
          scrolls: el.scrollHeight > el.clientHeight && el.scrollTop > 0,
          overflow: Math.max(el.scrollWidth - el.clientWidth, content.scrollWidth - content.clientWidth),
        };
      });
      t.diagnostic(JSON.stringify({ engine, width, height, modal, ...metrics }));
      assert.ok(metrics.height > 0 && metrics.height <= 160 && metrics.gapAbove >= 0 && metrics.gapBelow >= 0);
      assert.ok(metrics.scrolls && !metrics.overflow);
      await button('预览恢复').click();
      const preview = page.locator('.db-backup-preview');
      assert.match(await preview.innerText(), /orders_49 → orders_0/);
      assert.ok(await preview.evaluate(el => {
        const box = el.getBoundingClientRect();
        const content = el.closest('.db-backup-content').getBoundingClientRect();
        return box.top >= content.top - 1 && box.bottom <= content.bottom + 1;
      }));
      await button('开始恢复').click();
      const confirm = page.locator('.app-confirmation');
      assert.match(await confirm.innerText(), /orders_0_.*orders_49_/s);
      await confirm.getByRole('button', { name: '取消' }).click();
      assert.equal(await confirm.count(), 0);
      await page.close();
    }
  }
});
