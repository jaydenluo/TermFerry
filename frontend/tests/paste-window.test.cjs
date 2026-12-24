const { test } = require('node:test');
const assert = require('node:assert/strict');
const { chromium } = require('playwright');
const { resolve } = require('node:path');
const { pathToFileURL } = require('node:url');
const { buildSync } = require('esbuild');

test('paste window controls, conflicts, progress and retry', async t => {
  const browser = await chromium.launch();
  t.after(() => browser.close());
  for (const locale of ['zh-CN', 'en-US']) {
    const page = await browser.newPage({ locale, viewport: { width: 460, height: 300 } });
    page.setDefaultTimeout(3000);
    await page.addInitScript(() => {
      const data = window.data = {
        Progress: { Done: 2, Files: 5, Total: 2000, Bytes: 1000, Current: 'folder/one.txt' },
        Source: 'folder', Count: 1, Destination: '/destination', Phase: 'copying',
      };
      window.go = { paste: { Window: {
        Snapshot: async () => data,
        Pause: async v => { data.Paused = v; },
        Choose: async (...args) => { window.chosen = args; data.Conflict = null; },
        Retry: async () => { data.Phase = 'complete'; data.Retryable = false; data.Error = ''; },
        OpenDestination: async () => { window.opened = true; },
      }}};
    });
    await page.goto(pathToFileURL(resolve(__dirname, '../../internal/desktop/paste/ui/index.html')).href);
    await page.getByText('50%').waitFor();
    await page.locator('#pause').click();
    await page.waitForFunction(() => window.data.Paused);
    await page.locator('#pause').click();
    await page.waitForFunction(() => !window.data.Paused);
    await page.evaluate(() => Object.assign(window.data, { Question: 5, Conflict: {
      Name: '<b>unsafe</b>.txt', SourceSize: 10, TargetSize: 20, SourceTime: 1, TargetTime: 2,
    }}));
    await page.locator('#question').waitFor();
    assert.equal(await page.locator('#source').textContent(), '<b>unsafe</b>.txt');
    assert.equal(await page.locator('#source b').count(), 0);
    assert.ok(await page.evaluate(() => document.body.scrollWidth <= innerWidth && document.body.scrollHeight <= innerHeight));
    await page.locator('#all').check();
    await page.locator('#newer').click();
    assert.deepEqual(await page.evaluate(() => window.chosen), [5, 'newer', true]);
    await page.evaluate(() => Object.assign(window.data, { Phase: 'failed', Error: 'file changed', Retryable: true }));
    await page.getByText('file changed').waitFor();
    await page.locator('#retry').click();
    await page.getByText('100%').waitFor();
    await page.locator('#open').click();
    await page.waitForFunction(() => window.opened);
    await page.close();
  }
});

test('system integration settings retain preferences across menu changes', async t => {
  const { outputFiles } = buildSync({
    stdin: {resolveDir: __dirname, loader: 'tsx', contents: `
      import { createRoot } from 'react-dom/client';
      import PasteSettings from '../src/components/PasteSettings';
      import { applyLanguage } from '../src/i18n';
      applyLanguage('zh-CN');
      window.prefs = {enabled:false, autoClose:true, verify:false};
      window.go = {main:{App:{
        GetPastePreferences: async () => window.prefs,
        SetPastePreferences: async value => {window.prefs = value}
      }}};
      createRoot(document.body).render(<PasteSettings finder={true}/>);
    `}, bundle: true, write: false, jsx:'automatic',
  });
  const browser = await chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage();
  page.setDefaultTimeout(3000);
  await page.setContent('<!doctype html><body></body>');
  await page.addScriptTag({ content:outputFiles[0].text });
  const enable = page.getByLabel('使用 TermFerry 粘贴');
  await enable.check();
  await page.getByLabel('复制后校验文件内容', {exact:false}).check();
  await page.getByLabel('复制成功后自动关闭窗口').uncheck();
  await enable.uncheck();
  await enable.check();
  assert.deepEqual(await page.evaluate(() => window.prefs), {enabled:true, autoClose:false, verify:true});
});
