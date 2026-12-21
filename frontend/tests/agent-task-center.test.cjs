const { test } = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { chromium } = require('playwright');

const assets = buildSync({
    stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
      import { createRoot } from 'react-dom/client';
      import GlobalTaskCenter from '../src/components/GlobalTaskCenter';
      import { applyLanguage } from '../src/i18n';
      import '../src/style.css';
      import '../src/workspace/AIWorkspace.css';
      applyLanguage('zh-CN');
      const grant = { kind:'remote_directory', workspaceId:'workspace', serverId:'fixture', account:'tester', resourceId:'/isolated' };
      window.tasks = [{ id:'first', goal:'fixture 0', status:'waiting_approval', active:true, plan:['Review change'], selections:[grant],
        steps:[{ name:'files.write', arguments:'path="file.txt"', resource:0, peer:-1, status:'waiting_approval', remote:false }],
        log:[{ at:new Date().toISOString(), status:'waiting_approval' }] }];
      for (let i = 1; i <= 18; i++) window.tasks.push({ ...window.tasks[0], id:'task'+i, goal:'fixture '+i, status:'failed', active:false });
      window.controls = [];
      window.go = { main: { App: {
        ListAgentTasks: async () => JSON.parse(JSON.stringify(window.tasks)),
        ListWorkspaceTransfers: async () => [],
        FileSyncProgress: async () => ({ state: 'idle' }),
        ListFileSyncTasks: async () => [],
        ListDatabaseBackupJobs: async () => [],
        ControlAgentTask: async (id, command, plan) => {
          window.controls.push([id, command, plan]);
          const task = window.tasks.find(item => item.id === id);
          if (command === 'pause') task.status = 'paused';
          if (command === 'edit') task.plan = [plan];
        },
        ResumeAgentTask: async (id, grants) => { window.controls.push([id, 'resume']); window.lastGrants = grants; },
      } } };
      createRoot(document.getElementById('root')).render(<GlobalTaskCenter grants={[grant]} onNavigate={action => {
        window.located = action;
        return true;
      }} />);
    ` },
    bundle: true, write: false, outdir: 'out', jsx: 'automatic', loader: { '.svg': 'dataurl' },
}).outputFiles;

test('task center scrolls through history and exposes lifecycle and resource controls', async t => {
  const browser = await chromium.launch();
  t.after(() => browser.close());
  for (const [width, height] of [[1100, 740], [340, 520], [420, 420]]) {
    const page = await browser.newPage({ viewport: { width, height } });
    page.setDefaultTimeout(6000);
    await page.setContent('<main id="root" style="height:95vh;display:flex;flex-direction:column"></main>');
    await page.addStyleTag({ content: assets.find(file => file.path.endsWith('.css')).text });
    await page.addScriptTag({ content: assets.find(file => file.path.endsWith('.js')).text });
    const list = page.getByRole('list');
    await list.waitFor();
    assert.equal(await page.locator('.task-page').evaluate(element => element.scrollHeight > element.clientHeight), true);
    const last = list.getByRole('button', { name: /^fixture 18\b/ });
    await last.click();
    await page.getByRole('heading', { name: 'fixture 18' }).waitFor();
    await page.getByRole('button', { name: '修改计划' }).click();
    await page.getByRole('textbox', { name: '执行计划' }).fill('Revised fixture plan');
    await page.getByRole('button', { name: '保存计划' }).click();
    await page.getByText('Revised fixture plan', { exact: true }).waitFor();
    await page.getByRole('button', { name: '重试' }).click();
    await page.getByText('files.write', { exact: false }).click();
    await page.getByRole('button', { name: '定位资源' }).click();
    assert.deepEqual(await page.evaluate(() => window.controls.slice(-2)),
      [['task18', 'edit', 'Revised fixture plan'], ['task18', 'resume']]);
    assert.equal(await page.evaluate(() => window.located.path), '/isolated/file.txt');
    await page.getByRole('button', { name: '返回任务列表' }).click();
    await list.getByRole('button', { name: /^fixture 0\b/ }).click();
    await page.getByRole('button', { name: '暂停', exact: true }).click();
    await page.getByRole('status').filter({ hasText: '已暂停 · 有在途步骤' }).waitFor();
    await page.close();
  }
});

test('task center keeps one-run grants scoped when returning to another task', async t => {
  const { testDOM } = require('./test-dom.cjs');
  const { window } = testDOM('<main><div id="root"></div></main>', {
    url: 'https://fixture.invalid/', runScripts: 'outside-only', pretendToBeVisual: true,
  });
  t.after(() => window.close());
  window.eval(assets.find(file => file.path.endsWith('.js')).text);
  const find = (selector, text) => [...window.document.querySelectorAll(selector)].find(node => node.textContent === text);
  async function until(check) {
    for (let i = 0; i < 100; i++) {
      const result = check();
      if (result) return result;
      await new Promise(resolve => setTimeout(resolve, 20));
    }
    assert.fail('task center did not update');
  }
  const row = title => [...window.document.querySelectorAll('.task-page-row')]
    .find(node => node.querySelector('strong')?.textContent === title);
  await until(() => row('fixture 18')).then(button => button.click());
  await until(() => find('h3', 'fixture 18'));
  await until(() => find('button', '定位资源')).then(button => button.click());
  assert.equal(window.located.path, '/isolated/file.txt');
  find('button', '协作').click();
  const write = await until(() => window.document.querySelector('.ai-grant-row input'));
  write.click();
  await until(() => window.document.querySelectorAll('.ai-grant-row input').length === 2);
  find('button', '重试').click();
  await until(() => window.controls.some(([id, command]) => id === 'task18' && command === 'resume'));
  assert.equal(window.lastGrants[0].authorization.mode, 'collaborative');
  assert.equal(window.lastGrants[0].authorization.write, true);
  await until(() => !find('button', '重试').disabled && find('button', '只读').getAttribute('aria-pressed') === 'true');
  find('button', '重试').click();
  await until(() => window.lastGrants[0].authorization === undefined);
  find('button', '返回任务列表').click();
  await until(() => row('fixture 0')).then(button => button.click());
  await until(() => find('button', '暂停')).then(button => button.click());
  await until(() => window.document.querySelector('[role=status]')?.textContent.includes('已暂停 · 有在途步骤'));
});
