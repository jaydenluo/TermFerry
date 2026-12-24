const { assertAnchoredPopup } = require('./anchored-popup.cjs');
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
      await trigger.scrollIntoViewIfNeeded();
      const next = page.locator(dialog ? '.db-profile-dialog .modal-footer' : '.db-workspace-body');
      const before = await next.boundingBox();
      await trigger.click();
      const list = page.locator('.dropdown-options');
      await list.waitFor();
      await assertAnchoredPopup(trigger, list, next, before);
      if (!dialog && viewport.width === 420) {
        await page.setViewportSize({ width: 420, height: 340 });
        // Positioning responds to the window resize event on the next rendered frame.
        await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
        await assertAnchoredPopup(trigger, list);
        await list.locator('[role=option]:not([aria-disabled])').last().click({ trial: true });
        await page.setViewportSize(viewport);
      }
      await list.getByRole('option').last().click({ trial: true });
      await page.keyboard.press('Escape');
      await list.waitFor({ state: 'hidden' });
      await trigger.click();
      await trigger.click();
      await list.waitFor({ state: 'hidden' });
    }
    await page.close();
  }
});
