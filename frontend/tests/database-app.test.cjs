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
  await page.goto('http://localhost/');
  await page.evaluate(() => {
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
      ListDatabaseCatalog:()=>({database:'shop',databases:['shop'],tables:[{name:'orders',kind:'TABLE',schema:'shop'}]}),
      GetDatabaseTableStructure:()=>({columns:[],indexes:[],constraints:[]}),
      PreviewDatabaseTable:id=>({columns:[{name:'id',type:'int'},{name:'source',type:'text'}],rows:[['1',id]]}),
    };
    window.go={main:{App:new Proxy(app,{get:(obj,key)=>async(...args)=>{
      window.calls.push([key,args[0]]);
      return obj[key] ? obj[key](...args) : [];
    }})}};
  });
  await page.addStyleTag({content:files.find(f=>f.path.endsWith('.css')).text});
  await page.addScriptTag({content:files.find(f=>f.path.endsWith('.js')).text});
  const nav = name => page.locator('.sidebar-link').filter({hasText:name}).click();
  try {
    await nav('数据库');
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
    if(process.env.TERMFERRY_SCREENSHOT) await page.screenshot({path:process.env.TERMFERRY_SCREENSHOT});
    assert.equal(await page.getByText(/返回工作台|打开 SSH 工作台/).count(),0);
    await page.locator('.db-status-bar:visible').getByText('断开数据库').click();
    await page.waitForFunction(()=>window.calls.some(([k,id])=>k==='CloseWorkspace'&&id==='ssh-East'));
    const calls=await page.evaluate(()=>window.calls);
    assert.equal(calls.filter(([k])=>k==='OpenDatabaseTunnel').length,2);
    assert.ok(!calls.some(([k])=>/OpenWorkspace|StartTerminal/.test(k)));
    assert.ok(!calls.some(([k,id])=>k==='CloseWorkspace'&&id==='ssh-West'));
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
