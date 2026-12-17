// Optional UI checks. Database writes are covered separately in the isolated Go tests.
const test = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');

const files = buildSync({
  stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
    import { act } from 'react';
    import { createRoot } from 'react-dom/client';
    import '../src/style.css';
    import '../src/workspace/database/DatabaseWorkspace.css';
    import '../src/workspace/database/DatabaseBackupPanel.css';
    import '../src/workspace/database/DatabaseSpacePanel.css';
    import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
    import Panel from '../src/workspace/database/DatabaseCleanupPanel';
    window.act = act;
    window.go = {main: {App: {
      ListDatabaseCleanupSchedules: async () => window.items || [],
      CancelDatabaseRequest: async () => {},
      PreviewDatabaseCleanup: async (_, id, input) => {
        if (window.delay) await new Promise(resolve => {window.release = resolve});
        return {...input, version:'checked', expectedRows:2, estimatedBytes:2048, filter:'ts < 2025-01-01'};
      },
      ScheduleDatabaseCleanup: async (_, id, version, input, at) => {
        window.items = [{input, id, at, version, result:{}, nextRun:'2030-01-01 '+at}];
      }
    }}};
    const root=createRoot(document.querySelector('main'));
    window.openPanel = id => root.render(<ConfirmationProvider><Panel key={id} workspaceId="w" profileId={id}
      database={id} engine="postgres" profileName={id} /></ConfirmationProvider>);
    if (!window.IS_REACT_ACT_ENVIRONMENT) window.openPanel('db');
  ` }, bundle:true, outdir:'unused', write:false, jsx:'automatic', loader:{'.svg':'dataurl','.png':'dataurl','.webp':'dataurl'},
}).outputFiles;

test('inline action, reviewed schedule, late preview after target switch', async t => {
  const { JSDOM } = require('jsdom');
  for (const [width,modal] of [[1024,false],[360,false],[420,true]]) {
    const { window:w } = new JSDOM(modal?'<dialog open><main></main></dialog>':'<main></main>',{url:'https://localhost/',runScripts:'outside-only'});
    t.after(() => w.close());
    w.innerWidth=width;
    w.IS_REACT_ACT_ENVIRONMENT=true;
    w.localStorage.setItem('termferry.language','zh-CN');
    w.HTMLElement.prototype.scrollIntoView=()=>{};
    w.HTMLDialogElement.prototype.showModal=function(){this.open=true;};
    w.HTMLDialogElement.prototype.close=function(){this.open=false;};
    const doc=w.document;
    const style=doc.createElement('style');
    style.textContent=files.find(f=>f.path.endsWith('.css')).text;
    doc.head.appendChild(style);
    w.eval(files.find(f=>f.path.endsWith('.js')).text);
    w.MessageChannel = class { port1 = {}; port2 = { postMessage: () => setImmediate(this.port1.onmessage) }; };
    const act=fn=>w.act(async()=>{fn()});
    await act(()=>w.openPanel('first'));
    const click=(text,selector='section button')=>act(()=>[...doc.querySelectorAll(selector)].find(b=>b.textContent===text).click());
    const control=doc.querySelector('[role=combobox]');
    await act(()=>control.click());
    const list=control.closest('.dropdown').querySelector('[role=listbox]');
    assert.equal(w.getComputedStyle(list).position,'relative');
    assert.equal(w.getComputedStyle(list).overflow,'auto');
    await act(()=>list.firstChild.click());
    const fill=(i,value)=>act(()=>{
      const field=doc.querySelectorAll('fieldset input')[i];
      Object.getOwnPropertyDescriptor(w.HTMLInputElement.prototype,'value').set.call(field,value);
      field.dispatchEvent(new w.Event('input',{bubbles:true}));
    });
    await fill(2,'events');
    await fill(3,'ts');
    await fill(5,'2025-01-01');
    await click('预览清理');
    assert.match(doc.body.textContent,/预计可回收/);
    await click('保存清理计划');
    await click('保存清理计划','.app-confirmation button');
    assert.equal(w.items[0].version,'checked');
    assert.equal(w.items[0].input.table,'events');
    assert.equal(w.items[0].at,'02:00');
    w.delay=true;
    await click('预览清理');
    await act(()=>w.openPanel('second'));
    await act(()=>w.release());
    assert.equal(doc.querySelector('fieldset input').value,'second');
    assert.doesNotMatch(doc.body.textContent,/执行清理/);
  }
});

test('cleanup options fit ordinary, narrow and bottom-of-dialog layouts', {skip:!process.env.TERMFERRY_LAYOUT}, async t=>{
  const browser=await require('playwright').chromium.launch();
  t.after(()=>browser.close());
  for (const [width,height,modal] of [[1024,780,false],[360,540,false],[420,420,true]]) {
    const page=await browser.newPage({viewport:{width,height},locale:'zh-CN'});
    page.setDefaultTimeout(4000);
    const host='<main style="height:100vh;display:flex"></main>';
    await page.route('http://localhost/',route=>route.fulfill({contentType:'text/html',body:modal?'<dialog style="width:90vw">'+host.replace('100vh','300px')+'</dialog>':host}));
    await page.goto('http://localhost/');
    await page.evaluate(()=>{localStorage.setItem('termferry.language','zh-CN');document.querySelector('dialog')?.showModal()});
    for(const f of files) await (f.path.endsWith('.css')?page.addStyleTag({content:f.text}):page.addScriptTag({content:f.text}));
    const control=page.getByRole('combobox');
    await control.evaluate(el=>el.scrollIntoView({block:'end'}));
    await control.click();
    const ok=await control.evaluate(el=>{
      const box=el.closest('.db-space').getBoundingClientRect(), menu=el.closest('.dropdown').querySelector('[role=listbox]');
      const r=menu.getBoundingClientRect(), trigger=el.getBoundingClientRect();
      return trigger.top>=box.top-1 && trigger.bottom<=r.top && r.bottom<=box.bottom+1 && getComputedStyle(menu).overflowY==='auto' &&
        [...el.closest('form').querySelectorAll('input, button')].every(field=>{
          const b=field.getBoundingClientRect();
          return b.top>=r.bottom || b.bottom<=r.top || b.left>=r.right || b.right<=r.left;
        });
    });
    assert.ok(ok,width+'px');
    await page.getByRole('option').nth(1).click();
    await page.getByText('浏览',{exact:true}).click({trial:true});
    await page.close();
  }
});
