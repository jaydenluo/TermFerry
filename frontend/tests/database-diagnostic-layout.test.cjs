const { assertAnchoredPopup } = require('./anchored-popup.cjs');
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { chromium } = require('playwright');

test('B05 comparison connection choices float without moving adjacent fields', async t => {
  const assets = buildSync({
    stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
      import { createRoot } from 'react-dom/client';
      import '../src/style.css';
      import '../src/workspace/database/DatabaseWorkspace.css';
      import { applyLanguage } from '../src/i18n';
      import Compare from '../src/workspace/database/DatabaseComparePanel';
      applyLanguage('zh-CN');
      const workspaces = Array.from({ length: 20 }, (_, i) => ({
        workspaceId: 'w' + i, name: '主机 ' + i,
        endpoints: [{ profileId: 'db' + i, name: '连接 ' + i, engine: 'postgres', database: 'shop' }],
      }));
      const endpoint = (i, table) => ({
        workspaceId: 'w' + i, connectionId: 'db' + i, database: 'shop', schema: 'public', table,
      });
      createRoot(document.getElementById('root')).render(<Compare workspaces={workspaces}
        workspaceId="w0" profileId="db0" initial={{ source: endpoint(0, 'orders'), target: endpoint(1, 'orders_copy') }}
        onSync={() => { throw Error('unexpected sync'); }} />);
    ` },
    bundle: true, write: false, outdir: 'out', jsx: 'automatic', loader: { '.svg': 'dataurl' },
  }).outputFiles;
  const browser = await chromium.launch();
  t.after(() => browser.close());
  for (const { width, height, modal } of [
    { width: 1100, height: 740 }, { width: 420, height: 560 }, { width: 420, height: 420, modal: true },
  ]) {
    const page = await browser.newPage({ viewport: { width, height } });
    const root = '<div id="root" style="display:flex;height:100%"></div>';
    await page.setContent(modal
      ? '<!doctype html><dialog style="width:calc(100% - 40px);height:70vh">' + root + '</dialog>'
      : '<!doctype html><main style="height:100vh">' + root + '</main>');
    if (modal) await page.locator('dialog').evaluate(dialog => dialog.showModal());
    await page.addStyleTag({ content: assets.find(file => file.path.endsWith('.css')).text });
    await page.addScriptTag({ content: assets.find(file => file.path.endsWith('.js')).text });
    const endpoint = page.locator('.db-compare-endpoint').last();
    const trigger = endpoint.getByRole('combobox', { name: '数据库连接' });
    const field = endpoint.getByText('数据库', { exact: true }).locator('..').locator('input');
    await field.waitFor();
    await trigger.scrollIntoViewIfNeeded();
    const before = await field.boundingBox();
    await trigger.click();
    const list = endpoint.getByRole('listbox');
    await list.waitFor();
    await assertAnchoredPopup(trigger, list, field, before);
    assert.ok(await list.evaluate(el => el.scrollHeight > el.clientHeight));
    await trigger.click({ trial: true });
    await list.getByRole('option').last().click();
    await list.waitFor({ state: 'hidden' });
    assert.match(await trigger.textContent(), /连接 19/);
    await page.close();
  }
});
