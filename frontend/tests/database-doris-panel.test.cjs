// Optional jsdom regression. Run with node --test frontend/tests/database-doris-panel.test.cjs.
const assert = require('node:assert/strict');
const test = require('node:test');
const { buildSync } = require('../node_modules/esbuild');
const { JSDOM } = require('jsdom');

const bundle = buildSync({
  stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
    import { createRoot } from 'react-dom/client';
    import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
    import Panel from '../src/workspace/database/DatabaseDorisPanel';
    import { act } from 'react';
    window.IS_REACT_ACT_ENVIRONMENT = true;
    const workspaces = [
      { workspaceId: 'target', name: 'Doris', endpoints: [
        { profileId: 'doris', name: 'Doris 1', engine: 'doris', database: 'warehouse' },
        { profileId: 'other', name: 'Doris 2', engine: 'doris', database: 'archive' },
      ] },
      { workspaceId: 'source', name: 'Source', endpoints: [
        { profileId: 'pg', name: 'PostgreSQL', engine: 'postgres', database: 'orders' },
      ] },
    ];
    window.renderPanel = () => act(async () => {
      createRoot(document.getElementById('root')).render(<ConfirmationProvider>
        <Panel workspaceId="target" profileId="doris" workspaces={workspaces} visible />
      </ConfirmationProvider>);
    });
    window.flush = act;
  ` },
  bundle: true, write: false, jsx: 'automatic', loader: { '.css': 'empty' },
}).outputFiles[0].text;

test('Doris verifies A, switches to B, and can verify A by its original label', async (t) => {
  const { window } = new JSDOM('<div id="root"></div>', { url: 'https://localhost/', runScripts: 'outside-only' });
  t.after(() => window.close());
  const doc = window.document;
  window.localStorage.setItem('termferry.language', 'zh-CN');
  window.HTMLElement.prototype.scrollIntoView = () => {};
  window.MessageChannel = class { port1 = {}; port2 = { postMessage: () => setImmediate(this.port1.onmessage) }; };
  window.requests = [];
  window.replies = {};
  const delay = (key, reply) => new Promise((resolve, reject) => {
    window.replies[key] = (error) => error ? reject(error) : resolve(reply);
  });
  window.go = { main: { App: {
    TransferDorisTable: async (workspace, connection, input, id) => {
      window.requests.push({ workspace, connection, input, id, delayed: window.delayBatch || undefined });
      const { batchId } = input;
      const result = { batchId, label: 'label_' + batchId, digest: 'digest_' + batchId, state: 'VISIBLE' };
      if (input.preflightOnly) Object.assign(result, { state: 'READY', previewToken: 'token', strategy: 'Aggregate Key SUM', mapping: 'source_id → id' });
      return window.delayBatch ? delay('batch', result) : result;
    },
    ConfigureDatabaseMapping: async (input, id) => {
      window.requests.push({ action: input.action, rules: input.rules, id });
      const result = { rules: [{ source: 'orders', target: 'orders_copy', stamp: 'checked-mapping',
        fields: [{ source: 'source_id', target: 'id' }], notes: ['缺少兼容字段，请手工指定或跳过'] }] };
      if (window.delayMapping) return delay('mapping', result);
      if (window.staleMapping) throw new Error('映射规则的连接、表身份或结构已变化，请重新选择并保存映射');
      return result;
    },
    GetDorisLoadState: async (workspace, connection, database, label, id) => {
      window.requests.push({ workspace, connection, database, label, id, delayed: window.delayQuery ? 'query' : undefined });
      return window.delayQuery ? delay('query', 'state_' + label) : 'state_' + label;
    },
    // Cancellation deliberately leaves the original promise pending.
    CancelDatabaseRequest: async (workspace, id) => window.requests.push({ cancel: id, workspace }),
  } } };
  window.eval(bundle);
  await window.renderPanel();
  const target = [...doc.querySelectorAll('fieldset')].find((el) => el.querySelector('legend')?.textContent === '目标端');
  const source = [...doc.querySelectorAll('fieldset')].find((el) => el.querySelector('legend')?.textContent === '源端');
  const field = (name, root = doc) => {
    const label = [...root.querySelectorAll('label')].find((el) => el.querySelector('.field-label')?.textContent === name);
    const input = label?.querySelector('input,textarea');
    assert.ok(input, 'missing field ' + name);
    return input;
  };
  const act = (fn) => window.flush(async () => { fn(); });
  const click = (name) => act(() => {
    const button = [...doc.querySelectorAll('button')].find((el) => el.textContent === name);
    assert.ok(button && !button.matches(':disabled'), 'missing or disabled ' + name);
    button.click();
  });
  const fill = (input, value) => act(() => {
    assert.ok(!input.matches(':disabled'), 'disabled field');
    Object.getOwnPropertyDescriptor(Object.getPrototypeOf(input), 'value').set.call(input, value);
    input.dispatchEvent(new window.Event('input', { bubbles: true }));
  });
  const label = field('Doris 导入标签');
  const batch = field('导入批次 ID');
  const result = (value) => [...doc.querySelectorAll('.db-compare-summary dd')].some((el) => el.textContent === 'digest_' + value);
  const state = (value) => [...doc.querySelectorAll('[role=status]')].some((el) => el.textContent === 'state_' + value);
  const verify = async (value) => {
    await click('核对已提交批次');
    assert.ok(result(value));
  };
  const query = async (value) => {
    await click('查询导入状态');
    assert.ok(state(value));
  };
  await fill(field('表或视图', source), 'orders');
  await fill(field('表或视图', target), 'orders_copy');
  await fill(batch, 'A');
  await verify('A');
  await query('label_A');

  window.delayQuery = true;
  await click('查询导入状态');
  await fill(batch, 'B');
  assert.equal(result('A'), false);
  assert.equal(state('label_A'), false);
  assert.equal(label.value, '');
  await verify('B');
  window.delayQuery = false;
  await query('label_B');
  await act(() => window.replies.query());
  assert.equal(state('label_A'), false);
  assert.equal(state('label_B'), true);

  await fill(batch, 'A');
  await verify('A');
  window.delayBatch = 'batch';
  await click('核对已提交批次');
  await fill(batch, 'B');
  window.delayBatch = false;
  await verify('B');
  await query('label_B');
  await act(() => window.replies.batch());
  assert.equal(result('A'), false);
  assert.equal(result('B'), true);
  assert.equal(label.value, 'label_B');
  assert.equal(state('label_B'), true);

  await fill(batch, 'A');
  await verify('A');
  await query('label_A');
  assert.equal(result('B'), false);
  assert.equal(result('A'), true);
  assert.equal(label.value, 'label_A');
  assert.equal(state('label_A'), true);

  await fill(label, 'manual');
  assert.equal(result('A'), false);
  assert.equal(state('label_A'), false);
  await query('manual');
  for (const [input, value] of [
    [field('表或视图', source), 'different_source'],
    [field('表或视图', target), 'different_target'],
    [field('数据字段映射'), 'source_id → id'],
  ]) {
    await verify('A');
    await query('label_A');
    await fill(input, value);
    assert.equal(result('A'), false);
    assert.equal(state('label_A'), false);
    assert.equal(label.value, '');
  }

  window.delayBatch = 'cancelled';
  await click('核对已提交批次');
  await click('取消作业');
  window.delayBatch = false;
  await verify('A');
  await act(() => window.replies.batch('obsolete error'));
  assert.equal(doc.querySelector('[role=alert]'), null);
  assert.ok(result('A'));

  const connection = target.querySelector('[role=combobox][aria-label="数据库连接"]');
  await act(() => connection.click());
  const list = target.querySelector('.dropdown-options-inline[role=listbox]');
  assert.ok(list);
  await act(() => [...list.querySelectorAll('[role=option]')].find((el) => el.textContent.startsWith('Doris 2 · ')).click());
  assert.equal(result('A'), false);

  const requests = JSON.parse(JSON.stringify(window.requests));
  assert.ok(requests.filter(({ input }) => input).every(({ input }) => input.verifyOnly === true));
  assert.deepEqual(requests.filter(({ label }) => label?.startsWith('label_')).slice(0, 5).map(({ label }) => label),
    ['label_A', 'label_A', 'label_B', 'label_B', 'label_A']);
  assert.deepEqual(requests.filter(({ cancel }) => cancel).map(({ workspace, cancel }) => [workspace, cancel]),
    ['query', 'batch', 'cancelled'].map((kind) => {
      const { workspace, id } = requests.find((request) => request.delayed === kind);
      return [workspace, id];
    }));

  await click('读取映射规则');
  assert.equal(field('表或视图', target).value, 'orders_copy');
  assert.equal(field('数据字段映射').value, 'source_id → id');
  await verify('A');
  assert.equal(window.requests.at(-1).input.mappingStamp, 'checked-mapping');
  await fill(field('数据字段映射'), 'other_id → id');
  await click('保存映射规则');
  assert.equal(window.requests.at(-1).rules[0].fields[0].source, 'other_id');

  const loadButton = [...doc.querySelectorAll('button')].find((el) => el.textContent === '导入批次');
  assert.ok(loadButton.disabled);
  await click('写入预检');
  assert.match(doc.body.textContent, /Aggregate Key SUM/);
  assert.equal(loadButton.disabled, false);
  await fill(batch, 'changed');
  assert.ok(loadButton.disabled);
  window.delayBatch = 'preview';
  await click('写入预检');
  await fill(batch, 'next');
  await act(() => window.replies.batch());
  assert.ok(loadButton.disabled);
  assert.doesNotMatch(doc.body.textContent, /Aggregate Key SUM/);
  window.delayBatch = false;

  window.delayMapping = true;
  await click('自动匹配');
  await click('取消匹配');
  await fill(field('表或视图', target), 'new_target');
  await act(() => window.replies.mapping());
  assert.equal(field('表或视图', target).value, 'new_target');
  assert.equal(field('数据字段映射').value, '');

  window.delayMapping = false;
  window.staleMapping = true;
  await click('读取映射规则');
  assert.match(doc.querySelector('[role=alert]').textContent, /重新选择/);
  assert.equal(field('表或视图', target).value, 'new_target');

});
