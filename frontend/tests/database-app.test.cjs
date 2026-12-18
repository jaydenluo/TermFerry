const test = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { chromium, webkit } = require('playwright');

test('database navigation owns SSH independently and preserves tabs across servers', async t => {
  const files = buildSync({ entryPoints:[require.resolve('../src/main.tsx')], bundle:true, outdir:'out',
    write:false, jsx:'automatic', loader:{'.webp':'dataurl','.svg':'dataurl','.png':'dataurl','.woff2':'dataurl'} }).outputFiles;
  const browser = await (process.env.TERMFERRY_LAYOUT === 'webkit' ? webkit : chromium).launch();
  t.after(() => browser.close());
  const page = await browser.newPage({locale:'zh-CN',viewport:{width:1240,height:760}});
  page.setDefaultTimeout(5500);
  const errors = [];
  page.on('pageerror', e => errors.push(e.message));
  page.on('console', msg => { if(msg.type()==='error') errors.push(msg.text().slice(0,200)); });
  await page.route('http://localhost/', route => route.fulfill({contentType:'text/html', body:'<!doctype html><div id="root"></div>'}));
  const initialize = () => {
    localStorage.setItem('termferry.language','zh-CN');
    const servers = ['East','West'].map(id=>({id,alias:id,user:'admin',host:'localhost',port:22,connection:{},keys:[]}));
    const profiles = servers.map(({id})=>({id,serverId:id,name:id+' DB',database:'shop',engine:'mysql',host:'localhost',port:3306,transport:'tcp',username:'sales',hasPassword:true,environment:'test'}));
    window.calls = [];
    window.runtime = new Proxy({EventsOnMultiple:()=>()=>{}}, {get:(obj,key)=>obj[key]||(()=>{})});
    const app = {
      ListServers:()=>servers, GetAppInfo:()=>({version:'test'}), GetSchedule:()=>({}),
      ListSavedDatabaseProfiles:()=>profiles, ListDatabaseProfiles:()=>profiles,
      OpenDatabaseTunnel:server=>({workspaceId:'ssh-'+server}),
      OpenDatabaseConnection:()=>({version:'8.0',database:'shop'}),
      ListDatabaseCatalog:()=>({database:'shop',databases:['shop', ...Array.from({length:12}, (_, i) => 'db_' + i)],tables:[{name:'orders',kind:'TABLE',schema:'shop'}]}),
      GetDatabaseTableStructure:()=>({columns:[],indexes:[],constraints:[]}),
      PreviewDatabaseTable:id=>({columns:[{name:'id',type:'int'},{name:'source',type:'text'}],rows:[['1',id]]}),
    };
    window.go={main:{App:new Proxy(app,{get:(obj,key)=>async(...args)=>{
      window.calls.push([key,args[0]]);
      return obj[key] ? obj[key](...args) : [];
    }})}};
  };
  async function loadApp() {
    await page.goto('http://localhost/');
    await page.evaluate(initialize);
    await page.addStyleTag({content:files.find(f=>f.path.endsWith('.css')).text});
    await page.addScriptTag({content:files.find(f=>f.path.endsWith('.js')).text});
  }
  await loadApp();
  const nav = name => page.locator('.sidebar-link').filter({hasText:name}).click();
  try {
    await nav('数据库');
    const start = page.locator('.db-start');
    await start.getByRole('button', {name:'新建连接'}).click();
    const dialog = page.locator('.db-profile-dialog');
    await dialog.locator('input:focus').waitFor();
    assert.equal(await dialog.locator('[name=database-transport]:checked').inputValue(), 'direct');
    await page.keyboard.press('Escape');
    await dialog.waitFor({state:'hidden'});
    await start.getByRole('button', {name:'从服务器发现'}).click();
    await page.locator('.db-discovery-list').getByText('East').waitFor();
    await page.keyboard.press('Escape');
    await page.locator('.db-discovery-list').waitFor({state:'hidden'});
    const connectionSearch = page.getByLabel('搜索数据库连接');
    await connectionSearch.fill('no-such-server');
    await page.locator('.db-clear-search').click();
    assert.equal(await connectionSearch.inputValue(), '');
    for(const name of ['East','West']){
      await page.locator('.db-directory-entry').filter({hasText:name}).dblclick();
      await page.locator('.db-object:visible').first().dblclick();
      await page.locator('.db-grid:visible').filter({hasText:'ssh-'+name}).first().waitFor();
    }
    await nav('工作台');
    assert.equal(await page.locator('.ws-server-tab').count(),0);
    await nav('数据库');
    await page.locator('.db-global-tabs .db-open-tab-label').first().click();
    await page.locator('.db-grid:visible').filter({hasText:'ssh-East'}).first().waitFor();
    await page.mouse.move(0, 0);
    for (const theme of ['light', 'dark']) {
      const styles = await page.evaluate(theme => {
        document.documentElement.dataset.theme = theme;
        const style = selector => getComputedStyle(document.querySelector(selector));
        const accent = style('.db-open-tab-label[aria-pressed=true]').color;
        const buttons = ['.db-directory-mode', '.db-catalog-views', '.db-view-tabs']
          .map(group => style(group + ' button[aria-pressed=true]'));
        const connection = '.db-saved-connection[aria-pressed=true]';
        const object = style('.db-object[aria-pressed=true]');
        return {
          labelsUseAccent: [...buttons, style(connection + ' .db-directory-entry-title'), object]
            .every(button => button.color === accent),
          backgroundsAreTransparent: [...buttons, object, style(connection), style('.db-open-tab:has([aria-pressed=true])')]
            .every(item => item.backgroundColor === 'rgba(0, 0, 0, 0)'),
          tabsHaveNoTopBorder: [...document.querySelectorAll('.db-open-tab')]
            .every(tab => getComputedStyle(tab).borderTopWidth === '0px'),
        };
      }, theme);
      assert.deepEqual(styles, {labelsUseAccent: true, backgroundsAreTransparent: true, tabsHaveNoTopBorder: true}, theme);
    }
    if(process.env.TERMFERRY_SCREENSHOT) await page.screenshot({path:process.env.TERMFERRY_SCREENSHOT});
    const catalog = page.locator('.db-directory-catalog');
    const searchToggle = catalog.getByRole('button', {name:'筛选对象',exact:true});
    const objectFilter = catalog.getByRole('textbox', {name:'筛选对象'});
    await objectFilter.waitFor({state:'hidden'});
    await searchToggle.click();
    await catalog.locator('input:focus').waitFor();
    await objectFilter.fill('no-matches');
    await catalog.getByText('没有匹配的对象。').waitFor();
    await objectFilter.press('Escape');
    await objectFilter.waitFor({state:'hidden'});
    assert.equal(await searchToggle.evaluate(el => el === document.activeElement), true);
    await catalog.getByRole('button', {name:'表 orders',exact:true}).waitFor();
    const toggle = page.locator('.db-tree-toggle');
    const filter = page.getByLabel('搜索数据库连接');
    const grid = page.locator('.db-grid:visible').first();
    const activeTab = page.locator('.db-open-tab-label[aria-pressed=true]');
    const sidebar = page.locator('.app-sidebar');
    const divider = page.locator('.db-directory-divider');
    await divider.press('ArrowRight');
    assert.equal(await divider.getAttribute('aria-valuenow'), '256');
    assert.equal(await page.evaluate(() => localStorage.getItem('termferry.database-directory-width')), '256');
    await activeTab.dblclick();
    await sidebar.waitFor({state:'hidden'});
    await divider.waitFor({state:'hidden'});
    assert.equal(await toggle.getAttribute('aria-label'), '恢复工作区布局');
    assert.equal(await page.evaluate(() => localStorage.getItem('termferry.database-directory-collapsed')), 'false');
    await activeTab.dblclick();
    await sidebar.waitFor();
    await divider.waitFor();
    assert.equal(await divider.getAttribute('aria-valuenow'), '256');
    await divider.dblclick();
    assert.equal(await divider.getAttribute('aria-valuenow'), '240');
    const width = (await page.locator(".db-grid-wrap:visible").first().boundingBox()).width;
    await filter.fill('West');
    await toggle.click();
    assert.ok((await page.locator(".db-grid-wrap:visible").first().boundingBox()).width > width);
    await activeTab.dblclick();
    await sidebar.waitFor({state:'hidden'});
    await toggle.click();
    await sidebar.waitFor();
    assert.equal(await toggle.getAttribute('aria-label'), '展开连接目录');
    assert.equal(await page.evaluate(() => localStorage.getItem('termferry.database-directory-collapsed')), 'true');
    await activeTab.dblclick();
    await sidebar.waitFor({state:'hidden'});
    await page.keyboard.press('Control+p');
    await page.locator('.db-catalog-search input:focus').waitFor();
    assert.equal(await filter.inputValue(), '');
    assert.match(await grid.innerText(), /ssh-East/);
    await sidebar.waitFor();
    await page.keyboard.press('Escape');
    const view = name => page.locator('.db-view-tabs:visible').getByRole('button', {name,exact:true});
    await view('结构').click();
    await page.locator('.db-open-tab:has([aria-pressed=true]) .db-open-tab-close').click();
    await view('结构').waitFor({state:'hidden'});
    await catalog.getByRole('button', {name:'表 orders',exact:true}).dblclick();
    assert.equal(await view('结构').getAttribute('aria-pressed'), 'true');
    await page.locator('.db-open-tab-label[aria-pressed=false]').click();
    assert.equal(await view('数据').getAttribute('aria-pressed'), 'true');
    await page.locator('.db-open-tab-label[aria-pressed=false]').click();
    await view('数据').click();
    await grid.filter({hasText:'ssh-East'}).waitFor();
    const discover = page.getByRole('button',{name:'发现数据库',exact:true});
    for (const width of [1240,680]) {
      await page.setViewportSize({width,height:620});
      await discover.click();
      const list = page.locator('.db-discovery-list');
      const box = await list.boundingBox();
      const trigger = await discover.boundingBox();
      assert.ok(trigger.y + trigger.height <= box.y && box.y + box.height <= (await filter.boundingBox()).y);
      await page.keyboard.press('Escape');
      await list.waitFor({state:'hidden'});
      const database = catalog.getByRole('combobox', {name:'数据库',exact:true});
      await database.click();
      const options = catalog.getByRole('listbox');
      await options.waitFor();
      const menu = await options.boundingBox();
      const control = await database.boundingBox();
      const actions = await catalog.locator('.db-catalog-toolbar').boundingBox();
      assert.ok(control.y + control.height <= menu.y && menu.y + menu.height <= actions.y);
      assert.ok(await options.evaluate(el => el.scrollHeight > el.clientHeight));
      await options.getByRole('option', {name:'shop',exact:true}).click();
      await options.waitFor({state:'hidden'});
      assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth <= innerWidth));
      if(width===680 && process.env.TERMFERRY_SCREENSHOT) await page.screenshot({path:'/tmp/tf-narrow.png'});
    }
    await page.setViewportSize({width:1240,height:760});
    await discover.click();
    await filter.click();
    await page.locator('.db-discovery-list').waitFor({state:'hidden'});
    assert.equal(await page.getByText(/返回工作台|打开 SSH 工作台/).count(),0);
    await page.locator('.db-status-bar:visible').getByText('断开数据库').click();
    await page.waitForFunction(()=>window.calls.some(([k,id])=>k==='CloseWorkspace'&&id==='ssh-East'));
    const calls=await page.evaluate(()=>window.calls);
    assert.equal(calls.filter(([k])=>k==='OpenDatabaseTunnel').length,2);
    assert.ok(!calls.some(([k])=>/OpenWorkspace|StartTerminal/.test(k)));
    assert.ok(!calls.some(([k,id])=>k==='CloseWorkspace'&&id==='ssh-West'));
    // The initial page must still offer connection actions after a restart with a hidden directory.
    await loadApp();
    await nav('数据库');
    await page.locator('.db-directory-entry').filter({hasText:'East'}).dblclick();
    await catalog.getByRole('button', {name:'表 orders',exact:true}).dblclick();
    await view('结构').click();
    await divider.press('ArrowRight');
    await toggle.click();
    await page.waitForFunction(() => localStorage.getItem('termferry.database-directory-collapsed') === 'true');
    await loadApp();
    await nav('数据库');
    await start.getByRole('button', {name:'新建连接'}).waitFor();
    assert.equal(await divider.getAttribute('aria-valuenow'), '256');
    await page.locator('.db-directory-entry').filter({hasText:'East'}).dblclick();
    await toggle.waitFor();
    assert.equal(await toggle.getAttribute('aria-expanded'), 'false');
    await toggle.click();
    await catalog.getByRole('button', {name:'表 orders',exact:true}).dblclick();
    assert.equal(await view('结构').getAttribute('aria-pressed'), 'true');
    assert.deepEqual(errors,[]);
  } catch(e) {
    console.error(errors.slice(0,4), (await page.locator('body').innerText()).slice(0,550));
    throw e;
  }
});

test('shared SSH closes once and only after both users release it', async t => {
  const {JSDOM}=require('jsdom');
  const {window:w}=new JSDOM('<main></main>',{url:'https://localhost',runScripts:'outside-only'});
  t.after(()=>w.close());
  const closed=[];
  w.MessageChannel=class { port1={}; port2={postMessage:()=>setImmediate(this.port1.onmessage)}; };
  w.go={main:{App:{CloseWorkspace:async id=>closed.push(id)}}};
  w.runtime={EventsOnMultiple:()=>()=>{}};
  w.eval(buildSync({stdin:{resolveDir:__dirname,loader:'tsx',contents:`
    import {createRoot} from 'react-dom/client';
    import {act} from 'react';
    import {DatabaseTunnel,ownSSH,releaseSSH} from '../src/workspace/database/DatabaseTunnel';
    window.IS_REACT_ACT_ENVIRONMENT=true;
    const root=createRoot(document.querySelector('main'));
    window.retain=id=>act(()=>{ownSSH(id,'flow'); root.render(<DatabaseTunnel serverId="s" name="s" existing={id} onChange={()=>{}}>{value=><span>{value}</span>}</DatabaseTunnel>)});
    window.closeShell=releaseSSH;
    window.closeDB=()=>act(()=>root.render(null));
  `},bundle:true,write:false,jsx:'automatic',loader:{'.css':'empty'}}).outputFiles[0].text);
  await w.retain('a');
  w.closeShell('a');
  assert.equal(w.document.querySelector('span').textContent,'a');
  assert.deepEqual(closed,[]);
  await w.closeDB();
  await w.retain('b');
  await w.closeDB();
  assert.deepEqual(closed,['a']);
  w.closeShell('b');
  assert.deepEqual(closed,['a','b']);
});
