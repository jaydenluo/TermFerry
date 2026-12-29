const { assertAnchoredPopup } = require('./anchored-popup.cjs');
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { chromium, webkit } = require('playwright');

const files = buildSync({
  entryPoints: [require.resolve('../src/main.tsx')], bundle: true, outdir: 'out',
  write: false, jsx: 'automatic', loader: { '.webp': 'dataurl', '.svg': 'dataurl', '.png': 'dataurl', '.woff2': 'dataurl' },
}).outputFiles;
const browserType = process.env.TERMFERRY_LAYOUT === 'webkit' ? webkit : chromium;

async function openApp(browser, viewport, secondDatabase = false, platform, tools = true) {
  const page = await browser.newPage({ locale: 'zh-CN', viewport });
  page.setDefaultTimeout(6000);
  if (platform) await page.addInitScript(value => Object.defineProperty(navigator, 'platform', { value }), platform);
  await page.route('http://localhost/', route => route.fulfill({
    contentType: 'text/html', body: '<!doctype html><div id="root"></div>',
  }));
  await page.goto('http://localhost/');
  await page.evaluate(({ secondDatabase, tools }) => {
    localStorage.setItem('termferry.language', 'zh-CN');
    localStorage.setItem('termferry.workspace-sidebar-open', 'false');
    localStorage.setItem('termferry.workspace-session.v1', JSON.stringify({
      tabs: [{ id: 1, serverId: 'east' }, { id: 2, serverId: 'west' }], activeId: 1,
    }));
    const servers = ['east', 'west', ...Array.from({ length: 18 }, (_, i) => 'fixture-' + i)].map(id => ({
      id, alias: id, user: 'fixture', host: id + '.invalid', port: 22, connection: {}, keys: [],
    }));
    const primary = { id: 'primary', model: 'gpt-6.3-astra', provider: 'openai', baseUrl: 'https://primary.invalid/v1', effortLevels: 5,
      tools };
    const backup = { id: 'backup', tools: true, model: 'gpt-4.1-mini', provider: 'custom', baseUrl: 'https://backup.invalid/v1' };
    const profile = {
      id: 'fixture-db', serverId: '', name: 'fixture-db', database: 'shop', username: 'sales',
      engine: 'mysql', host: 'db.invalid', port: 3306, transport: 'tcp', hasPassword: true, environment: 'test',
    };
    const events = new Map();
    const runs = new Map();
    const calls = window.fixtureCalls = [];
    window.fixtureUpdate = (id, update) => events.get('agent:update')?.(id, update);
    window.fixtureFinish = (id, result) => {
      if (Array.isArray(id)) [id, result] = id;
      runs.get(id)?.(result ?? { status: 'completed', answer: 'fixture answer' });
    };
    window.runtime = new Proxy({
      WindowIsMaximised: async () => false,
      EventsOn(name, handler) {
        events.set(name, handler);
        return () => events.delete(name);
      },
      EventsOnMultiple(name, handler) {
        return this.EventsOn(name, handler);
      },
    }, { get: (object, key) => object[key] || (() => {}) });
    window.WebSocket = class {
      static OPEN = 1;
      readyState = 1;
      constructor() {
        setTimeout(() => {
          this.onopen?.();
          this.onmessage?.({ data: '$ fixture-command\r\nfixture error: unavailable\r\n' });
        });
      }
      send(data) { calls.push(['terminalInput', data]); }
      close() {}
    };
    const app = {
      ListServers: () => servers,
      PickLocalFolder: () => '/private/fixture-artifacts',
      GetAppInfo: () => ({ version: 'test' }),
      GetSchedule: () => ({}),
      OpenWorkspaceAuthenticated: id => ({
        workspaceId: 'ssh-' + id, serverId: id, alias: id, host: id + '.invalid',
        homeDir: '/fixture', user: 'fixture', authMethod: 'key', hostKey: 'fixture',
      }),
      ListRemoteDir: () => [
        { path: '/fixture/error.log', name: 'error.log', isDir: false },
        { path: '/fixture/config', name: 'config', isDir: true },
      ],
      StartTerminal: id => 'terminal-' + id,
      TerminalWSURL: () => 'ws://fixture.invalid',
      GetContainerWorkspaceID: id => 'ssh-' + id,
      ListDockerContainers: () => [{
        id: 'aabbccdd1234' + 'a'.repeat(52), name: 'fixture-container', image: 'fixture', state: 'running', project: '', status: 'up', ports: '',
      }],
      GetDockerContainerLogs: () => ({ text: '2026-12-17T09:04:00.123456789Z fixture timeout\n2026-12-17T09:06:00Z retry failed\n' }),
      ListSavedDatabaseProfiles: () => secondDatabase ? [profile, { ...profile, id: 'peer-db', name: 'peer-db' }] : [profile],
      ListDatabaseProfiles: () => secondDatabase ? [profile, { ...profile, id: 'peer-db', name: 'peer-db' }] : [profile],
      OpenDatabaseConnection: () => ({ version: '8.0', database: 'shop' }),
      ListDatabaseCatalog: () => ({ database: 'shop', databases: ['shop'], tables: [{ name: 'orders', kind: 'TABLE', schema: 'shop' }] }),
      PreviewDatabaseTable: () => ({ columns: [{ name: 'id', type: 'int' }], rows: [['1']] }),
      CompareDatabaseData: input => ({
        source: input.source, target: input.target, engine: 'mysql', summary: { sourceOnly: 1, targetOnly: 0, changed: 0, equal: 0, duplicateKey: 0, nullKey: 0, collationConflict: 0 },
        keyColumns: [{ source: 'id', target: 'id' }], columnMappings: [{ source: 'id', target: 'id' }],
        differences: [{ id: 'r1', kind: 'sourceOnly', key: ['1'], source: ['1'], target: [], columns: ['id'], sourceCount: 1, targetCount: 0 }],
        warnings: [], sourceRows: 1, targetRows: 0, fingerprint: 'fixture-fingerprint', comparisonMode: 'full', durationMs: 12,
      }),
      FileSyncProgress: () => ({ state: 'idle', id: '' }),
      LoadAIHistory: () => localStorage.getItem('fixture.vault') || '{}',
      SaveAIHistory: raw => localStorage.setItem('fixture.vault', raw),
      ListAIModels: () => [primary, backup],
      ConversationModelCatalog: id => id === primary.id
        ? [primary, { ...primary, model: 'gpt-from-catalog', effortLevels: 0 },
            { ...primary, model: 'gpt-6.2-astra' }, { ...primary, model: 'gpt-5.4' }]
        : [backup],
      GetAIPolicy: () => ({
        automatic: true,
        rates: [], daily: '', perTask: '',
        routes: ['qa', 'complex'].map(purpose => ({ purpose, primary: primary.id, backup: '' })),
      }),
      CheckCodexCLI: () => 'codex-cli fixture',
      RunCodexProject: id => new Promise(resolve => {
        runs.set(id, resolve);
        events.get('codex:project')?.(id, { kind: 'resume', text: 'fixture-session' });
        events.get('codex:project')?.(id, { kind: 'plan', text: 'inspect fixture project' });
        events.get('codex:project')?.(id, { kind: 'delta', text: 'inspect in progress' });
      }),
      SteerCodexProject: (id, text) => {
        events.get('codex:project')?.(id, { kind: 'steer', text });
        return true;
      },
      RunAgent: (id, input) => input.goal === 'refused'
        ? Promise.reject(new Error('fixture access denied'))
        : new Promise(resolve => runs.set(id, resolve)),
      CancelAgentRun: id => {
        if (!runs.has(id)) return false;
        runs.get(id)({ status: 'canceled', reason: 'fixture canceled' });
        runs.delete(id);
        return true;
      },
    };
    window.go = { main: { App: new Proxy(app, {
      get: (object, key) => async (...args) => {
        calls.push([key, ...args]);
        return object[key] ? object[key](...args) : [];
      },
    }) } };
  }, { secondDatabase, tools });
  await page.addStyleTag({ content: files.find(file => file.path.endsWith('.css')).text });
  await page.addScriptTag({ content: files.find(file => file.path.endsWith('.js')).text });
  return page;
}

const button = (page, name) => page.getByRole('button', { name, exact: true });
const callsTo = (page, method) => page.evaluate(method => window.fixtureCalls.filter(([name]) => name === method), method);
const scope = page => page.getByRole('region', { name: '发送范围' });
const messages = page => page.locator('.ai-messages');
const field = page => page.getByRole('textbox', { name: '向 AI 提问' });
const AI = page => page.getByRole('navigation', { name: '主导航' }).getByRole('button', { name: 'AI 助手', exact: true });
const navigateTo = (page, name) => page.getByRole('navigation', { name: '主导航' }).getByRole('button', { name, exact: true }).click();
async function assertHighlighted(control) {
  await control.page().mouse.move(0, 0);
  await control.evaluate(el => Promise.all(el.getAnimations().map(animation => animation.finished)));
  assert.ok(await control.evaluate(el => {
    const style = getComputedStyle(el);
    return style.borderTopWidth === '0px' && style.backgroundColor !== 'rgba(0, 0, 0, 0)' &&
      style.backgroundColor !== 'transparent';
  }), 'the selected control stays highlighted after the pointer leaves');
}

async function selectContext(page, name) {
  await page.getByRole('combobox', { name: '会话上下文' }).click();
  await page.getByRole('option', { name, exact: true }).click();
}
const hostTab = (page, name) => page.locator('.ws-server-tab').filter({ hasText: name }).locator('.ws-server-tab-name');

async function waitForSingleTerminal(page, host) {
  // WebKit can briefly show both xterms while restoring or switching tabs.
  await page.waitForFunction(expected => {
    const active = document.querySelector('.ws-server-tab-name[aria-pressed="true"]');
    const screens = [...document.querySelectorAll('.ws-pane .xterm-screen')].filter(el =>
      el.getClientRects().length && getComputedStyle(el).visibility === 'visible');
    return active?.textContent.trim() === expected && screens.length === 1;
  }, host);
  await page.locator('.ws-pane:visible .xterm-screen:visible').waitFor();
}

async function connectWorkspace(page) {
  await button(page, '连接').click();
  await waitForSingleTerminal(page, 'east');
}

async function switchWorkspace(page, host) {
  await hostTab(page, host).click();
  await waitForSingleTerminal(page, host);
}

async function pick(page, label) {
  const search = page.getByRole('textbox', { name: '搜索引用资源' });
  if (!await search.isVisible()) await button(page, '@ 引用资源').click();
  await search.fill(label);
  await page.locator('.ai-options button').filter({ hasText: label }).first().click();
}

test('AI has a dedicated page and the sidebar has no task center', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  const page = await openApp(browser, { width: 1280, height: 800 });
  const capture = process.env.TERMFERRY_OPS_SCREENSHOTS;
  const main = page.locator('main.app-content');
  assert.equal(await page.getByRole('navigation', { name: '主导航' }).getByRole('button', { name: '任务中心', exact: true }).count(), 0);
  await navigateTo(page, '设置');
  const settings = await main.boundingBox();
  await AI(page).click();
  await main.getByRole('heading', { name: 'AI 助手' }).waitFor();
  await main.getByRole('heading', { name: '你想排查什么？' }).waitFor();
  assert.equal(await AI(page).getAttribute('aria-current'), 'page');
  assert.equal(await field(page).isVisible(), true);
  if (capture) await page.screenshot({ path: capture + '/ai.png' });
  await navigateTo(page, '设置');
  assert.equal((await main.boundingBox()).width, settings.width);
  assert.equal(await page.locator('.ai-page').count(), 0);
});

test('AI image picker, paste, drop, preview, draft isolation, retry and next message', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  const page = await openApp(browser, { width: 1280, height: 800 });
  await connectWorkspace(page);
  await AI(page).click();
  const screenshot = await page.locator('.ai-page').screenshot();
  const form = page.locator('.ai-composer');
  const chooser = page.waitForEvent('filechooser');
  await button(form, '上传图片').click();
  await (await chooser).setFiles({ name: 'test.png', mimeType: 'image/png', buffer: screenshot });
  const preview = button(form, '预览图片 1');
  await preview.click();
  const dialog = page.getByRole('dialog', { name: '图片预览' });
  await dialog.waitFor();
  await button(dialog, '关闭').click();
  await selectContext(page, 'west');
  assert.equal(await preview.count(), 0);
  await selectContext(page, 'east');
  await preview.waitFor();
  for (const [i, event] of ['paste', 'drop'].entries()) {
    await field(page).evaluate((el, { event, data }) => {
      const transfer = new DataTransfer();
      const file = new File([Uint8Array.from(atob(data), c => c.charCodeAt(0))], 'shot.png', { type: 'image/png' });
      transfer.items.add(file);
      const input = new Event(event, { bubbles: true, cancelable: true });
      Object.defineProperty(input, event === 'paste' ? 'clipboardData' : 'dataTransfer', { value: transfer });
      el.dispatchEvent(input);
    }, { event, data: screenshot.toString('base64') });
    await button(form, '预览图片 ' + (i + 2)).waitFor();
  }
  await button(form, '移除图片 2').click();
  assert.equal(await form.locator('.ai-thumbnail').count(), 2);
  await form.locator('input[type=file]').setInputFiles({ name:'bad.png', mimeType:'image/png', buffer:Buffer.from('invalid') });
  await form.getByRole('alert').filter({ hasText: '无法读取图片' }).waitFor();
  await button(form, '移除图片 2').click();
  assert.equal((await callsTo(page, 'RunAgent')).length, 0);
  await field(page).fill('请帮我分析截图中的磁盘告警');
  if (process.env.TERMFERRY_OPS_SCREENSHOTS) {
    await form.screenshot({ path: process.env.TERMFERRY_OPS_SCREENSHOTS + '/attached.png' });
  }
  await field(page).fill('refused');
  await button(form, '发送').click();
  await messages(page).getByRole('alert').waitFor();
  await preview.waitFor();
  await field(page).fill('');
  await field(page).press('Meta+Enter');
  const [, id, input] = (await callsTo(page, 'RunAgent')).at(-1);
  assert.equal(input.goal, '请分析图片中的内容。');
  assert.equal(input.images.length, 1);
  assert.match(input.images[0], /^data:image\/(png|jpeg);base64,/);
  assert.doesNotMatch(input.selected, /base64|test.png/);
  await page.evaluate(id => window.fixtureFinish(id), id);
  await preview.waitFor({ state: 'detached' });
  await messages(page).getByText('fixture answer').waitFor();
  await field(page).fill('下一条');
  await button(form, '发送').click();
  const [, nextID, next] = (await callsTo(page, 'RunAgent')).at(-1);
  assert.equal(next.images, undefined);
  assert.doesNotMatch(next.selected, /base64|test.png/);
  await page.evaluate(id => window.fixtureFinish(id), nextID);
});

test('AI composer dropdowns at the bottom of a dialog remain anchored', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  const page = await openApp(browser, { width: 860, height: 560 });
  await AI(page).click();
  await page.locator('.ai-composer').waitFor();
  await page.evaluate(() => {
    const dialog = document.body.appendChild(document.createElement('dialog'));
    dialog.style.cssText = 'width: 680px; height: 360px; padding: 8px; overflow: auto';
    dialog.appendChild(document.querySelector('#root'));
    dialog.showModal();
  });
  const form = page.locator('.ai-composer');
  for (const name of ['模型', '工具权限', '助手引擎']) {
    if (name === '模型') await button(form, '模型设置').click();
    const control = form.getByRole('combobox', { name });
    await control.scrollIntoViewIfNeeded();
    const upload = button(form, '上传图片');
    const before = await upload.boundingBox();
    await control.click();
    const list = form.getByRole('listbox');
    await assertAnchoredPopup(control, list, upload, before);
    if (name === '助手引擎') await list.getByRole('option', {name:'Codex 运维'}).click();
    else await list.getByRole('option').last().click();
    await list.waitFor({ state: 'hidden' });
  }
});

test('GPT effort follows each conversation and reaches the agent, including reset and provider default', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  const page = await openApp(browser, { width: 1010, height: 740 });
  await AI(page).click();
  const toggle = button(page, '模型设置');
  const slider = page.getByRole('slider', { name: '推理强度' });
  const auto = button(page, '使用模型默认强度');
  await field(page).fill('effort check');
  await toggle.click();
  await slider.press('End');
  assert.equal(await slider.getAttribute('aria-valuetext'), '最高');
  await slider.press('ArrowLeft');
  assert.match(await toggle.innerText(), /超高/);
  await button(page, '发送').click();
  const [[, id, first]] = await callsTo(page, 'RunAgent');
  assert.equal(first.reasoningEffort, 'xhigh');
  assert.equal(first.modelId, '');
  assert.ok(await toggle.isDisabled());
  await page.evaluate(id => window.fixtureFinish(id), id);
  await messages(page).getByText('fixture answer').waitFor();
  await button(page, '新会话').click();
  assert.doesNotMatch(await toggle.innerText(), /超高/);
  await button(page, '会话历史').click();
  await page.locator('.ai-thread-list').getByRole('button', { name: 'effort check' }).click();
  assert.match(await toggle.innerText(), /超高/);
  await field(page).fill('default check');
  await toggle.click();
  await button(page, '恢复默认').click();
  assert.equal(await slider.getAttribute('aria-valuetext'), '高');
  await auto.click();
  assert.equal(await auto.getAttribute('aria-pressed'), 'true');
  await button(page, '发送').click();
  const [, next, second] = (await callsTo(page, 'RunAgent')).at(-1);
  assert.notEqual(id, next);
  assert.equal(second.reasoningEffort, undefined);
  assert.equal(second.maxTurns, 0);
  await page.evaluate(id => window.fixtureFinish(id), next);
});

test('chat can select a remotely discovered model using the existing connection', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  const page = await openApp(browser, { width: 820, height: 640 });
  await AI(page).click();
  await button(page, '模型设置').click();
  await page.getByRole('combobox', { name: '模型' }).click();
  await page.getByRole('option', { name: 'gpt-6.2-astra', exact: true }).waitFor();
  assert.deepEqual(await page.locator('[role=option] .ai-model-detail').allTextContents(),
    ['默认模型', 'gpt-6.3-astra', 'gpt-6.2-astra', 'gpt-5.4', 'gpt-4.1-mini', 'gpt-from-catalog']);
  await page.getByRole('option', { name: 'gpt-from-catalog', exact: true }).click();
  await field(page).fill('remote model question');
  await button(page, '发送').click();
  const [[, id, input]] = await callsTo(page, 'RunAgent');
  assert.equal(input.modelId, 'primary');
  assert.equal(input.modelName, 'gpt-from-catalog');
  assert.equal((await callsTo(page, 'SaveAIModel')).length, 0);
  await page.evaluate(id => window.fixtureFinish(id), id);
});

test('read-only diagnosis is blocked until the model passes the tool probe', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  const page = await openApp(browser, { width: 820, height: 640 }, false, undefined, false);
  await AI(page).click();
  await page.getByRole('combobox', { name: '工具权限' }).click();
  await page.getByRole('option', { name: /^检查/ }).click();
  await field(page).fill('检查数据库慢查询');
  assert.equal(await button(page, '发送').isDisabled(), true);
  assert.equal((await callsTo(page, 'RunAgent')).length, 0);
  await page.getByRole('button', { name: '前往模型设置', exact: true }).waitFor();
});

test('execution is blocked until at least one authorized resource is selected', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  const page = await openApp(browser, { width: 820, height: 640 }, false, undefined, true);
  await AI(page).click();
  await page.getByRole('combobox', { name: '工具权限' }).click();
  await page.getByRole('option', { name: /^执行/ }).click();
  await field(page).fill('检查并修复服务');
  assert.equal(await button(page, '发送').isDisabled(), true);
  assert.match(await page.locator('.ai-error').innerText(), /请先引用要操作/);
  assert.equal((await callsTo(page, 'RunAgent')).length, 0);
});

test('Docker diagnosis binds the active SSH account and previews collection before sending', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  const page = await openApp(browser, { width: 1100, height: 740 });
  await connectWorkspace(page);
  await button(page, '查看容器').click();
  await button(page, 'fixture-container').click();
  await page.getByLabel('自动刷新日志').uncheck();
  const log = page.getByLabel('容器日志', { exact: true });
  await log.getByText(/fixture timeout/).or(log.filter({ hasText: /fixture timeout/ })).first().waitFor();
  await log.evaluate(el => {
    const range = document.createRange();
    range.selectNodeContents(el);
    window.getSelection().removeAllRanges();
    window.getSelection().addRange(range);
    el.dispatchEvent(new Event('contextmenu', { bubbles: true, cancelable: true }));
  });
  await page.getByRole('menuitem', { name: '用 AI 解释选区' }).click();
  assert.match(await page.getByRole('combobox', { name: '工具权限' }).innerText(), /检查/);
  assert.equal(await page.getByRole('checkbox', { name: '预采集诊断证据' }).isChecked(), true);
  assert.match(await page.locator('.ai-data-preview details:not(.ai-task-options) summary').innerText(), /primary.invalid.*远程接口/);
  assert.equal((await callsTo(page, 'RunAgent')).length, 0);
  await button(page, '发送').click();
  const [[, id, input, grants]] = await callsTo(page, 'RunAgent');
  assert.deepEqual(grants.map(g => [g.serverId, g.workspaceId, g.account]), [['east','ssh-east','fixture']]);
  assert.equal(JSON.parse(input.selected).containers[0].containerId, 'aabbccdd1234' + 'a'.repeat(52));
  assert.equal(JSON.parse(input.selected).collect, true);
  await page.evaluate(id => window.fixtureUpdate(id, { phase:'reading', tool:'ssh.diagnose', turn:1 }), id);
  await messages(page).getByText('正在调用 ssh.diagnose').waitFor();
  await page.evaluate(id => window.fixtureFinish(id), id);
});

test('plan and access preserve the chosen model and require an explicit send', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  const page = await openApp(browser, { width: 1100, height: 740 });
  await connectWorkspace(page);
  await AI(page).click();
  const access = page.getByRole('combobox', { name: '工具权限' });
  const plan = button(page, '计划');
  const toggle = button(page, '模型设置');
  await toggle.click();
  const model = page.getByRole('combobox', { name: '模型' });
  await model.click();
  await page.getByRole('option', { name: 'gpt-4.1-mini', exact: true }).click();
  if (await model.isVisible()) await model.press('Escape');
  await page.locator('.ai-model-card').waitFor({state:'hidden'});
  await field(page).fill('检查服务器状态');
  await access.click();
  if (process.env.TERMFERRY_OPS_SCREENSHOTS) await page.screenshot({ path: process.env.TERMFERRY_OPS_SCREENSHOTS + '/ai-access.png' });
  await page.getByRole('option', { name: /^检查/ }).click();
  await plan.click();
  assert.equal(await access.isDisabled(), true);
  assert.equal(await plan.getAttribute('aria-pressed'), 'true');
  await assertHighlighted(plan);
  assert.match(await toggle.innerText(), /4.1 Mini/);
  await plan.click();
  assert.match(await access.innerText(), /检查/);
  await access.click();
  await page.getByRole('option', { name: /^分析/ }).click();
  await page.getByRole('button', { name: /检查当前主机/ }).click();
  assert.equal((await callsTo(page, 'RunAgent')).length, 0);
  await button(page, '发送').click();
  const [[,id,input,grants]] = await callsTo(page, 'RunAgent');
  assert.equal(input.modelId, 'backup');
  assert.equal(input.mode, 'diagnose');
  assert.equal(grants.length, 1);
  assert.equal(grants[0].authorization, undefined);
  await page.evaluate(id => window.fixtureFinish(id), id);
});


test('Codex engines isolate project sessions, steer active runs and retain only a resume handle', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  const page = await openApp(browser, { width: 1180, height: 800 });
  await connectWorkspace(page);
  await AI(page).click();
  async function switchEngine(name) {
    await page.getByRole('combobox', { name: '助手引擎' }).click();
    await page.getByRole('option', { name, exact: true }).click();
  }
  await switchEngine('Codex 运维');
  await page.getByLabel('仅本机', {exact: true}).check();
  await field(page).fill('测试模型');
  assert.ok(await button(page, '发送').isDisabled());
  await page.getByLabel('仅本机', {exact: true}).uncheck();
  await button(page, '发送').click();
  const [[, id, input]] = await callsTo(page, 'RunAgent');
  assert.equal(input.engine, 'codex');
  assert.equal(input.maxTurns, 64);
  assert.equal(input.modelId, undefined);
  await page.evaluate(id => window.fixtureFinish(id), id);
  await messages(page).getByText('fixture answer').waitFor();
  await switchEngine('Codex 远程项目');
  assert.equal(await field(page).inputValue(), '');
  await page.getByLabel('项目目录').fill('/srv/project');
  await field(page).fill('read project fixture');
  await button(page, '发送').click();
  await messages(page).getByText('inspect in progress').waitFor();
  const [[, projectID, args]] = await callsTo(page, 'RunCodexProject');
  assert.equal(args.workspaceId, 'ssh-east');
  assert.equal(args.writable, false);
  assert.doesNotMatch(JSON.stringify(args), /fixture answer|references|authorization/);
  await page.getByRole('textbox', {name:'追加指令'}).fill('only run tests');
  await button(page, '追加指令').click();
  assert.deepEqual(await callsTo(page, 'SteerCodexProject'), [['SteerCodexProject', projectID, 'only run tests']]);
  await page.evaluate(id => window.fixtureFinish(id, {answer:'tested',diff:'+ test fixture',resume:'fixture-session'}), projectID);
  await messages(page).getByText('tested').waitFor();
  await messages(page).locator('summary').filter({hasText:'变更差异'}).click();
  await messages(page).getByText('+ test fixture').waitFor();
  await page.setViewportSize({width:480,height:740});
  assert.ok(await page.locator('.ai-composer').evaluate(el=>el.scrollWidth<=el.clientWidth+1));
  await page.waitForFunction(()=>localStorage.getItem('fixture.vault')?.includes('fixture-session'));
  const vault = await page.evaluate(()=>localStorage.getItem('fixture.vault'));
  assert.doesNotMatch(vault,/only run tests|test fixture|read project fixture/);
  await field(page).fill('continue project');
  await button(page, '发送').click();
  await page.getByRole('textbox', {name:'追加指令'}).waitFor();
  assert.equal((await callsTo(page, 'RunCodexProject'))[1][2].resume, 'fixture-session');
  await button(page, '停止').click();
  await field(page).waitFor();
  await switchEngine('Codex 本机项目');
  assert.equal(await page.getByLabel('项目目录').inputValue(), '');
  if (process.env.TERMFERRY_OPS_SCREENSHOTS) await page.screenshot({path:process.env.TERMFERRY_OPS_SCREENSHOTS+'/project-narrow.png'});
});

test('extended task pins constraints across long conversations and omitting history drops prior dialogue', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  const page = await openApp(browser, {width:1100,height:760});
  await AI(page).click();
  await page.locator('.ai-task-options summary').click();
  await page.getByLabel('固定任务约束').fill('禁止停机');
  await page.getByLabel(/长任务/).check();
  await page.locator('.ai-task-options summary').click();
  for (let i=0;i<8;i++) {
    await field(page).fill('question '+i);
    await button(page,'发送').click();
    const [,id,input]=(await callsTo(page,'RunAgent')).at(-1);
    const sent=JSON.parse(input.selected);
    assert.equal(input.maxTurns,64);
    assert.equal(input.constraints,'禁止停机');
    assert.equal(sent.constraints,undefined);
    assert.equal(sent.history.length,i);
    if(i) assert.equal(sent.history[0].goal,'question 0');
    await page.evaluate(id => window.fixtureFinish(id), id);
    await button(page,'发送').waitFor();
  }
  await scope(page).getByRole('button',{name:/8 轮对话/}).click();
  await page.getByLabel('不发送历史摘要').check();
  await field(page).fill('independent');
  await button(page,'发送').click();
  const selected=JSON.parse((await callsTo(page,'RunAgent')).at(-1)[2].selected);
  assert.equal((await callsTo(page,'RunAgent')).at(-1)[2].constraints,'禁止停机');
  assert.deepEqual(selected.history,[]);
});

test('quick checks scope the read, keep the draft private and omit results from later model calls', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  const page = await openApp(browser, {width: 1100, height: 760}, false, undefined, false);
  await connectWorkspace(page);
  await AI(page).click();
  await button(page, '快速检查').click();
  const panel = page.locator('.ai-checks');
  await panel.getByText('主机概况').waitFor();
  assert.equal((await callsTo(page, 'RunAgent')).length, 0);
  for (const width of [1100,480]) {
    await page.setViewportSize({width,height:740});
    assert.ok(await panel.evaluate(el => el.scrollWidth <= el.clientWidth + 1));
    if (process.env.TERMFERRY_OPS_SCREENSHOTS) await page.screenshot({path:process.env.TERMFERRY_OPS_SCREENSHOTS+'/quick-'+width+'.png'});
  }
  await field(page).fill('unsent-private-draft');
  await panel.getByText('磁盘与 inode').click();
  const [[,id,input,grants]] = await callsTo(page,'RunAgent');
  assert.equal(input.workflow,'disk');
  assert.equal(input.mode,'diagnose');
  assert.equal(input.sensitive,true);
  assert.equal(input.selected,'');
  assert.doesNotMatch(JSON.stringify(input),/unsent-private-draft|primary|access_token/);
  assert.deepEqual(grants.map(g=>[g.serverId,g.workspaceId,!!g.authorization]),[['east','ssh-east',false]]);
  await page.evaluate(id=>window.fixtureUpdate(id,{phase:'reading',total:1,turn:1,resource:'east'}),id);
  await messages(page).getByText('正在读取 east · 1/1').waitFor();
  await page.evaluate(id=>window.fixtureFinish(id,{status:'completed',answer:'fixture-private-check',turns:0,evidence:[]}),id);
  await messages(page).getByText('fixture-private-check').waitFor();
  assert.equal(await field(page).inputValue(),'unsent-private-draft');
  await button(page,'发送').click();
  const [,next,question] = (await callsTo(page,'RunAgent'))[1];
  assert.equal(question.mode,'ask');
  assert.doesNotMatch(JSON.stringify(question),/fixture-private-check/);
  await page.evaluate(id=>window.fixtureFinish(id),next);
  await page.waitForFunction(()=>localStorage.getItem('fixture.vault')?.includes('unsent-private-draft'));
  assert.doesNotMatch(await page.evaluate(()=>localStorage.getItem('fixture.vault')),/fixture-private-check/);
});

test('agent shows real change checkpoints and distinguishes a verified recovery from a successful change', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  const page = await openApp(browser, {width:1100,height:740});
  await connectWorkspace(page);
  await AI(page).click();
  await page.getByRole('button',{name:/检查当前主机/}).click();
  await page.getByRole('combobox',{name:'工具权限'}).click();
  await page.getByRole('option',{name:/^执行/}).click();
  assert.equal(await button(page,'快速检查').count(),0);
  await field(page).fill('fixture update');
  await button(page,'发送').click();
  const [[,id]]=await callsTo(page,'RunAgent');
  for (const [phase,label] of [['approval','等待审批'],['backing_up','创建并校验备份'],['applying','正在执行变更'],['verifying','正在复核结果'],['restoring','正在恢复并复核']]) {
    await page.evaluate(([id,phase])=>window.fixtureUpdate(id,{phase,tool:'files.write',turn:2}),[id,phase]);
    await messages(page).getByText(label+' · files.write').waitFor();
  }
  await page.evaluate(id=>window.fixtureFinish(id,{status:'change_failed',reason:'fixture verification failed',evidence:[
    {id:'E1',tool:'files.write',changeState:'restored',source:{serverId:'east'},status:'failed',at:'2026-12-24T00:00:00Z'}
  ]}),id);
  await messages(page).getByText('已恢复并验证').waitFor();
  assert.match(await messages(page).innerText(),/工具成功 0\/1/);
  assert.doesNotMatch(await messages(page).innerText(),/变更已验证/);
  assert.match(await page.getByRole('combobox',{name:'工具权限'}).innerText(),/分析/);
});

test('a check summary enters the local planning draft only on explicit request', async t=>{
  const browser=await browserType.launch();
  t.after(()=>browser.close());
  const page=await openApp(browser,{width:1100,height:740});
  await connectWorkspace(page);
  await AI(page).click();
  await button(page,'检查服务器状态').click();
  assert.equal((await callsTo(page,'RunAgent')).length,0);
  await page.locator('.ai-checks').getByText('主机概况').click();
  const [[,id,input]]=await callsTo(page,'RunAgent');
  assert.equal(input.workflow,'host');
  await page.evaluate(id=>window.fixtureFinish(id,{status:'completed',answer:'local report',turns:0,evidence:[]}),id);
  await button(page,'引用摘要做计划 · 仅本机').click();
  assert.equal((await callsTo(page,'RunAgent')).length,1);
  assert.equal(await button(page,'计划').getAttribute('aria-pressed'),'true');
  assert.equal(await page.getByRole('checkbox',{name:'仅本机'}).isChecked(),true);
  assert.equal(await page.getByRole('checkbox',{name:'仅本机'}).isDisabled(),true);
  assert.match(await field(page).inputValue(),/风险、验证方法和恢复步骤/);
  assert.doesNotMatch(await field(page).inputValue(),/local report/);
});

async function openFileTabs(t) {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  const page = await openApp(browser, { width: 1280, height: 800 });
  await page.evaluate(() => {
    const files = ['a','b','c','d','e'].map(name => ({
      kind:'file', id:'f-/fixture/' + name + '.txt', name:name + '.txt', path:'/fixture/' + name + '.txt',
    }));
    const terminal = { kind:'terminal', id:'t-initial', number:1 };
    localStorage.setItem('termferry.workspace-tabs.' + JSON.stringify(['east','east.invalid',null,'fixture']),
      JSON.stringify({tabs:[files[0], terminal, ...files.slice(1)], activeId:terminal.id}));
    window.go.main.App.ReadRemoteFile = () => 'original';
    window.go.main.App.WriteRemoteFileIfUnchanged = () => ({changed:false});
  });
  await connectWorkspace(page);
  // StrictMode can dispose the first terminal during initial mount.
  const stopped = await callsTo(page, 'StopTerminal');
  const tab = name => page.locator('.ws-tab').filter({hasText:name + '.txt'});
  const menu = name => tab(name).click({button:'right'});
  const item = name => page.getByRole('menuitem', { name, exact:true });
  const edit = async name => {
    await tab(name).click();
    await page.locator('.cm-host .cm-content:visible').click();
    await page.keyboard.type('draft');
    await tab(name).locator('.ws-dirty').waitFor();
  };
  return { page, stopped, tab, menu, item, edit };
}

test('remote file tab menu closes relative to the clicked file and protects unsaved edits', async t => {
  const { page, stopped, tab, menu, item, edit } = await openFileTabs(t);
  await menu('a');
  assert.ok(await item('关闭左边').isDisabled());
  await page.keyboard.press('Escape');
  await menu('b');
  await item('关闭左边').click();
  assert.equal(await tab('a').count(), 0);
  await menu('d');
  await item('关闭右边').click();
  assert.equal(await tab('e').count(), 0);
  for (const name of ['b','d']) await edit(name);
  const prompt = page.getByRole('dialog', {name:'未保存的修改'});
  await menu('c');
  await item('关闭其他').click();
  await page.evaluate(() => {
    window.go.main.App.WriteRemoteFileIfUnchanged = () => { throw new Error('fixture save failed'); };
  });
  await button(prompt, '保存并关闭').click();
  await prompt.getByText(/fixture save failed/).waitFor();
  await button(prompt, '取消').click();
  assert.equal(await page.locator('.ws-tab .ws-dirty').count(), 2);
  await page.evaluate(() => { window.go.main.App.WriteRemoteFileIfUnchanged = () => ({changed:false}); });
  await menu('c');
  await item('关闭其他').click();
  await button(prompt, '保存并关闭').click();
  await page.waitForFunction(() => document.querySelectorAll('.ws-tab .ws-dirty').length === 1);
  await button(prompt, '不保存并关闭').click();
  await prompt.waitFor({state:'hidden'});
  assert.deepEqual((await callsTo(page, 'WriteRemoteFileIfUnchanged')).map(call => call[2]), ['/fixture/b.txt', '/fixture/b.txt']);
  await menu('c');
  for (const label of ['关闭左边','关闭右边','关闭其他']) assert.ok(await item(label).isDisabled());
  await item('关闭').click();
  await waitForSingleTerminal(page, 'east');
  assert.equal(await page.locator('.ws-tab').count(), 1);
  assert.deepEqual(await callsTo(page, 'StopTerminal'), stopped);
});

test('remote file tab menu saves one background draft or all modified files without switching tabs', async t => {
  const { page, tab, menu, item, edit } = await openFileTabs(t);
  await menu('a');
  assert.ok(await item('保存').isDisabled());
  assert.ok(await item('全部保存').isDisabled());
  await page.keyboard.press('Escape');
  for (const name of ['a','b','d']) await edit(name);
  await menu('b');
  await item('保存').click();
  await tab('b').locator('.ws-dirty').waitFor({state:'hidden'});
  assert.match(await tab('d').getAttribute('class'), /active/);
  const writes = () => callsTo(page, 'WriteRemoteFileIfUnchanged');
  assert.deepEqual((await writes()).map(call => call[2]), ['/fixture/b.txt']);
  await menu('c');
  assert.ok(await item('保存').isDisabled());
  await item('全部保存').click();
  await page.waitForFunction(() => !document.querySelector('.ws-tab .ws-dirty'));
  const saved = await writes();
  assert.deepEqual(saved.map(call => call[2]), ['/fixture/b.txt', '/fixture/a.txt', '/fixture/d.txt']);
  for (const [,workspace,,content,baseline] of saved) {
    assert.equal(workspace, 'ssh-east');
    assert.match(content, /draft/);
    assert.equal(baseline, 'original');
  }
  assert.match(await tab('d').getAttribute('class'), /active/);
  assert.equal(await page.locator('.ws-tab').count(), 6);
});

test('remote file tab menu keeps failed and conflicting drafts while saving later tabs', async t => {
  const { page, tab, menu, item, edit } = await openFileTabs(t);
  for (const name of ['a','b','c']) await edit(name);
  await page.evaluate(() => {
    window.go.main.App.WriteRemoteFileIfUnchanged = (_, path) => {
      if (path.endsWith('/a.txt')) throw new Error('fixture write failed');
      if (path.endsWith('/b.txt')) {
        // Activating the conflicted tab reads the server again.
        window.go.main.App.ReadRemoteFile = (_, file) => file === path ? 'remote edit' : 'original';
        return {changed:true, content:'remote edit'};
      }
      return {changed:false};
    };
  });
  await menu('c');
  await item('全部保存').click();
  await tab('c').locator('.ws-dirty').waitFor({state:'hidden'});
  await page.locator('.toast-error').filter({hasText:'fixture write failed'}).waitFor();
  assert.equal(await page.locator('.ws-tab .ws-dirty').count(), 2);
  assert.equal((await callsTo(page, 'WriteRemoteFileIfUnchanged')).length, 3);
  await menu('b');
  assert.ok(await item('保存').isDisabled());
  await page.keyboard.press('Escape');
  await tab('b').click();
  await button(page,'用草稿覆盖').waitFor();
  assert.match(await page.locator('.cm-host .cm-content:visible').innerText(), /draft/);
});
