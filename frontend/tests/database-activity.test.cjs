// Component regression only. Real transactions run in TestEditDatabaseCellIntegration.
const test = require('node:test');
const assert = require('node:assert/strict');
const { testDOM } = require('./test-dom.cjs');
const { buildSync } = require('esbuild');

test('dirty table tabs require a deliberate discard and cannot close while saving', async (t) => {
  const { window: w } = testDOM('<main></main>', { url: 'https://localhost/', runScripts: 'outside-only' });
  t.after(() => w.close());
  w.localStorage.setItem('termferry.language', 'zh-CN');
  w.MessageChannel = class { port1 = {}; port2 = { postMessage: () => setImmediate(this.port1.onmessage) }; };
  w.HTMLElement.prototype.scrollIntoView = () => {};
  w.HTMLDialogElement.prototype.showModal = function () { this.open = true; };
  w.HTMLDialogElement.prototype.close = function () { this.open = false; };
  w.runtime = {};
  const writes = [];
  let resolveWrite;
  w.go = { main: { App: {
    CancelDatabaseRequest: async () => {},
    ListDatabaseProfiles: async () => [{ id: 'p', name: 'Alpha', engine: 'postgres', hasPassword: true }],
    OpenDatabaseConnection: async () => ({database: 'main'}),
    ListDatabaseCatalog: async () => ({database: 'main', schema: 'public', tables: ['items', 'orders'].map(name => ({schema: 'public', name, kind: 'TABLE'}))}),
    GetDatabaseTableStructure: async () => ({}),
    PreviewDatabaseTable: async (_, input) => ({
      columns: ['tenant','id','note','tag'].map(name => ({name, type:'text'})),
      editing: { key:['tenant','id'], columns:['note','tag'] },
      rows: (input.offset ? ['3'] : input.sorts.length ? ['2','1'] : ['1','2'])
        .map(id => [id, '9007199254740993', 'old', null]), hasMore: !input.offset,
    }),
    UpdateDatabaseCellsInTab: async (_, input) => {
      writes.push(JSON.parse(JSON.stringify(input)));
      await new Promise(resolve => { resolveWrite = resolve; });
    },
  } } };
  w.eval(buildSync({ stdin: { resolveDir: __dirname, loader:'tsx', contents: `
    import { createRoot } from 'react-dom/client';
    import { act } from 'react';
    import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
    import { ContextMenuProvider } from '../src/components/ContextMenu';
    import { ToastProvider } from '../src/components/Toast';
    import Workspace from '../src/workspace/database/DatabaseWorkspace';
    window.IS_REACT_ACT_ENVIRONMENT = true;
    window.act = act;
    const root = createRoot(document.querySelector('main'));
    const noop = () => {};
    window.render = () => root.render(<ToastProvider><ConfirmationProvider><ContextMenuProvider>
      <Workspace workspaceId="w" serverName="test" connected active visible
        pageRequest={{profileId: 'p'}} profileRevision={0} connectionVersions={{}} connectionServers={[]}
        onSelectionChange={noop} onProfilesChanged={noop} onProfileMoved={noop}
        databaseWorkspaces={[]} onDatabaseEndpointsChange={noop} />
    </ContextMenuProvider></ConfirmationProvider></ToastProvider>);
  ` }, bundle:true, write:false, jsx:'automatic', loader:{'.css':'empty','.svg':'dataurl'} }).outputFiles[0].text);
  const act = fn => w.act(async () => { fn(); });
  const get = selector => w.document.querySelector(selector);
  const cell = (r,c) => get('td[data-row="'+r+'"][data-column="'+c+'"]');
  const editor = () => get('td textarea');
  const edit = (r,c) => act(() => cell(r,c).dispatchEvent(new w.MouseEvent('dblclick',{bubbles:true})));
  const fill = value => act(() => {
    Object.getOwnPropertyDescriptor(w.HTMLTextAreaElement.prototype,'value').set.call(editor(),value);
    editor().dispatchEvent(new w.Event('input',{bubbles:true}));
  });

  const button = label => [...w.document.querySelectorAll('button')].find(el =>
    !el.closest('[hidden]') && (el.textContent.trim() === label || el.getAttribute('aria-label') === label));
  const click = label => act(() => {
    const el = button(label);
    assert.ok(el && !el.disabled, label);
    el.click();
  });
  const close = () => act(() => get('.db-open-tab-close[aria-label$="items"]').click());
  const stage = async () => {
    await click('items');
    await edit(0,2);
    await fill('pending change');
    await act(() => editor().blur());
    assert.equal(cell(0,2).textContent, 'pending change');
  };
  await act(() => w.render());
  await stage();
  await click('对象');
  await click('orders');
  assert.equal(w.document.querySelectorAll('.db-open-tab-label').length, 2);
  assert.equal(get('.db-tab-content:not([hidden]) td[data-row="0"][data-column="2"]').textContent, 'old');
  await act(() => get('.db-open-tab-label[title$="public.items"]').click());
  assert.equal(get('.db-tab-content:not([hidden]) td[data-row="0"][data-column="2"]').textContent, 'pending change');
  await act(() => get('.db-open-tab-close[aria-label$="orders"]').click());
  assert.equal(writes.length, 0);
  await act(() => get('[aria-label="工具"]').click());
  await act(() => [...w.document.querySelectorAll('[role=option]')].find(el => el.textContent.includes('比较数据库')).click());
  await click('浏览数据库');
  assert.equal(cell(0,2).textContent, 'pending change');
  await click('断开数据库');
  await click('继续编辑');
  await close();
  await click('继续编辑');
  assert.equal(cell(0,2).textContent, 'pending change');
  await close();
  await click('放弃修改');
  assert.equal(get('.db-open-tab-close[aria-label$="items"]'), null);
  assert.equal(writes.length, 0);
  await stage();
  await click('统一提交');
  await close();
  assert.match(get('dialog').textContent, /数据库任务进行中/);
  await click('确定');
  assert.ok(get('.db-open-tab-close[aria-label$="items"]'));
  await act(resolveWrite);
  await close();
  assert.equal(get('.db-open-tab-close[aria-label$="items"]'), null);
  assert.equal(writes.length, 1);
});
