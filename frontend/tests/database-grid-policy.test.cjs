const test = require('node:test');
const assert = require('node:assert/strict');
const { JSDOM } = require('jsdom');
const { buildSync } = require('esbuild');

test('catalog keyboard navigation, recent objects, structure pages, read-only and protected deletes', async t => {
  const { window: w } = new JSDOM('<main></main>', { url: 'https://localhost/', runScripts: 'outside-only' });
  t.after(() => w.close());
  w.localStorage.setItem('termferry.language', 'zh-CN');
  w.MessageChannel = class { port1 = {}; port2 = { postMessage: () => setImmediate(this.port1.onmessage) }; };
  w.HTMLDialogElement.prototype.showModal = function () { this.open = true; };
  w.HTMLDialogElement.prototype.close = function () { this.open = false; };
  const columns = [{ name: 'id', type: 'int' }, { name: 'name', type: 'text' }];
  const writes = [];
  w.go = { main: { App: {
    CancelDatabaseRequest: async () => {},
    ListDatabaseCatalog: async () => ({ database:'db', tables: ['a', 'items'].map(name => ({name, schema:'public', kind:'TABLE'})) }),
    GetDatabaseTableStructure: async () => ({ columns, constraints: [{name:'fk',kind:'FOREIGN KEY',definition:'REFERENCES customers'}] }),
    PreviewDatabaseTable: async () => ({ columns, rows:[['1','test']], durationMs:12, editing:{key:['id'], columns:['name'], canDelete:true} }),
    UpdateDatabaseCellsInTab: async (_, input) => writes.push(input),
  } } };
  w.eval(buildSync({ stdin: { resolveDir: __dirname, loader:'tsx', contents: `
    import { createRoot } from 'react-dom/client';
    import { act } from 'react';
    import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
    import { ContextMenuProvider } from '../src/components/ContextMenu';
    import { ToastProvider } from '../src/components/Toast';
    import { DatabasePolicy } from '../src/workspace/database/DatabasePolicy';
    import Explorer from '../src/workspace/database/DatabaseExplorer';
    window.IS_REACT_ACT_ENVIRONMENT = true;
    window.act = act;
    const root = createRoot(document.querySelector('main'));
    window.render = (readOnly, view='data') => root.render(<ToastProvider><ConfirmationProvider><ContextMenuProvider>
      <DatabasePolicy.Provider value={{readOnly,confirmWrites:true}}>
      <Explorer workspaceId="w" connection={{database:'db'}} profileId="p" engine="postgres" visible shown drafts={[]}
        onOpenTable={item => window.opened = item.table}
        activeTab="t" tabs={[{id:'t',kind:'table',view,connectionId:'p',database:'db',schema:'public',table:'items'}]} />
      </DatabasePolicy.Provider>
    </ContextMenuProvider></ConfirmationProvider></ToastProvider>);
  ` }, bundle:true, write:false, jsx:'automatic', loader:{'.css':'empty','.svg':'dataurl'} }).outputFiles[0].text);
  const act = fn => w.act(async () => { fn(); await new Promise(resolve => setImmediate(resolve)); });
  const get = selector => w.document.querySelector(selector);
  const click = name => act(() => [...w.document.querySelectorAll('button')].find(b => b.textContent.trim() === name).click());
  await act(() => w.render(true));
  assert.equal(get('[data-editable=true]'), null);
  assert.ok(get('[aria-label="导入"]').disabled);
  assert.match(get('.db-page-info').textContent, /12 毫秒/);
  await click('最近');
  assert.equal(get('.db-object').textContent, 'items');
  const search = get('.db-catalog-search input');
  await act(() => search.dispatchEvent(new w.KeyboardEvent('keydown', {bubbles:true, key:'ArrowDown'})));
  assert.equal(w.document.activeElement, get('.db-object'));
  await act(() => w.document.activeElement.click());
  assert.equal(w.opened, 'items');
  await act(() => w.render(true,'structure'));
  await click('外键 · 1');
  assert.match(get('.db-structure').textContent, /REFERENCES customers/);
  await click('DDL');
  assert.match(get('.db-structure pre').textContent, /CREATE TABLE "public"."items"/);
  await act(() => w.render(false));
  await act(() => get('.db-record-select').click());
  await click('删除已选 1 行');
  assert.ok(get('[data-operation=delete]'));
  await click('统一提交');
  assert.match(get('dialog').textContent, /其中删除 1 行/);
  await act(() => get('dialog .btn-ghost').click());
  assert.equal(writes.length, 0);
  await click('统一提交');
  await act(() => get('dialog .btn-danger-ghost').click());
  assert.equal(writes.length, 1);
});
