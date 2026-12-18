// Run with PostgreSQL tools on PATH, Playwright available to Node, and
// TERMFERRY_TAB_TEST_BINARY pointing to a binary from go test -c .
const test = require('node:test');
const assert = require('node:assert/strict');
const { spawn, execFileSync } = require('node:child_process');
const { mkdtempSync, readFileSync, rmSync } = require('node:fs');
const { once } = require('node:events');
const { createServer } = require('node:net');
const { tmpdir } = require('node:os');
const { join } = require('node:path');
const { createInterface } = require('node:readline');
const { buildSync } = require('esbuild');
const { chromium } = require('playwright');

test('SQL completion and formatting with an isolated PostgreSQL instance', { timeout: 60_000 }, async (t) => {
  const socket = createServer().listen(0, '127.0.0.1');
  await once(socket, 'listening');
  const { port } = socket.address();
  await new Promise((resolve) => socket.close(resolve));
  const dir = mkdtempSync(join(tmpdir(), 'termferry-sql-editor-'));
  const data = join(dir, 'db');
  const run = (file, args) => execFileSync(file, args, { encoding: 'utf8' });
  run('initdb', ['-D', data, '-U', 'fixture', '-A', 'trust', '--no-sync', '-E', 'UTF8']);
  run('pg_ctl', ['-D', data, '-l', join(dir, 'log'), '-o', `-h 127.0.0.1 -p ${port} -c unix_socket_directories=''`, '-w', 'start']);
  t.after(() => {
    run('pg_ctl', ['-D', data, '-m', 'immediate', '-w', 'stop']);
    rmSync(dir, { recursive: true, force: true });
  });
  const psql = (database, sql, user = 'fixture') => run('psql', [
    '-XqAt', '-v', 'ON_ERROR_STOP=1', '-h', '127.0.0.1', '-p', String(port), '-U', user, '-d', database, '-c', sql,
  ]);
  psql('postgres', 'CREATE ROLE reader LOGIN');
  psql('postgres', 'CREATE DATABASE other');
  psql('postgres', 'CREATE DATABASE restricted');
  psql('postgres', `CREATE SCHEMA sales;
    CREATE TABLE public.items (public_field text);
    CREATE TABLE sales.items (sales_field text);
    INSERT INTO public.items VALUES ('fixture');
    GRANT USAGE ON SCHEMA sales TO reader;
    GRANT SELECT ON public.items, sales.items TO reader;`);
  psql('postgres', "CREATE TABLE public.tx_items (id integer primary key, n integer); GRANT SELECT, INSERT, UPDATE, DELETE ON public.tx_items TO reader");
  psql('other', 'CREATE TABLE other_items (other_field text); GRANT SELECT ON other_items TO reader');
  psql('restricted', 'REVOKE SELECT ON pg_catalog.pg_namespace FROM PUBLIC');

  const binary = process.env.TERMFERRY_TAB_TEST_BINARY;
  assert.ok(binary);
  const fixture = spawn(binary, ['-test.run=^TestDatabaseTabsBrowserFixture$'], {
    env: { ...process.env, TERMFERRY_TAB_FIXTURE: '1', TERMFERRY_TAB_POSTGRES_PORT: String(port) },
  });
  t.after(async () => {
    fixture.stdin.end();
    if (fixture.exitCode === null) await once(fixture, 'exit');
  });
  let nextID = 0;
  const pending = new Map();
  const calls = [];
  createInterface({ input: fixture.stdout }).on('line', (line) => {
    if (!line.startsWith('{')) return;
    const { id, data, error } = JSON.parse(line);
    const { resolve, reject } = pending.get(id);
    pending.delete(id);
    if (error) reject(Error(error));
    else resolve(data);
  });
  fixture.on('exit', (code) => {
    for (const { reject } of pending.values()) reject(Error('Database fixture exited with code ' + code));
  });
  let holdColumns;
  const call = (method, ...args) => {
    calls.push({ method, args });
    const response = new Promise((resolve, reject) => {
      const id = ++nextID;
      pending.set(id, { resolve, reject });
      fixture.stdin.write(JSON.stringify({ id, method, args }) + '\n');
    });
    if (holdColumns && method === 'GetDatabaseTableStructure' && args[1].schema === 'public') {
      const hold = holdColumns;
      return response.then(async (result) => { await hold; return result; });
    }
    return response;
  };
  const profile = (await call('ListDatabaseProfiles', 'database-direct')).find((entry) => entry.name === 'Editor PostgreSQL');
  const bundle = buildSync({
    stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
      import { createRoot } from 'react-dom/client';
      import { EditorView } from '@codemirror/view';
      import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
      import { ContextMenuProvider } from '../src/components/ContextMenu';
      import { ToastProvider } from '../src/components/Toast';
      import Workspace from '../src/workspace/database/DatabaseWorkspace';
      const catalog = document.getElementById('catalog');
      catalog.dataset.profileId = window.profileID;
      const noop = () => {};
      createRoot(document.getElementById('root')).render(<ToastProvider><ConfirmationProvider><ContextMenuProvider>
        <Workspace workspaceId="database-direct" serverName="Fixture" connected active visible databasePage
          pageRequest={{profileId: window.profileID}} profileRevision={0} connectionVersions={{}}
          connectionServers={[]} catalogSlot={catalog} onSelectionChange={noop} onProfilesChanged={noop}
          onProfileMoved={noop} databaseWorkspaces={[]} onDatabaseEndpointsChange={noop} />
      </ContextMenuProvider></ConfirmationProvider></ToastProvider>);
      window.editor = () => EditorView.findFromDOM(document.querySelector('.db-tab-content:not([hidden]) .cm-editor'));
    ` },
    bundle: true, write: false, jsx: 'automatic', loader: { '.css': 'empty', '.svg': 'dataurl' },
  }).outputFiles[0].text;
  const browser = await chromium.launch({ executablePath: process.env.TERMFERRY_CHROMIUM, args: ['--no-sandbox'] });
  t.after(() => browser.close());
  const page = await browser.newPage({ viewport: { width: 1250, height: 800 } });
  page.setDefaultTimeout(4500);
  const errors = [];
  page.on('pageerror', (error) => errors.push(String(error)));
  page.on('console', (message) => { if (message.type() === 'error') errors.push(message.text()); });
  await page.exposeFunction('callDatabase', call);
  await page.route('https://fixture.test/', (route) => route.fulfill({
    contentType: 'text/html',
    body: '<main style="display:flex;height:95vh"><div id="catalog" style="flex:none;width:min(25%,200px);overflow:auto"></div><div id="root" style="flex:1;min-width:0;display:flex"></div></main>',
  }));
  await page.goto('https://fixture.test/');
  await page.evaluate((id) => {
    localStorage.setItem('termferry.language', 'zh-CN');
    window.profileID = id;
    window.runtime = { ClipboardSetText: async (text) => { window.copiedResult = text; return true; } };
    window.go = { main: { App: new Proxy({}, { get: (_, method) => (...args) => window.callDatabase(method, ...args) }) } };
  }, profile.id);
  for (const css of ['style.css', 'workspace/database/DatabaseWorkspace.css']) {
    await page.addStyleTag({ content: readFileSync(join(__dirname, '../src', css), 'utf8') });
  }
  await page.addScriptTag({ content: bundle });
  const button = (name) => page.getByRole('button', { name, exact: true });
  const editor = page.getByRole('textbox', { name: 'SQL 查询语句' });
  const suggestions = page.getByRole('listbox', { name: 'SQL 补全' });
  const edit = (text, position = text.length, anchor = position) => page.evaluate(({ text, position, anchor }) => {
    const view = window.editor();
    view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: text }, selection: { anchor, head: position } });
    view.focus();
  }, { text, position, anchor });
  const sql = () => page.evaluate(() => window.editor().state.doc.toString());
  const complete = () => editor.press('Control+Space');
  const openQuery = () => button('新建查询').click();
  const choose = async (label, value) => {
    await page.getByRole('combobox', { name: label, exact: true }).click();
    await page.getByRole('option', { name: value, exact: true }).click();
  };

  await button('连接数据库').click();
  await page.getByRole('button', { name: 'items', exact: true }).first().waitFor();
  await openQuery();
  await edit('SELECT * FROM it');
  await complete();
  await suggestions.getByRole('option', { name: /postgres.public.items/ }).waitFor();
  await suggestions.getByRole('option', { name: /postgres.sales.items/ }).waitFor();
  const editorBox = await editor.boundingBox();
  const listBox = await suggestions.boundingBox();
  const runBox = await button('执行查询').boundingBox();
  assert.ok(editorBox.y + editorBox.height <= listBox.y + 1);
  assert.ok(listBox.y + listBox.height <= runBox.y);
  const title = await page.locator('.db-open-tab-label').first().getAttribute('title');

  let release;
  holdColumns = new Promise((resolve) => { release = resolve; });
  const query = 'SELECT i. FROM items AS i';
  await edit(query, 'SELECT i.'.length);
  await complete();
  await t.waitFor(() => calls.some(({ method, args }) => method === 'GetDatabaseTableStructure' && args[1].schema === 'public'));
  await choose('Schema', 'sales');
  await openQuery();
  await edit(query, 'SELECT i.'.length);
  await complete();
  await suggestions.getByRole('option', { name: /sales_field/ }).waitFor();
  release();
  holdColumns = undefined;
  await t.waitFor(() => calls.some(({ method, args }) => method === 'CancelDatabaseRequest' && args[1] ===
    calls.find(({ method, args }) => method === 'GetDatabaseTableStructure' && args[1].schema === 'public').args[2]));
  assert.equal(await suggestions.getByRole('option', { name: /public_field/ }).count(), 0);
  await editor.press('Enter');
  assert.equal(await sql(), 'SELECT i.sales_field FROM items AS i');

  await choose('数据库', 'other');
  await openQuery();
  await edit('SELECT * FROM other_');
  await complete();
  await suggestions.getByRole('option', { name: /other_items/ }).waitFor();
  assert.equal(await suggestions.getByRole('option', { name: /sales.items/ }).count(), 0);
  await choose('数据库', 'restricted');
  await openQuery();
  // The same restricted role can execute SQL, while the real catalog query fails.
  await assert.rejects(call('ListDatabaseCatalog', 'database-direct', {
    connectionId: profile.id, database: 'restricted', schema: '', allSchemas: true,
  }, 'restricted-proof'), /permission denied/);
  await edit('SEL');
  await complete();
  await suggestions.getByRole('option', { name: 'SELECT', exact: true }).waitFor();
  await editor.press('Enter');
  await editor.press('End');
  await editor.press('Space');
  await page.keyboard.insertText('42');
  assert.equal(await sql(), 'SELECT 42');
  await button('执行查询').click();
  await page.getByRole('cell', { name: '42' }).waitFor();

  const selectedQuery = "SELECT 'first;value' AS value; /* ; */ SELECT 'second' AS value";
  const prefix = "SELECT 'outside';\n";
  await edit(prefix + selectedQuery + '; SELECT missing_column', prefix.length + selectedQuery.length, prefix.length);
  await button('执行查询').click();
  await page.getByRole('cell', { name: 'first;value' }).waitFor();
  const results = page.locator('.db-tab-content:not([hidden]) .db-query-results button[aria-pressed]');
  assert.equal(await results.count(), 2);
  await button('复制结果').click();
  assert.match(await page.evaluate(() => window.copiedResult), /first;value/);
  await results.nth(1).click();
  await page.getByRole('cell', { name: 'second' }).waitFor();
  await button('复制结果').click();
  assert.match(await page.evaluate(() => window.copiedResult), /second/);
  await edit('SELECT pg_sleep(5)');
  await button('执行查询').click();
  await button('取消查询').click();
  await page.getByRole('alert').filter({ hasText: '查询已取消' }).waitFor();
  await edit('SELECT 42');
  await button('执行计划预览').click();
  await page.locator('.db-explain-plan pre').waitFor();
  assert.match(await page.locator('.db-explain-plan pre').textContent(), /"Plan Rows"/);
  assert.equal(await page.locator('.db-explain-scans tbody td').nth(1).textContent(), 'Result');
  await button('复制结果').click();
  assert.equal(await page.evaluate(() => window.copiedResult), await page.locator('.db-explain-plan pre').textContent());

  const checkRowLimit = async () => {
    const trigger = page.getByRole('combobox', { name: '结果行数上限' });
    await trigger.click();
    const options = page.getByRole('listbox', { name: '结果行数上限' });
    const triggerBox = await trigger.boundingBox();
    const optionsBox = await options.boundingBox();
    assert.ok(optionsBox && triggerBox.y + triggerBox.height <= optionsBox.y + 1);
    const resultBox = await results.first().boundingBox();
    assert.ok(resultBox.y >= optionsBox.y + optionsBox.height - 1);
    await options.getByRole('option', { name: '25', exact: true }).click();
  };
  await checkRowLimit();
  await page.setViewportSize({ width: 535, height: 460 });
  await checkRowLimit();
  await page.setViewportSize({ width: 1250, height: 800 });

  await page.locator(`.db-open-tab-label[title="${title}"]`).click();
  assert.equal(await sql(), query);
  const original = `SELECT /* keep SELECT FROM */ 'first
second' AS "quoted alias", $tag$line 1
FROM line 2$tag$ AS literal FROM public.items WHERE public_field='fixture' -- keep WHERE`;
  await edit(original);
  await button('格式化全文').click();
  const formatted = await sql();
  assert.notEqual(formatted, original);
  assert.match(formatted, /\nFROM public\.items\nWHERE /);
  assert.equal(psql('postgres', original, 'reader'), psql('postgres', formatted, 'reader'));
  assert.ok(formatted.includes('/* keep SELECT FROM */'));
  assert.ok(formatted.endsWith('-- keep WHERE'));
  await editor.press(process.platform === 'darwin' ? 'Meta+z' : 'Control+z');
  assert.equal(await sql(), original);
  const selected = "SELECT 'inside' AS v FROM public.items WHERE true";
  await edit('SELECT 0;\n' + selected + ';\nSELECT 1 FROM public.items', 10 + selected.length, 10);
  await button('格式化选区').click();
  assert.equal(await sql(), "SELECT 0;\nSELECT 'inside' AS v\nFROM public.items\nWHERE true;\nSELECT 1 FROM public.items");

  await page.setViewportSize({ width: 535, height: 460 });
  await edit('SELECT * FROM it');
  await complete();
  const choice = suggestions.getByRole('option', { name: /postgres.public.items/ });
  await choice.click();
  assert.equal(await sql(), 'SELECT * FROM "public".items');
  const long = 'SELECT 1 FROM public.items WHERE true;\n'.repeat(8000);
  await edit(long);
  await button('格式化全文').click();
  assert.match(await sql(), /^SELECT 1\nFROM public.items\nWHERE true;/);
  await openQuery();
  assert.equal(await sql(), '');
  await page.locator(`.db-open-tab-label[title="${title}"]`).click();
  assert.ok((await sql()).length > 300_000);
  await editor.locator('.cm-line span').first().waitFor({state:'attached'});
  await openQuery();
  const txLabel = await page.locator('.db-open-tab-label').last().getAttribute('title');
  await edit('INSERT INTO public.tx_items VALUES (1, 10)');
  await button('执行查询').click();
  await page.getByRole('alert').filter({ hasText: '只读 SQL' }).waitFor();
  await button('开启可写事务').click();
  await button('执行 SQL').waitFor();
  await button('执行 SQL').click();
  await page.getByRole('status').filter({ hasText: '影响 1 行' }).waitFor();
  assert.equal(psql('postgres', 'SELECT count(*) FROM public.tx_items').trim(), '0');
  assert.ok(await page.locator('.db-tab-content:not([hidden])').getByText('目标库 · postgres').isVisible());
  for (const size of [{ width: 1250, height: 800 }, { width: 535, height: 460 }]) {
    await page.setViewportSize(size);
    const trigger = page.getByRole('combobox', { name: '结果行数上限' });
    await trigger.click();
    const options = page.getByRole('listbox', { name: '结果行数上限' });
    const triggerBox = await trigger.boundingBox(), optionsBox = await options.boundingBox();
    assert.ok(optionsBox.y >= triggerBox.y + triggerBox.height - 1);
    await options.getByRole('option', { name: '25', exact: true }).click();
    assert.ok(await button('提交').isVisible());
    assert.ok(await button('回滚').isVisible());
  }
  await page.setViewportSize({ width: 1250, height: 800 });
  await page.getByRole('combobox', { name: '数据库', exact: true }).click();
  await page.getByRole('option', { name: 'other', exact: true }).click();
  await page.getByRole('dialog').getByText(/当前库有未结束/).waitFor();
  await page.getByRole('dialog').getByRole('button', { name: '取消', exact: true }).click();
  await button('提交').click();
  await button('开启可写事务').waitFor();
  assert.equal(psql('postgres', 'SELECT n FROM public.tx_items WHERE id=1').trim(), '10');
  await button('开启可写事务').click();
  await button('执行 SQL').waitFor();
  await edit('UPDATE public.tx_items SET n=20 WHERE id=1');
  await button('执行 SQL').click();
  await page.getByRole('status').filter({ hasText: '影响 1 行' }).waitFor();
  await page.getByRole('button', { name: '关闭 ' + txLabel, exact: true }).click();
  await page.getByRole('dialog').getByText(/有未提交事务/).waitFor();
  await page.getByRole('dialog').getByRole('button', { name: '回滚并关闭', exact: true }).click();
  await page.getByRole('dialog').getByRole('button', { name: '放弃草稿', exact: true }).click();
  assert.equal(psql('postgres', 'SELECT n FROM public.tx_items WHERE id=1').trim(), '10');
  assert.deepEqual(errors, []);
});
