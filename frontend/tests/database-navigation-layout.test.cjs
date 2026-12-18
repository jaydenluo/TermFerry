// Run with node --test frontend/tests/database-navigation-layout.test.cjs and Playwright on NODE_PATH.
const test = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { chromium, webkit } = require('playwright');

test('tools and bottom TLS dropdown remain reachable in normal and narrow windows', async (t) => {
  const assets = buildSync({
    stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
      import { createRoot } from 'react-dom/client';
      import '../src/style.css';
      import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
      import { ContextMenuProvider } from '../src/components/ContextMenu';
      import { ToastProvider } from '../src/components/Toast';
      import Workspace from '../src/workspace/database/DatabaseWorkspace';
      import Form, { newDatabaseProfile } from '../src/workspace/database/DatabaseProfileForm';
      const noop = () => {};
      const root = createRoot(document.getElementById('root'));
      window.render = (dialog) => root.render(<ToastProvider><ConfirmationProvider><ContextMenuProvider>
        {dialog ? <Form workspaceId="database-direct" initial={newDatabaseProfile(undefined, true)}
          onCancel={() => window.render(false)} onSaved={noop} /> :
          <Workspace workspaceId="fixture" serverName="Layout" connected={false} active visible databasePage={false}
            profileRevision={0} connectionVersions={{}} connectionServers={[]} catalogSlot={null}
            onSelectionChange={noop} onProfilesChanged={noop} onProfileMoved={noop}
            databaseWorkspaces={[]} onDatabaseEndpointsChange={noop} />}
      </ContextMenuProvider></ConfirmationProvider></ToastProvider>);
    ` },
    bundle: true, write: false, outdir: 'out', jsx: 'automatic', loader: { '.svg': 'dataurl' },
  }).outputFiles;
  const browser = await (process.env.TERMFERRY_LAYOUT === 'webkit' ? webkit : chromium).launch();
  t.after(() => browser.close());
  for (const viewport of [{ width: 1100, height: 750 }, { width: 420, height: 560 }]) {
    const page = await browser.newPage({ viewport });
    await page.route('http://localhost/', (route) => route.fulfill({
      contentType: 'text/html', body: '<!doctype html><div id="root" style="display:flex;height:100vh"></div>',
    }));
    await page.goto('http://localhost/');
    await page.addStyleTag({ content: assets.find((file) => file.path.endsWith('.css')).text });
    await page.addScriptTag({ content: assets.find((file) => file.path.endsWith('.js')).text });
    for (const dialog of [false, true]) {
      await page.evaluate((modal) => window.render(modal), dialog);
      const trigger = page.locator(dialog ? '[role=combobox][aria-label="TLS"]' : '.db-mode-switch [role=combobox]');
      await trigger.click();
      const list = page.locator('.dropdown-options-inline');
      await list.waitFor();
      const next = page.locator(dialog ? '.db-profile-dialog .modal-footer' : '.db-workspace-body');
      const [a, b, c] = await Promise.all([trigger.boundingBox(), list.boundingBox(), next.boundingBox()]);
      assert.ok(a.y + a.height <= b.y + 1 && b.y + b.height <= c.y + 1);
      if (!dialog) {
        const items = list.locator('[role=option]:not([aria-disabled])');
        const first = await items.first().boundingBox();
        const second = await items.nth(1).boundingBox();
        assert.ok(first.y === second.y && first.x + first.width <= second.x);
        assert.ok(await list.evaluate(el => el.scrollWidth <= el.clientWidth));
        if (viewport.width === 420) {
          await page.setViewportSize({ width: 420, height: 340 });
          assert.ok(await list.evaluate(el => el.scrollHeight > el.clientHeight));
          await items.last().click({ trial: true });
          await page.setViewportSize(viewport);
        }
      } else {
        const safety = await page.locator('.db-profile-safety').boundingBox();
        assert.ok(b.y + b.height <= safety.y + 1);
      }
      await trigger.click({ trial: true });
      await list.getByRole('option').last().click({ trial: true });
      await page.keyboard.press('Escape');
      await list.waitFor({ state: 'hidden' });
      await trigger.click();
      await page.locator(dialog ? '.modal-footer button' : '.db-status-bar').first().click();
      await list.waitFor({ state: 'hidden' });
    }
    await page.close();
  }
});
