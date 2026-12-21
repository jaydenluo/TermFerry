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

async function openApp(browser, viewport, secondDatabase = false, platform) {
  const page = await browser.newPage({ locale: 'zh-CN', viewport });
  page.setDefaultTimeout(6000);
  if (platform) await page.addInitScript(value => Object.defineProperty(navigator, 'platform', { value }), platform);
  await page.route('http://localhost/', route => route.fulfill({
    contentType: 'text/html', body: '<!doctype html><div id="root"></div>',
  }));
  await page.goto('http://localhost/');
  await page.evaluate(secondDatabase => {
    localStorage.setItem('termferry.language', 'zh-CN');
    localStorage.setItem('termferry.workspace-sidebar-open', 'false');
    localStorage.setItem('termferry.workspace-session.v1', JSON.stringify({
      tabs: [{ id: 1, serverId: 'east' }, { id: 2, serverId: 'west' }], activeId: 1,
    }));
    const servers = ['east', 'west', ...Array.from({ length: 18 }, (_, i) => 'fixture-' + i)].map(id => ({
      id, alias: id, user: 'fixture', host: id + '.invalid', port: 22, connection: {}, keys: [],
    }));
    const primary = { id: 'primary', model: 'gpt-6.3-astra', provider: 'openai', baseUrl: 'https://primary.invalid/v1', effortLevels: 5 };
    const backup = { id: 'backup', model: 'gpt-4.1-mini', provider: 'custom', baseUrl: 'https://backup.invalid/v1' };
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
        id: 'aabbccdd1234', name: 'fixture-container', image: 'fixture', state: 'running', project: '', status: 'up', ports: '',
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
      GetInspections: () => {
        const rule = { id: 'disk-check', serverId: 'east', kind: 'disk', target: '/', intervalMinutes: 5, threshold: 85 };
        const sample = { at: new Date().toISOString(), status: 'alarm', detail: 'disk_percent', value: 92 };
        const event = { id: 'disk-alarm', rule, sample, kind: 'alarm' };
        const healthy = { rule: { ...rule, id: 'disk-healthy', serverId: 'west' },
          samples: [{ ...sample, status: 'healthy', value: 38 }] };
        return { autoRepair: false, checks: [healthy, { rule, samples: [sample], open: event }], events: [event] };
      },
      GetInspectionNotificationStatus: () => window.fixtureNotification ?? {},
      ListAgentTasks: () => window.fixtureTasks?.ai ?? [],
      ListWorkspaceTransfers: () => window.fixtureTasks?.transfers ?? [],
      FileSyncProgress: () => window.fixtureTasks?.progress ?? { state: 'idle', id: '' },
      ListFileSyncTasks: () => window.fixtureTasks?.sync ?? [],
      ListDatabaseBackupJobs: () => {
        if (window.fixtureTasks?.backupError) throw new Error('fixture backup unavailable');
        return window.fixtureTasks?.backups ?? [];
      },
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
  }, secondDatabase);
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

test('AI, task center and inspections have dedicated pages and notifications open their record', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  const page = await openApp(browser, { width: 1280, height: 800 });
  const capture = process.env.TERMFERRY_OPS_SCREENSHOTS;
  const main = page.locator('main.app-content');
  await navigateTo(page, '设置');
  const settings = await main.boundingBox();
  assert.equal(await button(page, '任务中心').count(), 1);
  assert.equal(await page.locator('.workspace-titlebar .inspection-trigger').count(), 0);
  await AI(page).click();
  await main.getByRole('heading', { name: 'AI 助手' }).waitFor();
  await main.getByRole('heading', { name: '你想排查什么？' }).waitFor();
  assert.equal(await AI(page).getAttribute('aria-current'), 'page');
  assert.equal(await field(page).isVisible(), true);
  assert.equal(await main.getByRole('button', { name: '任务中心', exact: true }).count(), 0);
  if (capture) await page.screenshot({ path: capture + '/ai.png' });
  await navigateTo(page, '任务中心');
  assert.equal(await button(page, '任务中心').getAttribute('aria-current'), 'page');
  await main.getByText('暂无执行任务').waitFor();
  assert.equal(await main.getByText('任务历史 (0)').count(), 0);
  await navigateTo(page, '设置');
  assert.equal((await main.boundingBox()).width, settings.width);
  assert.equal(await page.locator('.ai-page').count(), 0);
  await navigateTo(page, '巡检');
  await main.getByRole('heading', { name: '巡检', exact: true }).waitFor();
  const inspections = main.locator('.inspection-check');
  await inspections.first().waitFor();
  assert.equal(await inspections.first().getAttribute('data-attention'), 'true');
  assert.equal(await inspections.count(), 2);
  await main.getByRole('button', { name: '待处理 1', exact: true }).click();
  assert.equal(await inspections.count(), 1);
  await main.getByRole('button', { name: '全部 2', exact: true }).click();
  if (capture) await page.screenshot({ path: capture + '/inspection.png' });
  await page.setViewportSize({ width: 480, height: 620 });
  assert.equal(await main.locator('.inspection-page').evaluate(el => el.scrollWidth <= el.clientWidth), true);
  if (capture) await page.screenshot({ path: capture + '/inspection-narrow.png' });
  await page.setViewportSize({ width: 1280, height: 800 });
  await navigateTo(page, '设置');
  await page.evaluate(() => {
    window.fixtureNotification = { eventId: 'disk-alarm', sequence: 1 };
    window.dispatchEvent(new Event('focus'));
  });
  const event = main.locator('article[aria-current="true"]');
  await event.waitFor();
  await page.waitForFunction(() => document.activeElement?.matches('.inspection-card[aria-current="true"]'));
  assert.match(await event.innerText(), /巡检异常/);
  assert.equal(await page.locator('dialog[open]').count(), 0);
  if (capture) await page.screenshot({ path: capture + '/notifications.png' });
});

test('AI shows only the selected host’s pending checks and opens a reviewable draft', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  const page = await openApp(browser, { width: 1280, height: 800 });
  await connectWorkspace(page);
  await AI(page).click();
  const incident = page.locator('.ai-incidents button');
  await incident.waitFor();
  assert.match(await incident.innerText(), /east.*92 %/);
  await selectContext(page, 'west');
  await incident.waitFor({ state: 'detached' });
  await selectContext(page, 'east');
  await field(page).fill('检查进程');
  await incident.click();
  await page.getByRole('heading', { name: '分析巡检结果' }).waitFor();
  assert.match(await field(page).inputValue(), /east/);
  assert.match(await scope(page).innerText(), /巡检记录/);
  assert.equal((await callsTo(page, 'RunAgent')).length, 0);
  if (process.env.TERMFERRY_OPS_SCREENSHOTS) {
    await page.screenshot({ path: process.env.TERMFERRY_OPS_SCREENSHOTS + '/draft.png' });
  }
  await button(page, '会话历史').click();
  await button(page, '检查进程').click();
  assert.equal(await field(page).inputValue(), '检查进程');
});

test('inspection analysis preserves drafts and stages a command for the matching terminal without running it', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  const page = await openApp(browser, { width: 1280, height: 800 });
  await connectWorkspace(page);
  await AI(page).click();
  await field(page).pressSequentially('ssh admin@east');
  assert.equal(await page.getByRole('textbox', { name: '搜索引用资源' }).isVisible(), false);
  await navigateTo(page, '巡检');
  await page.getByRole('searchbox', { name: '搜索巡检' }).fill('east');
  await button(page, 'AI 分析').click();
  await scope(page).getByText(/巡检记录/).first().waitFor();
  assert.match(await field(page).inputValue(), /east/);
  assert.equal((await callsTo(page, 'RunAgent')).length, 0);
  await button(page, '发送').click();
  const [[, id, input]] = await callsTo(page, 'RunAgent');
  assert.equal(input.mode, 'diagnose');
  assert.match(input.selected, /92 %/);
  assert.deepEqual(input.sourceWorkspaces, ['ssh-east']);
  const before = await callsTo(page, 'terminalInput');
  await page.evaluate(windowId => window.fixtureFinish(windowId, {
    status: 'completed', answer: '```bash\ndf -h\n```',
  }), id);
  await button(page, '填入终端 · east').waitFor();
  assert.equal((await messages(page).innerText()).split('df -h').length, 2);
  await page.setViewportSize({ width: 480, height: 620 });
  const summary = scope(page).getByRole('button', { name: /2 项引用/ });
  assert.match(await summary.innerText(), /只读.*east/);
  for (const control of [button(page, '填入终端 · east'), button(page, '发送')]) {
    assert.ok(await control.evaluate(el => {
      const r = el.getBoundingClientRect();
      return el.contains(document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2));
    }));
  }
  if (process.env.TERMFERRY_OPS_SCREENSHOTS) {
    await page.screenshot({ path: process.env.TERMFERRY_OPS_SCREENSHOTS + '/response-narrow.png' });
  }
  await summary.click();
  assert.equal(await scope(page).getByRole('listitem').count(), 2);
  await summary.click();
  await page.setViewportSize({ width: 1280, height: 800 });
  if (process.env.TERMFERRY_OPS_SCREENSHOTS) {
    await page.screenshot({ path: process.env.TERMFERRY_OPS_SCREENSHOTS + '/response.png' });
  }
  await button(page, '填入终端 · east').click();
  await waitForSingleTerminal(page, 'east');
  assert.equal(await page.getByRole('textbox', { name: '快捷输入框' }).inputValue(), 'df -h');
  assert.deepEqual(await callsTo(page, 'terminalInput'), before);
  await AI(page).click();
  await button(page, '会话历史').click();
  await page.getByRole('button', { name: /ssh admin@east/ }).click();
  assert.equal(await field(page).inputValue(), 'ssh admin@east');
});

test('global tasks prioritize attention, refresh independently and open the matching source record', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  const page = await openApp(browser, { width: 1280, height: 800 });
  await connectWorkspace(page);
  await page.evaluate(() => {
    const at = '2026-12-18T10:00:00Z';
    const endpoint = { kind: 'local', path: '/fixture' };
    const transfer = { server: 'east', direction: 'download', total: 4096, bytes: 2048, updatedAt: at };
    window.fixtureTasks = {
      ai: [{ id: 'approval', goal: '审批清理计划', status: 'waiting_approval', active: true, selections: [],
        plan: ['等待操作确认'], steps: [], log: [{ at, status: 'waiting_approval' }] }],
      transfers: [
        { ...transfer, id: 'active', workspaceId: 'ssh-east', remotePath: '/fixture/report.log', status: 'running' },
        { ...transfer, id: 'offline', workspaceId: 'closed', remotePath: '/fixture/archive.log', status: 'failed', error: 'fixture network error' },
      ],
      progress: { id: 'run-1', taskId: 'sync-2', state: 'running', completed: 1, total: 4, errors: [] },
      sync: [
        { id: 'sync-1', name: '示例配置', left: endpoint, right: endpoint },
        { id: 'sync-2', name: '同步报表', left: endpoint, right: endpoint, direction: 'right' },
        { id: 'sync-3', name: '旧报表同步', left: endpoint, right: endpoint, lastRun: at, lastResult: 'success' },
      ],
      backups: [
        { id: 'b1', kind: 'backup', status: 'failed', database: 'orders', path: '/fixture/orders.tfbackup', startedAt: at, error: 'fixture backup failed' },
        { id: 'b2', kind: 'backup', status: 'succeeded', database: 'billing', path: '/fixture/billing.tfbackup', startedAt: at },
        { id: 'r1', kind: 'restore', status: 'failed', database: 'archive', path: '/fixture/restore.tfbackup', startedAt: at },
      ],
      backupError: true,
    };
  });
  const center = page.locator('.task-page');
  const rows = center.locator('.task-page-row');
  await navigateTo(page, '任务中心');
  await center.getByRole('alert').filter({ hasText: 'fixture backup unavailable' }).waitFor();
  await rows.filter({ hasText: '同步报表' }).waitFor();
  const titles = () => rows.locator('strong').allTextContents();
  assert.deepEqual(await titles(), ['审批清理计划', 'report.log', '同步报表', 'archive.log', '旧报表同步']);
  await page.evaluate(() => { window.fixtureTasks.backupError = false; });
  await rows.filter({ hasText: 'orders' }).waitFor();
  assert.equal(await center.getByRole('alert').count(), 0);
  assert.deepEqual(await titles(), ['审批清理计划', 'report.log', '同步报表', 'orders', 'archive.log', 'billing', '旧报表同步']);
  const capture = process.env.TERMFERRY_OPS_SCREENSHOTS;
  if (capture) await page.screenshot({ path: capture + '/global-tasks.png' });
  await page.setViewportSize({ width: 650, height: 500 });
  assert.equal(await center.evaluate(el => el.scrollWidth <= el.clientWidth), true);
  if (capture) await page.screenshot({ path: capture + '/global-tasks-narrow.png' });
  await page.setViewportSize({ width: 1280, height: 800 });
  const details = center.getByRole('region', { name: '任务详情' });
  const stateFilters = center.getByRole('group', { name: '任务状态' });
  await stateFilters.getByRole('button', { name: '失败及中断 2' }).click();
  assert.deepEqual(await titles(), ['orders', 'archive.log']);
  await rows.filter({ hasText: 'orders' }).click();
  await details.getByText('fixture backup failed', { exact: true }).waitFor();
  const [listBox, detailBox] = await Promise.all([rows.first().boundingBox(), details.boundingBox()]);
  assert.ok(listBox.x + listBox.width <= detailBox.x);
  if (capture) await page.screenshot({ path: capture + '/global-tasks-detail.png' });
  await page.setViewportSize({ width: 650, height: 500 });
  assert.equal(await rows.first().isVisible(), false);
  assert.equal(await details.isVisible(), true);
  assert.equal(await stateFilters.isVisible(), false);
  if (capture) await page.screenshot({ path: capture + '/global-tasks-narrow-detail.png' });
  await button(center, '返回任务列表').click();
  assert.equal(await rows.first().isVisible(), true);
  assert.deepEqual(await titles(), ['orders', 'archive.log']);
  await center.getByRole('searchbox').fill('missing file');
  await button(center, '重置筛选').click();
  assert.equal(await rows.count(), 7);
  await page.setViewportSize({ width: 1280, height: 800 });
  await stateFilters.getByRole('button', { name: /^全部状态/ }).click();
  await button(center, 'AI 执行').click();
  assert.deepEqual(await titles(), ['审批清理计划']);
  await rows.first().click();
  await center.getByText('等待操作确认', { exact: true }).waitFor();
  await page.evaluate(() => { window.fixtureTasks.ai[0].status = 'running'; });
  await center.getByRole('status').filter({ hasText: '运行中' }).waitFor();
  await button(center, '返回任务列表').click();
  await button(center, '文件传输').click();
  await rows.filter({ hasText: 'archive.log' }).click();
  await center.getByText('fixture network error', { exact: true }).waitFor();
  assert.equal(await details.getByText('report.log', { exact: true }).count(), 0);
  await button(details, '打开工作台传输队列').click();
  await details.getByText('原工作台已断开连接。').waitFor();
  await button(center, '返回任务列表').click();
  await rows.filter({ hasText: 'report.log' }).click();
  await button(details, '打开工作台传输队列').click();
  const queue = page.getByRole('region', { name: '文件传输队列' });
  await queue.getByText('report.log', { exact: true }).waitFor();
  await page.waitForFunction(() => document.activeElement?.matches('.transfer-queue-item') && document.activeElement.textContent.includes('report.log'));
  await navigateTo(page, '任务中心');
  await button(center, '文件同步').click();
  assert.deepEqual(await titles(), ['同步报表', '旧报表同步']);
  await rows.filter({ hasText: '同步报表' }).click();
  await details.getByRole('progressbar', { name: '同步进度' }).waitFor();
  await button(details, '打开同步任务').click();
  await page.getByRole('heading', { name: '同步报表', exact: true }).waitFor();
  await page.getByRole('heading', { name: '正在同步', exact: true }).waitFor();
  await navigateTo(page, '任务中心');
  await button(center, '数据库备份').click();
  await rows.filter({ hasText: 'orders' }).click();
  await button(details, '打开备份记录').click();
  const history = page.locator('.db-backup-history:visible');
  await history.getByText('fixture backup failed', { exact: true }).waitFor();
  assert.equal(await history.getByText('billing', { exact: false }).count(), 0);
  assert.equal((await callsTo(page, 'OpenDatabaseConnection')).length, 0);
  await button(page, '显示全部备份作业').click();
  await history.getByText('/fixture/billing.tfbackup', { exact: true }).waitFor();
});

test('B04.1 references, log window, streamed run, cancellation and host history', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  const page = await openApp(browser, { width: 1330, height: 820 });
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  await connectWorkspace(page);
  await switchWorkspace(page, 'west');
  await switchWorkspace(page, 'east');
  const terminal = page.locator('.ws-pane:visible .xterm-helper-textarea');
  await terminal.waitFor();
  await page.locator('.ws-pane:visible .xterm-screen').click({ button: 'right' });
  await page.getByRole('menuitem', { name: '全选', exact: true }).click();
  await terminal.press('Shift+F10');
  assert.deepEqual(await callsTo(page, 'terminalInput'), [], 'selection shortcut stays local');
  await page.getByRole('menuitem', { name: '用 AI 解释选区' }).click();
  assert.equal(await field(page).inputValue(), '请解释选中的内容');
  assert.equal((await callsTo(page, 'RunAgent')).length, 0);
  await scope(page).getByRole('button', { name: /^终端选区 ·/ }).click();
  assert.match(await scope(page).locator('pre').innerText(), /fixture-command[\s\S]+fixture error/);
  await scope(page).getByRole('button', { name: /^终端选区 ·/ }).click();
  await pick(page, '主机 · east');
  await pick(page, '主机 · west');
  await pick(page, '/fixture/error.log');
  await pick(page, '/fixture/config');
  const options = page.locator('.ai-options');
  await page.getByRole('textbox', { name: '搜索引用资源' }).fill('终端');
  const selection = button(options, '终端选区 · 终端 1 · fixture@east.invalid');
  const current = button(options, '终端 · 终端 1 · fixture@east.invalid');
  assert.equal(await selection.getAttribute('aria-pressed'), 'true');
  assert.equal(await current.getAttribute('aria-pressed'), 'false');
  await current.click();
  assert.equal(await current.getAttribute('aria-pressed'), 'true');
  assert.equal(await selection.getAttribute('aria-pressed'), 'true');
  await button(page, '@ 引用资源').click();
  await scope(page).getByRole('button', { name: /^移除引用 .*\/fixture\/config/ }).click();
  assert.doesNotMatch(await scope(page).innerText(), /\/fixture\/config/);
  await pick(page, '/fixture/config');
  await button(page, '@ 引用资源').click();
  await navigateTo(page, '远程工作台');
  await button(page, '查看容器').click();
  await button(page, 'fixture-container').click();
  await page.getByLabel('自动刷新日志').uncheck();
  const log = page.getByLabel('容器日志', { exact: true });
  await log.scrollIntoViewIfNeeded();
  const selectLog = () => log.evaluate(el => {
    const text = el.firstChild;
    const range = document.createRange();
    range.setStart(text, text.data.indexOf('fixture timeout'));
    range.setEnd(text, text.data.indexOf('retry failed') + 'retry failed'.length);
    const selection = window.getSelection();
    selection.removeAllRanges();
    selection.addRange(range);
    const rect = range.getClientRects()[0];
    return { x: rect.left + rect.width / 2, y: rect.top + rect.height / 2 };
  });
  const addLog = page.getByRole('menuitem', { name: '添加到 AI 引用' });
  const checkLogMenu = async () => {
    assert.ok(await addLog.evaluate(el => {
      const r = el.getBoundingClientRect();
      return r.left >= 0 && r.top >= 0 && r.right <= innerWidth && r.bottom <= innerHeight
        && el.contains(document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2));
    }), 'log action is visible and receives pointer events');
  };
  // Exercise the coordinate-less event separately from a native right click.
  await selectLog();
  await log.evaluate(el => el.dispatchEvent(new Event('contextmenu', { bubbles: true, cancelable: true })));
  await checkLogMenu();
  await page.keyboard.press('Escape');
  await addLog.waitFor({ state: 'hidden' });
  const point = await selectLog();
  await page.mouse.click(point.x, point.y, { button: 'right' });
  await checkLogMenu();
  await addLog.click();
  const logChip = scope(page).getByRole('button', { name: /^选中日志 ·/ });
  await logChip.click();
  await scope(page).getByText('2026-12-17T09:04:00.123456789Z → 2026-12-17T09:06:00Z').waitFor();
  await logChip.click();
  await pick(page, '容器 · fixture-container');
  await button(page, '@ 引用资源').click();
  await button(page, '模型设置').click();
  await page.getByRole('combobox', { name: '模型' }).click();
  await page.getByRole('option', { name: 'gpt-4.1-mini', exact: true }).click();
  await button(page, '发送').click();
  const [[, id, input, grants]] = await callsTo(page, 'RunAgent');
  assert.equal(input.modelId, 'backup');
  assert.deepEqual(grants, []);
  assert.deepEqual(new Set(input.sourceWorkspaces), new Set(['ssh-east', 'ssh-west']));
  const payload = JSON.parse(input.selected);
  assert.deepEqual(new Set(payload.references.map(item => item.kind)), new Set(['host', 'terminal', 'file', 'directory', 'container', 'log']));
  assert.equal(payload.references.filter(({ kind }) => kind === 'host').length, 2);
  const terminals = payload.references.filter(item => item.kind === 'terminal');
  assert.equal(terminals.length, 2);
  assert.ok(terminals.every(item => item.source === 'fixture@east.invalid'));
  assert.equal(terminals.filter(item => !item.text).length, 1);
  assert.match(terminals.find(item => item.text).text, /fixture-command[\s\S]+fixture error/);
  assert.deepEqual(payload.references.find(({ kind }) => kind === 'log').window, {
    from: '2026-12-17T09:04:00.123456789Z', until: '2026-12-17T09:06:00Z',
  });
  await page.evaluate(id => {
    window.fixtureUpdate('different-run', { phase: 'receiving', preview: 'foreign answer', turn: 1 });
    window.fixtureUpdate(id, { phase: 'receiving', preview: 'fixture preview', turn: 1 });
  }, id);
  await messages(page).getByText('fixture preview').waitFor();
  assert.doesNotMatch(await messages(page).innerText(), /foreign answer/);
  await selectContext(page, 'west');
  assert.equal(await field(page).inputValue(), '');
  assert.doesNotMatch(await scope(page).innerText(), /fixture-container|error.log/);
  await button(page, '停止另一会话').click();
  await button(page, '发送').waitFor();
  assert.deepEqual(await callsTo(page, 'CancelAgentRun'), [['CancelAgentRun', id]]);
  await selectContext(page, 'east');
  await messages(page).getByText('fixture canceled').waitFor();
  await field(page).fill('refused');
  await button(page, '发送').click();
  await messages(page).getByRole('alert').filter({ hasText: 'fixture access denied' }).waitFor();
  assert.equal((await callsTo(page, 'terminalInput')).length, 0);
  await field(page).fill('fixture followup');
  await button(page, '发送').click();
  const lastID = (await callsTo(page, 'RunAgent')).at(-1)[1];
  await page.evaluate(id => window.fixtureFinish(id), lastID);
  await messages(page).getByText('fixture answer').waitFor();
  await button(page, '新会话').click();
  assert.equal(await field(page).inputValue(), '');
  await button(page, '会话历史').click();
  await page.locator('.ai-thread-list').getByRole('button', { name: '请解释选中的内容' }).click();
  await messages(page).getByText('fixture answer').waitFor();

  await page.locator('.sidebar-link').filter({ hasText: '数据库' }).click();
  await page.locator('.db-directory-entry').filter({ hasText: 'fixture-db' }).dblclick();
  await page.locator('.db-directory-catalog:visible details[data-group="TABLE"] > summary').click();
  await page.locator('.db-object:visible').first().dblclick();
  await page.locator('.db-grid:visible').waitFor();
  await AI(page).click();
  await pick(page, '表 · shop.orders');
  await scope(page).getByText(/shop.orders/).waitFor();
  await button(page, '@ 引用资源').click();
  await navigateTo(page, '数据库');
  await page.getByRole('button', { name: /新建查询/ }).first().click();
  await page.locator('.cm-content:visible').fill('SELECT id FROM orders');
  await AI(page).click();
  await pick(page, 'SQL 查询语句');
  await button(page, '@ 引用资源').click();
  await scope(page).getByRole('button', { name: /^SQL ·/ }).click();
  assert.match(await scope(page).locator('pre').last().innerText(), /SELECT id FROM orders/);
  assert.deepEqual(errors, []);
});

test('B04.2 AI page dropdowns in wide, narrow and short windows', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  for (const [width, height] of [[1260, 820], [480, 740], [460, 420]]) {
    await t.test(width + 'x' + height, async t => {
      const page = await openApp(browser, { width, height });
      t.after(() => page.close());
      await connectWorkspace(page);
      const terminal = page.locator('.ws-pane:visible .xterm-helper-textarea');
      await terminal.waitFor();
      await AI(page).click();
      const panel = page.locator('.ai-page');
      await panel.getByRole('heading', { name: 'AI 助手' }).waitFor();
      assert.equal(await terminal.isVisible(), false);
      const model = panel.getByRole('combobox', { name: '模型' });
      const mode = panel.getByRole('combobox', { name: '模式' });
      const mention = button(panel, '@ 引用资源');
      const toggle = button(panel, '模型设置');
      await toggle.waitFor();
      if (process.env.TERMFERRY_OPS_SCREENSHOTS && width === 480) {
        await page.screenshot({ path: process.env.TERMFERRY_OPS_SCREENSHOTS + '/ai-narrow.png' });
      }
      async function openPopup(control, list, following) {
        await control.scrollIntoViewIfNeeded();
        const before = await following.boundingBox();
        await control.click();
        await assertAnchoredPopup(control, list, following, before);
      }
      const context = panel.getByRole('combobox', { name: '会话上下文' });
      await openPopup(context, panel.getByRole('listbox'), panel.locator('.ai-page-content'));
      await context.press('Escape');
      await toggle.click();
      const slider = panel.getByRole('slider', { name: '推理强度' });
      assert.equal(await slider.getAttribute('aria-valuetext'), '高');
      assert.match(await toggle.innerText(), /6.3 Astra/);
      if (process.env.TERMFERRY_OPS_SCREENSHOTS) await page.screenshot({ path: process.env.TERMFERRY_OPS_SCREENSHOTS + '/effort-' + width + '.png' });
      await openPopup(model, panel.getByRole('listbox'), slider);
      assert.doesNotMatch(await panel.getByRole('listbox', { name: '模型' }).innerText(), /https?:\/\//);
      await panel.getByRole('option', { name: 'gpt-4.1-mini', exact: true }).click();
      assert.match(await toggle.innerText(), /4.1 Mini/);
      assert.equal(await slider.count(), 0);
      if (await model.isVisible()) await model.press('Escape');
      await panel.locator('.ai-model-card').waitFor({ state: 'hidden' });
      await openPopup(mode, panel.getByRole('listbox'), button(panel, '发送'));
      await mode.press('ArrowDown');
      await mode.press('Enter');
      assert.match(await mode.innerText(), /只读诊断/);
      await openPopup(mention, panel.locator('.ai-picker'), field(panel));
      const options = panel.locator('.ai-options');
      assert.ok(await options.evaluate(el => el.scrollHeight > el.clientHeight));
      const search = panel.getByRole('textbox', { name: '搜索引用资源' });
      await search.press('ArrowDown');
      await page.keyboard.press('Space');
      assert.ok(await scope(panel).locator('li').count());
      await page.keyboard.press('Escape');
      assert.equal(await field(panel).evaluate(el => el === document.activeElement), true);
      await pick(page, '主机 · fixture-3');
      await pick(page, '主机 · fixture-7');
      await page.keyboard.press('Escape');
      const references = scope(panel).getByRole('list', { name: '已引用资源' });
      const [chips, trigger] = await Promise.all([references.boundingBox(), mention.boundingBox()]);
      assert.equal(await references.getByRole('listitem').count(), 3);
      assert.ok(chips && trigger && chips.x + chips.width <= trigger.x + 1);
      assert.ok(chips.y <= trigger.y + trigger.height && chips.y + chips.height >= trigger.y);
      if (width < 500) {
        const rows = await references.getByRole('listitem').evaluateAll(items =>
          new Set(items.map(item => Math.round(item.getBoundingClientRect().top))).size);
        assert.ok(rows > 1, 'references wrap beside the trigger in narrower windows');
      }
      if (process.env.TERMFERRY_OPS_SCREENSHOTS) {
        await panel.locator('.ai-composer').screenshot({ path: process.env.TERMFERRY_OPS_SCREENSHOTS + '/references-' + width + '.png' });
      }
      await navigateTo(page, '远程工作台');
      await panel.waitFor({ state: 'hidden' });
      await terminal.waitFor();
      await terminal.focus();
      await page.keyboard.press('a');
      assert.deepEqual(await callsTo(page, 'terminalInput'), [['terminalInput', 'a']]);
    });
  }
});

test('terminal preserves printable symbols and control keys alongside its search shortcut', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  for (const [platform, find] of [['MacIntel', 'Meta+f'], ['Win32', 'Control+Shift+f']]) {
    await t.test(platform, async t => {
      const page = await openApp(browser, { width: 1000, height: 700 }, false, platform);
      t.after(() => page.close());
      await connectWorkspace(page);
      const terminal = page.locator('.ws-pane:visible .xterm-helper-textarea');
      const search = page.getByRole('searchbox', { name: '搜索终端输出' });
      await terminal.focus();

      // Press the translated keys. Playwright's Shift+1 reports key "1", unlike a native US layout.
      for (const key of ['!', '@', '"', '|', '+', '{', ':', '?', '>', '<']) await page.keyboard.press(key);
      await page.keyboard.down('Shift');
      await page.keyboard.press('Slash');
      await page.keyboard.press('Slash');
      await page.keyboard.up('Shift');
      await page.keyboard.press('Control+f');
      await page.keyboard.press('Shift+Tab');
      await page.keyboard.press('Control+Shift+ArrowLeft');
      const input = async () => (await callsTo(page, 'terminalInput')).map(([, value]) => value);
      const expected = ['!', '@', '"', '|', '+', '{', ':', '?', '>', '<', '?', '?', '\x06', '\x1b[Z', '\x1b[1;6D'];
      assert.deepEqual(await input(), expected);
      assert.equal(await search.count(), 0);

      await page.keyboard.press(find);
      await search.waitFor();
      assert.deepEqual(await input(), expected, 'local search should not send bytes to the PTY');
      await search.press('Escape');
      assert.equal(await terminal.evaluate(el => el === document.activeElement), true);
    });
  }
});

test('terminal forwards IME punctuation committed before the shifted keydown exactly once', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  const page = await openApp(browser, { width: 1000, height: 700 }, false, 'MacIntel');
  await connectWorkspace(page);
  const terminal = page.locator('.ws-pane:visible .xterm-helper-textarea');
  await terminal.focus();

  // WKWebView with Baidu Wubi commits the punctuation before dispatching the Slash keydown.
  await page.keyboard.down('Shift');
  for (const count of [1, 2]) {
    await terminal.evaluate((textarea, data) => {
      textarea.value += data;
      textarea.dispatchEvent(new InputEvent('input', { data, inputType: 'insertText', bubbles: true, composed: true }));
      textarea.dispatchEvent(new KeyboardEvent('keydown', {
        key: '?', code: 'Slash', keyCode: 229, shiftKey: true, bubbles: true,
      }));
      textarea.dispatchEvent(new KeyboardEvent('keyup', {
        key: '?', code: 'Slash', keyCode: 191, shiftKey: true, bubbles: true,
      }));
    }, '？');
    const sent = (await callsTo(page, 'terminalInput')).map(([, value]) => value);
    assert.deepEqual(sent, Array(count).fill('？'));
  }
  await page.keyboard.up('Shift');
  await page.keyboard.press('a');
  assert.deepEqual(await callsTo(page, 'terminalInput'), [
    ['terminalInput', '？'], ['terminalInput', '？'], ['terminalInput', 'a'],
  ]);
});

test('B05 diagnostic replays, exact navigation, comparison selection and incomplete UTC timeline', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  const page = await openApp(browser, { width: 1330, height: 820 }, true);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  await connectWorkspace(page);
  await switchWorkspace(page, 'west');
  await page.locator('.sidebar-link').filter({ hasText: '数据库' }).click();
  for (const name of ['fixture-db', 'peer-db']) {
    await page.locator('.db-directory-entry').filter({ hasText: name }).dblclick();
    const group = page.locator('.db-directory-catalog:visible details[data-group="TABLE"]');
    await group.locator('summary').click();
    await page.locator('.db-object:visible').first().dblclick();
    await page.locator('.db-grid:visible').waitFor();
  }
  await page.locator('.sidebar-link').filter({ hasText: '工作台' }).click();
  await switchWorkspace(page, 'east');
  await AI(page).click();
  await page.getByRole('combobox', { name: '模式' }).click();
  await page.getByRole('option', { name: '只读诊断' }).click();
  await pick(page, '主机 · east');
  await pick(page, '主机 · west');
  await pick(page, '目录 · /fixture · fixture@east.invalid');
  await pick(page, '数据库 · shop · fixture-db');
  await pick(page, '数据库 · shop · peer-db');
  await button(page, '@ 引用资源').click();
  await field(page).fill('fixture incident');
  await button(page, '发送').click();
  const [[, runId, , grants]] = await callsTo(page, 'RunAgent');
  assert.equal(grants.length, 5);
  const host = grants.find(grant => grant.kind === 'workspace' && grant.serverId === 'east');
  const west = grants.find(grant => grant.kind === 'workspace' && grant.serverId === 'west');
  const disk = grants.find(grant => grant.kind === 'remote_directory');
  const db = grants.find(grant => grant.connectionId === 'fixture-db');
  const peer = grants.find(grant => grant.connectionId === 'peer-db');
  assert.ok(host && west && disk && db && peer);
  const resource = grant => ({ handle: 'fixture-' + (grant.connectionId || grant.workspaceId), serverId: grant.serverId,
    account: grant.account, kind: grant.kind, resourceId: grant.kind === 'database' ?
      [grant.connectionId, grant.database, grant.schema].join('/') : grant.resourceId });
  function item(id, tool, grant, args, content, extra = {}) {
    return { id, callId: id, tool, source: resource(grant), status: 'succeeded', at: '2026-12-18T00:10:00Z',
      view: { workspaceId: grant.workspaceId, arguments: JSON.stringify(args), snapshot: JSON.stringify(content), ...extra } };
  }
  const window = { from: '2026-12-18T00:00:00Z', until: '2026-12-18T00:05:00Z' };
  function section(source, data, extra = {}) {
    return { source, time: '2026-12-18T00:10:00Z', zone: 'UTC', missing: [], truncated: false, data, ...extra };
  }
  const containerId = 'a'.repeat(64);
  const hostArgs = { containerId, window };
  function docker(id, grant, name, timestamp, message, extra = {}) {
    return item(id, 'ssh.diagnose', grant, hostArgs, {
      containers: section('Docker ps', { containers: [{ id: containerId, name, image: name }] }),
      logs: section('Docker logs', timestamp + ' ' + message, { window }),
      ...extra,
    });
  }
  const evidence = [
    docker('E1', west, 'nginx', '2026-12-18T08:00:01+08:00', 'proxy timeout', {
      host: section('Linux /proc and df', { collectedAt: '2026-12-18T00:10:05Z' }, {
        observedFrom: '2026-12-18T00:10:00Z', observedUntil: '2026-12-18T00:10:01Z',
      }),
      trend: section('TermFerry collector', [{ time: Date.parse('2026-12-18T00:01:00Z'), cpu: 23 }], {
        window, missing: ['missing interval: 00:02–00:05'],
      }),
    }),
    docker('E2', host, 'backend-app', '2026-12-17T19:00:02-05:00', 'app timeout'),
    docker('E3', host, 'redis', '2026-12-18T00:00:03Z', 'cache slowdown'),
    item('E4', 'database.slow_queries', db, {}, { observations: [{ at: '2026-12-18T00:00:04Z', durationMs: 900 }] }),
    item('E5', 'disk.scan', disk, {}, section('remote filesystem', { largestFiles: [
      { path: '/fixture/error.log', sizeBytes: 200 }, { path: '/ungranted/private.log', sizeBytes: 300 },
    ] })),
    item('E6', 'database.compare', db, { sourceTable: 'orders', targetTable: 'orders_copy' }, { changes: [] },
      { peerWorkspaceId: peer.workspaceId, peerSource: resource(peer) }),
    item('E7', 'database.query', db, { table: 'orders', columns: ['id'], limit: 10 }, { rows: [['1']] }),
    { ...docker('E8', host, 'missing', '2026-12-18T00:00:00', 'no offset'), status: 'failed', error: 'offline' },
  ];
  await page.evaluate(([id, evidence]) => window.fixtureFinish([id, { status: 'completed', answer: 'fixture answer',
    evidence, remaining: ['database wait reason'] }]), [runId, evidence]);
  const timeline = page.locator('.diagnostic-timeline');
  await timeline.getByText(/proxy timeout/).waitFor();
  const timelineText = await timeline.innerText();
  assert.ok(timelineText.indexOf('proxy timeout') < timelineText.indexOf('app timeout'));
  assert.ok(timelineText.indexOf('app timeout') < timelineText.indexOf('cache slowdown'));
  assert.match(timelineText, /2026-12-18T00:00:01\.000Z/);
  assert.match(timelineText, /时钟偏移估计 5000 ms/);
  assert.match(timelineText, /missing interval/);
  assert.match(timelineText, /时间待核实/);
  assert.match(timelineText, /待验证/);
  assert.doesNotMatch(timelineText, /CPU 0%/);
  const card = id => page.locator('.diagnostic-card').filter({ has: page.locator('summary').filter({ hasText: new RegExp('^' + id + ' ·') }) });
  async function show(id) {
    const element = card(id);
    if (!(await element.evaluate(el => el.open))) await element.locator('summary').first().click();
    return element;
  }
  const diskCard = await show('E5');
  assert.equal(await diskCard.getByRole('button', { name: '定位文件' }).count(), 1);
  await diskCard.getByRole('button', { name: '定位文件' }).click();
  await page.locator('.ws-pane:visible .tree-row[aria-selected="true"]').filter({ hasText: 'error.log' }).waitFor();
  assert.equal((await callsTo(page, 'SetDefaultPath')).length, 0);
  await AI(page).click();
  await (await show('E1')).getByRole('button', { name: '打开原始日志' }).click();
  await page.getByLabel('诊断证据回放').getByLabel('容器日志').waitFor();
  assert.match(await page.getByLabel('容器日志').innerText(), /proxy timeout/);
  await button(page, '返回工作台').click();
  await switchWorkspace(page, 'east');
  await AI(page).click();
  await (await show('E1')).getByRole('button', { name: '打开资源趋势' }).click();
  await page.getByLabel('诊断证据回放').getByText('missing interval: 00:02–00:05', { exact: false }).waitFor();
  await button(page, '返回工作台').click();
  await switchWorkspace(page, 'east');
  await AI(page).click();
  await (await show('E1')).getByRole('button', { name: '打开服务器监控' }).click();
  await page.getByText('原始指标回放').waitFor();
  await switchWorkspace(page, 'east');
  await AI(page).click();
  await (await show('E7')).getByRole('button', { name: '打开原始查询或表' }).click();
  await page.locator('.cm-content:visible').waitFor();
  assert.match(await page.locator('.cm-content:visible').innerText(), /SELECT `id` FROM `shop`\.`orders` LIMIT 11/);
  assert.equal((await callsTo(page, 'RunDatabaseQuery')).length, 0);
  await page.locator('.sidebar-link').filter({ hasText: '工作台' }).click();
  await switchWorkspace(page, 'east');
  await AI(page).click();
  await (await show('E6')).getByRole('button', { name: '打开数据库对比' }).click();
  const compare = page.locator('.db-compare-panel:visible');
  await compare.getByRole('button', { name: '开始比较' }).waitFor();
  assert.equal(await compare.getByText('源端', { exact: true }).count(), 1);
  const fields = compare.locator('.db-compare-endpoint input');
  assert.deepEqual(await fields.evaluateAll(inputs => inputs.map(input => input.value)), ['shop', 'orders', 'shop', 'orders_copy']);
  assert.equal((await callsTo(page, 'CompareDatabaseData')).length, 0);
  await compare.getByRole('button', { name: '开始比较' }).click();
  const checked = compare.getByRole('checkbox', { name: '选择操作 1' });
  await checked.waitFor();
  assert.equal(await checked.isChecked(), false);
  await checked.check();
  assert.equal(await checked.isChecked(), true);
  await checked.uncheck();
  assert.equal(await checked.isChecked(), false);
  const [[, input]] = await callsTo(page, 'CompareDatabaseData');
  assert.equal(input.source.connectionId, 'fixture-db');
  assert.equal(input.target.connectionId, 'peer-db');
  assert.equal(input.source.table, 'orders');
  assert.equal(input.target.table, 'orders_copy');
  const writes = await page.evaluate(() => window.fixtureCalls.filter(([name]) =>
    /^(Write|Delete|RunDatabaseQuery|Apply|Execute|SetWorkspaceDefaultPath|SetDefaultPath|terminalInput)/.test(name)));
  assert.deepEqual(writes, []);
  assert.deepEqual(errors, []);
});

test('F02 desktop permissions are resource-specific, one-run and absent from model input', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  const page = await openApp(browser, { width: 1160, height: 760 });
  await connectWorkspace(page);
  await AI(page).click();
  await page.getByRole('combobox', { name: '模式' }).click();
  await page.getByRole('option', { name: '执行（逐次审批）' }).click();
  await pick(page, '主机 · east');
  await pick(page, '目录 · /fixture · fixture@east.invalid');
  await button(page, '@ 引用资源').click();
  const groups = page.locator('.ai-authorization fieldset');
  const host = groups.first(), dir = groups.last();
  assert.equal(await groups.locator('button[aria-pressed=true]').filter({ hasText: '只读' }).count(), 2);
  await button(host, '协作').click();
  await button(host, '1 分钟').click();
  await host.getByLabel('Shell', { exact: true }).check();
  assert.equal(await host.getByLabel('提权').isChecked(), false);
  assert.equal(await host.getByLabel('写入').isChecked(), false);
  await button(dir, '自主').click();
  await dir.getByLabel('写入').check();
  await dir.getByLabel('相对路径').fill('fixture.txt');
  await dir.getByLabel(/完整文件内容/).fill('fixture-private-content');
  for (const width of [1160, 580]) {
    await page.setViewportSize({ width, height: 620 });
    assert.ok(await page.locator('.ai-composer').evaluate(el => el.scrollWidth <= el.clientWidth + 1));
    await button(dir, '3 分钟').click();
  }
  await field(page).fill('fixture');
  const before = await page.evaluate(() => Date.now());
  await button(page, '发送').click();
  const [[, firstID, input, grants]] = await callsTo(page, 'RunAgent');
  assert.equal(JSON.stringify(input).includes('fixture-private-content'), false);
  assert.deepEqual(grants.map(({ authorization: a }) => [a.mode, a.shell, a.write, a.elevate, a.release]),
    [['collaborative', true, false, false, false], ['autonomous', false, true, false, false]]);
  assert.equal(grants[1].authorization.content, 'fixture-private-content');
  assert.ok(Math.abs(grants[0].authorization.expiresAt - before - 60000) < 3000);
  assert.equal(grants[1].authorization.expiresAt - grants[0].authorization.expiresAt, 120000);
  await button(page, '停止').click();
  await messages(page).getByText('fixture canceled').waitFor();
  assert.deepEqual(await callsTo(page, 'CancelAgentRun'), [['CancelAgentRun', firstID]]);
  assert.equal((await callsTo(page, 'RunAgent')).length, 1, 'stopping must not submit another run');
  await button(host, '只读').waitFor();
  assert.equal(await groups.locator('button[aria-pressed=true]').filter({ hasText: '只读' }).count(), 2);
  await button(page, '发送').click();
  const runs = await callsTo(page, 'RunAgent');
  assert.equal(runs.length, 2);
  assert.notEqual(runs[1][1], firstID);
  assert.equal(runs[1][3].length, 2);
  assert.ok(runs[1][3].every(item => !item.authorization));
});

test('AI image picker, paste, drop, preview, draft isolation, retry and next message', async t => {
  const browser = await browserType.launch();
  t.after(() => browser.close());
  const page = await openApp(browser, { width: 1280, height: 800 });
  await connectWorkspace(page);
  await navigateTo(page, '巡检');
  await page.locator('.inspection-check').first().waitFor();
  await page.setViewportSize({ width: 480, height: 740 });
  const screenshot = await page.locator('.inspection-check').first().screenshot();
  await page.setViewportSize({ width: 1280, height: 800 });
  await AI(page).click();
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
  for (const name of ['模型', '模式']) {
    if (name === '模型') await button(form, '模型设置').click();
    const control = form.getByRole('combobox', { name });
    await control.scrollIntoViewIfNeeded();
    const upload = button(form, '上传图片');
    const before = await upload.boundingBox();
    await control.click();
    const list = form.getByRole('listbox');
    await assertAnchoredPopup(control, list, upload, before);
    await list.getByRole('option').last().click();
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
