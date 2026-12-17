const test = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { chromium } = require('playwright');

test('new table requires current SQL preview, refreshes the catalog and opens the new table', async t => {
  const browser = await chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage({viewport: {width: 420, height: 560}});
  page.setDefaultTimeout(4000);
  await page.route('http://localhost/', route => route.fulfill({contentType:'text/html',body:'<main></main>'}));
  await page.addInitScript(() => localStorage.setItem('termferry.language','zh-CN'));
  await page.goto('http://localhost/');
  const assets = buildSync({stdin:{resolveDir:__dirname,loader:'tsx',contents:`
    import {createRoot} from 'react-dom/client';
    import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
    import { ContextMenuProvider } from '../src/components/ContextMenu';
    import { ToastProvider } from '../src/components/Toast';
    import Explorer from '../src/workspace/database/DatabaseExplorer';
    import '../src/style.css';
    import '../src/workspace/database/DatabaseWorkspace.css';

    window.calls = [];
    window.refreshes = 0;
    window.go={main:{App:{
      ListDatabaseCatalog: async()=>{window.refreshes++; return {database:'db',schema:'public'};},
      CreateDatabaseTable: async(_,input,apply)=>{
        window.calls.push({input,apply});
        return {sql:'CREATE TABLE '+input.table,token:'plan'+window.calls.length,schema:'public'};
      },
    }}};
    createRoot(document.querySelector('main')).render(<ToastProvider><ConfirmationProvider><ContextMenuProvider>
      <Explorer workspaceId="w" connection={{database:'db'}} profileId="p" engine="postgres" visible shown drafts={[]}
        onOpenTable={item=>window.opened=item.table} tabs={[]} />
    </ContextMenuProvider></ConfirmationProvider></ToastProvider>);
  `},bundle:true,write:false,outdir:'out',jsx:'automatic',loader:{'.svg':'dataurl'}}).outputFiles;
  for (const asset of assets) {
    if (asset.path.endsWith('.css')) await page.addStyleTag({content: asset.text});
    else await page.addScriptTag({content: asset.text});
  }
  const click = name => page.getByRole('button',{name,exact:true}).click();
  await click('新建表');
  await page.getByLabel('表名',{exact:true}).fill('items');
  await click('预览 SQL');
  await page.locator('dialog pre').waitFor();
  await click('新增字段');
  assert.equal(await page.getByText('确认建表').count(), 0);
  await page.getByLabel('字段名',{exact:true}).last().fill('name');
  await click('预览 SQL');
  await click('确认建表');
  await page.waitForFunction(() => window.opened==='items' && window.refreshes>=2);
  const calls = await page.evaluate(()=>window.calls);
  assert.deepEqual(calls.map(c=>c.apply),[false,false,true]);
  assert.equal(calls[2].input.token,'plan2');
  assert.equal(calls[2].input.columns[0].primary,true);
  assert.equal(calls[2].input.columns[1].name,'name');
});
