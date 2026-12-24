const { test } = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { JSDOM } = require('jsdom');

test('AI sidebar sends only reviewed references and isolates drafts, previews, cancellation and history', async () => {
  const dom = new JSDOM('<div id="root"></div>', { url: 'https://fixture.invalid', runScripts: 'outside-only', pretendToBeVisual: true });
  try {
    const w = dom.window;
    w.MessageChannel = class {
      constructor() {
        this.port1 = {};
        this.port2 = { postMessage: () => w.setTimeout(() => this.port1.onmessage?.(), 0) };
      }
    };
    w.TextEncoder = TextEncoder;
    w.TextDecoder = TextDecoder;
    w.IS_REACT_ACT_ENVIRONMENT = true;
    w.HTMLElement.prototype.scrollIntoView = () => {};
    w.localStorage.setItem('termferry.language', 'zh-CN');
    let history = '{}';
    let handler;
    let finish;
    let activeRule = null;
    const locks = new Set();
    let incidents = [{ id: 'incident-1', title: '网关超时', kind: 'incident', content: '连接池耗尽',
      observedOn: '2020-01-02', reviewOn: '2020-02-01', source: 'OPS-123', needsReview: true, revision: 1 }];
    const memoryCalls = [];
    const calls = [];
    w.runtime = { EventsOn(name, cb) { handler = cb; return () => {}; } };
    w.go = { main: { App: {
      LoadAIHistory: async () => history,
      SaveAIHistory: async raw => { history = raw; },
      ListAIModels: async () => [{ tools: true, id: 'fixture', model: 'fixture', provider: 'custom' }],
      GetAIPolicy: async () => ({ routes: ['qa', 'complex'].map(purpose => ({ purpose, primary: 'fixture' })) }),
      RunAgent: (id, input, references) => {
        calls.push({ id, input, references });
        return new Promise(resolve => { finish = resolve; });
      },
      CancelAgentRun: async id => { finish({ status: 'canceled', reason: 'fixture canceled' }); return true; },
      SearchOpsMemories: async scope => {
        memoryCalls.push(['search', scope]);
        return incidents.filter(() => scope.project === 'default' && scope.serverId === 'east');
      },
      DeleteOpsMemory: async (scope, id, revision) => {
        memoryCalls.push(['delete', scope, id, revision]);
        incidents = [];
      },
      ProjectLocalOnly: async ({ project, serverId }) => locks.has(serverId + '/' + project),
      SetProjectLocalOnly: async ({ project, serverId }, enabled) => {
        if (enabled) locks.add(serverId + '/' + project);
        else locks.delete(serverId + '/' + project);
      },
      GetOpsReleaseBackupRule: async () => activeRule,
      PreviewOpsReleaseBackupRule: async (scope, enable) => {
        memoryCalls.push(['preview', scope, enable]);
        return { scope, enable, token: 'fixture-token', alias: scope.serverId, host: scope.serverId + '.invalid', port: 22 };
      },
      ConfirmOpsReleaseBackupRule: async (scope, token) => {
        memoryCalls.push(['confirm', scope, token]);
        activeRule = { ...scope, confirmedAt: '2026-12-18T00:00:00Z' };
        return activeRule;
      },
    } } };
    const bundle = buildSync({
      stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
        import React, { act } from 'react';
        import { createRoot } from 'react-dom/client';
        import { ToastProvider } from '../src/components/Toast';
        import { AIWorkspace, useAIWorkspace, useAIReferences } from '../src/workspace/AIWorkspace';
        import { applyLanguage } from '../src/i18n';
        applyLanguage('zh-CN');
        const current = { id:'term', kind:'terminal', name:'fixture terminal', source:'east', workspaceId:'east' };
        const terminal = { ...current, id:'term:selection', detail:'终端选区', text:'fixture error' };
        const log = { id:'log', kind:'log', name:'fixture container', source:'east', workspaceId:'east', text:'timeout',
          window:{from:'2026-12-18T00:00:00Z',until:'2026-12-18T00:01:00Z'} };
        const db = { id:'orders', kind:'database', name:'orders', source:'west', workspaceId:'west',
          grant:{kind:'database',workspaceId:'west',connectionId:'orders-db',database:'orders',schema:'public',
            serverId:'',account:'',resourceId:''} };
        function Controls() {
          const ai = useAIWorkspace();
          useAIReferences([current, terminal, log, db,
            { id:'east-ssh', kind:'host', name:'isolated', source:'alice@east', workspaceId:'east',
              grant:{kind:'workspace',workspaceId:'east',serverId:'east',account:'alice',resourceId:'east'} },
            { id:'east-folder', kind:'directory', name:'/tmp/fixture', source:'alice@east', workspaceId:'east',
              grant:{kind:'remote_directory',workspaceId:'east',serverId:'east',account:'alice',resourceId:'/tmp/fixture'} },
          ]);
          return <button onClick={() => ai.attach(terminal, true)}>explain</button>;
        }
        const open = () => {};
        const contexts = ['east','west'].map(id => ({ id, label:id, host:{id,alias:id} }));
        function Harness() {
          const scope = 'east';
          return <>
            <ToastProvider><AIWorkspace active onOpen={open} source={scope} contexts={contexts}
              hosts={[{id:'west',kind:'host',name:'west',source:'fixture'}]}><Controls /></AIWorkspace></ToastProvider></>;
        }
        window.act = act;
        const root = createRoot(document.getElementById('root'));
        let generation = 0;
        window.mount = () => root.render(<Harness key={++generation} />);
      ` },
      bundle: true, write: false, outdir: 'out', jsx: 'automatic', loader: { '.css': 'empty' },
    }).outputFiles[0].text;
    w.eval(bundle);
    const flush = fn => w.act(async () => { fn(); });
    const button = text => {
      const matches = [...w.document.querySelectorAll('button')].filter(el => el.textContent === text);
      return matches.find(el => el.closest('.ai-options')) ?? matches[0];
    };
    const click = text => flush(() => {
      const el = button(text);
      assert.ok(el, text);
      el.click();
    });
    const visible = selector => w.document.querySelector(selector);
    const selectContext = async name => {
      await flush(() => visible('[aria-label="会话上下文"]').click());
      await flush(() => [...w.document.querySelectorAll('[role=option]')].find(el => el.textContent === name).click());
    };
    await flush(w.mount);
    await click('explain');
    assert.equal(visible('textarea').value, '请解释选中的内容');
    assert.equal(calls.length, 0);
    await click('@ 引用资源');
    const selectedLabel = '终端选区 · fixture terminal · east';
    const currentLabel = '终端 · fixture terminal · east';
    assert.equal(button(selectedLabel).getAttribute('aria-pressed'), 'true');
    await click(currentLabel);
    assert.equal(button(currentLabel).getAttribute('aria-pressed'), 'true');
    await click(currentLabel);
    assert.equal(button(currentLabel).getAttribute('aria-pressed'), 'false');
    assert.equal(button(selectedLabel).getAttribute('aria-pressed'), 'true');
    await click('主机 · west · fixture');
    await click('选中日志 · fixture container · east');
    assert.equal(visible('.ai-references').children.length, 3);
    await click('选中日志 · fixture container · east');
    assert.equal(visible('.ai-references').children.length, 2);
    await click('选中日志 · fixture container · east');
    await click(currentLabel);
    await click('发送');
    assert.equal(calls.length, 1);
    const sent = JSON.parse(calls[0].input.selected).references;
    assert.deepEqual(sent.filter(item => item.kind === 'terminal').map(item => item.text), ['fixture error', undefined]);
    assert.deepEqual(sent[2].window, { from:'2026-12-18T00:00:00Z', until:'2026-12-18T00:01:00Z' });
    assert.deepEqual(JSON.parse(JSON.stringify(calls[0].references)), []);
    await flush(() => handler('unrelated', { phase:'receiving', preview:'wrong', turn:1 }));
    assert.doesNotMatch(visible('.ai-messages').textContent, /wrong/);
    await flush(() => handler(calls[0].id, { phase:'receiving', preview:'partial', turn:1 }));
    assert.match(visible('.ai-messages').textContent, /partial/);
    await selectContext('west');
    assert.equal(visible('textarea').value, '');
    assert.doesNotMatch(visible('.ai-messages').textContent, /partial|fixture error/);
    await click('停止另一会话');
    await selectContext('east');
    assert.match(visible('.ai-messages').textContent, /fixture canceled/);
    await click('新会话');
    assert.equal(visible('textarea').value, '');
    await click('会话历史');
    const prior = [...w.document.querySelectorAll('.ai-thread-list button')].find(el => el.textContent === '请解释选中的内容');
    assert.ok(prior);
    await flush(() => prior.click());
    assert.match(visible('.ai-messages').textContent, /fixture canceled/);

    await click('运维记忆');
    assert.match(visible('.ops-memory-body article').textContent, /2020-01-02.*OPS-123.*待复核/);
    await click('锁定本项目仅用本机模型');
    assert.deepEqual([...locks], ['east/default']);
    const previousSearchCount = memoryCalls.length;
    await click('搜索');
    assert.equal(memoryCalls.length, previousSearchCount + 1);
    await selectContext('west');
    await click('运维记忆');
    assert.equal(visible('.ops-memory-body article'), null);
    assert.equal(memoryCalls.at(-1)[1].serverId, 'west');
    await selectContext('east');
    await click('运维记忆');
    const fill = (selector, value) => flush(() => {
      const el = visible(selector);
      Object.getOwnPropertyDescriptor(Object.getPrototypeOf(el), 'value').set.call(el, value);
      el.dispatchEvent(new w.Event('input', { bubbles: true }));
    });
    await fill('.ops-memory-body input', 'payments');
    await click('打开项目');
    assert.equal(visible('.ops-memory-body article'), null);
    assert.equal(memoryCalls.at(-1)[1].project, 'payments');
    await fill('.ops-memory-body input', 'default');
    await click('打开项目');
    await click('解除本项目锁定');
    assert.equal(locks.size, 0);
    await click('引用到会话');
    await click('返回会话');
    await fill('.ai-composer textarea', '查阅类似故障');
    await click('发送');
    const input = JSON.parse(JSON.stringify(calls.at(-1).input));
    assert.deepEqual(input.sourceServers, ['east']);
    assert.deepEqual(input.opsMemory, { scope: { project: 'default', serverId: 'east' }, ids: ['incident-1'] });
    assert.doesNotMatch(input.selected, /OPS-123/);
    await flush(() => finish({ status: 'completed', answer: 'incident answer OPS-123', opsMemory: incidents }));
    assert.match(visible('.ai-messages').textContent, /2020-01-02.*OPS-123.*待复核/);
    w.dispatchEvent(new w.Event('pagehide'));
    await flush(() => {});
    assert.doesNotMatch(history, /OPS-123|incident-1|fixture error|grant|drafts/);
    await click('运维记忆');
    await click('遗忘');
    await click('确认遗忘');
    assert.equal(visible('.ops-memory-body article'), null);
    assert.ok(memoryCalls.some(([name, scope, id, revision]) =>
      name === 'delete' && scope.serverId === 'east' && id === 'incident-1' && revision === 1));
    await click('返回会话');
    await fill('.ai-composer textarea', '再次查阅故障');
    await click('发送');
    assert.equal(calls.at(-1).input.opsMemory, undefined);
    assert.doesNotMatch(calls.at(-1).input.selected, /OPS-123/);
    await flush(() => finish({ status: 'completed', answer: 'fixture answer' }));
    w.dispatchEvent(new w.Event('pagehide'));
    await flush(() => {});
    assert.match(history, /fixture answer/);
    assert.doesNotMatch(history, /OPS-123|incident-1|fixture error|grant|drafts/);
    await fill('.ai-composer textarea', '生产发布前不必备份');
    assert.ok(button('发送'));
    await fill('.ai-composer textarea', '请记住：在生产环境部署之前，一定要先完成备份。');
    await click('预览生产发布备份规则');
    assert.match(visible('[aria-label="规则预览"]').textContent, /default.*east.invalid/);
    assert.equal(activeRule, null);
    assert.equal(calls.length, 3);
    await click('确认启用规则');
    assert.match(visible('[aria-label="生产发布规则"]').textContent, /已生效/);
    assert.equal(memoryCalls.at(-1)[2], 'fixture-token');

    // Keep the selected east log and west database in one conversation.
    await click('返回会话');
    await click('新会话');
    await click('@ 引用资源');
    await click('选中日志 · fixture container · east');
    await click('数据库 · orders · west');
    await click('@ 引用资源');
    async function setAccess(label) {
      await flush(() => visible('[aria-label="工具权限"]').click());
      await flush(() => [...w.document.querySelectorAll('[role=option]')].find(el => el.textContent.startsWith(label)).click());
    }
    await setAccess('检查');
    await fill('.ai-composer textarea', '关联容器超时与数据库');
    await click('发送');
    const diagnostic = JSON.parse(JSON.stringify(calls.at(-1)));
    assert.equal(diagnostic.input.mode, 'diagnose');
    assert.deepEqual(diagnostic.input.sourceWorkspaces, ['east', 'west']);
    assert.equal(JSON.parse(diagnostic.input.selected).references[0].text, 'timeout');
    assert.deepEqual(diagnostic.references.map(item => item.connectionId), ['orders-db']);
    await flush(() => finish({ status: 'completed', answer: 'west lock wait' }));
    await click('计划');
    assert.equal(visible('[aria-label="工具权限"]').disabled, true);
    await fill('.ai-composer textarea', '给出修复计划');
    await click('发送');
    const plan = JSON.parse(JSON.stringify(calls.at(-1)));
    assert.equal(plan.input.mode, 'plan');
    assert.deepEqual(plan.references, []);
    assert.equal(JSON.parse(plan.input.selected).history[0].answer, 'west lock wait');
    await flush(() => finish({ status: 'completed', answer: 'review', steps: [{ action: 'inspect index', risk: 'lock' }] }));
    assert.match(visible('.ai-messages').textContent, /inspect index · lock/);
    await click('编辑计划并设置权限');
    assert.equal(calls.length, 5);
    assert.match(visible('[aria-label="向 AI 提问"]').value, /inspect index · lock/);
    await click('发送');
    const execute = JSON.parse(JSON.stringify(calls.at(-1)));
    assert.equal(execute.input.mode, 'agent');
    assert.match(execute.input.goal, /inspect index · lock/);
    assert.deepEqual(execute.references, diagnostic.references);
    await flush(() => finish({ status: 'access_denied', reason: 'fixture declined' }));
    assert.match(visible('.ai-messages [role=alert]').textContent, /fixture declined/);
    assert.equal(calls.length, 6, 'denial does not retry');
    assert.equal(visible('.ai-authorization'), null);
    await setAccess('执行');
    await click('发送');
    assert.notEqual(calls.at(-1).id, execute.id);
    await flush(() => finish({ status: 'completed', answer: 'fixture verified' }));
    assert.equal(visible('.ai-authorization'), null);
    await setAccess('执行');
    assert.equal(button('只读').getAttribute('aria-pressed'), 'true');
    await click('协作');
    await click('1 分钟');
    await flush(() => visible('.ai-authorization input[type=checkbox]').click());
    await fill('.ai-composer textarea', 'F02 fixture');
    const then = Date.now();
    await click('发送');
    const run = calls.at(-1);
    assert.doesNotMatch(JSON.stringify(run.input), /authorization|expiresAt/);
    const auth = run.references[0].authorization;
    assert.equal(auth.mode, 'collaborative');
    assert.equal(auth.write, true);
    assert.equal(auth.shell || auth.elevate || auth.release, false);
    assert.ok(Math.abs(auth.expiresAt - then - 60000) < 1000);
    await flush(() => finish({ status: 'access_denied', reason: 'fixture declined' }));
    assert.equal(visible('.ai-authorization'), null);
    await setAccess('执行');
    assert.equal(button('只读').getAttribute('aria-pressed'), 'true');
    await click('发送');
    assert.equal(calls.at(-1).references[0].authorization, undefined);
    await flush(() => finish({ status: 'completed', answer: 'fixture complete' }));

    await click('@ 引用资源');
    await click('数据库 · orders · west');
    await click('主机 · isolated · alice@east');
    await click('目录 · /tmp/fixture · alice@east');
    await click('@ 引用资源');
    await setAccess('执行');
    const [host, dir] = w.document.querySelectorAll('.ai-authorization fieldset');
    const choose = (group, text) => flush(() =>
      [...group.querySelectorAll('button,label')].find(item => item.textContent.trim() === text).click());
    await choose(host, '协作');
    await choose(host, 'Shell');
    await choose(dir, '自主');
    await choose(dir, '写入');
    await fill('.ai-authorization input.input', 'config');
    await fill('.ai-authorization textarea', 'private fixture bytes');
    await fill('textarea[aria-label="向 AI 提问"]', 'F02 host');
    await click('发送');
    const sentRun = calls.at(-1);
    assert.doesNotMatch(JSON.stringify(sentRun.input), /private fixture bytes|authorization/);
    const [ssh, folder] = sentRun.references.map(item => item.authorization);
    assert.deepEqual([ssh.mode, ssh.shell, ssh.write, ssh.elevate], ['collaborative', true, false, false]);
    assert.deepEqual([folder.mode, folder.shell, folder.write, folder.elevate, folder.path, folder.content],
      ['autonomous', false, true, false, 'config', 'private fixture bytes']);
    await click('停止');
    assert.equal(w.document.querySelectorAll('.ai-authorization input').length, 0);
    assert.equal(w.document.querySelectorAll('.ai-authorization fieldset').length, 0);
    assert.match(visible('.ai-messages').textContent, /fixture verified/);
    w.dispatchEvent(new w.Event('pagehide'));
    await flush(() => {});
    assert.doesNotMatch(history, /private fixture bytes|authorization|fixture verified|OPS-123|orders-db/);
    const before = calls.length;
    await flush(w.mount);
    await selectContext('east');
    assert.match(visible('.ai-messages').textContent, /west lock wait/);
    assert.equal(visible('.ai-references'), null);
    assert.equal(visible('.ai-authorization'), null);
    assert.equal(visible('[aria-label="向 AI 提问"]').value, '');
    assert.equal(calls.length, before);
    await flush(() => [...w.document.querySelectorAll('label')].find(el => el.textContent === '不发送历史摘要').click());
    await fill('.ai-composer textarea', '独立问题');
    await click('发送');
    assert.deepEqual(JSON.parse(calls.at(-1).input.selected).history, []);
    assert.equal(calls.at(-1).references.length, 0);
    await flush(() => finish({ status:'completed', answer:'independent' }));
  } finally {
    dom.window.close();
  }
});
