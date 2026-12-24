// Run with TERMFERRY_TAB_TEST_BINARY=/path/to/go-test-binary node --test frontend/tests/database-tabs.test.cjs.
// Build the binary with go test -c -o /path/to/go-test-binary ./internal/desktop/database from the repository root.
const test = require('node:test');
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { createInterface } = require('node:readline');
const { testDOM } = require('./test-dom.cjs');
const { buildSync } = require('esbuild');

test('shared database workspace keeps each tab isolated using live SQLite data', { timeout: 15000 }, async (t) => {
  assert.ok(process.env.TERMFERRY_TAB_TEST_BINARY, 'build and set TERMFERRY_TAB_TEST_BINARY');
  const fixture = spawn(process.env.TERMFERRY_TAB_TEST_BINARY, ['-test.run=^TestDatabaseTabsBrowserFixture$'], {
    env: { ...process.env, TERMFERRY_TAB_FIXTURE: '1' },
  });
  const pending = new Map();
  const calls = [];
  let nextId = 0;
  t.after(() => fixture.stdin.end());
  createInterface({ input: fixture.stdout }).on('line', (line) => {
    if (!line.startsWith('{')) return;
    const { id, data, error } = JSON.parse(line);
    const { resolve, reject } = pending.get(id);
    pending.delete(id);
    if (error) reject(Error(error));
    else resolve(data);
  });
  fixture.on('exit', (code) => {
    for (const { reject } of pending.values()) reject(Error('database fixture exited with code ' + code));
  });

  let hold, release;
  function call(method, ...args) {
    calls.push({ method, args });
    const response = new Promise((resolve, reject) => {
      const id = ++nextId;
      pending.set(id, { resolve, reject });
      fixture.stdin.write(JSON.stringify({ id, method, args }) + '\n');
    });
    if (method === 'RunDatabaseQuery' && args[1].sql === hold) {
      return response.then((result) => new Promise((resolve) => { release = () => resolve(result); }));
    }
    return response;
  }
  const profiles = await call('ListDatabaseProfiles', 'database-direct');
  const profile = (name) => profiles.find((entry) => entry.name === name);
  const alpha = profile('Alpha'), beta = profile('Beta');
  const { window } = testDOM('<div id="root"></div><div id="catalog"></div>', {
    url: 'https://localhost/', runScripts: 'outside-only', pretendToBeVisual: true,
  });
  t.after(() => window.close());
  const doc = window.document;
  window.localStorage.setItem('termferry.language', 'zh-CN');
  window.HTMLDialogElement.prototype.showModal = function () { this.open = true; };
  window.HTMLDialogElement.prototype.close = function () { this.open = false; };
  window.HTMLElement.prototype.scrollIntoView = () => {};
  window.Range.prototype.getClientRects = () => [];
  window.Range.prototype.getBoundingClientRect = () => new window.DOMRect();
  window.MessageChannel = class { port1 = {}; port2 = { postMessage: () => setImmediate(this.port1.onmessage) }; };
  let clipboard;
  window.runtime = { ClipboardSetText: async (text) => { clipboard = text; return true; } };
  window.go = { main: { App: new Proxy({}, { get: (_, method) => (...args) => call(method, ...args) }) } };
  const script = buildSync({
    stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
      import { createRoot } from 'react-dom/client';
      import { act } from 'react';
      import { EditorView } from '@codemirror/view';
      import { undo } from '@codemirror/commands';
      import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
      import { ContextMenuProvider } from '../src/components/ContextMenu';
      import { ToastProvider } from '../src/components/Toast';
      import Workspace from '../src/workspace/database/DatabaseWorkspace';
      const root = createRoot(document.getElementById('root'));
      const catalog = document.getElementById('catalog');
      const noop = () => {};
      window.IS_REACT_ACT_ENVIRONMENT = true;
      window.act = act;
      window.sqlView = (editor) => EditorView.findFromDOM(editor);
      window.undoSQL = undo;
      window.renderWorkspace = (databasePage, connected, profileId) => {
        catalog.dataset.profileId = profileId ?? '';
        root.render(<ToastProvider><ConfirmationProvider><ContextMenuProvider>
          <Workspace workspaceId="database-direct" serverName="Test" connected={connected} active visible
            databasePage={databasePage} pageRequest={profileId ? {profileId} : undefined}
            profileRevision={0} connectionVersions={{}} connectionServers={[]} catalogSlot={catalog}
            onSelectionChange={noop} onProfilesChanged={noop} onProfileMoved={noop}
            databaseWorkspaces={[]} onDatabaseEndpointsChange={noop} />
        </ContextMenuProvider></ConfirmationProvider></ToastProvider>);
      };
    ` },
    bundle: true, write: false, jsx: 'automatic', loader: { '.css': 'empty', '.svg': 'dataurl' },
  }).outputFiles[0].text;
  window.eval(script);
  const act = (fn) => window.act(async () => { fn(); });
  const visible = (el) => !el.closest('[hidden]');
  function find(selector, condition = () => true) {
    return [...doc.querySelectorAll(selector)].find((el) => visible(el) && condition(el));
  }
  const button = (name) => find('button, summary', (el) => el.textContent.trim() === name || el.getAttribute('aria-label') === name);
  const tab = (prefix) => find('.db-open-tab-label', (el) => el.title.startsWith(prefix));
  async function click(el) {
    assert.ok(el && !el.disabled, 'missing or disabled control');
    await act(() => el.click());
  }
  async function waitFor(findResult) {
    for (let attempt = 0; attempt < 100; attempt++) {
      const result = findResult();
      if (result) return result;
      await window.act(async () => new Promise((resolve) => setTimeout(resolve, 5)));
    }
    assert.fail('expected database UI state: ' + findResult);
  }
  async function fill(el, value) {
    assert.ok(el);
    if (el.matches('.db-sql-editor')) {
      const view = window.sqlView(el.firstElementChild);
      await act(() => view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: value } }));
      return;
    }
    await act(() => {
      Object.getOwnPropertyDescriptor(Object.getPrototypeOf(el), 'value').set.call(el, value);
      el.dispatchEvent(new window.Event('input', { bubbles: true }));
    });
  }
  const select = async (label, option) => {
    const trigger = find('[role=combobox]', (el) => el.getAttribute('aria-label') === label);
    await click(trigger);
    const list = trigger.closest('.dropdown').querySelector('.dropdown-options');
    assert.ok(list && list.previousElementSibling.contains(trigger), 'options participate in local layout');
    await click([...list.querySelectorAll('[role=option]')].find((el) => el.firstElementChild.textContent === option));
  };
  const tableGrid = () => find('.db-tab-content .db-grid-wrap');
  const editor = () => find('.db-sql-editor');
  const sqlValue = () => window.sqlView(editor().firstElementChild).state.doc.toString();
  const gridText = (value) => tableGrid()?.textContent.includes(value);
  const table = (name) => find('.db-list-object', (el) => el.textContent === name);
  const alphaTable = () => tab('Alpha / main / main.items');

  async function checkNavigation() {
    await click(button('筛选对象'));
    const search = await waitFor(() => find('.db-object-search'));
    assert.ok(find('.db-toolbar-slot .db-object-search'));
    const databaseNode = button('数据库 main');
    if (databaseNode) {
      assert.equal(databaseNode.getAttribute('aria-expanded'), 'true');
    } else {
      assert.match(find('.db-location').textContent, /\/ main$/);
    }
    assert.equal(find('[data-group="FUNCTION"] .db-routine'), undefined);
    const views = find('[data-group="VIEW"]');
    if (!views.open) await click(views.querySelector('summary'));
    assert.ok(views.open);
    await click(views.querySelector('summary'));
    assert.equal(views.open, false);
    await fill(search, 'ITEM_N');
    assert.equal(views.open, false);
    assert.equal(table('items'), undefined);
    assert.ok(table('item_names'));
    await fill(search, '');
    await click(button('筛选对象'));
    assert.equal(find('.db-object-search'), undefined);
  }
  await act(() => window.renderWorkspace(true, true, alpha.id));
  await waitFor(() => table('items'));
  await checkNavigation();
  await click(table('items'));
  await waitFor(() => gridText('Alpha1'));
  await click(button('筛选与排序'));
  await select('筛选字段', 'tag');
  await fill(find('input[aria-label="精确匹配值"]'), 'keep');
  await click(button('添加排序字段'));
  await select('排序字段', 'id');
  await select('排序方向', '降序');
  await click(button('应用筛选与排序'));
  await waitFor(() => gridText('Alpha125'));
  assert.ok(!gridText('excluded'));
  await click(button('下一页'));
  await waitFor(() => gridText('Alpha75'));
  await click(button('选择第 51 行'));
  await act(() => {
    const grid = tableGrid();
    grid.scrollTop = 253;
    grid.scrollLeft = 37;
    grid.dispatchEvent(new window.Event('scroll'));
  });

  await act(() => window.renderWorkspace(true, true, beta.id));
  await waitFor(() => table('items'));
  await click(table('items'));
  await waitFor(() => gridText('Beta1'));
  assert.equal(doc.querySelectorAll('.db-open-tab-label').length, 2);
  await act(() => window.renderWorkspace(false, true));
  await click(alphaTable());
  assert.ok(gridText('Alpha75'));
  assert.equal(tableGrid().querySelector('th[aria-sort]').getAttribute('aria-sort'), 'descending');
  assert.equal(button('选择第 51 行').getAttribute('aria-pressed'), 'true');
  assert.equal(tableGrid().scrollTop, 253);
  assert.equal(tableGrid().scrollLeft, 37);
  assert.ok(button('清除筛选'));

  await checkNavigation();
  await click(alphaTable());
  assert.ok(gridText('Alpha75'));
  await click(button("对象"));
  assert.ok(!button('导入') && !button('导出'));
  await click(alphaTable());
  assert.ok(button('导入').disabled); // SQLite table import is unsupported.
  await click(button('导出'));
  assert.ok(button('保存导出文件'));
  await click(button('导出'));
  await click(button('新建查询'));
  await fill(editor(), 'WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<1000000000) SELECT sum(x) FROM n');
  await click(button('执行查询'));
  await select('工具', '比较数据库');
  await select('工具', '备份与恢复');
  await click(button('浏览数据库'));
  await click(button('取消查询'));
  await waitFor(() => find('[role=alert]', (el) => el.textContent.includes('查询已取消')));
  const originalSQL = "SELECT /* comment FROM */ 'literal\nWHERE data' AS note FROM items WHERE id=2";
  await fill(editor(), originalSQL);
  await click(button('执行查询'));
  await waitFor(() => gridText('literal\nWHERE data'));
  await click(button('导出'));
  assert.ok(button('保存导出文件'));
  await click(button('导出'));
  await click(button('格式化全文'));
  assert.equal(sqlValue(), "SELECT /* comment FROM */ 'literal\nWHERE data' AS note\nFROM items\nWHERE id=2");
  await click(button('执行查询'));
  await waitFor(() => gridText('literal\nWHERE data'));
  await act(() => window.undoSQL(window.sqlView(editor().firstElementChild)));
  assert.equal(sqlValue(), originalSQL);
  const aliasSQL = 'SELECT i. FROM items AS i';
  await fill(editor(), aliasSQL);
  await act(() => window.sqlView(editor().firstElementChild).dispatch({ selection: { anchor: 'SELECT i.'.length } }));
  await click(button('SQL 补全'));
  const qualifiedColumn = await waitFor(() => find('.db-sql-suggestions [role=option]', (el) => el.textContent.includes('note')));
  assert.ok(qualifiedColumn.closest('.db-sql-suggestions').previousElementSibling.matches('.db-sql-editor'));
  await click(qualifiedColumn);
  assert.equal(sqlValue(), 'SELECT i.note FROM items AS i');
  const outside = 'SELECT 1 FROM items';
  const inside = 'SELECT note FROM items WHERE id=2';
  await fill(editor(), outside + ';\n' + inside);
  await act(() => window.sqlView(editor().firstElementChild).dispatch({
    selection: { anchor: outside.length + 2, head: outside.length + 2 + inside.length },
  }));
  await click(button('格式化选区'));
  assert.equal(sqlValue(), outside + ';\nSELECT note\nFROM items\nWHERE id=2');
  const longLiteral = 'payload'.repeat(200);
  const longSQL = `SELECT '${longLiteral}' FROM items WHERE id=2;\n`.repeat(200);
  await fill(editor(), longSQL);
  await click(button('格式化全文'));
  const longFormatted = `SELECT '${longLiteral}'\nFROM items\nWHERE id=2;\n`.repeat(200);
  assert.equal(sqlValue(), longFormatted);
  await click(alphaTable());
  await click(tab('Alpha / main / 查询 1'));
  assert.equal(sqlValue(), longFormatted);
  await fill(editor(), 'SELECT note FROM items WHERE id=2');
  await click(button('执行查询'));
  await waitFor(() => gridText('Alpha2'));
  const beforeSelection = `SELECT 'outside';\n`;
  const selectedSQL = `SELECT 'first;value' AS value; /* ; */ SELECT 'second' AS value`;
  await fill(editor(), beforeSelection + selectedSQL + '; SELECT missing FROM items');
  await act(() => window.sqlView(editor().firstElementChild).dispatch({
    selection: { anchor: beforeSelection.length, head: beforeSelection.length + selectedSQL.length },
  }));
  await click(button('执行查询'));
  await waitFor(() => gridText('first;value'));
  const resultButtons = () => [...doc.querySelectorAll('.db-query-results button[aria-pressed]')].filter(visible);
  assert.equal(resultButtons().length, 2);
  await click(button('复制结果'));
  assert.match(clipboard, /first;value/);
  await click(resultButtons()[1]);
  await waitFor(() => gridText('second'));
  await click(button('复制结果'));
  assert.match(clipboard, /second/);
  assert.ok(!clipboard.includes('first;value'));
  await click(resultButtons()[0]);
  assert.ok(gridText('first;value'));
  await fill(editor(), 'SELECT note FROM items WHERE id=2');
  await act(() => window.sqlView(editor().firstElementChild).dispatch({ selection: { anchor: 0 } }));
  await click(button('执行查询'));
  await waitFor(() => gridText('Alpha2'));
  await click(button('新建查询'));
  assert.equal(sqlValue(), '');
  hold = 'SELECT note FROM items WHERE id=3';
  await fill(editor(), hold);
  await click(button('执行查询'));
  await waitFor(() => release);
  const tools = find('[aria-label="工具"]');
  await click(tools);
  assert.ok(find('.db-mode-switch .dropdown-options'));
  await act(() => doc.body.dispatchEvent(new window.Event('pointerdown', { bubbles: true })));
  assert.equal(tools.getAttribute('aria-expanded'), 'false');
  const key = (key) => act(() => tools.dispatchEvent(new window.KeyboardEvent('keydown', { key, bubbles: true })));
  await key('ArrowDown');
  await key('Escape');
  assert.equal(tools.getAttribute('aria-expanded'), 'false');
  await select('工具', '比较数据库');
  const panel = find('.db-compare-panel');
  assert.ok(panel);
  await select('工具', '备份与恢复');
  await select('工具', '比较数据库');
  assert.equal(find('.db-compare-panel'), panel);
  await click(button('浏览数据库'));
  assert.equal(sqlValue(), hold);
  const closedRequest = calls.findLast(({ method }) => method === 'RunDatabaseQuery').args[2];
  await click(button('关闭 Alpha / main / 查询 2'));
  await click(button('取消'));
  assert.equal(sqlValue(), hold);
  await click(button('关闭 Alpha / main / 查询 2'));
  await click(button('保留草稿并关闭'));
  await waitFor(() => calls.some(({ method, args }) => method === 'CancelDatabaseRequest' && args[1] === closedRequest));
  await act(release);
  assert.ok(gridText('Alpha2'));
  assert.ok(!gridText('Alpha3'));
  await click(button('恢复 SQL 草稿'));
  await click(button('main / 查询 2'));
  assert.equal(sqlValue(), hold);
  assert.equal(tableGrid(), undefined);
  await click(button('关闭 Alpha / main / 查询 2'));
  await click(button('放弃草稿'));
  assert.equal(button('恢复 SQL 草稿'), undefined);

  await click(tab('Beta / main / main.items'));
  await click(button('新建查询'));
  await fill(editor(), 'SELECT note FROM items WHERE id=5');
  await click(button('执行查询'));
  await waitFor(() => gridText('Beta5'));
  await click(tab('Alpha / main / 查询 1'));
  assert.equal(sqlValue(), 'SELECT note FROM items WHERE id=2');
  assert.ok(gridText('Alpha2'));
  await click(tab('Beta / main / 查询 3'));
  assert.equal(sqlValue(), 'SELECT note FROM items WHERE id=5');
  assert.ok(gridText('Beta5'));
  await click(tab('Alpha / main / 查询 1'));

  hold = 'SELECT note FROM items WHERE id=4';
  release = undefined;
  await fill(editor(), hold);
  await click(button('执行查询'));
  await waitFor(() => release);
  const disconnectedRequest = calls.findLast(({ method }) => method === 'RunDatabaseQuery').args[2];
  await click(button('断开数据库'));
  await waitFor(() => calls.some(({ method, args }) => method === 'CancelDatabaseRequest' && args[1] === disconnectedRequest));
  assert.equal(alphaTable(), undefined);
  const betaTable = tab('Beta / main / main.items');
  await click(betaTable);
  await act(release);
  assert.ok(gridText('Beta1'));
  assert.ok(!gridText('Alpha4'));
  await click(button('Alpha · SQLite · ' + alpha.localPath));
  await waitFor(() => button('恢复 SQL 草稿'));
  await click(button('恢复 SQL 草稿'));
  await click(button('main / 查询 1'));
  assert.equal(sqlValue(), hold);
  assert.equal(tableGrid(), undefined);

  // History is backed by real SQLite query responses and scoped to the active profile.
  await click(button('SQL 历史与收藏'));
  const library = () => find('.db-sql-library');
  const libraryRecords = () => [...library().querySelectorAll('.db-sql-library-record')];
  const inRecord = (record, label) => [...record.querySelectorAll('button')].find(el => el.textContent === label);
  const matchRecord = text => libraryRecords().find(el => el.querySelector('pre').textContent === text);
  await waitFor(() => matchRecord(selectedSQL));
  const record = matchRecord(selectedSQL);
  assert.match(record.textContent, /成功.*毫秒/);
  assert.ok(libraryRecords().some(el => el.textContent.includes('已取消')));
  assert.ok(!matchRecord('SELECT note FROM items WHERE id=5'));
  const filters = library().querySelectorAll('.db-sql-library-filters input');
  await fill(filters[0], 'other');
  assert.equal(libraryRecords().length, 0);
  await fill(filters[0], 'main');
  await fill(filters[2], '2099-01-01');
  assert.equal(libraryRecords().length, 0);
  await fill(filters[2], '');
  await fill(filters[1], 'first;value');
  assert.equal(libraryRecords().length, 1);
  await fill(filters[1], '');
  for (const sql of [selectedSQL, 'SELECT note FROM items WHERE id=2']) {
    await waitFor(() => matchRecord(sql));
    await click(inRecord(matchRecord(sql), '收藏'));
    await fill(library().querySelector('form input'), 'same');
    await click(library().querySelector('button[type=submit]'));
    await waitFor(() => button('SQL 收藏')?.getAttribute('aria-pressed') === 'true' &&
      matchRecord(sql) && inRecord(matchRecord(sql), '重命名'));
    await click(button('历史'));
    await waitFor(() => matchRecord(sql));
  }
  await click(button('SQL 收藏'));
  await waitFor(() => libraryRecords().length === 2);
  assert.notEqual(libraryRecords()[0].dataset.recordId, libraryRecords()[1].dataset.recordId);
  await click(inRecord(matchRecord(selectedSQL), '重命名'));
  await fill(library().querySelector('form input'), 'renamed');
  await click(library().querySelector('button[type=submit]'));
  await waitFor(() => matchRecord(selectedSQL)?.textContent.includes('renamed'));
  await click(button('历史'));
  await click(button('清空历史'));
  await click(button('确定'));
  await waitFor(() => libraryRecords().length === 0);
  await click(button('SQL 收藏'));
  await waitFor(() => libraryRecords().length === 2);
  const callCount = calls.filter(({method}) => method === 'RunDatabaseQuery').length;
  await click(inRecord(matchRecord(selectedSQL), '重新打开'));
  assert.equal(sqlValue(), selectedSQL);
  assert.equal(tableGrid(), undefined);
  assert.equal(calls.filter(({method}) => method === 'RunDatabaseQuery').length, callCount);
  await click(tab('Beta / main / 查询 3'));
  await click(button('SQL 历史与收藏'));
  await waitFor(() => matchRecord('SELECT note FROM items WHERE id=5'));
  assert.equal(libraryRecords().length, 1);
  await click(button('关闭'));

  const schemas = profile('Schemas');
  if (schemas) {
    await act(() => window.renderWorkspace(true, true, schemas.id));
    await waitFor(() => table('items'));
    await click(table('items'));
    await waitFor(() => gridText('Main schema'));
    await click(button('对象'));
    await click(button('Schema second'));
    await waitFor(() => table('items'));
    await click(table('items'));
    await waitFor(() => gridText('Second schema'));
    const mainTab = find('.db-open-tab-label', (el) => el.title.endsWith('/ main.items') && el.title.startsWith('Schemas'));
    const secondTab = find('.db-open-tab-label', (el) => el.title.endsWith('/ second.items') && el.title.startsWith('Schemas'));
    await click(mainTab);
    assert.ok(gridText('Main schema'));
    await click(secondTab);
    assert.ok(gridText('Second schema'));
  } else {
    t.diagnostic('DuckDB driver unavailable, same-connection schema check skipped');
  }

  await act(() => window.renderWorkspace(false, true));
  await click(tab('Beta / main / 查询 3'));
  hold = 'SELECT note FROM items WHERE id=6';
  release = undefined;
  await fill(editor(), hold);
  await click(button('执行查询'));
  await waitFor(() => release);
  const workspaceRequest = calls.findLast(({ method }) => method === 'RunDatabaseQuery').args[2];
  await act(() => window.renderWorkspace(false, false));
  await waitFor(() => calls.some(({ method, args }) => method === 'CancelDatabaseRequest' && args[1] === workspaceRequest));
  await act(release);
  assert.equal(doc.querySelectorAll('.db-open-tab-label').length, 0);
  assert.equal(doc.querySelectorAll('.db-tab-content').length, 0);
});
