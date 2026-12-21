// Run with playwright and jsdom on NODE_PATH and Node >= 22.13. Each database is private to this test.
const test = require('node:test');
const assert = require('node:assert/strict');
const { DatabaseSync } = require('node:sqlite');
const { buildSync } = require('esbuild');

function fixture(t) {
  const databases = new Map();
  for (const name of ['alpha', 'beta']) {
    const db = new DatabaseSync(':memory:');
    t.after(() => db.close());
    databases.set(name, db);
    db.exec(`CREATE TABLE items (note text, tenant int, tag text, id int, detail text,
      a text, b text, c text, d text, e text, PRIMARY KEY (tenant, id));
      WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<50)
      INSERT INTO items SELECT 'note'||i, 7, 'tag'||i, i, '这是用于测试列宽自适应的中文字符串和数字0123456789',
        'a','b','c','d','e' FROM seq;`);
  }
  const assets = buildSync({
    stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
      import { createRoot } from 'react-dom/client';
      import {act} from 'react';
      window.act = act;
      import '../src/style.css';
      import '../src/workspace/database/DatabaseWorkspace.css';
      import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
      import { ContextMenuProvider } from '../src/components/ContextMenu';
      import { ToastProvider } from '../src/components/Toast';
      import Explorer from '../src/workspace/database/DatabaseExplorer';
      const root = createRoot(document.getElementById('root'));
      window.render = (database, connectionId='p', schema='public') => root.render(
        <ToastProvider><ConfirmationProvider><ContextMenuProvider>
          <Explorer workspaceId="w" connection={{database}} profileId={connectionId} engine="postgres"
            directory={document.querySelector('aside')} visible shown drafts={[]} activeTab="t"
            tabs={[{id:'t',kind:'table',view:'data',connectionId,database,schema,table:'items'}]} />
        </ContextMenuProvider></ConfirmationProvider></ToastProvider>);
      if (!window.IS_REACT_ACT_ENVIRONMENT) window.render('alpha');
    ` }, bundle:true, write:false, outdir:'out', jsx:'automatic', loader:{'.svg':'dataurl'},
  }).outputFiles;
  // The test bridge uses actual SQL reads and writes against isolated SQLite databases.
  function preview({database}) {
    const db = databases.get(database);
    const columns = db.prepare('PRAGMA table_info(items)').all();
    const key = columns.filter(c => c.pk).map(c => c.name);
    const rows = db.prepare('SELECT * FROM items ORDER BY id').all().map(row => columns.map(c => String(row[c.name])));
    return { columns, rows, editing:{key,columns:columns.filter(c => !c.pk).map(c => c.name)} };
  }
  function save({database,rows}) {
    for (const {key,changes} of rows) for (const {column,before,value} of changes) {
      assert.ok(['tag','note'].includes(column));
      assert.equal(databases.get(database).prepare(`UPDATE items SET ${column}=? WHERE tenant=? AND id=? AND ${column}=?`)
        .run(value,key.tenant,key.id,before).changes,1);
    }
  }
  return { databases, assets, preview, save };
}

function initialize(window) {
  window.localStorage.setItem('termferry.language','zh-CN');
  window.runtime = { ClipboardSetText: text => { window.copied = text; return true; } };
  window.go = {main:{App:{ListDatabaseCatalog:async()=>({}),CancelDatabaseRequest:async()=>{},
    GetDatabaseTableStructure:async()=>({}), PreviewDatabaseTable:(_,input)=>window.preview(input),
    UpdateDatabaseCellsInTab:(_,input)=>window.save(input)}}};
}

test('table layout, scrolling and visual cell coordinates across frozen columns', async t => {
  const { databases, assets, preview, save } = fixture(t);
  const browser = await require('playwright')[process.env.TERMFERRY_LAYOUT === 'webkit' ? 'webkit' : 'chromium'].launch();
  t.after(() => browser.close());
  const page = await browser.newPage({ viewport:{width:960,height:640} });
  page.setDefaultTimeout(5000);
  page.on('pageerror', error => t.diagnostic(error.message));
  await page.route('http://localhost/', route => route.fulfill({contentType:'text/html',
    body:'<!doctype html><aside hidden></aside><div id="root" style="display:flex;height:100vh"></div>'}));
  await page.exposeFunction('preview', preview);
  await page.exposeFunction('save', save);
  async function open() {
    await page.goto('http://localhost/');
    await page.addScriptTag({content:'(' + initialize.toString() + ')(window)'});
    for (const {path,text} of assets) {
      if (path.endsWith('.css')) await page.addStyleTag({content:text});
      else await page.addScriptTag({content:text});
    }
    await page.locator('tbody tr').first().waitFor();
  }
  await open();
  const header = name => page.locator('th').filter({has:page.getByRole('button',{name,exact:true})});
  const pin = name => header(name).locator('.db-column-pin').click();
  const handle = name => header(name).getByRole('separator');
  const button = name => page.getByRole('button',{name,exact:true});
  const grid = page.locator('.db-grid-wrap:visible');
  const cell = (row,col) => page.locator(`td[data-row="${row}"][data-column="${col}"]`);
  const width = async name => (await header(name).boundingBox()).width;
  const order = () => page.locator('.db-column-sort').allTextContents().then(names => names.map(n=>n.trim()));
  await button('查找当前页').click();
  await page.locator('.db-grid-find input').fill('NOTE4');
  assert.equal(await page.locator('td[data-match]').count(), 11);
  await button('下一个').click();
  assert.equal(await page.locator('td[data-match=active]').textContent(), 'note40');
  await button('关闭').click();
  await grid.evaluate(el => el.scrollTo(0,0));
  await cell(0,0).click({button:'right'});
  await page.getByText('复制为 JSON', {exact:true}).click();
  assert.equal(JSON.parse(await page.evaluate(() => window.copied))[0].note, 'note1');
  await cell(0,0).click({button:'right'});
  await page.getByText('复制为 INSERT', {exact:true}).click();
  assert.equal(await page.evaluate(() => window.copied), 'INSERT INTO "public"."items" ("note") VALUES (\'note1\');');
  await button('冻结主键').click();
  assert.deepEqual((await order()).slice(0,3), ['tenant','id','note']);
  await button('取消冻结').click();
  await pin('tag');
  const initial = await width('tag');
  const edge = await handle('tag').boundingBox();
  await page.mouse.move(edge.x+3,edge.y+6);
  await page.mouse.down();
  await page.mouse.move(edge.x+55,edge.y+6,{steps:4});
  await page.mouse.up();
  const resized = await width('tag');
  assert.equal(resized,initial+52);
  await handle('detail').dblclick();
  assert.ok(await width('detail') > 260);
  const left = (await header('tag').boundingBox()).x;
  await grid.evaluate(el => el.scrollTo(240,180));
  await page.waitForFunction(() => {
    const el = Array.from(document.querySelectorAll('.db-grid-wrap')).find(node => node.clientWidth > 0);
    return el.scrollLeft === 240 && el.scrollTop === 180;
  });
  for (const [name,col] of [['tag',0],['detail',4]]) {
    const head = await header(name).boundingBox();
    const body = await cell(10,col).boundingBox();
    assert.equal(head.x,body.x);
    assert.equal(head.width,body.width);
    assert.equal(head.y,(await grid.boundingBox()).y);
  }
  assert.equal((await header('tag').boundingBox()).x,left);
  await cell(10,0).click();
  await page.keyboard.press('ArrowRight');
  assert.equal(await cell(10,1).getAttribute('data-selected'),'true');
  assert.ok((await cell(10,1).boundingBox()).x >= left + resized);
  for (let i = 0; i < 8; i++) await page.keyboard.press('ArrowRight');
  for (let i = 0; i < 18; i++) await page.keyboard.press('ArrowDown');
  assert.equal(await cell(28,9).getAttribute('data-selected'),'true');
  const bounds = await grid.boundingBox(), target = await cell(28,9).boundingBox();
  assert.ok(target.x + target.width <= bounds.x + bounds.width + 1);
  assert.ok(target.y + target.height <= bounds.y + bounds.height + 1);
  await page.keyboard.press('F2');
  await page.locator('td textarea[aria-label=e]').fill('discard');
  await page.keyboard.press('Escape');
  assert.equal(await cell(28,9).textContent(),'e');
  await grid.evaluate(el => el.scrollTo(40,0));
  const start = await cell(0,0).boundingBox(), end = await cell(1,1).boundingBox();
  await page.mouse.move(start.x+15,start.y+10);
  await page.mouse.down();
  await page.mouse.move(end.x+end.width-15,end.y+10,{steps:6});
  await page.mouse.up();
  assert.equal(await page.locator('td[data-selected]').count(),4);
  await page.keyboard.press('Control+c');
  assert.equal(await page.evaluate(()=>window.copied),'tag1\tnote1\ntag2\tnote2');
  await cell(1,0).dblclick();
  await page.locator('td textarea').fill('new-tag');
  await page.keyboard.press('Tab');
  await page.locator('td textarea[aria-label=note]').fill('new-note');
  await page.keyboard.press('Enter');
  assert.equal(await cell(2,1).getAttribute('data-selected'),'true');
  assert.equal(databases.get('alpha').prepare('SELECT note FROM items WHERE id=2').get().note,'note2');
  await button('统一提交').click();
  await page.waitForFunction(() => !document.querySelector('td[data-changed]'));
  assert.deepEqual({...databases.get('alpha').prepare('SELECT tag,note FROM items WHERE id=2').get()},
    {tag:'new-tag',note:'new-note'});
  await open();
  assert.equal(await width('tag'),resized);
  assert.equal((await order())[0],'tag');
  for (const args of [['beta'],['alpha','other'],['alpha','p','other']]) {
    await page.evaluate(args => window.render(...args),args);
    await page.waitForFunction(() => document.querySelector('.db-column-sort')?.textContent.trim()==='note');
    assert.equal(await width('tag'),initial);
    await open();
    assert.equal(await width('tag'),resized);
  }
  await page.setViewportSize({width:420,height:560});
  await grid.evaluate(el => el.scrollTo(600,0));
  assert.equal((await header('tag').boundingBox()).x,left);
  await button('重置列布局').click();
  await open();
  assert.equal(await width('tag'),initial);
  assert.equal((await order())[0],'note');
  const resetDetail = await width('detail');
  await button('自动适配列宽').click();
  const fitted = await width('detail');
  assert.ok(fitted > resetDetail);
  await handle('detail').dblclick();
  assert.equal(await width('detail'), fitted);
  await pin('tag');
  await cell(0,1).dblclick();
  await page.locator('td textarea').fill('暂存的长内容'.repeat(12));
  await page.keyboard.press('Enter');
  await button('自动适配列宽').click();
  assert.equal((await order())[0], 'tag');
  assert.ok(await width('note') > fitted);
  assert.equal(await width('detail'), fitted);
  await button('重置列布局').click();
  await pin('tag');
  databases.get('alpha').exec('ALTER TABLE items DROP COLUMN tag');
  await open();
  assert.equal((await order())[0],'note');
  assert.equal(await header('tag').count(),0);
  assert.equal(await button('取消冻结').count(),0);
});

test('SQLite edits, clipboard, layout isolation and dropped fields in the mounted explorer', async t => {
  const { testDOM } = require('./test-dom.cjs');
  const { databases, assets, preview, save } = fixture(t);
  const {window:w} = testDOM('<aside hidden></aside><div id="root"></div>', {
    url:'https://localhost/', runScripts:'outside-only',
  });
  t.after(()=>w.close());
  w.MessageChannel = class { port1 = {}; port2 = {postMessage:()=>setImmediate(this.port1.onmessage)}; };
  w.IS_REACT_ACT_ENVIRONMENT = true;
  w.preview = async input => preview(input);
  w.save = async input => save(input);
  initialize(w);
  w.eval(assets.find(asset=>asset.path.endsWith('.js')).text);
  const act = fn => w.act(async()=>{fn();});
  const render = (...args) => act(()=>w.render(...args));
  const get = selector => w.document.querySelector(selector);
  const all = selector => [...w.document.querySelectorAll(selector)];
  const click = label => act(()=>all('button').find(b=>b.textContent===label || b.getAttribute('aria-label')===label).click());
  const order = () => all('.db-column-sort').map(b=>b.textContent.trim());
  const cell = (row,col) => get(`td[data-row="${row}"][data-column="${col}"]`);
  const mouse = (el,type) => act(()=>el.dispatchEvent(new w.MouseEvent(type,{bubbles:true,buttons:1})));
  const key = (el,key) => act(()=>el.dispatchEvent(new w.KeyboardEvent('keydown',{key,ctrlKey:key==='c',bubbles:true})));
  const fill = value => act(()=>{
    const editor = get('td textarea');
    Object.getOwnPropertyDescriptor(w.HTMLTextAreaElement.prototype,'value').set.call(editor,value);
    editor.dispatchEvent(new w.Event('input',{bubbles:true}));
  });
  await render('alpha');
  await act(()=>{
    const grid = get('.db-grid-wrap');
    grid.scrollTop = 190;
    grid.dispatchEvent(new w.Event('scroll'));
  });
  await click('冻结主键');
  assert.equal(get('.db-grid-wrap').scrollTop,190);
  assert.deepEqual(order().slice(0,3),['tenant','id','note']);
  assert.deepEqual(all('th[data-pinned]').map(el=>el.style.left),['0px','80px','220px']);
  assert.deepEqual(all('tbody tr:first-child [data-pinned]').map(el=>el.style.left),['0px','80px','220px']);
  await click('取消冻结');
  await click('冻结字段 tag');
  await key(get('.db-column-resize'),'ArrowRight');
  assert.equal(get('col:nth-child(2)').style.width,'150px');
  await mouse(cell(0,0),'mousedown');
  await mouse(cell(1,1),'mouseover');
  await mouse(cell(1,1),'mouseup');
  assert.equal(all('td[data-selected]').length,4);
  await key(get('.db-result-selection'),'c');
  assert.equal(w.copied,'tag1\tnote1\ntag2\tnote2');
  await mouse(cell(1,0),'dblclick');
  await fill('edited tag');
  await key(get('td textarea'),'Tab');
  assert.equal(get('td textarea').getAttribute('aria-label'),'note');
  await fill('edited note');
  await key(get('td textarea'),'Enter');
  await click('统一提交');
  assert.deepEqual({...databases.get('alpha').prepare('SELECT tag,note FROM items WHERE tenant=7 AND id=2').get()},
    {tag:'edited tag',note:'edited note'});
  for (const args of [['beta'],['alpha','other'],['alpha','p','other']]) {
    await render(...args);
    assert.equal(order()[0],'note');
    assert.equal(get('col:nth-child(4)').style.width,'140px');
    await render('alpha');
    assert.equal(order()[0],'tag');
    assert.equal(get('col:nth-child(2)').style.width,'150px');
  }
  // Let a stale read resolve after the target changes. It must not prune the active layout.
  databases.get('beta').exec('ALTER TABLE items DROP COLUMN tag');
  let release;
  w.preview = async input => {
    const response = preview(input);
    if (input.database === 'beta') await new Promise(resolve => { release = resolve; });
    return response;
  };
  await render('beta');
  await render('alpha');
  await act(()=>release());
  assert.equal(order()[0],'tag');
  assert.equal(get('col:nth-child(2)').style.width,'150px');
  w.preview = async input => preview(input);
  await click('重置列布局');
  await render('beta');
  await render('alpha');
  assert.equal(order()[0],'note');
  assert.equal(get('col:nth-child(4)').style.width,'140px');
  await click('冻结字段 tag');
  await key(get('.db-column-resize'),'ArrowRight');
  await render('beta');
  databases.get('alpha').exec('ALTER TABLE items DROP COLUMN tag');
  await render('alpha');
  assert.equal(order()[0],'note');
  assert.equal(order().includes('tag'),false);
  assert.equal(all('th[data-pinned]').length,1);
  assert.equal(Object.keys(w.localStorage).some(key=>key.startsWith('termferry.database-grid-layout.')),false);
  await render('beta');
  w.localStorage.setItem('termferry.database-grid-layout.'+JSON.stringify(['postgres','p','alpha','public','items']),'{bad');
  await render('alpha');
  assert.equal(order()[0],'note');
  assert.equal(all('th[data-pinned]').length,1);
});
