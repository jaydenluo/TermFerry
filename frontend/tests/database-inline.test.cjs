// Component regression only. Real transactions run in TestEditDatabaseCellIntegration.
const test = require('node:test');
const assert = require('node:assert/strict');
const { testDOM } = require('./test-dom.cjs');
const { buildSync } = require('esbuild');

test('inline drafts follow composite keys across pages and survive rejected writes', async (t) => {
  const { window: w } = testDOM('<main></main>', { url: 'https://localhost/', runScripts: 'outside-only' });
  t.after(() => w.close());
  w.localStorage.setItem('termferry.language', 'zh-CN');
  w.MessageChannel = class { port1 = {}; port2 = { postMessage: () => setImmediate(this.port1.onmessage) }; };
  w.HTMLElement.prototype.scrollIntoView = () => {};
  w.runtime = {};
  const writes = [];
  let resolveWrite;
  w.go = { main: { App: {
    CancelDatabaseRequest: async () => {},
    ListDatabaseCatalog: async () => ({}),
    GetDatabaseTableStructure: async () => ({}),
    PreviewDatabaseTable: async (_, input) => ({
      columns: ['tenant','id','note','tag'].map(name => ({name, type:'text'})),
      editing: { key:['tenant','id'], columns:['note','tag'] },
      rows: (input.offset ? ['3'] : input.sorts.length ? ['2','1'] : ['1','2'])
        .map(id => [id, '9007199254740993', 'old', null]), hasMore: !input.offset,
    }),
    UpdateDatabaseCellsInTab: async (_, input) => {
      writes.push(JSON.parse(JSON.stringify(input)));
      if (writes.length === 1) throw Error('conflict');
      await new Promise(resolve => { resolveWrite = resolve; });
    },
  } } };
  w.eval(buildSync({ stdin: { resolveDir: __dirname, loader:'tsx', contents: `
    import { createRoot } from 'react-dom/client';
    import { act } from 'react';
    import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
    import { ContextMenuProvider } from '../src/components/ContextMenu';
    import { ToastProvider } from '../src/components/Toast';
    import Explorer from '../src/workspace/database/DatabaseExplorer';
    window.IS_REACT_ACT_ENVIRONMENT = true;
    window.act = act;
    const root = createRoot(document.querySelector('main'));
    window.render = (table) => root.render(<ToastProvider><ConfirmationProvider><ContextMenuProvider>
      <Explorer workspaceId="w" connection={{database:'db'}} profileId="p" engine="postgres" visible shown drafts={[]}
        activeTab="t" tabs={[{id:'t',kind:'table',view:'data',connectionId:'p',database:'db',schema:'public',table}]} />
    </ContextMenuProvider></ConfirmationProvider></ToastProvider>);
  ` }, bundle:true, write:false, jsx:'automatic', loader:{'.css':'empty','.svg':'dataurl'} }).outputFiles[0].text);
  const act = fn => w.act(async () => { fn(); });
  const get = selector => w.document.querySelector(selector);
  const cell = (r,c) => get('td[data-row="'+r+'"][data-column="'+c+'"]');
  const editor = () => get('td textarea');
  const edit = (r,c) => act(() => cell(r,c).dispatchEvent(new w.MouseEvent('dblclick',{bubbles:true})));
  const key = (key, options = {}) => act(() => w.document.activeElement.dispatchEvent(
    new w.KeyboardEvent('keydown',{key,bubbles:true,cancelable:true,...options})));
  const fill = value => act(() => {
    Object.getOwnPropertyDescriptor(w.HTMLTextAreaElement.prototype,'value').set.call(editor(),value);
    editor().dispatchEvent(new w.Event('input',{bubbles:true}));
  });
  const click = label => act(() => [...w.document.querySelectorAll('button')].find(b => b.textContent.includes(label)).click());
  await act(() => w.render('items'));
  assert.match(cell(0,0).title,/主键/);
  await act(() => cell(0,1).dispatchEvent(new w.MouseEvent('mousedown',{bubbles:true})));
  let copied;
  const copy = new w.Event('copy',{bubbles:true,cancelable:true});
  copy.clipboardData = { setData: (_, text) => { copied = text; } };
  get('.db-result-selection').dispatchEvent(copy);
  assert.equal(copied,'9007199254740993');
  await edit(0,1);
  assert.equal(editor(),null);
  await key('F2');
  await key('Enter');
  assert.equal(editor(),null);
  await key('ArrowRight');
  await key('ArrowRight',{shiftKey:true});
  await key('ArrowDown',{shiftKey:true});
  get('.db-result-selection').dispatchEvent(copy);
  assert.equal(w.document.querySelectorAll('td[data-selected]').length,4);
  assert.equal(copied,'old\t\\N\nold\t\\N');
  await key('ArrowUp');
  await key('ArrowLeft');
  await key('ArrowUp');
  await key('ArrowRight',{altKey:true});
  await key('ArrowDown',{isComposing:true});
  assert.equal(get('td[data-selected]'),cell(0,2));
  await key('F2');
  await key('Enter',{isComposing:true});
  await key('Enter',{shiftKey:true});
  assert.equal(editor().closest('td'),cell(0,2));
  await fill('a\nb');
  await key('Tab');
  assert.equal(editor().closest('td'),cell(0,3));
  await key('Tab',{shiftKey:true});
  assert.equal(editor().closest('td'),cell(0,2));
  await key('Tab');
  await act(() => get('td input[type=checkbox]').click());
  await key('Enter');
  assert.equal(w.document.activeElement,get('.db-result-selection'));
  assert.equal(get('td[data-selected]'),cell(1,3));
  await key('Enter');
  assert.equal(editor().closest('td'),cell(1,3));
  await key('Enter');
  assert.equal(get('td[data-selected]'),cell(1,3));
  assert.equal(writes.length,0);
  await edit(0,2);
  await fill('discard');
  await key('Escape');
  assert.equal(cell(0,2).textContent,'a\nb');
  await act(() => get('.db-column-sort').click());
  assert.equal(cell(1,2).textContent,'a\nb');
  await click('下一页');
  assert.equal(cell(0,2).textContent,'old');
  await edit(0,2);
  await act(() => get('td input[type=checkbox]').click());
  await key('Enter');
  await click('上一页');
  assert.equal(cell(1,2).textContent,'a\nb');
  assert.equal(writes.length,0);
  await click('SQL 预览');
  assert.match(get('.db-edit-review').textContent,/UPDATE "public"."items"/);
  await click('统一提交');
  assert.equal(writes[0].rows[0].key.tenant,'1');
  assert.deepEqual(writes[0].rows[0].changes.map(c=>[c.before,c.value]),[['old','a\nb'],[null,'']]);
  assert.equal(writes[0].rows[1].changes[0].value,null);
  assert.equal(cell(1,2).textContent,'a\nb');
  await click('统一提交');
  assert.deepEqual(writes[0],writes[1]);
  assert.ok([...w.document.querySelectorAll('button')].some(b => b.disabled && b.textContent.includes('正在提交')));
  await edit(0,2);
  assert.equal(editor(),null);
  assert.equal(writes.length,2);
  await act(() => resolveWrite());
  assert.equal(get('.db-edit-review'),null);
  await edit(0,2);
  await fill('new');
  await key('Enter');
  await edit(1,2);
  await fill('keep');
  await key('Enter');
  await edit(0,2);
  await fill('changed again');
  await key('Enter');
  await click('撤销');
  assert.equal(cell(1,2).textContent,'keep');
  assert.equal(cell(0,2).textContent,'old');
  await edit(0,2);
  await fill('isolated');
  await key('Enter');
  await act(() => w.render('other'));
  assert.equal(cell(0,2).textContent,'old');
});
