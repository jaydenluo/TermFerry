const test = require('node:test');
const assert = require('node:assert/strict');
const { JSDOM } = require('jsdom');
const { buildSync } = require('esbuild');

const bundle = buildSync({ stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
  import { createRoot } from 'react-dom/client';
  import { act } from 'react';
  import { DatabaseImport, DatabaseExport } from '../src/workspace/database/DatabaseTransfer';
  window.IS_REACT_ACT_ENVIRONMENT = true;
  window.act = act;
  const root = createRoot(document.querySelector('main'));
  window.render = (visible = true, database = 'db', exporting = false) => {
    const props = { workspaceId: 'w', visible, engine: 'postgres', onBusyChange: value => window.busy.push(value) };
    root.render(exporting
      ? <DatabaseExport {...props} tableName="items" sources={[{value:'rows', label:'rows', data:{rows:[['x']]}}]} />
      : <DatabaseImport {...props} target={{connectionId:'c', database, schema:'public', table:'items'}} onImported={()=>{}} />);
  };
` }, bundle: true, write: false, jsx: 'automatic', loader: { '.css': 'empty' } }).outputFiles[0].text;

function mount(t, app) {
  const { window: w } = new JSDOM('<main></main>', { url: 'https://localhost/', runScripts: 'outside-only' });
  t.after(() => w.close());
  w.localStorage.setItem('termferry.language', 'zh-CN');
  w.MessageChannel = class { port1 = {}; port2 = { postMessage: () => setImmediate(this.port1.onmessage) }; };
  w.busy = [];
  const cancelled = [];
  w.go = { main: { App: {
    PickLocalFile: async () => '/tmp/example.sql',
    CancelDatabaseRequest: async (_, request) => cancelled.push(request),
    ...app,
  } } };
  w.eval(bundle);
  const act = fn => w.act(async () => { fn(); await new Promise(resolve => setImmediate(resolve)); });
  const button = label => [...w.document.querySelectorAll('button')].find(item => item.textContent === label);
  return {
    w, act, button, cancelled,
    render: (...args) => act(() => w.render(...args)),
    click: label => act(() => button(label).click()),
  };
}

test('replacing the SQL at the same path requires a fresh approval for the new digest', async t => {
  const calls = [];
  const { w, act, render, click, button } = mount(t, {
    ImportDatabaseData: async (_, path, input, action) => {
      calls.push({ action, digest: input.reviewDigest });
      return { count: 1, digest: String(calls.length), statements: [
        { line: 1, sql: calls.length === 1 ? 'INSERT INTO items VALUES(1)' : 'DELETE FROM items' },
      ] };
    },
  });
  const review = () => w.document.querySelector('input[type=checkbox]');
  await render();
  await click('选择文件');
  await click('校验并预览');
  await act(() => review().click());
  assert.equal(button('执行 SQL 脚本').disabled, false);
  await click('校验并预览');
  assert.match(w.document.querySelector('pre').textContent, /DELETE/);
  assert.equal(review().checked, false);
  assert.equal(button('执行 SQL 脚本').disabled, true);
  await act(() => review().click());
  await click('执行 SQL 脚本');
  assert.deepEqual(calls.at(-1), { action: 'apply', digest: '2' });
});

test('hiding a tab leaves preview running, replacing its target rejects late results', async t => {
  let finish, requestId;
  const { w, act, render, click, cancelled, button } = mount(t, {
    ImportDatabaseData: (_, path, input, action, id) => new Promise(resolve => { finish = resolve; requestId = id; }),
  });
  await render();
  await click('选择文件');
  await click('校验并预览');
  await render(false);
  assert.deepEqual(cancelled, []);
  assert.equal(w.busy.at(-1), true);
  await render(true, 'other');
  assert.deepEqual(cancelled, [requestId]);
  assert.equal(w.busy.at(-1), false);
  await act(() => finish({ count: 1, digest: 'old', statements: [{ line: 1, sql: 'DELETE FROM items' }] }));
  assert.equal(button('执行 SQL 脚本'), undefined);
  assert.equal(button('校验并预览').disabled, true);
});

test('export completes while hidden and shows its result on return', async t => {
  let finish;
  const { w, act, render, click, cancelled } = mount(t, {
    ExportDatabaseData: () => new Promise(resolve => { finish = resolve; }),
  });
  await render(true, 'db', true);
  await click('保存导出文件');
  await render(false, 'db', true);
  await act(() => finish({ count: 1, path: 'out.csv' }));
  await render(true, 'db', true);
  assert.deepEqual(cancelled, []);
  assert.deepEqual(w.busy, [true, false]);
  assert.match(w.document.querySelector('[role=status]').textContent, /out.csv/);
});
