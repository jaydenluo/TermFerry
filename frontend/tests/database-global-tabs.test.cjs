const test = require('node:test');
const assert = require('node:assert/strict');
const { chromium } = require('playwright');
const { buildSync } = require('esbuild');

test('shared strip routes tabs across workspaces and keeps pinned and running tabs open', async t => {
  const browser = await chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage();
  const errors = [];
  page.on('pageerror', error => errors.push(error));
  const assets = buildSync({
    stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
      import { createRoot } from 'react-dom/client';
      import { useState } from 'react';
      import { applyLanguage } from '../src/i18n';
      import { ToastProvider } from '../src/components/Toast';
      import { ContextMenuProvider } from '../src/components/ContextMenu';
      import { DatabaseTabsProvider, WorkspaceTabs } from '../src/workspace/database/DatabaseTabs';
      import '../src/style.css';
      import '../src/workspace/database/DatabaseWorkspace.css';
      applyLanguage('zh-CN');
      function Host() {
        const [active, setActive] = useState('east');
        const [closed, setClosed] = useState([]);
        return <DatabaseTabsProvider slot={document.getElementById('strip')}
          onActivate={(workspace, profile) => { setActive(workspace); window.selection = [workspace, profile]; }}>
          {['east', 'west', 'south', 'north'].map(id => <WorkspaceTabs key={id} workspaceId={id} enabled={active === id}
            items={closed.includes(id) ? [] : [{
              id: 'same-id', profileId: id + '-db', caption: id, label: id, active: active === id,
              locked: id === 'north', activate: async () => true,
              close: async () => { setClosed(prev => [...prev, id]); return true; },
            }]} />)}
        </DatabaseTabsProvider>;
      }
      createRoot(document.querySelector('main')).render(<ToastProvider><ContextMenuProvider><Host /></ContextMenuProvider></ToastProvider>);
    ` },
    bundle: true, write: false, outdir: 'out', jsx: 'automatic', loader: { '.svg': 'dataurl' },
  }).outputFiles;
  await page.setContent('<main></main><div id="strip"></div>');
  await page.addStyleTag({ content: assets.find(file => file.path.endsWith('.css')).text });
  await page.addScriptTag({ content: assets.find(file => file.path.endsWith('.js')).text });
  const label = id => page.locator('.db-open-tab-label[title="' + id + '"]');
  const labels = () => page.locator('.db-open-tab-label').allTextContents();
  await label('west').click({ timeout: 3000 });
  await page.waitForFunction(() => window.selection?.[0] === 'west');
  assert.deepEqual(await page.evaluate(() => window.selection), ['west', 'west-db']);
  await page.keyboard.press('Control+Tab');
  await page.waitForFunction(() => window.selection?.[0] === 'south', null, {timeout: 2000});
  await label('south').dragTo(label('east'));
  assert.deepEqual(await labels(), ['south', 'east', 'west', 'north']);
  await label('west').click({ button: 'right' });
  await page.getByText('固定标签', {exact:true}).click({ timeout: 2000 });
  assert.deepEqual(await labels(), ['west', 'south', 'east', 'north']);
  await label('east').click({ button: 'middle' });
  await label('east').waitFor({state:'detached', timeout: 2000});
  await label('west').click({ button: 'right' });
  await page.getByText('关闭其他标签').click({timeout: 2000});
  await label('south').waitFor({state:'detached', timeout: 2000});
  assert.deepEqual(await labels(), ['west', 'north']);
  assert.deepEqual(errors, []);
});
