// Optional jsdom regression test. Run with node --test frontend/tests/database-backup-panel.test.cjs.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const { testDOM } = require('./test-dom.cjs');
const { buildSync } = require('esbuild');

test('restore always confirms and submits the latest preview, never a late response', async (t) => {
  const { window } = testDOM('<div id="root"></div>', { url: 'https://localhost/', runScripts: 'outside-only' });
  t.after(() => window.close());
  const doc = window.document;
  window.localStorage.setItem('termferry.language', 'zh-CN');
  window.HTMLDialogElement.prototype.showModal = function () { this.open = true; };
  window.HTMLDialogElement.prototype.close = function () { this.open = false; };
  window.HTMLElement.prototype.scrollIntoView = () => {};
  window.runtime = { EventsOnMultiple: () => () => {} };
  const archive = (name) => ({
    path: '/' + name + '.tfbackup',
    manifest: { database: 'src_' + name, engine: 'postgres', files: [{ name: 'dump', size: 1, sha256: 'digest_' + name }] },
  });
  // The optional PostgreSQL fixture supplies a live preview and consumes the
  // exact request emitted by the panel through the generated Wails binding.
  const fixture = process.env.TERMFERRY_PANEL_FIXTURE && JSON.parse(fs.readFileSync(process.env.TERMFERRY_PANEL_FIXTURE, 'utf8'));
  const a = archive('A'), b = fixture ?? archive('B'), c = archive('C');
  const workspace = fixture?.workspace ?? 'ws', profile = fixture?.profile ?? 'p';
  window.endpoint = { workspace, profile };
  let delayed, release, cancelFails, samePathReplacement;
  const requests = [];
  const encrypted = [];
  const verified = [];
  window.go = { main: { App: {
    PickLocalFolder: async () => a.path,
    PickSavePath: async () => b.path,
    PickLocalFile: async () => '/bin/pg_restore',
    ListDatabaseBackupPresets: async () => [{ id: 'one', profileId: profile, name: 'batch' }],
    ListDatabaseBackupJobs: async () => [{ ...a, id: 'a', profileId: profile, status: 'succeeded' }],
    CreateDatabaseBackup: async () => b,
    CreateEncryptedDatabaseBackup: async (_, __, input, passphrase) => {
      encrypted.push([input.compressionLevel, input.passphrase, passphrase]);
      return b;
    },
    VerifyDatabaseBackupWithPassphrase: async (_, path, passphrase) => {
      verified.push([path, passphrase]);
      return b.manifest;
    },
    CreateDatabaseBackupFromPreset: async () => c,
    CancelDatabaseRequest: async () => { if (cancelFails) throw 'cancel failed'; },
    PreviewDatabaseRestore: async (_, __, input) => {
      if (delayed) await new Promise((resolve) => { release = resolve; });
      if (fixture && input.path === b.path) return fixture.preview;
      const { manifest } = samePathReplacement && input.path === a.path
        ? samePathReplacement : [a, b, c].find((item) => item.path === input.path);
      return { database: input.database, ready: true, manifest, objects: input.selection?.tables, previewToken: 'token_' + manifest.database, toolVersion: 'pg_restore 18' };
    },
    RestoreDatabaseBackup: async (ws, id, input) => {
      requests.push([ws, id, JSON.parse(JSON.stringify(input))]);
      if (samePathReplacement && input.path === a.path && input.previewToken !== 'token_' + samePathReplacement.manifest.database) {
        throw '备份包、连接、目标库或恢复工具已变化，请重新预览';
      }
      return { database: input.database, verified: true, manifest: samePathReplacement?.manifest ?? b.manifest };
    },
  } } };
  const script = buildSync({
    stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
      import { createRoot } from 'react-dom/client';
      import { act } from 'react';
      import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
      import Panel from '../src/workspace/database/DatabaseBackupPanel';
      const root = createRoot(document.getElementById('root'));
      window.IS_REACT_ACT_ENVIRONMENT = true;
      window.act = act;
      window.connect = () => root.render(<ConfirmationProvider><Panel active visible workspaceId={window.endpoint.workspace}
        profile={{id:window.endpoint.profile, name:'fixture', engine:'postgres'}} connection={{profileId:window.endpoint.profile, database:'src'}} /></ConfirmationProvider>);
    ` },
    bundle: true, write: false, jsx: 'automatic', loader: { '.css': 'empty' },
  }).outputFiles[0].text;
  window.eval(script);
  window.MessageChannel = class { port1 = {}; port2 = { postMessage: () => setImmediate(this.port1.onmessage) }; };
  const act = (fn) => window.act(async () => { fn(); });
  const button = (name, root = doc) => [...root.querySelectorAll('button')].find((el) => el.textContent === name);
  const click = (name, root) => act(() => {
    const el = button(name, root);
    assert.ok(el && !el.matches(':disabled'), 'missing or disabled ' + name);
    el.click();
  });
  const noRestore = () => assert.equal(!!button('开始恢复'), false, 'obsolete restore enabled');
  const preview = async () => {
    await click('预览恢复');
    assert.ok(button('开始恢复'));
  };
  const type = (el, value) => act(() => {
    Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value').set.call(el, value);
    el.dispatchEvent(new window.Event('input', { bubbles: true }));
  });
  await act(window.connect);
  await click('整个数据库');
  assert.ok(doc.querySelector('.db-form-grid .dropdown .dropdown-options[role=listbox]'));
  await act(() => doc.querySelector('[role=option]').click());
  await click('作业历史');
  await click('校验与恢复', doc.querySelector('tbody'));
  await act(() => {
    const input = doc.querySelector('input[placeholder="输入已创建的空数据库"]');
    Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value').set.call(input, 'empty_b');
    input.dispatchEvent(new window.Event('input', { bubbles: true }));
  });
  await preview();
  await click('备份到本机');
  await click('浏览');
  if (!fixture) {
    await act(() => doc.querySelectorAll('input[name=compressionLevel]')[2].click());
    await act(() => [...doc.querySelectorAll('label')].find(el => el.textContent.includes('使用口令加密')).click());
    const passwords = doc.querySelectorAll('input[type=password]');
    await type(passwords[0], 'example');
    await type(passwords[1], 'different');
    assert.ok(button('开始备份').disabled);
    await type(passwords[1], 'example');
    assert.ok(button('保存备份配置').disabled);
  }
  await click('开始备份');
  if (!fixture) {
    assert.deepEqual(encrypted, [[6, undefined, 'example']]);
    for (const el of doc.querySelectorAll('input[type=password]')) assert.equal(el.value, '');
    const app = window.go.main.App;
    const create = app.CreateEncryptedDatabaseBackup;
    for (const cancel of [false, true]) {
      app.CreateEncryptedDatabaseBackup = async () => {
        if (cancel) await new Promise(resolve => { release = resolve; });
        throw 'backup interrupted';
      };
      for (const el of doc.querySelectorAll('input[type=password]')) await type(el, 'one-time');
      await click('开始备份');
      if (cancel) {
        await click('取消作业');
        await act(release);
      }
      for (const el of doc.querySelectorAll('input[type=password]')) assert.equal(el.value, '');
      assert.ok(button('开始备份').disabled);
    }
    app.CreateEncryptedDatabaseBackup = create;
  }
  await click('校验与恢复');
  noRestore();
  if (!fixture) {
    const unlock = doc.querySelector('input[type=password]');
    await type(unlock, 'example');
    await click('校验备份文件');
    assert.deepEqual(verified, [[b.path, 'example']]);
    await preview();
    await type(unlock, 'changed');
    noRestore();
    await type(unlock, 'example');
  }
  await preview();
  await click('开始恢复');
  const dialog = doc.querySelector('dialog');
  if (!fixture) assert.ok(!dialog.textContent.includes('example'));
  const digest = b.manifest.files[0].sha256;
  for (const value of [b.path, b.manifest.database, digest, 'fixture', 'empty_b', fixture?.preview.toolVersion ?? 'pg_restore 18']) {
    assert.ok(dialog.textContent.includes(value), 'missing confirmation field ' + value);
  }
  assert.equal(doc.querySelector('.db-backup-manifest code').textContent, digest);
  await click('开始恢复', dialog);
  assert.deepEqual(requests, [[workspace, profile, {
    path: b.path, database: 'empty_b', toolPath: '', previewToken: fixture?.preview.previewToken ?? 'token_src_B',
    ...(fixture ? {} : { passphrase: 'example' }),
  }]]);
  assert.equal(doc.querySelector('input[type=password]').value, '');
  if (fixture) {
    fs.writeFileSync(fixture.output, JSON.stringify(requests[0][2]));
    return;
  }
  noRestore();
  await preview();
  await click('备份到本机');
  await act(() => [...doc.querySelectorAll('label')].find(el => el.textContent.includes('使用口令加密')).click());
  await act(() => doc.querySelector('.db-preset-list input').click());
  await click('运行所选备份');
  await click('校验与恢复');
  noRestore();
  assert.equal(doc.querySelector('.db-backup-path input').value, c.path);
  await preview();
  await click('浏览', doc.querySelectorAll('.db-backup-path')[1]);
  noRestore();
  delayed = true;
  await type(doc.querySelector('input[type=password]'), 'first-file-only');
  await click('预览恢复');
  await click('作业历史');
  await click('校验与恢复', doc.querySelector('tbody'));
  await act(release);
  noRestore();
  assert.equal(doc.querySelector('.db-backup-path input').value, a.path);
  assert.equal(doc.querySelector('.db-backup-manifest'), null);
  assert.equal(doc.querySelector('input[type=password]').value, '');
  await type(doc.querySelector('input[type=password]'), 'cancelled-preview');
  await click('预览恢复');
  await click('取消作业');
  await act(release);
  noRestore();
  assert.equal(doc.querySelector('input[type=password]').value, '');
  cancelFails = true;
  await click('预览恢复');
  await click('取消作业');
  await act(release);
  noRestore();
  assert.equal(doc.querySelector('[role=alert]').textContent, 'cancel failed');
  delayed = false;
  await preview();
  await click('浏览');
  noRestore();
  await preview();
  await click('开始恢复');
  await click('取消', doc.querySelector('dialog'));
  assert.equal(requests.length, 1);
  await click('清空');
  noRestore();
  await preview();
  await click('开始恢复');
  await act(window.connect);
  await click('开始恢复', doc.querySelector('dialog'));
  assert.equal(requests.length, 1, 'reconnected while confirming');
  noRestore();

  await preview();
  await click('开始恢复');
  samePathReplacement = c;
  await click('开始恢复', doc.querySelector('dialog'));
  assert.equal(requests[1][2].path, a.path);
  assert.equal(requests[1][2].previewToken, 'token_src_A');
  assert.match(doc.querySelector('[role=alert]').textContent, /请重新预览/);
  noRestore();
  await preview();
  assert.equal(doc.querySelector('.db-backup-manifest code').textContent, c.manifest.files[0].sha256);
  c.manifest.objects = ['public', 'other'].map(schema => ({ schema, name: 'same', kind: 'TABLE' }));
  c.manifest.objects.push({ schema: 'public', name: 'ignored', kind: 'VIEW' });
  c.manifest.salt = 'salt';
  await type(doc.querySelector('input[type=password]'), 'first');
  await preview();
  await act(() => doc.querySelector('.db-restore-scope input').click());
  noRestore();
  assert.ok(button('预览恢复').disabled);
  const tables = () => doc.querySelectorAll('.db-restore-scope .db-backup-object-picker input');
  assert.equal(tables().length, 2);
  await act(() => tables()[0].click());
  // After a dependency error the password is cleared. Re-entering it must
  // never silently change a selective retry into a full database restore.
  const api = window.go.main.App;
  const previewAPI = api.PreviewDatabaseRestore;
  api.PreviewDatabaseRestore = async () => { throw 'missing parent'; };
  await click('预览恢复');
  noRestore();
  assert.match(doc.querySelector('[role=alert]').textContent, /missing parent/);
  const retryUnlock = doc.querySelector('input[type=password]');
  assert.equal(retryUnlock.value, '');
  assert.ok(button('预览恢复').disabled);
  assert.match(doc.querySelector('.db-restore-scope').textContent, /重新输入备份口令/);
  await type(retryUnlock, 'retry');
  assert.ok(tables()[0]?.checked, 'lost selected table on retry');
  api.VerifyDatabaseBackupWithPassphrase = async () => JSON.parse(JSON.stringify(c.manifest));
  await click('校验备份文件');
  assert.ok(tables()[0]?.checked, 'lost selection on same archive verification');
  api.PreviewDatabaseRestore = previewAPI;
  await preview();
  await act(() => tables()[1].click());
  noRestore();
  const restoreAPI = api.RestoreDatabaseBackup;
  api.RestoreDatabaseBackup = async (...args) => ({
    ...await restoreAPI(...args), warnings: ['public.same → public.same_id_seq（自有序列）'],
  });
  await preview();
  await click('开始恢复');
  assert.match(doc.querySelector("dialog").textContent, /public.same、other.same/);
  await click('开始恢复', doc.querySelector("dialog"));
  assert.deepEqual(requests.at(-1)[2].selection, { sha256: 'digest_C', tables: c.manifest.objects.slice(0, 2) });
  assert.equal(requests.at(-1)[2].passphrase, 'retry');
  assert.equal(doc.querySelector('[role=alert]')?.textContent, undefined);
  assert.match(doc.querySelector('[role=status]').textContent, /已恢复并核对/);
  assert.match(doc.querySelector('.db-backup-content').textContent, /same_id_seq/);
  await type(doc.querySelector('input[type=password]'), 'previous-profile');
  api.VerifyDatabaseBackupWithPassphrase = async () => ({ ...a.manifest, objects: c.manifest.objects });
  await click('校验备份文件');
  assert.equal(tables().length, 2);
  assert.ok([...tables()].every(el => !el.checked), 'same names on another digest must be reselected');
  assert.ok(button('预览恢复').disabled);
  api.VerifyDatabaseBackupWithPassphrase = async () => a.manifest;
  await click('校验备份文件');
  assert.equal(tables().length, 0);
  assert.match(doc.querySelector('.db-restore-scope').textContent, /隔离空库/);
  assert.ok(button('预览恢复').disabled, 'must opt out explicitly to preview a full restore');
  await act(() => doc.querySelector('.db-restore-scope input').click());
  assert.ok(!button('预览恢复').disabled);
  window.endpoint.profile = 'another-profile';
  await act(window.connect);
  assert.equal(doc.querySelector('.db-backup-path input').value, '');
  assert.equal(doc.querySelector('input[type=password]').value, '');
  assert.ok(button('校验备份文件').disabled);
  noRestore();
});
