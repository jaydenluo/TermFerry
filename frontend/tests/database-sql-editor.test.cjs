const { assertAnchoredPopup } = require('./anchored-popup.cjs');
// Run with PostgreSQL tools on PATH, Playwright available to Node, and
// TERMFERRY_TAB_TEST_BINARY pointing to a binary from go test -c ./internal/desktop/database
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
const { chromium, webkit } = require('playwright');

async function postgresWorkspace(t, routines = false, views = false) {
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

  if (routines) {
    psql('postgres', 'GRANT CREATE ON SCHEMA public TO reader');
    psql('postgres', `CREATE FUNCTION lookup(x integer) RETURNS integer LANGUAGE sql IMMUTABLE STRICT AS 'SELECT x + 1';
      CREATE FUNCTION lookup(x text) RETURNS text LANGUAGE sql AS $$ SELECT COALESCE(x, 'null value') $$;
      CREATE PROCEDURE double_it(INOUT x integer) LANGUAGE sql AS 'SELECT x * 2';`, 'reader');
    if (psql('postgres', "SELECT 1 FROM pg_available_extensions WHERE name='pgcrypto'").trim()) {
      psql('postgres', 'CREATE EXTENSION pgcrypto');
    }
  }
  if (views) {
    psql('postgres', `CREATE TABLE public.view_items (id integer primary key, note text);
      INSERT INTO public.view_items VALUES (1, 'one'), (2, 'two');
      CREATE VIEW public.item_view AS SELECT id, note FROM public.view_items;
      CREATE MATERIALIZED VIEW public.item_mv AS SELECT id, note FROM public.view_items WITH DATA;
      GRANT SELECT ON public.view_items, public.item_view, public.item_mv TO reader;`);
  }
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
  let holdColumns, holdRoutine;
  const call = (method, ...args) => {
    calls.push({ method, args });
    const response = new Promise((resolve, reject) => {
      const id = ++nextID;
      pending.set(id, { resolve, reject });
      fixture.stdin.write(JSON.stringify({ id, method, args }) + '\n');
    });
    if (holdRoutine && method === 'GetDatabaseRoutine') {
      const hold = holdRoutine;
      holdRoutine = undefined;
      return response.then(async result => { await hold; return result; });
    }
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
  const browser = (routines || views) && process.env.TERMFERRY_LAYOUT === 'webkit' ? await webkit.launch() : await chromium.launch({ executablePath: process.env.TERMFERRY_CHROMIUM, args: ['--no-sandbox'] });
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
  const styles = ['style.css', 'workspace/database/DatabaseWorkspace.css'];
  if (routines) styles.push(...['DatabaseDirectory', 'DatabaseGridTools', 'DatabaseRoutines'].map(name => 'workspace/database/' + name + '.css'));
  if (views) styles.push('workspace/database/DatabaseViews.css');
  for (const css of styles) {
    await page.addStyleTag({ content: readFileSync(join(__dirname, '../src', css), 'utf8') });
  }
  await page.addScriptTag({ content: bundle });
  const button = (name) => page.getByRole('button', { name, exact: true });
  return { page, button, psql, errors, calls, call, profile, hold: promise => { holdColumns = promise; }, delayRoutine: promise => { holdRoutine = promise; } };
}

test('SQL completion and formatting with an isolated PostgreSQL instance', { timeout: 60_000 }, async (t) => {
  const { page, button, psql, errors, calls, call, profile, hold } = await postgresWorkspace(t);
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
  const chooseCatalogNode = async (name) => {
    const node = button(name);
    await node.click();
    await node.and(page.locator('[aria-expanded="true"]')).waitFor();
  };

  await button('连接数据库').click();
  await page.getByRole('button', { name: 'items', exact: true }).first().waitFor();
  await openQuery();
  await edit('SELECT * FROM it');
  const runBefore = await button('执行查询').boundingBox();
  await complete();
  await suggestions.getByRole('option', { name: /postgres.public.items/ }).waitFor();
  await suggestions.getByRole('option', { name: /postgres.sales.items/ }).waitFor();
  await assertAnchoredPopup(button('SQL 补全'), suggestions, button('执行查询'), runBefore);
  const title = await page.locator('.db-open-tab-label').first().getAttribute('title');

  let release;
  hold(new Promise((resolve) => { release = resolve; }));
  const query = 'SELECT i. FROM items AS i';
  await edit(query, 'SELECT i.'.length);
  await complete();
  await t.waitFor(() => calls.some(({ method, args }) => method === 'GetDatabaseTableStructure' && args[1].schema === 'public'));
  await chooseCatalogNode('Schema sales');
  await openQuery();
  await edit(query, 'SELECT i.'.length);
  await complete();
  await suggestions.getByRole('option', { name: /sales_field/ }).waitFor();
  release();
  hold(undefined);
  await t.waitFor(() => calls.some(({ method, args }) => method === 'CancelDatabaseRequest' && args[1] ===
    calls.find(({ method, args }) => method === 'GetDatabaseTableStructure' && args[1].schema === 'public').args[2]));
  assert.equal(await suggestions.getByRole('option', { name: /public_field/ }).count(), 0);
  await editor.press('Enter');
  assert.equal(await sql(), 'SELECT i.sales_field FROM items AS i');

  await chooseCatalogNode('数据库 other');
  await openQuery();
  await edit('SELECT * FROM other_');
  await complete();
  await suggestions.getByRole('option', { name: /other_items/ }).waitFor();
  assert.equal(await suggestions.getByRole('option', { name: /sales.items/ }).count(), 0);
  await chooseCatalogNode('数据库 restricted');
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
    await trigger.scrollIntoViewIfNeeded();
    const before = await results.first().boundingBox();
    await trigger.click();
    const options = page.getByRole('listbox', { name: '结果行数上限' });
    await assertAnchoredPopup(trigger, options, results.first(), before);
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
    await assertAnchoredPopup(trigger, options);
    await options.getByRole('option', { name: '25', exact: true }).click();
    assert.ok(await button('提交').isVisible());
    assert.ok(await button('回滚').isVisible());
  }
  await page.setViewportSize({ width: 1250, height: 800 });
  await button('数据库 other').click();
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

test('PostgreSQL routine browser targets a single overload through the desktop bindings', { timeout: 60_000 }, async t => {
  const { page, button, psql, errors, calls, delayRoutine } = await postgresWorkspace(t, true);
  const panel = page.locator('.db-routines');
  const table = panel.locator('tbody');
  const info = panel.locator('.db-routine-info');
  const dialog = page.locator('.db-routine-dialog');
  const action = name => dialog.getByRole('button', { name, exact: true });
  const tree = page.locator('details[data-group=FUNCTION]');
  const row = name => table.getByRole('button', { name, exact: true });
  const query = sql => psql('postgres', sql).trim();
  await button('连接数据库').click();
  await tree.locator('summary').click();
  await info.locator('dd').first().waitFor();
  if (await row('armor(bytea)').count()) {
    await row('armor(bytea)').click();
    await info.getByText('pgcrypto', { exact: true }).waitFor();
    if (process.env.TERMFERRY_ROUTINE_SCREENSHOT) await page.screenshot({ path: process.env.TERMFERRY_ROUTINE_SCREENSHOT + 'armor.png' });
    assert.ok(await button('删除函数').isDisabled());
    assert.ok(await button('编辑定义').isDisabled());
    assert.equal(await table.locator('button').filter({ hasText: 'armor(' }).filter({ hasNotText: 'dearmor(' }).count(), 2);
  }
  const textLookup = tree.getByRole('button', { name: 'lookup(x text)', exact: true });
  await textLookup.click({ button: 'right' });
  await page.getByRole('menuitem', { name: '复制签名', exact: true }).click();
  assert.equal(await page.evaluate(() => window.copiedResult), 'lookup(x text)');
  await textLookup.click({ button: 'right' });
  await page.getByRole('menuitem', { name: '查看详情', exact: true }).click();
  await info.getByText(/SELECT COALESCE/).waitFor();
  assert.equal(await tree.locator('.db-routine[aria-pressed=true] span[title]').getAttribute('title'), 'lookup(x text)');
  const before = calls.length;
  let release;
  delayRoutine(new Promise(resolve => { release = resolve; }));
  await tree.getByRole('button', { name: 'lookup(x integer)' }).click();
  await t.waitFor(() => calls.slice(before).some(c => c.method === 'GetDatabaseRoutine' && c.args[1].rawName === 'lookup'));
  await row('lookup(x text)').click();
  await info.getByText(/SELECT COALESCE/).waitFor();
  release();
  await button('DDL').click();
  await button('复制 DDL').click();
  assert.match(await page.evaluate(() => window.copiedResult), /lookup\(x text\)/);
  await button('属性').click();
  await panel.getByRole('searchbox').fill('reader');
  assert.equal(await table.locator('tr').count(), 2);
  await panel.getByRole('searchbox').fill('');
  await panel.getByRole('columnheader', { name: '名称' }).getByRole('button').click();
  assert.equal(await panel.locator('th').first().getAttribute('aria-sort'), 'descending');
  for (const width of [1250, 715]) {
    await page.setViewportSize({ width, height: 720 });
    const [grid, right] = await Promise.all([panel.locator('.db-routine-table').boundingBox(), info.boundingBox()]);
    assert.ok(width === 1250 ? grid.x + grid.width <= right.x + 1 : grid.y + grid.height <= right.y + 1);
    assert.ok(grid.width > 200 && grid.height > 100 && right.height > 100);
    if (process.env.TERMFERRY_ROUTINE_SCREENSHOT) await page.screenshot({ path: process.env.TERMFERRY_ROUTINE_SCREENSHOT + width + '.png' });
  }
  await page.setViewportSize({ width: 1250, height: 800 });
  await button('运行').click();
  const arg = dialog.getByRole('textbox');
  await arg.fill("O'Brien");
  await action('运行').click();
  await dialog.getByRole('cell', { name: "O'Brien" }).waitFor();
  await dialog.getByRole('checkbox').check();
  await action('运行').click();
  await dialog.getByRole('cell', { name: 'null value' }).waitFor();
  await action('关闭').click();
  await row('lookup(x integer)').click();
  await button('编辑定义').click();
  const code = dialog.locator('.cm-content');
  await code.click();
  await page.keyboard.press('ControlOrMeta+a');
  await page.keyboard.insertText('CREATE OR REPLACE FUNCTION public.lookup(x integer) RETURNS integer LANGUAGE sql AS $$ SELECT x + 2; $$;');
  await action('保存定义').click();
  await dialog.waitFor({ state: 'hidden' });
  assert.equal(query('SELECT lookup(40)'), '42');
  await button('删除函数').click();
  assert.match(await dialog.locator('pre').innerText(), /lookup"\(x integer\) RESTRICT/);
  await action('确认删除').click();
  await row('lookup(x integer)').waitFor({ state: 'detached' });
  assert.equal(query("SELECT lookup('still here'::text)"), 'still here');
  await button('新建函数').click();
  await dialog.getByLabel('名称').fill('triple');
  await dialog.getByLabel('返回类型').fill('integer');
  await action('新增参数').click();
  for (const [width, height] of [[1250, 800], [405, 470], [560, 320]]) {
    await page.setViewportSize({width, height});
    const mode = dialog.getByRole('combobox', {name: '参数模式'});
    const popup = dialog.getByRole('listbox', {name: '参数模式'});
    await mode.scrollIntoViewIfNeeded();
    const before = await action('新增参数').boundingBox();
    await mode.click();
    await popup.waitFor();
    await assertAnchoredPopup(mode, popup, action('新增参数'), before);
    await popup.getByRole('option', {name: 'IN', exact: true}).click();
  }
  await page.setViewportSize({width:1250, height:800});
  await dialog.getByLabel('参数名').fill('n');
  await dialog.getByLabel('参数类型').fill('integer');
  await action('编辑定义').click();
  assert.match(await code.innerText(), /"triple"\("n" integer\)/);
  await code.click();
  await page.keyboard.press('ControlOrMeta+a');
  await page.keyboard.insertText('CREATE FUNCTION "public"."triple"("n" integer) RETURNS integer LANGUAGE sql AS $$ SELECT n * 3 $$;');
  await action('保存定义').click();
  await row('triple(n integer)').waitFor();
  assert.equal(query('SELECT triple(14)'), '42');
  await tree.locator('.db-routine[aria-pressed=true]').filter({hasText:'triple'}).waitFor();
  await page.locator('details[data-group=PROCEDURE] summary').click();
  await info.getByText(/SELECT x \* 2/).waitFor();
  await button('运行').click();
  await arg.fill('21');
  await action('运行').click();
  await dialog.getByRole('cell', { name: '42' }).waitFor();
  await action('关闭').click();
  await page.locator('details[data-group=TABLE] summary').click();
  await page.locator('.db-routines').waitFor({ state: 'hidden' });
  await page.locator('.db-grid-output .db-list-object').filter({ hasText: 'items' }).first().waitFor();
  await button('对象').click();
  await panel.waitFor({ state: 'hidden' });
  assert.deepEqual(errors, []);
});

test('PostgreSQL object list opens distinct tables and restores the original data without reloading', { timeout: 60_000 }, async t => {
  const { page, button, calls, errors, psql } = await postgresWorkspace(t, false, true);
  psql('postgres', "INSERT INTO sales.items VALUES ('sales row')");
  const tabs = page.locator('.db-open-tab-label');
  const objects = page.locator('.db-objects-tab');
  const listItem = name => page.locator('.db-grid-output .db-list-object').filter({ hasText: name });
  const cell = name => page.getByRole('cell', { name, exact: true }).waitFor();
  await button('连接数据库').click();
  await listItem(/^items$/).dblclick();
  await cell('fixture');
  await objects.click();
  assert.equal(await listItem(/^items$/).getAttribute('aria-current'), 'true');
  await page.locator('.db-grid-output').getByRole('row').filter({ hasText: 'view_items' }).getByRole('cell').nth(1).dblclick();
  await cell('two');
  await button('Schema sales').click();
  await listItem(/^items$/).press('Enter');
  await cell('sales row');
  assert.equal(await tabs.count(), 3);
  const first = page.locator('.db-open-tab-label[title$="public.items"]');
  await first.click();
  await cell('fixture');
  await objects.click();
  await listItem(/^items$/).dblclick();
  await cell('fixture');
  assert.equal(await tabs.count(), 3);
  assert.deepEqual(calls.filter(c => c.method === 'PreviewDatabaseTable').map(c => [c.args[1].schema, c.args[1].table]),
    [['public','items'], ['public','view_items'], ['sales','items']]);
  assert.deepEqual(errors, []);
});

test('PostgreSQL view browser opens ordinary and materialized views as read-only data', { timeout: 60_000 }, async t => {
  const { page, button, errors } = await postgresWorkspace(t, false, true);
  const panel = page.locator('.db-views');
  await button('连接数据库').click();
  const viewGroup = page.locator('details[data-group=VIEW]');
  await viewGroup.locator('summary').click();
  await panel.waitFor();
  await panel.getByRole('button', { name: 'item_view', exact: true }).waitFor();
  await panel.getByRole('button', { name: 'DDL', exact: true }).click();
  await panel.locator('pre').getByText(/CREATE VIEW/).waitFor();
  await panel.getByRole('button', { name: '打开数据', exact: true }).click();
  await page.getByRole('cell', { name: 'one', exact: true }).waitFor();
  assert.equal(await page.getByRole('button', { name: '导入', exact: true }).count(), 0);

  await button('对象').click();
  const materializedGroup = page.locator('details[data-group="MATERIALIZED VIEW"]');
  await materializedGroup.locator('summary').click();
  await panel.waitFor();
  await materializedGroup.locator('.db-object').filter({ hasText: 'item_mv' }).click({ button: 'right' });
  await page.getByRole('menuitem', { name: '查看详情', exact: true }).click();
  await panel.getByRole('button', { name: 'item_mv', exact: true }).waitFor();
  await panel.getByText('已填充', { exact: true }).waitFor();
  await panel.getByRole('button', { name: '打开数据', exact: true }).click();
  await page.getByRole('cell', { name: 'two', exact: true }).waitFor();
  assert.deepEqual(errors, []);
});
