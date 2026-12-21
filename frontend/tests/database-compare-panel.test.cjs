const test = require('node:test');
const assert = require('node:assert/strict');
const { JSDOM } = require('jsdom');
const { buildSync } = require('../node_modules/esbuild');

test('comparison retains selections through sync handoff and renders live progress', async (t) => {
  const { window } = new JSDOM('<div id="root"></div>', { url: 'https://localhost/', runScripts: 'outside-only' });
  t.after(() => window.close());
  window.HTMLDialogElement.prototype.showModal = function () { this.setAttribute('open', ''); };
  window.HTMLDialogElement.prototype.close = function () { this.removeAttribute('open'); };
  window.localStorage.setItem('termferry.language', 'zh-CN');
  window.MessageChannel = class { port1 = {}; port2 = { postMessage: () => setImmediate(this.port1.onmessage) }; };
  const requests = [];
  let fingerprint = 'first-snapshot';
  let job;
  let finishRun;
  let progress;
  let pendingProgress;
  let progressReads = 0;
  const keyColumns = [{ source: 'id', target: 'id' }];
  const columnMappings = [...keyColumns, { source: 'payload', target: 'text' }];
  const summary = { sourceOnly: 51, changed: 1, targetOnly: 1, equal: 0, duplicateKey: 0, nullKey: 1, collationConflict: 0 };
  const insertRows = Array.from({ length: 51 }, (_, i) => ({
    id: 'insert-' + i, kind: 'sourceOnly', key: [String(i)], sourceCount: 1, targetCount: 0,
    source: [String(i), 'x'], sourceExtra: ['present'], columns: [],
  }));
  const rows = [...insertRows,
    { id: 'update', kind: 'changed', key: ['90'], sourceCount: 1, targetCount: 1, source: ['90', null],
      target: ['90', ''], sourceExtra: ['long'], sourceExtraTruncated: [true], columns: ['payload'] },
    { id: 'delete', kind: 'targetOnly', key: ['91'], sourceCount: 0, targetCount: 1, target: ['91', 'x'], columns: [] },
    { id: 'null-key', kind: 'nullKey', key: [null], sourceCount: 1, targetCount: 0, source: [null, 'conflict'], columns: [] },
  ];
  const counts = (included, excluded) => ({
    inserts: insertRows.filter(({ id }) => included.includes(id) && !excluded.includes(id)).length,
    updates: Number(included.includes('update') && !excluded.includes('update')), deletes: 0, ddl: 0, conflicts: 1,
  });
  window.go = { main: { App: {
    CompareDatabaseData: async (input) => {
      requests.push({ type: 'compare', input });
      const matched = rows.filter((row) => !input.kind || (input.kind === 'conflict' ? row.kind === 'nullKey' : row.kind === input.kind));
      return { ...input, canDelete: true, keyColumns, columnMappings, summary, fingerprint, sourceRows: 53, targetRows: 2,
        comparisonMode: 'full', sourceOnlyColumns: ['extra'], warnings: [], durationMs: 4,
        differences: matched.slice(input.offset, input.offset + input.limit), hasMore: matched.length > input.offset + input.limit };
    },
    CancelDatabaseRequest: async () => {},
    PreviewDatabaseSync: async (input) => {
      requests.push({ type: 'preview', input });
      if (fingerprint !== input.comparisonFingerprint) throw new Error('比较范围、行版本或所选差异已变化，请返回对比页重新审批');
      const included = [...input.includedDifferenceIds];
      const excluded = [];
      job = { id: fingerprint, status: 'ready', mode: 'difference', summary, keyColumns, columnMappings, comparison: input.comparison,
        source: input.comparison.source, target: { ...input.comparison.target, schema: 'resolved' },
        comparisonFingerprint: fingerprint, includedDifferenceIds: included, update: input.update, delete: input.delete,
        planned: counts(included, excluded), pending: counts(included, excluded),
        selection: { selected: true, excluded, revision: 1 },
        progress: { phase: 'ready', completedRows: 0, totalRows: 53, totalBatches: 3 },
        operations: rows.filter(({ id }) => included.includes(id)).map(({ id, kind, key }) => ({ id, kind, key, editable: true })) };
      return job;
    },
    SaveDatabaseSyncSelection: async (input) => {
      requests.push({ type: 'selection', input });
      job = { ...job, selection: { ...input, revision: input.revision + 1 }, comparisonChanged: !input.selected && job.comparisonChanged,
        planned: counts(job.includedDifferenceIds, input.excluded), pending: counts(job.includedDifferenceIds, input.excluded) };
      return job;
    },
    RunDatabaseSync: async () => new Promise((resolve) => { finishRun = resolve; }),
    GetDatabaseSync: async () => {
      progressReads++;
      if (progressReads === 3) return new Promise((resolve) => { pendingProgress = resolve; });
      return { ...job, status: 'running', progress };
    },
  } } };
  window.eval(buildSync({
    stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
      import { useState } from 'react';
      import { createRoot } from 'react-dom/client';
      import { act } from 'react';
      import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
      import Compare from '../src/workspace/database/DatabaseComparePanel';
      import Sync from '../src/workspace/database/DatabaseSyncPanel';
      window.IS_REACT_ACT_ENVIRONMENT = true;
      window.flush = act;
      const workspaces = ['origin', 'destination'].map((workspaceId) => ({ workspaceId, name: 'East',
        endpoints: [{ profileId: 'origin', name: 'Sales', engine: 'postgres', database: workspaceId }] }));
      function Fixture() {
        const [handoff, setHandoff] = useState();
        return <ConfirmationProvider><Compare workspaces={workspaces} workspaceId="origin" profileId="origin" onSync={setHandoff} />
          <Sync workspaces={workspaces} workspaceId="origin" profileId="origin" visible handoff={handoff} /></ConfirmationProvider>;
      }
      window.renderFixture = () => act(async () => createRoot(document.getElementById('root')).render(<Fixture />));
    ` }, bundle: true, write: false, jsx: 'automatic', loader: { '.css': 'empty' },
  }).outputFiles[0].text);
  await window.renderFixture();
  const doc = window.document;
  const compare = doc.querySelector('[aria-label="比较数据库"]');
  const sync = doc.querySelector('[aria-label="数据库同步"]');
  const act = (fn) => window.flush(async () => { fn(); });
  const button = (root, name) => [...root.querySelectorAll('button')].find((item) => item.textContent === name);
  const click = (root, name) => act(() => {
    const item = typeof name === 'string' ? button(root, name) : name;
    assert.ok(item && !item.disabled, 'missing or disabled ' + name);
    item.click();
  });
  const fill = (input, value) => act(() => {
    Object.getOwnPropertyDescriptor(Object.getPrototypeOf(input), 'value').set.call(input, value);
    input.dispatchEvent(new window.Event('input', { bubbles: true }));
  });
  const field = (root, name) => [...root.querySelectorAll('label.field')]
    .find((label) => label.querySelector('.field-label')?.textContent === name).querySelector('input,textarea');
  const firstCheck = (root) => root.querySelector('.db-difference-item input');
  const route = root => [...root.querySelectorAll('.db-compare-actions .db-compare-flow span[title]')].map(item => item.title);
  await fill(field(sync, '源表'), 'orders');
  await click(sync, '同名填入');
  assert.equal(field(sync, '目标表').value, 'orders');
  await fill(field(sync, '目标表'), 'custom');
  await fill(field(sync, '源表'), 'different');
  assert.equal(button(sync, '同名填入'), undefined);
  assert.equal(field(sync, '目标表').value, 'custom');
  await fill(field(compare, 'Schema'), 'store');
  const expectedRoute = ['East · 1 / Sales / origin.store', 'East · 2 / Sales / destination'];
  assert.deepEqual(route(compare), expectedRoute);
  await click(compare, '数据比较');
  await fill(field(compare, '表名映射'), 'orders → orders_copy');
  await fill(field(compare, '数据字段映射'), 'id\npayload → text');
  const form = compare.querySelector('form');
  await act(() => form.dispatchEvent(new window.Event('submit', { bubbles: true, cancelable: true })));
  assert.match(compare.textContent, /新增 51、更新 1、删除 1、冲突 1/);
  assert.equal(firstCheck(compare).checked, false);
  assert.equal(button(compare, '进入同步预览').disabled, true);
  await click(compare, firstCheck(compare));
  await click(compare, '下一页');
  await click(compare, firstCheck(compare));
  await click(compare, '更新');
  assert.equal(compare.querySelector('.db-field-differences [data-changed="true"] td').textContent, 'NULL');
  assert.match(compare.querySelector('.db-field-differences').textContent, /""/);
  assert.match(compare.querySelector('.db-field-differences').textContent, /缺列/);
  assert.match(compare.querySelector('.db-field-differences').textContent, /已截断/);
  await click(compare, firstCheck(compare));
  await click(compare, '冲突');
  assert.match(compare.querySelector('.db-difference-tree').textContent, /空键/);
  assert.equal(firstCheck(compare), null);
  assert.match(compare.textContent, /已选新增 2、更新 1、删除 0/);
  assert.ok(requests.every(({ type }) => type === 'compare'));

  await click(compare, '进入同步预览');
  assert.deepEqual(route(sync), expectedRoute);
  assert.equal(field(sync, '数据字段映射').value, 'id\npayload → text');
  await click(sync, '预览同步');
  assert.deepEqual(route(sync), [expectedRoute[0], expectedRoute[1] + '.resolved']);
  const preview = requests.find(({ type }) => type === 'preview').input;
  assert.deepEqual([...preview.includedDifferenceIds], ['insert-0', 'insert-50', 'update']);
  assert.equal(preview.excludedDifferenceIds, undefined);
  assert.equal(preview.comparisonFingerprint, 'first-snapshot');
  assert.match(sync.querySelector('.db-sync-result summary').textContent, /待执行新增 2、更新 1、删除 0/);
  await click(sync, '读取差异详情');
  assert.equal(firstCheck(sync).checked, true);
  assert.equal(sync.querySelectorAll('.db-difference-item input').length, 1);

  fingerprint = 'changed-snapshot';
  await click(sync, '更新');
  assert.match(sync.textContent, /请重新查询并确认选择/);
  assert.equal(button(sync, '开始同步').disabled, true);
  await click(sync, '预览同步');
  assert.match(sync.textContent, /请返回对比页重新审批/);
  assert.equal(button(sync, '开始同步').disabled, true);
  await act(() => form.dispatchEvent(new window.Event('submit', { bubbles: true, cancelable: true })));
  assert.equal(firstCheck(compare).checked, false);
  await click(compare, firstCheck(compare));
  await click(compare, '进入同步预览');
  await click(sync, '预览同步');
  assert.equal(finishRun, undefined);
  progress = { phase: 'checking', totalRows: 53, completedRows: 0, totalBatches: 3,
    checkedBatches: 1, concurrency: 1, rowsPerSecond: 0, bytesPerSecond: 0 };
  await click(sync, '开始同步');
  await click(doc.querySelector('dialog'), '取消');
  assert.equal(finishRun, undefined);
  await click(sync, '开始同步');
  const confirmation = doc.querySelector('dialog p').textContent;
  assert.ok(confirmation.includes(expectedRoute.join(' → ') + '.resolved'));
  assert.match(confirmation, /orders → orders_copy/);
  assert.match(confirmation, /匹配键字段 · id/);
  await click(doc, [...doc.querySelectorAll('button')].find((item) => item.textContent === '开始同步' && !item.disabled));
  assert.equal(typeof finishRun, 'function');
  await window.flush(async () => new Promise((resolve) => setTimeout(resolve, 600)));
  assert.match(sync.querySelector('.db-sync-progress').textContent, /已预检 1 \/ 3 批，并发 1/);
  assert.match(sync.querySelector('.db-sync-progress').textContent, /剩余时间无法估计/);

  progress = { ...progress, phase: 'writing', completedRows: 20, doneBatches: 1, batchRows: 20, rowsPerSecond: 4, bytesPerSecond: 8192, etaSeconds: 9 };
  await window.flush(async () => new Promise((resolve) => setTimeout(resolve, 1050)));
  assert.equal(sync.querySelector('progress').value, 20);
  assert.match(sync.querySelector('.db-sync-progress').textContent, /已处理 1 \/ 3 批/);
  assert.match(sync.querySelector('.db-sync-progress').textContent, /4 行\/秒 · 8 KiB\/秒/);
  assert.match(sync.querySelector('.db-sync-progress').textContent, /预计剩余 9 秒/);

  await window.flush(async () => new Promise((resolve) => setTimeout(resolve, 1000)));
  assert.equal(typeof pendingProgress, 'function');
  await act(() => finishRun({ ...job, status: 'complete', progress: { ...progress, phase: 'complete', completedRows: 53 } }));
  await act(() => pendingProgress({ ...job, status: 'running', progress }));
  assert.equal(sync.querySelector('progress').value, 53);
  assert.doesNotMatch(sync.querySelector('.db-sync-progress').textContent, /预计剩余/);

  // A selection belongs to the exact comparison scope. Even when the
  // fixture returns the same fingerprint, editing a key or endpoint must
  // require the user to select rows again.
  await fill(field(compare, '匹配键字段'), 'id');
  assert.equal(button(compare, '进入同步预览'), undefined);
  await act(() => form.dispatchEvent(new window.Event('submit', { bubbles: true, cancelable: true })));
  assert.equal(firstCheck(compare).checked, false);
  await click(compare, firstCheck(compare));
  await fill(field(compare, 'Schema'), 'other_schema');
  assert.equal(button(compare, '进入同步预览'), undefined);
  await act(() => form.dispatchEvent(new window.Event('submit', { bubbles: true, cancelable: true })));
  assert.equal(firstCheck(compare).checked, false);
  await click(compare, firstCheck(compare));
  await click(compare, '进入同步预览');
  await click(sync, '预览同步');
  assert.equal(button(sync, '开始同步').disabled, false);
  await fill(field(sync, 'Schema'), 'another_schema');
  assert.equal(button(sync, '开始同步').disabled, true);
  assert.equal(field(sync, '源表').value, '');
  assert.equal(button(sync, '预览同步').disabled, true);
});
