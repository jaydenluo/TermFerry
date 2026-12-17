const test = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { chromium, webkit } = require('playwright');

test('database directory navigation, groups, recent connections and profile protection', async (t) => {
  const assets = buildSync({
    stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
      import { createRoot } from 'react-dom/client';
      import '../src/style.css';
      import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
      import { ContextMenuProvider } from '../src/components/ContextMenu';
      import { ToastProvider } from '../src/components/Toast';
      import Directory from '../src/workspace/database/DatabaseDirectory';
      import { newDatabaseProfile } from '../src/workspace/database/DatabaseProfileForm';
      const noop = () => {};
      const saved = [
        { ...newDatabaseProfile(undefined, true), id: 'a', name: 'Orders', username: 'sales', environment: 'test', hasPassword: true },
        { ...newDatabaseProfile(), id: 'b', name: 'Stock', username: 'admin', engine: 'postgres', port: 5432, serverId: 's', readOnly: true },
      ];
      window.go = { main: { App: {
        ListSavedDatabaseProfiles: async () => saved,
        UpdateSavedDatabaseProfile: async (_, input) => { window.updated = input.profile; return input.profile; },
      } } };
      const root = createRoot(document.getElementById('root'));
      root.render(<ToastProvider><ConfirmationProvider><ContextMenuProvider>
        <Directory active servers={[{id:'s',alias:'East'}]} revision={0} connectedIds={new Set(['a'])}
          connectionStates={{b:'failed'}} onSelect={p => window.selected = p.id} onDiscover={noop}
          onSave={noop} onConnectionChanged={noop} connectionServers={[{id:'s',alias:'East'}]}
          onShowServers={noop} onCatalogSlot={noop} />
      </ContextMenuProvider></ConfirmationProvider></ToastProvider>);
    ` },
    bundle: true, write: false, outdir: 'out', jsx: 'automatic', loader: { '.svg': 'dataurl' },
  }).outputFiles;
  const browser = await (process.env.TERMFERRY_LAYOUT === 'webkit' ? webkit : chromium).launch();
  t.after(() => browser.close());
  const page = await browser.newPage({ locale: 'zh-CN', viewport: { width: 1000, height: 750 } });
  page.setDefaultTimeout(4500);
  await page.route('http://localhost/', route => route.fulfill({
    contentType: 'text/html', body: '<!doctype html><div id="root" style="display:flex;height:100vh;width:215px"></div>',
  }));
  await page.goto('http://localhost/');
  await page.evaluate(() => {
    localStorage.setItem('termferry.language', 'zh-CN');
    localStorage.setItem('termferry.database-groups.v1', JSON.stringify({names:['Finance'],assignments:{}}));
  });
  await page.addStyleTag({ content: assets.find(file => file.path.endsWith('.css')).text });
  await page.addScriptTag({ content: assets.find(file => file.path.endsWith('.js')).text });
  const entry = name => page.locator('.db-directory-entry').filter({hasText: name});
  const button = name => page.getByRole('button', {name, exact:true});
  const search = page.getByRole('searchbox');
  await entry('Stock').waitFor();
  assert.equal(await entry('Stock').getAttribute('data-state'), 'failed');
  assert.match(await entry('Stock').getAttribute('title'), /只读/);
  assert.equal(await entry('Orders').getAttribute('data-state'), 'connected');
  await button('按类型').click();
  assert.deepEqual(await page.locator('.db-directory-name').allTextContents(), ['MySQL', 'PostgreSQL']);
  await search.fill('East 5432 admin');
  assert.equal(await page.locator('.db-directory-entry:visible').count(), 1);
  await search.press('ArrowDown');
  await page.keyboard.press('ArrowRight');
  await page.keyboard.press('Enter');
  assert.equal(await page.evaluate(() => window.selected), 'b');
  await search.fill('');
  await button('最近使用').click();
  assert.equal(await entry('Stock').isVisible(), false);
  assert.equal(await entry('Orders').isVisible(), true);
  await button('最近使用').click();
  await button('自定义分组').click();
  await entry('Orders').dragTo(page.locator('summary[title=Finance]'));
  await page.waitForFunction(() => JSON.parse(localStorage.getItem('termferry.database-groups.v1')).assignments.a === 'Finance');
  await entry('Orders').press('Shift+F10');
  await page.getByRole('menuitem', {name:'复制连接'}).click();
  assert.equal(await page.getByLabel('连接名称').inputValue(), 'Orders 副本');
  assert.equal(await page.locator('input[type=password]').inputValue(), '');
  await button('取消').click();
  await entry('Orders').press('F2');
  for (const viewport of [{width:1000,height:750}, {width:420,height:560}]) {
    await page.setViewportSize(viewport);
    const trigger = page.locator('[role=combobox][aria-label="TLS"]');
    await trigger.click();
    const list = page.locator('.dropdown-options-inline');
    await list.waitFor();
    const [a,b,c] = await Promise.all([trigger.boundingBox(), list.boundingBox(), page.locator('.modal-footer').boundingBox()]);
    assert.ok(a.y + a.height <= b.y + 1 && b.y + b.height <= c.y + 1);
    await trigger.click({trial:true});
    await list.getByRole('option').last().click({trial:true});
    await page.keyboard.press('Escape');
    await list.waitFor({state:'hidden'});
  }
  await button('生产').click();
  assert.ok(await page.getByLabel('写入前确认').isChecked());
  await page.getByRole('checkbox', {name:'只读连接'}).check();
  assert.ok(await page.getByLabel('写入前确认').isDisabled());
  await button('保存').click();
  await page.waitForFunction(() => !!window.updated);
  const profile = await page.evaluate(() => window.updated);
  assert.equal(profile.environment, 'production');
  assert.equal(profile.confirmWrites, true);
  assert.equal(profile.readOnly, true);
});
