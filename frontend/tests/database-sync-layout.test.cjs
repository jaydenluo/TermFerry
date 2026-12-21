const { assertAnchoredPopup } = require('./anchored-popup.cjs');
// Run with Playwright on NODE_PATH, as for database-navigation-layout.test.cjs.
const test = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { chromium, webkit } = require('playwright');

const assets = buildSync({
  stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
    import { createRoot } from 'react-dom/client';
    import '../src/style.css';
    import { applyLanguage } from '../src/i18n';
    import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
    import Sync from '../src/workspace/database/DatabaseSyncPanel';
    import '../src/workspace/database/DatabaseWorkspace.css';
    applyLanguage('zh-CN');
    const workspaces = Array.from({ length: 15 }, (_, i) => ({
      workspaceId: String(i), name: '工作台 ' + i,
      endpoints: [{ profileId: String(i), name: '连接 ' + i, engine: 'postgres', database: 'demo' }],
    }));
    createRoot(document.getElementById('root')).render(<ConfirmationProvider>
      <Sync workspaces={workspaces} workspaceId="0" profileId="0" visible />
    </ConfirmationProvider>);
  ` },
  bundle: true, write: false, outdir: 'out', jsx: 'automatic', loader: { '.svg': 'dataurl' },
}).outputFiles;

for (const engine of [chromium, webkit]) {
  test(engine.name() + ' sync dropdowns float without moving adjacent controls', async (t) => {
    const browser = await engine.launch();
    t.after(() => browser.close());
    for (const viewport of [{ width: 1100, height: 750 }, { width: 420, height: 560 }]) {
      const page = await browser.newPage({ viewport });
      await page.route('http://localhost/', (route) => route.fulfill({
        contentType: 'text/html', body: '<!doctype html><div id="root" style="display:flex;height:100vh"></div>',
      }));
      await page.goto('http://localhost/');
      await page.addStyleTag({ content: assets.find((file) => file.path.endsWith('.css')).text });
      await page.addScriptTag({ content: assets.find((file) => file.path.endsWith('.js')).text });
      for (const name of ['数据库连接', '同步方式']) {
        const trigger = page.getByRole('combobox', { name }).first();
        await trigger.scrollIntoViewIfNeeded();
        const next = page.locator(name === '同步方式' ? '.db-compare-actions' : '.db-sync-settings').first();
        const before = await next.boundingBox();
        await trigger.click();
        const list = page.locator('.dropdown-options');
        await list.waitFor();
        await assertAnchoredPopup(trigger, list, next, before);
        if (name === '数据库连接') assert.ok(await list.evaluate((el) => el.scrollHeight > el.clientHeight));
        await trigger.click({ trial: true });
        await list.getByRole('option').last().click({ trial: true });
        await page.keyboard.press('Escape');
        await list.waitFor({ state: 'hidden' });
      }
      await page.close();
    }
  });
}
