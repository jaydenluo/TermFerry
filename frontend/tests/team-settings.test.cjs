const { assertAnchoredPopup } = require('./anchored-popup.cjs');
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { chromium } = require('playwright');
const { testDOM } = require('./test-dom.cjs');

const bundle = buildSync({
    stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
      import { createRoot } from 'react-dom/client';
      import '../src/style.css';
      import TeamSettings from '../src/components/TeamSettings';
      import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
      import { applyLanguage } from '../src/i18n';
      applyLanguage('zh-CN');
      const many = (make) => Array.from({ length: 18 }, (_, i) => make(i + 1));
      window.requests = [];
      const backend = {
        GetTeamConnection: async () => ({ endpoint: 'https://team.example.test', identity: 'fixture-alice' }),
        TeamRequest: async request => {
          window.requests.push(request);
          if (request.action === 'projects') return { projects: many(i => ({id: 'p' + i, name: '项目 ' + i, permissions: 3, version: 1})) };
          return {};
        },
        ListServers: async () => many(i => ({ id: 's' + i, alias: '主机 ' + i })),
        SearchOpsMemories: async () => many(i => ({ id: 'k' + i, title: '条目 ' + i, content: 'fixture raw log and private history', source: 'fixture credential source' })),
        PreviewTeamText: async text => text.replace('password=fixture-pw', '[redacted]'),
      };
      window.go = { main: { App: backend } };
      createRoot(document.getElementById('fixture')).render(<ConfirmationProvider><TeamSettings/></ConfirmationProvider>);
    ` },
    bundle: true, write: false, outdir: 'out', jsx: 'automatic',
}).outputFiles;
const script = bundle.find(file => file.path.endsWith('.js')).text;

test('team editor keeps source material local and submits only the preview', async () => {
  const dom = testDOM('<!doctype html><main id="fixture"></main>', {
    url: 'http://localhost/', runScripts: 'outside-only', pretendToBeVisual: true,
    beforeParse(window) {
      window.HTMLElement.prototype.scrollIntoView = () => {};
      window.HTMLDialogElement.prototype.showModal = function () { this.open = true; };
    },
  });
  const { window } = dom;
  const { document } = window;
  function find(selector, text) {
    return Array.from(document.querySelectorAll(selector)).find(node => text == null || node.textContent.trim() === text);
  }
  async function waitFor(selector, text) {
    for (let i = 0; i < 100; i++) {
      const node = find(selector, text);
      if (node) return node;
      await new Promise(resolve => setTimeout(resolve, 10));
    }
    assert.fail(`Missing ${selector} ${text ?? ''}`);
  }
  try {
    window.eval(script);
    (await waitFor('button:enabled', '选择本地知识')).click();
    (await waitFor('[role=combobox][aria-label="本地主机"]')).click();
    (await waitFor('[role=option]', '主机 18')).click();
    (await waitFor('button:enabled', '查找本地知识')).click();
    (await waitFor('[role=combobox][aria-label="本地知识"]')).click();
    (await waitFor('[role=option]', '条目 18')).click();
    const summary = await waitFor('textarea');
    assert.equal(summary.value, '');
    const setter = Object.getOwnPropertyDescriptor(window.HTMLTextAreaElement.prototype, 'value').set;
    setter.call(summary, 'Check replication. password=fixture-pw');
    summary.dispatchEvent(new window.Event('input', { bubbles: true }));
    (await waitFor('button:enabled', '预览脱敏摘要')).click();
    await waitFor('p', 'Check replication. [redacted]');
    (await waitFor('button:enabled', '发布共享摘要')).click();
    await waitFor('[role=status]', '已发布共享摘要');
    const requests = JSON.parse(JSON.stringify(window.requests)).filter(row => row.action === 'publish');
    assert.deepEqual(requests, [{ action: 'publish', project: 'p1', target: 'k18', revision: 0,
      title: '条目 18', summary: 'Check replication. [redacted]' }]);
  } finally {
    window.close();
  }
});

test('team project and local-knowledge suggestions reserve room and remain clickable', async t => {
  const browser = await chromium.launch();
  t.after(() => browser.close());
  for (const [width, height] of [[1080, 780], [360, 620], [420, 380]]) {
    const page = await browser.newPage({ viewport: { width, height }, locale: 'zh-CN' });
    try {
      await page.route('http://localhost/', route => route.fulfill({ contentType: 'text/html', body:
        '<!doctype html><main id="fixture" class="settings-page" style="height:100dvh"></main>' }));
      await page.goto('http://localhost/');
      await page.addStyleTag({ content: bundle.find(file => file.path.endsWith('.css')).text });
      await page.addScriptTag({ content: script });
      const button = name => page.getByRole('button', { name, exact: true });
      async function open(name, following) {
        const trigger = page.getByRole('combobox', { name, exact: true });
        await trigger.scrollIntoViewIfNeeded();
        const previous = await following.boundingBox();
        await trigger.click();
        const list = page.getByRole('listbox', { name, exact: true });
        await assertAnchoredPopup(trigger, list, following, previous);
        assert.ok(await list.evaluate(el => el.scrollHeight > el.clientHeight && getComputedStyle(el).position === 'fixed'));
      }
      await open('共享项目', button('刷新共享项目'));
      await page.getByRole('option', { name: '项目 18', exact: true }).click();
      await button('选择本地知识').click();
      const dialog = page.getByRole('dialog');
      await dialog.waitFor();
      await open('本地主机', button('查找本地知识'));
      await page.getByRole('option', { name: '主机 18', exact: true }).click();
      await button('查找本地知识').click();
      await page.getByRole('combobox', { name: '本地知识' }).waitFor();
      await open('本地知识', button('预览脱敏摘要'));
      await page.getByRole('option', { name: '条目 18', exact: true }).click();
      const summary = dialog.getByRole('textbox', { name: '共享摘要', exact: true });
      assert.equal(await summary.inputValue(), '');
      await summary.fill('Check replication. password=fixture-pw');
      await button('预览脱敏摘要').click();
      await dialog.getByText('Check replication. [redacted]', { exact: true }).waitFor();
      await button('发布共享摘要').click();
      await dialog.waitFor({ state: 'hidden' });
      assert.deepEqual(await page.evaluate(() => window.requests.filter(row => row.action === 'publish').map(row => JSON.parse(JSON.stringify(row)))), [
        { action: 'publish', project: 'p18', target: 'k18', revision: 0, title: '条目 18', summary: 'Check replication. [redacted]' },
      ]);
      assert.ok(await page.locator('.settings-page').evaluate(el => el.scrollWidth - el.clientWidth <= 1));
    } finally {
      await page.close();
    }
  }
});
