// Optional Playwright regression. Real PostgreSQL and SSH are exercised in Go.
const test = require('node:test');
const assert = require('node:assert/strict');

const { buildSync } = require('esbuild');

function buildPanel() {
  return buildSync({
    stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
      import { act } from 'react';
      window.act = act;
      import { createRoot } from 'react-dom/client';
      import '../src/style.css';
      import '../src/workspace/database/DatabaseWorkspace.css';
      import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
      import Panel from '../src/workspace/database/DatabaseBackupPanel';
      const root = createRoot(document.querySelector('#panel'));
      let saved;
      window.go = { main: { App: {
        ListDatabaseBackupPresets: async id => saved?.profileId === id ? [saved] : [],
        ListDatabaseBackupJobs: async () => [],
        PickLocalFolder: async () => '/tmp/backups',
        SaveDatabaseBackupPreset: async (_, item) => {
          if (window.delay) await new Promise(resolve => { window.release = resolve; });
          return saved = {...item, id:'one', nextRun:'2032-02-29 07:13'};
        }
      } } };
      window.connect = id => root.render(<ConfirmationProvider><Panel active visible workspaceId="ws"
        profile={{id, name:id, engine:'sqlite'}} connection={{profileId:id, database:'main'}} /></ConfirmationProvider>);
      if (!window.IS_REACT_ACT_ENVIRONMENT) window.connect('a');
    ` },
    bundle: true, outdir: 'unused', write: false, jsx: 'automatic', loader: { '.svg': 'dataurl', '.png': 'dataurl', '.webp': 'dataurl' },
  }).outputFiles;
}

// jsdom verifies inline structure and interaction, not pixel geometry.
test('saved schedule, inline options and obsolete responses', async (t) => {
  const { JSDOM } = require('jsdom');
  const bundle = buildPanel();
  for (const [width, modal] of [[1024, false], [360, false], [420, true]]) {
    const host = '<div id="panel"></div>';
    const { window } = new JSDOM(modal ? '<dialog open>' + host + '</dialog>' : host, {
      url: 'https://localhost/', runScripts: 'outside-only',
    });
    t.after(() => window.close());
    window.IS_REACT_ACT_ENVIRONMENT = true;
    window.innerWidth = width;
    window.localStorage.setItem('termferry.language', 'zh-CN');
    window.HTMLElement.prototype.scrollIntoView = () => {};
    const doc = window.document;
    const style = doc.createElement('style');
    style.textContent = bundle.find(f => f.path.endsWith('.css')).text;
    doc.head.appendChild(style);
    window.eval(bundle.find(f => f.path.endsWith('.js')).text);
    window.MessageChannel = class { port1 = {}; port2 = { postMessage: () => setImmediate(this.port1.onmessage) }; };
    const act = fn => window.act(async () => { fn(); });
    await act(() => window.connect('a'));
    const choose = async (name, value) => {
      const button = doc.querySelector('[role=combobox][aria-label="' + name + '"]');
      await act(() => button.click());
      const list = button.closest('.dropdown').querySelector('.dropdown-options-inline');
      assert.equal(window.getComputedStyle(list).position, 'relative');
      assert.equal(window.getComputedStyle(list).overflow, 'auto');
      assert.ok(list.closest('fieldset').querySelector('.db-backup-path'));
      await act(() => [...list.children].find(el => el.firstChild.textContent === value).click());
    };
    await choose('备份周期', '每周');
    await choose('每周备份日', '周日');
    await choose('备份周期', '自定义时间');
    const fill = (selector, value) => act(() => {
      const field = doc.querySelector(selector);
      Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value').set.call(field, value);
      field.dispatchEvent(new window.Event('input', { bubbles: true }));
    });
    await fill('section input[placeholder="08:00, 18:30"]', '07:13,18:30');
    await choose('备份周期', '每月');
    await fill('input[type=number]', '31');
    await fill('section input[maxlength="50"]', 'monthly');
    const click = name => act(() => [...doc.querySelectorAll('section button')].find(el => el.textContent === name).click());
    await click('浏览');
    const retention = mode => act(() => [...doc.querySelectorAll('.db-retention-options label')]
      .find(el => el.textContent === mode).querySelector('input').click());
    await retention('按份数');
    await fill('.db-retention-options input[type=number]', '0');
    assert.ok([...doc.querySelectorAll('section button')].find(el => el.textContent === '保存备份配置').disabled);
    await retention('按天数');
    await fill('.db-retention-options input[type=number]', '15');
    await click('保存备份配置');
    assert.match(doc.body.textContent, /每月 31 日 07:13下次运行 2032-02-29 07:13/);
    await click('载入配置');
    assert.equal(doc.querySelector('input[type=number]').value, '31');
    assert.equal(doc.querySelector('.db-retention-options input[type=number]').value, '15');
    assert.match(doc.body.textContent, /保留最近 15 天/);
    const archive = '/tmp/backups/expired.tfbackup';
    const result = { mode: 'days', value: 15, expired: [archive], skipped: 1 };
    const app = window.go.main.App;
    app.PreviewDatabaseBackupRetention = async () => result;
    await click('预览过期清单');
    assert.match(doc.querySelector('.db-retention-preview').textContent, /当前过期 1 份，跳过 1 份/);
    assert.equal(doc.querySelector('.db-retention-preview li').textContent, archive);
    app.PreviewDatabaseBackupRetention = async () => ({ ...result, expired: ['/tmp/backups-copy/expired.tfbackup'] });
    await click('预览过期清单');
    assert.ok(!doc.querySelector('.db-retention-preview'), 'a sibling folder cannot match by prefix');
    assert.match(doc.body.textContent, /备份配置已变化，请重新预览/);
    const originalList = app.ListDatabaseBackupPresets;
    const [saved] = await originalList('a');
    app.PreviewDatabaseBackupRetention = async () => ({ ...result, expired: [] });
    app.ListDatabaseBackupPresets = async () => [{ ...saved, directory: '/tmp/elsewhere' }];
    await click('预览过期清单');
    assert.ok(!doc.querySelector('.db-retention-preview'), 'discard empty results for an edited target');
    assert.match(doc.body.textContent, /备份配置已变化，请重新预览/);
    app.ListDatabaseBackupPresets = originalList;
    let release;
    app.PreviewDatabaseBackupRetention = () => new Promise(resolve => { release = resolve; });
    app.CancelDatabaseRequest = async () => {};
    await click('预览过期清单');
    await act(() => doc.querySelector('.db-backup-progress button').click());
    await act(() => release(result));
    assert.equal(doc.querySelector('.db-retention-preview'), null);
    app.ListDatabaseBackupJobs = async () => [{ profileId: 'a', id: 'expired', kind: 'backup',
      status: 'succeeded', path: archive, cleanupState: 'removed', cleanupAt: '2032-02-29T01:00:00Z',
      retention: { mode: 'days', value: 15, removed: 2, skipped: 1 } }];
    const switchTab = name => act(() => [...doc.querySelectorAll('.db-backup-toolbar button')].find(el => el.textContent === name).click());
    await switchTab('作业历史');
    assert.match(doc.querySelector('.db-backup-history').textContent, /已清理 2 份，跳过 1 份/);
    assert.equal(doc.querySelector('.db-backup-history td button'), null);
    const api = window.go.main.App;
    const [previous] = await api.ListDatabaseBackupPresets('a');
    api.ListDatabaseBackupPresets = async id => id === 'a' ? [{ ...previous, nextRun: '2032-03-31 07:13' }] : [];
    await switchTab('备份到本机');
    assert.match(doc.body.textContent, /下次运行 2032-03-31 07:13/);
    window.delay = true;
    await click('保存备份配置');
    await act(() => window.connect('b'));
    await act(window.release);
    assert.doesNotMatch(doc.body.textContent, /已保存备份配置|删除备份配置/);
    assert.equal(doc.querySelector('section input[maxlength="50"]').value, '');
  }
});

test('schedule menu geometry and click targets', { skip: !process.env.TERMFERRY_LAYOUT }, async (t) => {
  const bundle = buildPanel();
  const { chromium, webkit } = require('playwright');
  const browser = await (process.env.TERMFERRY_LAYOUT === 'webkit' ? webkit : chromium).launch({
    executablePath: process.env.TERMFERRY_LAYOUT_EXECUTABLE,
  });
  t.after(() => browser.close());
  for (const [width, height, modal] of [[1024, 780, false], [360, 540, false], [420, 420, true]]) {
    const page = await browser.newPage({ viewport: { width, height }, locale: 'zh-CN' });
    page.setDefaultTimeout(4000);
    const host = '<div id="panel" style="height:100vh;display:flex"></div>';
    await page.route('http://localhost/', route => route.fulfill({contentType: 'text/html', body: modal ? '<dialog style="width:90vw">' + host.replace('100vh', '320px') + '</dialog>' : host }));
    await page.goto('http://localhost/');
    await page.evaluate(() => localStorage.setItem('termferry.language', 'zh-CN'));
    if (modal) await page.evaluate(() => document.querySelector('dialog').showModal());
    for (const file of bundle) {
      if (file.path.endsWith('.css')) await page.addStyleTag({ content: file.text });
      else await page.addScriptTag({ content: file.text });
    }
    const choose = async (name, option) => {
      const control = page.getByRole('combobox', { name, exact: true });
      await control.evaluate(el => el.scrollIntoView({ block: 'end' }));
      await control.click();
      const result = await control.evaluate(el => {
        const list = el.closest('.dropdown').querySelector('.dropdown-options-inline');
        const menu = list.getBoundingClientRect(), button = el.getBoundingClientRect();
        const container = el.closest('.db-backup-content').getBoundingClientRect();
        const below = el.closest('fieldset').querySelector('.db-backup-path').getBoundingClientRect();
        return button.top >= container.top - 1 && button.bottom <= menu.top && menu.bottom <= below.top &&
          menu.bottom <= container.bottom + 1 && getComputedStyle(list).overflowY === 'auto';
      });
      assert.ok(result, [width, height, modal, name].join(' '));
      await page.getByRole('option', { name: option, exact: true }).click();
    };
    await choose('备份周期', '每周');
    await choose('每周备份日', '周日');
    await choose('备份周期', '自定义时间');
    await page.getByPlaceholder('08:00, 18:30').fill('07:13,18:30');
    await choose('备份周期', '每月');
    await page.getByRole('spinbutton').fill('31');
    await page.getByLabel('配置名称').fill('monthly');
    await page.locator('section').getByText('浏览', { exact: true }).click();
    await page.getByText('保存备份配置', { exact: true }).click();
    await page.getByText('下次运行 2032-02-29 07:13').waitFor();
    await page.getByText('每月 31 日 07:13').waitFor();
    await page.getByText('载入配置').click();
    assert.equal(await page.getByRole('spinbutton').inputValue(), '31');
    await page.getByLabel('按份数').check();
    await page.getByLabel('保留份数').fill('2');
    await page.getByLabel('按天数').check();
    assert.equal(await page.getByLabel('保留天数').inputValue(), '2');
    await page.evaluate(() => { window.delay = true; });
    await page.getByText('保存备份配置', { exact: true }).click();
    await page.evaluate(() => window.connect('b'));
    await page.getByText('删除备份配置').waitFor({ state: 'hidden' });
    await page.evaluate(() => window.release());
    assert.equal(await page.getByText('已保存备份配置').count(), 0);
    assert.equal(await page.getByLabel('配置名称').inputValue(), '');
    await page.close();
  }
});
