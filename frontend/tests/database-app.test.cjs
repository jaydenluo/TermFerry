const { assertAnchoredPopup } = require('./anchored-popup.cjs');
const test = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { chromium, webkit } = require('playwright');

async function launchApp(t) {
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
  const initialize = () => {
    localStorage.setItem('termferry.language','zh-CN');
    const servers = ['East','West'].map(id=>({id,alias:id,user:'admin',host:'localhost',port:22,connection:{},keys:[]}));
    const profiles = servers.map(({id})=>({id,serverId:id,name:id+' DB',database:'shop',engine:id==='East'?'postgres':'mysql',host:'localhost',port:3306,transport:'tcp',username:'sales',hasPassword:true,environment:'test'}));
    window.calls = [];
    window.runtime = new Proxy({EventsOnMultiple:()=>()=>{}, ClipboardSetText: async text => { window.copiedDatabaseName = text; return true; }}, {get:(obj,key)=>obj[key]||(()=>{})});
    const app = {
      ListServers:()=>servers, GetAppInfo:()=>({version:'test'}), GetSchedule:()=>({}), GetTeamConnection:()=>({endpoint:""}),
      ListSavedDatabaseProfiles:()=>profiles, ListDatabaseProfiles:()=>profiles,
      TestDatabaseConnection:() => {
        if (window.testFailure) throw window.testFailure;
        return {version:'8.0',database:'shop'};
      },
      OpenDatabaseTunnel:server=>({workspaceId:'ssh-'+server}),
      OpenDatabaseConnection:async(workspace)=>{
        if (workspace==='ssh-East' && window.deferDatabaseConnection) {
          window.deferDatabaseConnection=false;
          await new Promise((resolve,reject)=> {window.finishDatabaseConnection=resolve; window.failDatabaseConnection=reject;});
        }
        return {version:'8.0',database:'shop'};
      },
      ListDatabaseCatalog:(workspace,input)=>{
        const database=input.database||'shop';
        const pg=workspace==='ssh-East';
        const schema=pg?(input.schema||'public'):database;
        return {database,schema,databases:['shop', ...Array.from({length:12}, (_, i) => 'db_' + i)],
          schemas:pg?['public','analytics']:[],tables:[{name:'orders',kind:'TABLE',schema},{name:'payments',kind:'TABLE',schema},
            ...(pg?[{name:'report',kind:'MATERIALIZED VIEW',schema}]:[])]};
      },
      GetDatabaseTableStructure:()=>({columns:[],indexes:[],constraints:[]}),
      PreviewDatabaseTable:(id,input)=>({columns:[{name:'id',type:'int'},{name:'source',type:'text'}],rows:[['1',id+'/'+input.table]]}),
    };
    window.go={main:{App:new Proxy(app,{get:(obj,key)=>async(...args)=>{
      window.calls.push([key,args[0],args[1]]);
      return obj[key] ? obj[key](...args) : [];
    }})}};
  };
  async function loadApp() {
    await page.goto('http://localhost/');
    await page.evaluate(initialize);
    await page.addStyleTag({content:files.find(f=>f.path.endsWith('.css')).text});
    await page.addScriptTag({content:files.find(f=>f.path.endsWith('.js')).text});
  }
  await loadApp();
  const nav = name => page.locator('.sidebar-link').filter({hasText:name}).click();
  return { page, nav, errors, loadApp };
}

test('connection test shows the server diagnostic and clears stale feedback when editing the password', async t => {
  const { page, nav, errors } = await launchApp(t);
  await nav('数据库');
  await page.locator('.db-start').getByRole('button', {name:'新建连接'}).click();
  const dialog = page.locator('.db-profile-dialog');
  await dialog.getByRole('textbox', {name:'连接名称'}).fill('fixture');
  await dialog.getByRole('textbox', {name:'数据库用户名'}).fill('fixture');
  const password = dialog.getByLabel('数据库密码', {exact:true});
  await password.fill('fixture-password');
  const failure = '已收到 MySQL 响应（错误 1044），账号无权访问指定数据库。';
  await page.evaluate(message => { window.testFailure = message; }, failure);
  await page.setViewportSize({width:520,height:510});
  const submit = dialog.getByRole('button', {name:'测试连接'});
  await submit.click();
  const alert = dialog.getByRole('alert');
  await alert.waitFor();
  assert.equal(await alert.textContent(), failure);
  await page.waitForFunction(() => {
    const body = document.querySelector('.db-profile-form .modal-body');
    return body.querySelector('[role=alert]').getBoundingClientRect().bottom <= body.getBoundingClientRect().bottom + 1;
  });
  await password.fill('replacement');
  await alert.waitFor({state:'hidden'});
  await page.evaluate(() => { window.testFailure = ''; });
  await submit.click();
  await dialog.getByText(/连接测试通过/).waitFor();
  assert.deepEqual(await page.evaluate(() => window.calls.filter(([name]) => name === 'TestDatabaseConnection')
    .map(([, , input]) => input.password)), ['fixture-password', 'replacement']);
  assert.deepEqual(errors, []);
});

test('sidebar switches between independent dialog drafts and Escape closes only the visible one', async t => {
  const { page, nav, errors } = await launchApp(t);
  await nav('数据库');
  await page.locator('.db-start').getByRole('button', {name:'新建连接'}).click();
  const db = page.locator('.db-profile-dialog');
  const name = db.getByRole('textbox', {name:'连接名称'});
  const password = db.getByLabel('数据库密码', {exact:true});
  await db.locator('.db-transport-option').filter({hasText:'Docker'}).click();
  const container = db.getByRole('textbox', {name:'容器名称'});
  await container.fill('draft-mysql');
  await name.fill('draft-db');
  await password.fill('fixture-only');

  await nav('服务器');
  await db.waitFor({state:'hidden'});
  await page.locator('.server-page-actions').getByRole('button', {name:'添加服务器'}).click();
  const server = page.locator('.server-dialog');
  const alias = server.getByPlaceholder('web-01');
  await alias.fill('draft-server');

  await nav('密钥');
  await server.waitFor({state:'hidden'});
  await page.getByRole('button', {name:'新建密钥'}).click();
  const keyName = page.getByPlaceholder('ops-2026');
  await keyName.fill('draft-key');

  await nav('文件同步');
  await page.getByRole('button', {name:'新建任务'}).click();
  const syncName = page.locator('.sync-task-dialog').getByLabel('任务名称');
  await syncName.fill('draft-sync');
  await nav('设置');
  await syncName.waitFor({state:'hidden'});
  await page.getByRole('button', {name:'配置 API Key'}).click();
  const modelUrl = page.locator('.ai-model-editor input[type=url]');
  await modelUrl.fill('https://draft.invalid/v1');
  await nav('远程工作台');
  await modelUrl.waitFor({state:'hidden'});
  await nav('数据库');
  assert.equal(await container.inputValue(), 'draft-mysql');
  assert.equal(await name.inputValue(), 'draft-db');
  assert.equal(await password.inputValue(), 'fixture-only');
  await page.setViewportSize({width:420,height:480});
  await nav('服务器');
  await alias.waitFor();
  await page.locator('.sidebar-brand-toggle').click();
  await nav('数据库');
  await password.fill('updated');
  await page.locator('.sidebar-brand-toggle').click();
  await page.setViewportSize({width:1240,height:760});
  await password.focus();
  await page.keyboard.press('Escape');
  await db.waitFor({state:'hidden'});

  for (const [menu, field, value] of [
    ['服务器', alias, 'draft-server'], ['密钥', keyName, 'draft-key'], ['文件同步', syncName, 'draft-sync'],
    ['设置', modelUrl, 'https://draft.invalid/v1'],
  ]) {
    await nav(menu);
    await field.waitFor();
    assert.equal(await field.inputValue(), value);
    await field.press('Escape');
    await field.waitFor({state:'hidden'});
  }
  await nav('数据库');
  assert.equal(await db.isVisible(), false);
  assert.deepEqual(errors, []);
});

test('database navigation owns SSH independently and preserves tabs across servers', async t => {
  const { page, nav, errors, loadApp } = await launchApp(t);
  try {
    await nav('数据库');
    const start = page.locator('.db-start');
    await start.getByRole('button', {name:'新建连接'}).click();
    const dialog = page.locator('.db-profile-dialog');
    await dialog.locator('input:focus').waitFor();
    assert.equal(await dialog.locator('[name=database-transport]:checked').inputValue(), 'direct');
    const typeControl = dialog.getByRole('combobox', {name:'数据库类型'});
    const engineOptions = dialog.getByRole('listbox', {name:'数据库类型'});
    const connectionName = dialog.getByRole('textbox', {name:'连接名称'});
    assert.equal(await dialog.locator('.db-transport-option svg').count(), 4);
    for (const [width, height, columns] of [[1240,760,5], [420,480,3]]) {
      await page.setViewportSize({width,height});
      const methods = await dialog.locator('.db-transport-option').evaluateAll(options => options.map(option => {
        const { top, right, left } = option.getBoundingClientRect();
        return { top, right, left };
      }));
      assert.equal(methods.length, 4);
      assert.ok(methods.every((option, index) => option.top === methods[0].top &&
        (index === 0 || option.left >= methods[index - 1].right)));
      const fields = dialog.locator('.db-form-grid > .field:visible').filter({has:dialog.locator('.field-label')});
      const alignment = await fields.evaluateAll(rows => rows.map(row => {
        const label = row.querySelector('.field-label').getBoundingClientRect();
        const control = row.querySelector('.dropdown-control, .pw-field, input:not([type=radio]), .db-transport-options').getBoundingClientRect();
        return { label: label.right, input: control.left, aligned: label.top < control.bottom && label.bottom > control.top };
      }));
      assert.ok(alignment.every(row => row.label <= row.input && row.aligned));
      assert.ok(alignment.every(row => Math.abs(row.input - alignment[0].input) < 1));
      const before = await connectionName.boundingBox();
      const triggerWidth = (await typeControl.boundingBox()).width;
      assert.ok(triggerWidth <= 174 && triggerWidth < before.width);
      await typeControl.click();
      await engineOptions.waitFor();
      assert.equal(await engineOptions.evaluate(element => getComputedStyle(element).gridTemplateColumns.split(' ').length), columns);
      assert.equal(await engineOptions.getByRole('option').count(), 10);
      assert.equal(await engineOptions.locator('.db-engine-icon').count(), 10);
      assert.deepEqual(await connectionName.boundingBox(), before);
      await assertAnchoredPopup(typeControl, engineOptions);
      assert.ok((await engineOptions.boundingBox()).width > triggerWidth);
      if (process.env.TERMFERRY_ENGINE_SCREENSHOT) await page.screenshot({path:process.env.TERMFERRY_ENGINE_SCREENSHOT + '-' + width + '.png'});
      await engineOptions.getByRole('option', {name:'PostgreSQL'}).click();
      await engineOptions.waitFor({state:'hidden'});
      assert.equal(await typeControl.locator('.db-engine-icon').getAttribute('data-engine'), 'postgres');
      assert.equal(await connectionName.locator('..').locator('.db-engine-icon').count(), 0);
      const help = dialog.getByRole('button', {name:'比较连接方式'});
      await help.scrollIntoViewIfNeeded();
      const transport = dialog.getByRole('radiogroup', {name:'连接方式'});
      const transportBefore = await transport.boundingBox();
      await help.click();
      const helpPopup = dialog.getByRole('region', {name:'比较连接方式'});
      await assertAnchoredPopup(help, helpPopup, transport, transportBefore);
      await page.keyboard.press('Escape');
      await helpPopup.waitFor({state:'hidden'});
    }
    const environments = dialog.getByRole('group', {name:'连接环境'});
    const production = environments.getByRole('button', {name:'生产',exact:true});
    await production.click();
    assert.equal(await production.getAttribute('aria-pressed'), 'true');
    assert.equal(await environments.locator('[aria-pressed=true]').count(), 1);
    assert.equal(await dialog.getByRole('checkbox', {name:'写入前确认'}).count(), 0);
    await page.setViewportSize({width:1240,height:760});
    await typeControl.click();
    await page.keyboard.press('Escape');
    await engineOptions.waitFor({state:'hidden'});
    await page.keyboard.press('Escape');
    await dialog.waitFor({state:'hidden'});
    const discoverFromStart = start.getByRole('button', {name:'从服务器发现'});
    const startBefore = await start.boundingBox();
    await discoverFromStart.click();
    const startPopup = page.locator('.db-discovery-list');
    await startPopup.getByText('East').waitFor();
    await assertAnchoredPopup(discoverFromStart, startPopup, start, startBefore);
    await page.keyboard.press('Escape');
    await startPopup.waitFor({state:'hidden'});
    const connectionSearch = page.getByLabel('搜索数据库连接');
    await connectionSearch.fill('no-such-server');
    await page.locator('.db-clear-search').click();
    assert.equal(await connectionSearch.inputValue(), '');
    const objects = page.locator('.db-tab-row .db-objects-tab');
    const tabs = page.locator('.db-global-tabs .db-open-tab-label');
    const activeTab = tabs.and(page.locator('[aria-pressed=true]'));
    const view = name => page.locator('.db-view-tabs:visible').getByRole('button', {name,exact:true});
    const openFromList = async name => {
      await page.locator('.db-list-object:visible').filter({hasText:name}).dblclick();
      await page.getByRole('cell', {name:'ssh-East/'+name,exact:true}).waitFor();
      assert.match(await activeTab.innerText(), new RegExp(name));
      assert.equal(await view('数据').getAttribute('aria-pressed'), 'true');
    };
    for(const name of ['East','West']){
      if (name==='East') await page.evaluate(()=>window.deferDatabaseConnection=true);
      await page.locator('.db-directory-entry').filter({hasText:name}).dblclick();
      if (name==='East') {
        const state = page.locator('.db-connection-state:visible');
        const loading = state.getByRole('status');
        await loading.waitFor();
        const [area, indicator] = await Promise.all([state.boundingBox(), loading.boundingBox()]);
        assert.ok(Math.abs(area.x+area.width/2-indicator.x-indicator.width/2)<2);
        assert.ok(Math.abs(area.y+area.height/2-indicator.y-indicator.height/2)<2);
        await loading.locator('.workspace-connecting-icon').waitFor();
        assert.equal(await state.getByRole('button',{name:'连接数据库'}).count(),0);
        await page.waitForFunction(()=>typeof window.failDatabaseConnection==='function');
        await page.evaluate(()=>window.failDatabaseConnection(new Error('fixture connection failure')));
        const connect = state.getByRole('button',{name:'连接数据库'});
        await connect.waitFor();
        assert.equal(await state.locator('.pw-field').count(),0);
        assert.equal(await state.getByText('密码已保存在本机').count(),0);
        assert.equal(await state.getByRole('button',{name:'输入其他密码'}).count(),0);
        assert.match(await state.getByRole('alert').textContent(),/fixture connection failure/);
        await connect.click();
        await objects.waitFor();
        assert.equal(await objects.getAttribute('aria-pressed'), 'true');
        await openFromList('orders');
        await view('结构').click();
        await objects.click();
        assert.equal(await tabs.count(), 1);
        await openFromList('payments');
        assert.equal(await tabs.count(), 2);
        await tabs.filter({hasText:'orders'}).click();
        assert.equal(await view('结构').getAttribute('aria-pressed'), 'true');
        await objects.click();
        assert.equal(await activeTab.count(), 0);
        await openFromList('orders');
        assert.equal(await tabs.count(), 2);
        await tabs.filter({hasText:'payments'}).click();
        await page.locator('.db-open-tab:has([aria-pressed=true]) .db-open-tab-close').click();
        await page.getByRole('cell', {name:'ssh-East/orders',exact:true}).waitFor();
        assert.equal(await tabs.count(), 1);
        await view('结构').click();
      }
      const tables = page.locator('.db-directory-catalog:visible details[data-group="TABLE"]');
      if (!await tables.evaluate(element => element.open)) await tables.locator('summary').click();
      await page.getByRole('button', {name:'表 orders',exact:true}).dblclick();
      await page.getByRole('cell', {name:'ssh-'+name+'/orders',exact:true}).waitFor();
      assert.equal(await objects.count(), 1);
      assert.equal(await tabs.count(), name==='East' ? 1 : 2);
      assert.match(await activeTab.getAttribute('title'), new RegExp(name+' DB.*orders'));
    }
    await nav('工作台');
    assert.equal(await page.locator('.ws-server-tab').count(),0);
    await nav('数据库');
    await page.locator('.db-global-tabs .db-open-tab-label').first().click();
    await page.locator('.db-grid:visible').filter({hasText:'ssh-East'}).first().waitFor();
    assert.deepEqual(await tabs.locator('.db-tab-name').allTextContents(), ['orders', 'orders']);
    assert.match(await tabs.first().innerText(), /East DB/);
    assert.match(await tabs.last().innerText(), /West DB/);
    await page.setViewportSize({width:760,height:620});
    const scroll = page.locator('.db-global-tabs .db-tab-scroll');
    assert.ok(await scroll.evaluate(el => el.scrollWidth > el.clientWidth));
    const objectsBefore = await objects.boundingBox();
    for (const host of ['West', 'East']) {
      await page.keyboard.press('Control+Tab');
      await page.getByRole('cell', {name:'ssh-'+host+'/orders',exact:true}).waitFor();
      const bar = await scroll.boundingBox();
      const current = await page.locator('.db-open-tab:has([aria-pressed=true])').boundingBox();
      assert.ok(current.x >= bar.x - 1 && current.x + current.width <= bar.x + bar.width + 1);
      assert.equal((await objects.boundingBox()).x, objectsBefore.x);
    }
    await page.setViewportSize({width:1240,height:760});
    await page.mouse.move(0, 0);
    for (const theme of ['light', 'dark']) {
      const styles = await page.evaluate(theme => {
        document.documentElement.dataset.theme = theme;
        const style = selector => getComputedStyle(document.querySelector(selector));
        const accent = style('.db-open-tab-label[aria-pressed=true]').color;
        const buttons = ['.db-directory-mode', '.db-catalog-views', '.db-view-tabs']
          .map(group => style(group + ' button[aria-pressed=true]'));
        const connection = '.db-saved-connection[aria-pressed=true]';
        const object = style('.db-object[aria-pressed=true]');
        return {
          labelsUseAccent: [...buttons, style(connection + ' .db-directory-entry-title'), object]
            .every(button => button.color === accent),
          backgroundsAreTransparent: [...buttons, object, style(connection), style('.db-open-tab:has([aria-pressed=true])')]
            .every(item => item.backgroundColor === 'rgba(0, 0, 0, 0)'),
          tabsHaveNoTopBorder: [...document.querySelectorAll('.db-open-tab')]
            .every(tab => getComputedStyle(tab).borderTopWidth === '0px'),
        };
      }, theme);
      assert.deepEqual(styles, {labelsUseAccent: true, backgroundsAreTransparent: true, tabsHaveNoTopBorder: true}, theme);
    }
    if(process.env.TERMFERRY_SCREENSHOT) await page.screenshot({path:process.env.TERMFERRY_SCREENSHOT});
    const catalog = page.locator('.db-directory-catalog');
    await page.getByRole('button', {name:'收起连接 East DB'}).click();
    await catalog.waitFor({state:'hidden'});
    await page.getByRole('button', {name:'展开连接 East DB'}).click();
    await catalog.waitFor({state:'visible'});

    const openTables = async () => {
      const group = catalog.locator('details[data-group="TABLE"]');
      if (!(await group.evaluate(element => element.open))) await group.locator('summary').click();
    };
    const toolbar = page.locator('.db-toolbar-slot:visible');
    const searchToggle = toolbar.getByRole('button', {name:'筛选对象',exact:true});
    const objectFilter = toolbar.getByRole('textbox', {name:'筛选对象'});
    assert.equal(await catalog.getByRole('button', {name:'筛选对象',exact:true}).count(), 0);
    await objectFilter.waitFor({state:'hidden'});
    await searchToggle.click();
    await toolbar.locator('.db-object-search:focus').waitFor();
    const objectGrid = page.locator('.db-explorer-main:visible > .db-grid-output');
    await objectFilter.fill('PAY');
    await objectGrid.getByRole('button', {name:'payments',exact:true}).waitFor();
    assert.equal(await objectGrid.getByRole('button', {name:'orders',exact:true}).count(), 0);
    await objectFilter.press('ArrowDown');
    await objectGrid.locator('.db-list-object:focus').waitFor();
    await page.keyboard.press('ArrowUp');
    await toolbar.locator('.db-object-search:focus').waitFor();
    await objectFilter.fill('no-matches');
    await objectGrid.getByText('没有匹配的对象。').waitFor();
    assert.equal(await catalog.locator('details[data-group="TABLE"]').evaluate(element => element.open), false);
    await openTables();
    await catalog.getByRole('button', {name:'表 orders',exact:true}).waitFor();
    await objectFilter.press('Escape');
    await objectFilter.waitFor({state:'hidden'});
    assert.equal(await searchToggle.evaluate(el => el === document.activeElement), true);
    assert.equal(await catalog.locator('details[data-group="TABLE"]').evaluate(element => element.open), true);
    assert.deepEqual(await objectGrid.locator('.db-list-object').allTextContents(), ['orders', 'payments', 'report']);
    const menuItem = name => page.getByRole('menuitem', {name,exact:true});
    const orderNode = catalog.getByRole('button', {name:'表 orders',exact:true});
    await orderNode.click({button:'right'});
    await menuItem('复制限定名称').click();
    assert.equal(await page.evaluate(() => window.copiedDatabaseName), '"public"."orders"');
    await orderNode.click({button:'right'});
    await menuItem('查看结构').click();
    assert.equal(await view('结构').getAttribute('aria-pressed'), 'true');
    await orderNode.click({button:'right'});
    await menuItem('打开数据').click();
    assert.equal(await view('数据').getAttribute('aria-pressed'), 'true');
    assert.equal(await tabs.count(), 2);
    const shopNode = catalog.getByRole('button', {name:'数据库 shop',exact:true});
    await shopNode.click({button:'right'});
    await menuItem('复制名称').click();
    assert.equal(await page.evaluate(() => window.copiedDatabaseName), 'shop');
    const schemaNode = catalog.getByRole('button', {name:'Schema public',exact:true});
    await schemaNode.click({button:'right'});
    await menuItem('新建查询').click();
    await page.locator('.db-sql-editor:visible').waitFor();
    await page.locator('.db-open-tab:has([aria-pressed=true]) .db-open-tab-close').click();
    await activeTab.waitFor();
    const toggle = page.locator('.db-tree-toggle');
    const filter = page.getByLabel('搜索数据库连接');
    const grid = page.locator('.db-grid:visible').first();
    const sidebar = page.locator('.app-sidebar');
    const divider = page.locator('.db-directory-divider');
    await divider.press('ArrowRight');
    assert.equal(await divider.getAttribute('aria-valuenow'), '256');
    assert.equal(await page.evaluate(() => localStorage.getItem('termferry.database-directory-width')), '256');
    await activeTab.dblclick();
    await sidebar.waitFor({state:'hidden'});
    await divider.waitFor({state:'hidden'});
    assert.equal(await toggle.getAttribute('aria-label'), '恢复工作区布局');
    assert.equal(await page.evaluate(() => localStorage.getItem('termferry.database-directory-collapsed')), 'false');
    await activeTab.dblclick();
    await sidebar.waitFor();
    await divider.waitFor();
    assert.equal(await divider.getAttribute('aria-valuenow'), '256');
    await divider.dblclick();
    assert.equal(await divider.getAttribute('aria-valuenow'), '240');
    const width = (await page.locator(".db-grid-wrap:visible").first().boundingBox()).width;
    await filter.fill('West');
    await toggle.click();
    assert.ok((await page.locator(".db-grid-wrap:visible").first().boundingBox()).width > width);
    await activeTab.dblclick();
    await sidebar.waitFor({state:'hidden'});
    await toggle.click();
    await sidebar.waitFor();
    assert.equal(await toggle.getAttribute('aria-label'), '展开连接目录');
    assert.equal(await page.evaluate(() => localStorage.getItem('termferry.database-directory-collapsed')), 'true');
    await activeTab.dblclick();
    await sidebar.waitFor({state:'hidden'});
    await page.keyboard.press('Control+p');
    await toolbar.locator('.db-object-search:focus').waitFor();
    assert.equal(await objectFilter.inputValue(), '');
    assert.match(await grid.innerText(), /orders/);
    await sidebar.waitFor({state:'hidden'});
    await page.keyboard.press('Escape');
    await page.locator('.db-grid-output .db-grid tbody tr').first().dblclick();
    await view('结构').click();
    await page.locator('.db-open-tab:has([aria-pressed=true]) .db-open-tab-close').click();
    await view('结构').waitFor({state:'hidden'});
    await page.locator('.db-grid-output .db-grid tbody tr').first().dblclick();
    assert.equal(await view('数据').getAttribute('aria-pressed'), 'true');
    await view('结构').click();
    await page.locator('.db-open-tab-label[aria-pressed=false]').click();
    assert.equal(await view('数据').getAttribute('aria-pressed'), 'true');
    await page.locator('.db-open-tab-label[aria-pressed=false]').click();
    assert.equal(await view('结构').getAttribute('aria-pressed'), 'true');
    await view('数据').click();
    await grid.filter({hasText:'ssh-East'}).waitFor();
    await toggle.click();
    await sidebar.waitFor();
    await toggle.click();
    await divider.waitFor();
    assert.equal(await filter.inputValue(), 'West');
    await filter.fill('');
    const discover = page.getByRole('button',{name:'发现数据库',exact:true});
    for (const width of [1240,680]) {
      await page.setViewportSize({width,height:620});
      await discover.scrollIntoViewIfNeeded();
      const filterBefore = await filter.boundingBox();
      await discover.click();
      const list = page.locator('.db-discovery-list');
      await assertAnchoredPopup(discover, list, filter, filterBefore);
      await page.keyboard.press('Escape');
      await list.waitFor({state:'hidden'});
      const database = catalog.getByRole('button', {name:'数据库 shop',exact:true});
      await database.scrollIntoViewIfNeeded();
      assert.equal(await database.getAttribute('aria-expanded'), 'true');
      const schema = catalog.getByRole('button', {name:'Schema public',exact:true});
      await schema.click();
      assert.equal(await schema.getAttribute('aria-expanded'), 'false');
      await schema.click();
      assert.equal(await schema.getAttribute('aria-expanded'), 'true');
      await catalog.locator('details[data-group="MATERIALIZED VIEW"]').waitFor();
      await database.click();
      assert.equal(await database.getAttribute('aria-expanded'), 'false');
      await database.click();
      assert.equal(await database.getAttribute('aria-expanded'), 'true');
      assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth <= innerWidth));
      if(width===680 && process.env.TERMFERRY_SCREENSHOT) await page.screenshot({path:'/tmp/tf-narrow.png'});
    }
    await page.setViewportSize({width:1240,height:760});
    await discover.click();
    await filter.click();
    await page.locator('.db-discovery-list').waitFor({state:'hidden'});
    await catalog.getByRole('button', {name:'数据库 db_1',exact:true}).click();
    await catalog.getByRole('button', {name:'Schema public',exact:true}).waitFor();
    await catalog.getByRole('button', {name:'Schema analytics',exact:true}).click();
    await page.waitForFunction(() => document.querySelector('[aria-label="Schema analytics"]')?.getAttribute('aria-expanded') === 'true');
    await catalog.locator('details[data-group="TABLE"] > summary').click();
    await catalog.getByRole('button', {name:'表 orders',exact:true}).dblclick();
    await page.waitForFunction(() => window.calls.some(([key,workspace,input]) => key==='PreviewDatabaseTable' && workspace==='ssh-East' && input?.database==='db_1' && input?.schema==='analytics' && input?.table==='orders'));
    assert.equal(await page.getByText(/返回工作台|打开 SSH 工作台/).count(),0);
    await page.locator('.db-status-bar:visible').getByText('断开数据库').click();
    await page.waitForFunction(()=>window.calls.some(([k,id])=>k==='CloseWorkspace'&&id==='ssh-East'));
    const calls=await page.evaluate(()=>window.calls);
    assert.equal(calls.filter(([k])=>k==='OpenDatabaseTunnel').length,2);
    assert.ok(!calls.some(([k])=>/OpenWorkspace|StartTerminal/.test(k)));
    assert.ok(!calls.some(([k,id])=>k==='CloseWorkspace'&&id==='ssh-West'));
    // The initial page must still offer connection actions after a restart with a hidden directory.
    await loadApp();
    await nav('数据库');
    await page.locator('.db-directory-entry').filter({hasText:'East'}).dblclick();
    await openTables();
    await catalog.getByRole('button', {name:'表 orders',exact:true}).dblclick();
    await view('结构').click();
    await divider.press('ArrowRight');
    await toggle.click();
    await page.waitForFunction(() => localStorage.getItem('termferry.database-directory-collapsed') === 'true');
    await loadApp();
    await nav('数据库');
    await start.getByRole('button', {name:'新建连接'}).waitFor();
    assert.equal(await divider.getAttribute('aria-valuenow'), '256');
    await page.locator('.db-directory-entry').filter({hasText:'East'}).dblclick();
    await toggle.waitFor();
    assert.equal(await toggle.getAttribute('aria-expanded'), 'false');
    await toggle.click();
    await openTables();
    await catalog.getByRole('button', {name:'表 orders',exact:true}).dblclick();
    assert.equal(await view('数据').getAttribute('aria-pressed'), 'true');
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
