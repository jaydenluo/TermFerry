// Component regression. The service integration test exercises the real transaction.
const test = require('node:test');
const assert = require('node:assert/strict');
const { JSDOM } = require('jsdom');
const { buildSync } = require('esbuild');

test('Excel append maps a header, skips identity fields, stages 101 rows and retries unchanged drafts', async (t) => {
  const { window: w } = new JSDOM('<main></main>', { url: 'https://localhost/', runScripts: 'outside-only' });
  t.after(() => w.close());
  w.localStorage.setItem('termferry.language', 'zh-CN');
  w.TextEncoder = TextEncoder;
  w.MessageChannel = class { port1 = {}; port2 = { postMessage: () => setImmediate(this.port1.onmessage) }; };
  w.HTMLElement.prototype.scrollIntoView = () => {};
  w.HTMLDialogElement.prototype.showModal = function () { this.open = true; };
  w.HTMLDialogElement.prototype.close = function () { this.open = false; };
  let previewRows = [];
  let clipboard = '';
  const writes = [];
  let failed = false;
  w.runtime = { ClipboardGetText: async () => clipboard, ClipboardSetText: async () => true };
  w.go = { main: { App: {
    CancelDatabaseRequest: async () => {},
    ListDatabaseCatalog: async () => ({}),
    GetDatabaseTableStructure: async () => ({ columns: [
      { name: 'id', type: 'bigint', autoIncrement: true }, { name: 'code', type: 'text' }, { name: 'note', type: 'text' },
    ] }),
    PreviewDatabaseTable: async () => ({
      columns: ['id', 'code', 'note', 'computed'].map(name => ({ name, type: 'text' })), rows: previewRows,
      editing: { key: ['id'], columns: ['code', 'note'], canInsert: true, insertColumns: ['code', 'note'], requiredColumns: ['code'] },
    }),
    UpdateDatabaseCellsInTab: async (_, input) => {
      writes.push(JSON.parse(JSON.stringify(input)));
      if (!failed) { failed = true; throw Error('第 102 行: 字段 "code": duplicate'); }
    },
  } } };
  w.eval(buildSync({ stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
    import { createRoot } from 'react-dom/client';
    import { act } from 'react';
    import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
    import { ContextMenuProvider } from '../src/components/ContextMenu';
    import { ToastProvider } from '../src/components/Toast';
    import Explorer from '../src/workspace/database/DatabaseExplorer';
    window.IS_REACT_ACT_ENVIRONMENT = true;
    window.act = act;
    const root = createRoot(document.querySelector('main'));
    window.render = (activeTab = "t") => root.render(<ToastProvider><ConfirmationProvider><ContextMenuProvider>
      <Explorer workspaceId="w" connection={{database:'db'}} profileId="p" profileName="p" engine="postgres" visible shown drafts={[]}
        activeTab={activeTab} tabs={[{id:'t',kind:'table',view:'data',connectionId:'p',database:'db',schema:'public',table:'items'}]}
        onOpenTable={()=>{}} onOpenQuery={()=>{}} onShowObjects={()=>{}} onTableView={()=>{}} onSQLChange={()=>{}} />
    </ContextMenuProvider></ConfirmationProvider></ToastProvider>);
  ` }, bundle:true, write:false, jsx:'automatic', loader:{'.css':'empty','.svg':'dataurl'} }).outputFiles[0].text);
  const act = fn => w.act(async () => { fn(); await new Promise(resolve => setImmediate(resolve)); });
  const buttons = () => [...w.document.querySelectorAll('button')];
  const button = label => buttons().find(item => item.textContent.includes(label));
  clipboard = ['id\tnote\tcode\tcomputed', ...Array.from({ length: 101 }, (_, row) =>
    `${row + 1}\t${row === 0 ? '"中文 ""引号""\n制表\t符"' : row === 1 ? '\\N' : ''}\tbulk-${row}\tignored`)].join('\r\n');
  await act(() => w.render());
  for (let i = 0; i < 5 && !button('从 Excel 追加'); i++) await act(() => {});
  const toolbar = name => buttons().find(el => el.closest('.db-view-tabs') && el.textContent === name);
  await act(() => toolbar('导入').click());
  assert.ok(w.document.querySelector('.db-transfer[aria-label="导入数据"]'));
  await act(() => toolbar('导出').click());
  let finish;
  w.go.main.App.ExportDatabaseData = () => new Promise(resolve => { finish = resolve; });
  await act(() => button('保存导出文件').click());
  assert.ok(toolbar('导入').disabled && toolbar('导出').disabled);
  await act(() => w.render(null));
  await act(() => finish({ path: 'items.csv', count: 12 }));
  await act(() => w.render());
  assert.match(w.document.querySelector('.db-transfer').textContent, /items.csv/);
  await act(() => toolbar('导出').click());
  assert.ok(button('从 Excel 追加'));
  await act(() => button('从 Excel 追加').click());
  for (let i = 0; i < 5 && !w.document.querySelector('.db-paste-append'); i++) await act(() => {});
  assert.ok(w.document.querySelector('.db-paste-append'), w.document.body.innerHTML);
  assert.match(w.document.querySelector('.db-paste-append').textContent, /共识别 102 行、4 列/);
  const mappings = () => [...w.document.querySelectorAll('.db-paste-mapping [role=combobox]')];
  assert.deepEqual(mappings().map(item => item.textContent), ['跳过（使用默认值）', 'note', 'code', '跳过（使用默认值）']);
  await act(() => mappings()[3].click());
  const list = w.document.querySelector('.db-paste-mapping .dropdown-options-inline');
  assert.ok(list);
  assert.doesNotMatch(list.textContent, /id|computed/);
  await act(() => mappings()[3].click());
  await act(() => button('暂存新增 101 行').click());
  assert.match(w.document.querySelector('dialog').textContent, /将暂存 101 行/);
  await act(() => w.document.querySelector('dialog .btn-ghost').click());
  assert.equal(button('统一提交'), undefined);
  assert.equal(writes.length, 0);
  await act(() => button('暂存新增 101 行').click());
  await act(() => buttons().find(item => item.closest('dialog') && item.textContent === '暂存新增').click());
  assert.match(button('SQL 预览').textContent, /已暂存 101 行/);
  await act(() => button('统一提交').click());
  assert.equal(writes.length, 1);
  assert.equal(writes[0].rows.length, 101);
  assert.equal(writes[0].rows[0].sourceRow, 2);
  assert.deepEqual(writes[0].rows[0].values.note, { null: false, value: '中文 "引号"\n制表\t符' });
  assert.equal(writes[0].rows[1].values.note.null, true);
  assert.equal(writes[0].rows[2].values.note.value, '');
  assert.equal(writes[0].rows[100].values.code.value, 'bulk-100');
  assert.deepEqual(Object.keys(writes[0].rows[0].values).sort(), ['code', 'note']);
  assert.match(w.document.querySelector('[role="alert"]').textContent, /第 102 行.*字段 "code"/);
  await act(() => button('统一提交').click());
  assert.equal(writes.length, 2);
  assert.deepEqual(writes[1].rows, writes[0].rows);
  assert.equal(button('统一提交'), undefined);

  let finishOldRead;
  w.runtime.ClipboardGetText = () => new Promise(resolve => { finishOldRead = resolve; });
  await act(() => button('从 Excel 追加').click());
  w.runtime.ClipboardGetText = async () => 'new-data';
  await act(() => button('从 Excel 追加').click());
  await act(() => finishOldRead('stale-data'));
  assert.match(w.document.querySelector('p.db-paste-preview').textContent, /new-data/);
  await act(() => w.document.querySelector('.db-paste-append .btn-ghost').click());
  assert.equal(w.document.querySelector('.db-paste-append'), null);

  previewRows = [['1','before','note','generated'], ['2','before2','note2','generated']];
  await act(() => w.document.querySelector('.db-data-toolbar button[aria-label="刷新"]').click());
  const grid = w.document.querySelector('.db-result-selection');
  const cell = (row, col) => grid.querySelector(`td[data-row="${row}"][data-column="${col}"]`);
  await act(() => cell(0,1).dispatchEvent(new w.MouseEvent('mousedown', { bubbles: true })));
  clipboard = '"中文 ""引号""\n制表\t符"\t\\N\r\n""\t末尾\r\n';
  w.runtime.ClipboardGetText = async () => clipboard;
  const shortcut = key => act(() => grid.dispatchEvent(new w.KeyboardEvent('keydown', { key, ctrlKey: true, bubbles: true })));
  await shortcut('v');
  assert.match(w.document.querySelector('dialog').textContent, /覆盖第 1–2 行，从「code」到「note」.*4 个单元格/);
  await act(() => w.document.querySelector('dialog .btn-primary').click());
  assert.equal(writes.length, 2);
  await act(() => cell(1,2).dispatchEvent(new w.MouseEvent('mousedown', { bubbles: true, shiftKey: true })));
  let copied;
  w.runtime.ClipboardSetText = async text => { copied = text; return true; };
  await shortcut('c');
  assert.equal(copied, clipboard.trimEnd().replace('\r\n', '\n'));

  clipboard = 'code\nnoreplay';
  await act(() => button('从 Excel 追加').click());
  await act(() => button('暂存新增 1 行').click());
  await act(() => w.document.querySelector('dialog .btn-primary').click());
  w.go.main.App.UpdateDatabaseCellsInTab = async (_, input) => {
    writes.push(input);
    throw Error('[DB_EDIT_COMMIT_UNKNOWN] Commit outcome uncertain');
  };
  await act(() => button('统一提交').click());
  assert.ok(button('统一提交').disabled);
  await act(() => button('统一提交').click());
  assert.equal(writes.length, 3);
  await act(() => button('移除结果未知').click());
  assert.match(button('SQL 预览').textContent, /已暂存 2 行/);
  assert.equal(button('统一提交').disabled, false);
});
