const { test } = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { chromium } = require('playwright');

test('local sync chooses smart copy automatically, including saved rsync tasks', async t => {
  const { outputFiles } = buildSync({
    stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
      import { createRoot } from 'react-dom/client';
      import '../src/style.css';
      import Dialog, { newTask, fileSyncTransportLabel } from '../src/components/FileSyncTaskDialog';
      import { applyLanguage } from '../src/i18n';

      applyLanguage('zh-CN');
      const task = { ...newTask(), transport: 'rsync', workers: 16, id: 'old',
        left: {serverId: '', path: '/a'}, right: {serverId: '', path: '/b'} };
      window.go = {main: {App: {SaveFileSyncTask: async draft => draft}}};
      window.label = fileSyncTransportLabel(task);
      createRoot(document.getElementById('fixture')).render(
        <Dialog task={task} servers={[{id: 'host', alias: 'Remote', host: 'fixture'}]}
          onClose={()=>{}} onSaved={draft => window.saved = draft} />
      );
    ` },
    bundle: true, write: false, outdir: 'out', jsx: 'automatic',
  });
  const browser = await chromium.launch();
  t.after(() => browser.close());
  for (const width of [1080, 390]) {
    const page = await browser.newPage({ viewport: { width, height: 740 } });
    page.setDefaultTimeout(4000);
    await page.setContent('<!doctype html><div id="fixture"></div>');
    for (const file of outputFiles) {
      if (file.path.endsWith('.css')) await page.addStyleTag({ content: file.text });
      else await page.addScriptTag({ content: file.text });
    }
    const method = page.locator('[aria-labelledby="sync-transport-title"]').first();
    await method.getByText('本机智能复制').waitFor();
    assert.equal(await page.evaluate(() => window.label), '本机智能复制');
    assert.equal(await page.locator('[name=sync-workers], [name=sync-transport]').count(), 0);
    await page.locator('.dropdown-control').last().click();
    await page.getByRole('option', {name:/Remote/}).click();
    assert.equal(await method.getByRole('radio', {name:'智能传输'}).isChecked(), true);
    await method.getByText(/根据延迟和文件大小/).waitFor();
    await method.getByRole('radio', {name:/rsync 差量/}).check();
    await page.locator('.dropdown-control').last().click();
    await page.getByRole('option', {name:'本机'}).click();
    await method.getByText('本机智能复制').waitFor();
    await page.locator('.sync-path input').last().fill('/c');
    await page.locator('button[type=submit]').click();
    await page.waitForFunction(() => !!window.saved);
    assert.equal(await page.evaluate(() => window.saved.transport), 'sftp');
    await page.close();
  }
});
