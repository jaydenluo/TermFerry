const { test } = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { chromium, webkit } = require('playwright');

const { outputFiles } = buildSync({
  stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
    import { createRoot } from 'react-dom/client';
    import { useState } from 'react';
    import '../src/style.css';
    import FileSyncPanel from '../src/components/FileSyncPanel';
    import FileTree from '../src/workspace/FileTree';
    import { ContextMenuProvider } from '../src/components/ContextMenu';
    import { ToastProvider } from '../src/components/Toast';
    import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
    import { applyLanguage } from '../src/i18n';

    applyLanguage('zh-CN');
    const task = {
      id: 'upload-task', name: '上传测试', direction: 'left', policy: 'update', transport: 'sftp',
      left: { serverId: 'host', path: '/srv/example' }, right: { serverId: '', path: '/local/example' },
    };
    const download = { ...task, id: 'download-task', name: '下载测试', direction: 'right' };
    const mirror = { ...task, id: 'mirror-task', name: '镜像测试', policy: 'mirror', deleteTargetOnly: true };
    let progress = { id: '', state: '', errors: [] };
    window.requests = [];
    window.savedTaskIds = [];
    window.openedFiles = [];
    window.terminalDirectories = [];
    window.runtime = { EventsOnMultiple: () => () => {} };
    window.go = { main: { App: {
      ListFileSyncTasks: async () => [task, download, mirror],
      SaveFileSyncTask: async chosen => {
        window.savedTaskIds.push(chosen.id);
        return { ...chosen, id: chosen.id || 'new-task' };
      },
      LastFileSyncComparison: async () => ({}),
      FileSyncProgress: async () => progress,
      ListFileSyncBackups: async () => [{ id: 'backup-1', runId: 'old-run', path: 'assets/site.css', createdAt: '2026-12-20T01:00:00Z' }],
      ListFileSyncUploadEntries: async (_, directory) => {
        window.requests.push(['list', directory]);
        return directory === '.' ? [{ name: 'assets', directory: true }, { name: 'app.js', directory: false }]
          : [{ name: 'images', directory: true }, { name: 'site.css', directory: false }];
      },
      ListFileSyncGitChanges: async () => [{ path: 'app.js', status: ' M' }, { path: 'assets/site.css', status: '??' }],
      RestoreFileSyncBackup: async (chosen, id) => { window.requests.push(['restore', chosen.id, id]); },
      PreviewFileSync: async () => {
        window.requests.push(['compare']);
        return { id: 'mirror-preview', leftRoot: '/local/example', rightRoot: '/srv/example',
          changes: [{ path: 'old.txt', action: 'delete', direction: 'left', bytes: 0, right: { bytes: 6, modified: '2026-12-20T00:00:00Z' } }] };
      },
      StartFileSyncUpload: async (chosen, directory) => {
        window.requests.push(['upload', chosen.id, directory]);
        progress = { id: 'upload-1', taskId: task.id, uploadDirectory: directory,
          state: 'running', completed: 0, total: 1, bytes: 10485760, totalBytes: 20971520,
          method: 'sftp', speed: 2097152, average: 1048576, eta: 10, resumed: 8388608, errors: [] };
        return progress;
      },
      StartFileSyncFiles: async (chosen, paths) => {
        window.requests.push(['files', chosen.id, paths]);
        progress = { id: 'upload-2', taskId: task.id, uploadFiles: paths.length,
          state: 'success', completed: paths.length, total: paths.length, bytes: 8, totalBytes: 8, errors: [] };
        return progress;
      },
      ListRemoteDir: async (_, path) => path === '/srv/docs'
        ? [{ path: '/srv/docs/test.txt', name: 'test.txt', isDir: false, size: 12 }]
        : path === '/other' ? [{ path: '/other/photo.png', name: 'photo.png', isDir: false, size: 12 }] : [
        ...['README', '.env', 'logo.PNG', 'bundle.tar.gz', 'archive.ZIP', 'program.exe'].map(name =>
          ({ name, path: '/srv/' + name, isDir: false, size: 12 })),
        { path: '/srv/docs', name: 'docs', isDir: true, size: 0 },
        { path: '/srv/notes.txt', name: 'notes.txt', isDir: false, size: 10 }],
    } } };
    const servers = [{ id: 'host', alias: '测试服务器', host: 'fixture' }];
    function Harness() {
      const [draft, setDraft] = useState();
      const [activeFilePath, setActiveFilePath] = useState();
      window.switchFile = setActiveFilePath;
      const [syncActive, setSyncActive] = useState(true);
      return <>
        <button type="button" onClick={() => setSyncActive(false)}>打开远程目录测试</button>
        {!syncActive && <FileTree activeFilePath={activeFilePath} serverId="host" workspaceId="workspace-1" homeDir="/srv"
          onCreateSyncTask={(path) => { setDraft({ serverId: 'host', path }); setSyncActive(true); }}
          onNavigate={async () => { window.changedDefault = true; }} onOpenFile={path => window.openedFiles.push(path)} onNotify={() => {}}
          onTransferQueued={() => {}} hasTerminal onTerminalDirectory={(path, create) => window.terminalDirectories.push([path, create])} onPathChange={() => {}} />}
        <FileSyncPanel active={syncActive} servers={servers} draftTarget={draft} onDraftOpened={() => setDraft(undefined)} />
      </>;
    }
    createRoot(document.getElementById('fixture')).render(
      <ToastProvider><ContextMenuProvider><ConfirmationProvider>
        <Harness />
      </ConfirmationProvider></ContextMenuProvider></ToastProvider>,
    );
  ` },
  bundle: true, write: false, outdir: 'out', jsx: 'automatic',
});

async function openSyncPage(browser, width, height) {
  const page = await browser.newPage({ viewport: { width, height } });
  page.setDefaultTimeout(6000);
  await page.setContent('<!doctype html><div id="fixture" style="display:flex; height:100vh"></div>');
  await page.addStyleTag({ content: outputFiles.find(file => file.path.endsWith('.css')).text });
  await page.addScriptTag({ content: outputFiles.find(file => file.path.endsWith('.js')).text });
  return page;
}

test('file selection, Git changes and backup restore use the selected paths', async t => {
  const browser = await (process.env.TERMFERRY_LAYOUT === 'webkit' ? webkit : chromium).launch();
  t.after(() => browser.close());
  for (const [width, height] of [[1060, 750], [390, 650]]) {
    const page = await openSyncPage(browser, width, height);
    try {
      const tree = page.getByRole('region', { name: '本机目录' });
      const app = tree.getByRole('checkbox', { name: 'app.js', exact: true });
      await app.focus();
      await tree.getByText('app.js', { exact: true }).click({ button: 'right' });
      await page.getByRole('menuitem', { name: '同步更新' }).click();
      await tree.getByRole('button', { name: 'assets', exact: true }).click();
      await app.check();
      await tree.getByRole('checkbox', { name: 'site.css', exact: true }).check();
      await tree.getByRole('button', { name: '上传所选文件（2）', exact: true }).click();
      await tree.getByRole('button', { name: 'Git 改动', exact: true }).click();
      await tree.getByRole('checkbox', { name: 'assets/site.css', exact: true }).check();
      await tree.getByRole('button', { name: '上传所选 Git 改动（1）', exact: true }).click();
      const backups = page.getByRole('region', { name: '覆盖备份记录' });
      await backups.locator('summary').click();
      await backups.getByRole('button', { name: '恢复文件' }).click();
      await page.getByRole('dialog', { name: '恢复远程文件' }).getByRole('button', { name: '恢复文件' }).click();
      await page.getByText('已恢复远程文件「assets/site.css」。').waitFor();
      const requests = await page.evaluate(() => window.requests.filter(([action]) => action !== 'list'));
      assert.deepEqual(requests, [
        ['files', 'upload-task', ['app.js']],
        ['files', 'upload-task', ['app.js', 'assets/site.css']],
        ['files', 'upload-task', ['assets/site.css']],
        ['restore', 'upload-task', 'backup-1'],
      ]);
    } finally {
      await page.close();
    }
  }
});

test('remote directory menu opens a task draft with the destination selected', async t => {
  const browser = await (process.env.TERMFERRY_LAYOUT === 'webkit' ? webkit : chromium).launch();
  t.after(() => browser.close());
  const page = await openSyncPage(browser, 1060, 750);
  await page.getByRole('button', { name: '打开远程目录测试' }).click();
  await page.getByText('docs', { exact: true }).click({ button: 'right' });
  await page.getByRole('menuitem', { name: '创建同步任务…' }).click();
  const dialog = page.locator('dialog.sync-task-dialog');
  await dialog.getByRole('heading', { name: '新建任务' }).waitFor();
  await dialog.waitFor();
  assert.equal(await dialog.getByRole('radio', {name: '智能传输'}).isChecked(), true);
  assert.equal(await dialog.getByRole('textbox', { name: '右侧目录' }).inputValue(), '/srv/docs');
  assert.match(await dialog.getByRole('combobox', { name: '右侧位置' }).innerText(), /测试服务器/);
  assert.equal(await dialog.getByRole('textbox', { name: '左侧目录' }).inputValue(), '');
  await dialog.getByRole('textbox', { name: '左侧目录' }).fill('/local/new-project');
  await dialog.getByRole('checkbox', { name: /覆盖前备份远程文件/ }).check();
  await dialog.getByRole('button', { name: '仅保存' }).click();
  await page.getByRole('heading', { name: '编辑任务' }).waitFor();
  await dialog.getByRole('button', { name: '保存并关闭' }).click();
  await dialog.waitFor({ state: 'hidden' });
  assert.deepEqual(await page.evaluate(() => window.savedTaskIds), ['', 'new-task']);
});

test('task selection and task creation remain available while comparison continues in background', async t => {
  const browser = await (process.env.TERMFERRY_LAYOUT === 'webkit' ? webkit : chromium).launch();
  t.after(() => browser.close());
  const page = await openSyncPage(browser, 1060, 750);
  await page.evaluate(() => {
    window.go.main.App.PreviewFileSync = () => new Promise(resolve => { window.resolvePreview = resolve; });
  });
  await page.getByRole('button', { name: '比较并预览' }).click();
  await page.getByRole('heading', { name: '目录扫描' }).waitFor();
  const taskRows = page.locator('.sync-task-list .sync-task');
  assert.equal(await taskRows.nth(1).isEnabled(), true);
  await taskRows.nth(1).click();
  await page.getByRole('heading', { name: '下载测试' }).waitFor();
  const create = page.getByRole('button', { name: '新建任务' });
  assert.equal(await create.isEnabled(), true);
  await create.click();
  const dialog = page.getByRole('dialog', { name: '新建任务' });
  await dialog.waitFor();
  assert.equal(await page.getByText(/正在后台比较任务「上传测试」/).count(), 1);
  await page.evaluate(() => window.resolvePreview({
    id: 'background-preview', leftRoot: '/local/example', rightRoot: '/srv/example',
    changes: [{ path: 'late-result.txt', action: 'copy', bytes: 10 }],
  }));
  await dialog.getByRole('button', { name: '取消' }).click();
  await page.waitForTimeout(50);
  assert.equal(await page.getByRole('heading', { name: '下载测试' }).count(), 1);
  assert.equal(await page.getByRole('heading', { name: '同步预览' }).count(), 0);
});

test('mirror task can preselect target-only deletions while keeping final confirmation', async t => {
  const browser = await (process.env.TERMFERRY_LAYOUT === 'webkit' ? webkit : chromium).launch();
  t.after(() => browser.close());
  const page = await openSyncPage(browser, 1060, 750);
  await page.locator('.sync-task-list .sync-task').nth(2).click();
  await page.getByRole('button', { name: '编辑任务' }).click();
  const dialog = page.getByRole('dialog', { name: '编辑任务' });
  await dialog.getByRole('radio', { name: '文件镜像' }).check();
  const setting = dialog.getByRole('checkbox', { name: /预览时自动勾选目标侧独有文件删除/ });
  assert.equal(await setting.isChecked(), true);
  await setting.check();
  await dialog.getByRole('button', { name: '仅保存' }).click();
  await dialog.getByRole('heading', { name: '编辑任务' }).waitFor();
  await dialog.getByRole('button', { name: '保存并关闭' }).click();
  await dialog.waitFor({ state: 'hidden' });

  await page.getByRole('button', { name: '比较并预览' }).click();
  await page.getByRole('button', { name: '同步所选（1）' }).waitFor();
  await page.getByRole('button', { name: /收起删除项/ }).waitFor();
  await page.getByRole('button', { name: '同步所选（1）' }).click();
  await page.getByRole('alertdialog', { name: '确认删除' }).waitFor();
  assert.match(await page.locator('#sync-delete-confirmation-message').innerText(), /删除 1 个选中的文件/);
});

test('directory context menu starts a scoped upload without comparing first', async t => {
  const browser = await (process.env.TERMFERRY_LAYOUT === 'webkit' ? webkit : chromium).launch();
  t.after(() => browser.close());
  for (const [width, height] of [[1060, 750], [390, 650]]) {
    const page = await browser.newPage({ viewport: { width, height } });
    page.setDefaultTimeout(6000);
    try {
      await page.setContent('<!doctype html><div id="fixture" style="display:flex; height:100vh"></div>');
      await page.addStyleTag({ content: outputFiles.find(file => file.path.endsWith('.css')).text });
      await page.addScriptTag({ content: outputFiles.find(file => file.path.endsWith('.js')).text });
      const tree = page.getByRole('region', { name: '本机目录' });
      await tree.getByRole('button', { name: 'assets', exact: true }).click();
      const images = tree.getByRole('button', { name: 'images', exact: true });
      await images.click({ button: 'right' });
      await page.getByRole('menuitem', { name: '同步更新' }).click();
      await page.getByRole('heading', { name: '正在同步更新' }).waitFor();
      await page.getByText(/SFTP 加速 · 当前 2.0 MB\/s · 平均 1.0 MB\/s · 剩余约 10 秒 · 已复用 8.0 MB/).waitFor();
      assert.deepEqual(await page.evaluate(() => window.requests), [
        ['list', '.'], ['list', 'assets'], ['upload', 'upload-task', 'assets/images'],
      ]);
      assert.equal(await page.getByRole('button', { name: '停止同步' }).count(), 1);
    } finally {
      await page.close();
    }
  }
});

test('remote tree selects on click and opens text and images on double click', async t => {
  const browser = await (process.env.TERMFERRY_LAYOUT === 'webkit' ? webkit : chromium).launch();
  t.after(() => browser.close());
  const page = await openSyncPage(browser, 1060, 750);
  await page.getByRole('button', { name: '打开远程目录测试' }).click();
  const row = name => page.getByRole('treeitem').filter({ hasText: name });
  const docs = row('docs');
  await docs.click();
  assert.equal(await docs.getAttribute('aria-selected'), 'true');
  await row('test.txt').waitFor();
  assert.equal(await docs.getAttribute('aria-expanded'), 'true');
  const caret = docs.locator('.tree-caret');
  await caret.click();
  await row('test.txt').waitFor({ state: 'hidden' });
  assert.equal(await docs.getAttribute('aria-expanded'), 'false');
  assert.deepEqual(await page.evaluate(() => window.terminalDirectories), []);
  await docs.dblclick();
  await row('test.txt').waitFor();
  await docs.dblclick();
  assert.equal(await docs.getAttribute('aria-expanded'), 'true');
  assert.deepEqual(await page.evaluate(() => window.terminalDirectories),
    [['/srv/docs', false], ['/srv/docs', false]]);
  await docs.click();
  assert.equal(await docs.getAttribute('aria-expanded'), 'false');
  await row('notes.txt').click();
  await row('README').click({ modifiers: ['ControlOrMeta'] });
  assert.equal(await page.locator('[role=treeitem][aria-selected=true]').count(), 2);
  for (const name of ['bundle.tar.gz', 'archive.ZIP', 'program.exe']) {
    await row(name).dblclick();
    await row(name).press('Enter');
  }
  assert.deepEqual(await page.evaluate(() => window.openedFiles), []);
  for (const name of ['README', '.env', 'logo.PNG']) await row(name).dblclick();
  await row('notes.txt').press('Enter');
  assert.deepEqual(await page.evaluate(() => window.openedFiles),
    ['/srv/README', '/srv/.env', '/srv/logo.PNG', '/srv/notes.txt']);
});

test('active file reveals the tree row without changing focus or server defaults', async t => {
  const browser = await (process.env.TERMFERRY_LAYOUT === 'webkit' ? webkit : chromium).launch();
  t.after(() => browser.close());
  const page = await openSyncPage(browser, 1060, 750);
  const button = page.getByRole('button', { name: '打开远程目录测试' });
  await button.click();
  const select = async path => {
    await page.evaluate(path => window.switchFile(path), path);
    await page.locator('[role=treeitem][aria-selected=true]').filter({ hasText: path.split('/').pop() }).waitFor();
  };
  await button.focus();
  await select('/srv/docs/test.txt');
  assert.equal(await button.evaluate(el => document.activeElement === el), true);
  await select('/srv/README');
  await page.getByRole('treeitem').filter({ hasText: 'docs' }).click();
  await select('/srv/docs/test.txt');
  await select('/other/photo.png');
  await select('/srv/notes.txt');
  assert.equal(await page.evaluate(() => Boolean(window.changedDefault)), false);
  assert.deepEqual(await page.evaluate(() => window.openedFiles), []);
});

test('remote upload picks local files and folders once and queues them in the right-clicked directory', async t => {
  const browser = await (process.env.TERMFERRY_LAYOUT === 'webkit' ? webkit : chromium).launch();
  t.after(() => browser.close());
  const page = await openSyncPage(browser, 1060, 750);
  await page.getByRole('button', { name: '打开远程目录测试' }).click();
  await page.evaluate(() => {
    window.picks = [];
    window.transfers = [];
    window.go.main.App.PickLocalUploadItems = async title => {
      window.picks.push(title);
      return window.selection;
    };
    window.go.main.App.EnqueueWorkspaceTransfer = async (...args) => window.transfers.push(args);
    window.go.main.App.ListLocalUploadItems = async () => ({
      path:'/local', parent:'/', items:[{name:'assets',path:'/local/assets',folder:true}],
    });
  });
  const pick = async (target, selection) => {
    await page.evaluate(items => { window.selection = items; }, selection);
    await target.click({button:'right'});
    await page.getByRole('menuitem', {name:'上传…', exact:true}).click();
  };
  const docs = page.getByRole('treeitem').filter({hasText:'docs'});
  const file = {path:'/local/测试 file.txt',folder:false};
  const folder = {path:'/local/assets',folder:true};
  await pick(docs, [file, folder]);
  await page.waitForFunction(() => window.transfers.length === 2);
  assert.equal(await page.getByRole('dialog').count(), 0);
  await pick(docs, []);
  await pick(page.getByRole('treeitem').filter({hasText:'README'}), [file]);
  await page.waitForFunction(() => window.transfers.length === 3);
  assert.deepEqual(await page.evaluate(() => window.picks), [
    '上传文件和文件夹到 /srv/docs', '上传文件和文件夹到 /srv/docs', '上传文件和文件夹到 /srv',
  ]);
  assert.deepEqual(await page.evaluate(() => window.transfers), [
    ['workspace-1', 'upload', file.path, '/srv/docs', false],
    ['workspace-1', 'upload', folder.path, '/srv/docs', true],
    ['workspace-1', 'upload', file.path, '/srv', false],
  ]);
  await pick(docs, null);
  const fallback = page.getByRole('dialog', {name:'选择要上传的文件和文件夹'});
  await fallback.getByRole('checkbox', {name:'assets'}).check();
  await fallback.getByRole('button', {name:'上传 (1)'}).click();
  await page.waitForFunction(() => window.transfers.length === 4);
  assert.deepEqual(await page.evaluate(() => window.transfers[3]), ['workspace-1', 'upload', folder.path, '/srv/docs', true]);
});
