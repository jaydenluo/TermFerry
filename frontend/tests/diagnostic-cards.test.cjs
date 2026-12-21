const { test } = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { testDOM } = require('./test-dom.cjs');

test('B05 evidence cards accept only original grants, replay UTC gaps and select comparison rows', async () => {
  const dom = testDOM('<div id="root"></div>', { url: 'https://fixture.invalid', runScripts: 'outside-only', pretendToBeVisual: true });
  const w = dom.window;
  try {
    w.IS_REACT_ACT_ENVIRONMENT = true;
    w.MessageChannel = class {
      constructor() {
        this.port1 = {};
        this.port2 = { postMessage: () => w.setTimeout(() => this.port1.onmessage?.(), 0) };
      }
    };
    w.ResizeObserver = class { observe() {} disconnect() {} };
    w.HTMLCanvasElement.prototype.getContext = () => null;
    w.HTMLElement.prototype.scrollIntoView = () => {};
    w.crypto.randomUUID = () => 'fixture-request';
    w.runtime = { EventsOnMultiple: () => () => {} };
    const calls = [];
    const directories = [];
    w.go = { main: { App: {
      ListRemoteDir: async (workspace, directory) => {
        directories.push([workspace, directory]);
        return [{ path: '/logs/a.log', name: 'a.log', isDir: false, size: 12 }];
      },
      CompareDatabaseData: async (input) => {
        calls.push(input);
        return {
          source: input.source, target: input.target, engine: 'mysql', summary: { sourceOnly: 1, targetOnly: 0, changed: 0, equal: 0, duplicateKey: 0, nullKey: 0, collationConflict: 0 },
          keyColumns: [{ source: 'id', target: 'id' }], columnMappings: [{ source: 'id', target: 'id' }],
          differences: [{ id: 'r1', kind: 'sourceOnly', key: ['1'], source: ['1'], target: [], columns: ['id'], sourceCount: 1, targetCount: 0 }],
          warnings: [], sourceRows: 1, targetRows: 0, fingerprint: 'fixture-fingerprint', comparisonMode: 'full', durationMs: 12,
        };
      },
    } } };
    const bundle = buildSync({
      stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
        import React, { act, useState } from 'react';
        import { createRoot } from 'react-dom/client';
        import { applyLanguage } from '../src/i18n';
        import { DiagnosticCards, faultTimeline } from '../src/workspace/DiagnosticCards';
        import { evidenceAction, trendPoints, sections } from '../src/workspace/diagnosticEvidence';
        import DatabaseComparePanel from '../src/workspace/database/DatabaseComparePanel';
        import DockerDashboard from '../src/workspace/DockerDashboard';
        import WorkspaceMonitor from '../src/workspace/WorkspaceMonitor';
        import FileTree from '../src/workspace/FileTree';
        import { ContextMenuProvider } from '../src/components/ContextMenu';
        import { ToastProvider } from '../src/components/Toast';
        applyLanguage('zh-CN');
        const grants = [
          { workspaceId:'east', serverId:'east-server', account:'ops', kind:'workspace', resourceId:'east' },
          { workspaceId:'west', serverId:'west-server', account:'ops', kind:'workspace', resourceId:'west' },
          { workspaceId:'east', serverId:'east-server', account:'ops', kind:'remote_directory', resourceId:'/logs' },
          { workspaceId:'east-db', kind:'database', connectionId:'db1', database:'shop', schema:'shop' },
          { workspaceId:'west-db', kind:'database', connectionId:'db2', database:'shop', schema:'shop' },
        ];
        const resource = g => ({ handle:'fixture', kind:g.kind, serverId:g.serverId, account:g.account,
          resourceId:g.kind === 'database' ? [g.connectionId,g.database,g.schema].join('/') : g.resourceId });
        const window = { from:'2026-12-18T00:00:00Z', until:'2026-12-18T00:05:00Z' };
        const containerId = 'a'.repeat(64);
        const section = (source, data, props = {}) => ({ source, data, time:'2026-12-18T00:10:00Z',zone:'UTC',missing:[],truncated:false,...props });
        const item = (id,tool,g,args,snapshot,extra = {}) => ({ id,tool,source:resource(g),status:'succeeded',at:'2026-12-18T00:10:00Z',
          view:{workspaceId:g.workspaceId,arguments:JSON.stringify(args),snapshot:JSON.stringify(snapshot),...extra} });
        const docker = (id,g,name,line,extra = {}) => item(id,'ssh.diagnose',g,{containerId,window},{
          containers:section('Docker ps',{containers:[{id:containerId,name}]}),
          logs:section('Docker logs',line,{window}),...extra
        });
        const evidence = [
          docker('E1',grants[1],'nginx','2026-12-18T08:00:01+08:00 proxy timeout',{
            host:section('Linux /proc',{collectedAt:'2026-12-18T00:10:05Z'},{observedFrom:'2026-12-18T00:10:00Z',observedUntil:'2026-12-18T00:10:01Z'}),
            trend:section('collector',[
              {time:Date.parse('2026-12-18T00:01:00Z'),cpu:0},
              {time:Date.parse('2026-12-18T00:02:00Z'),memory:12},
              {time:Date.parse('2026-12-18T00:06:00Z'),cpu:42},
              {time:'2026-12-18T00:03:00',memory:24}
            ],{window,missing:['missing interval']})
          }),
          docker('E2',grants[0],'backend-app','2026-12-17T19:00:02-05:00 app timeout'),
          docker('E3',grants[0],'redis','2026-12-18T00:00:03Z cache timeout'),
          item('E4','database.slow_queries',grants[3],{}, {observations:[{at:'2026-12-18T00:00:04Z',durationMs:9}]}),
          item('E5','disk.scan',grants[2],{},section('filesystem',{largestFiles:[{path:'/logs/a.log',sizeBytes:12},{path:'/private/x.log',sizeBytes:20},{path:'/logs/../x.log',sizeBytes:100}]})),
          item('E6','database.compare',grants[3],{sourceTable:'orders',targetTable:'copy'},{changes:[]},{peerSource:resource(grants[4]),peerWorkspaceId:'west-db'}),
          item('E7','database.query',grants[3],{table:'orders',columns:['id'],limit:10},{rows:[['1']]}),
          docker('E8',grants[0],'unknown','2026-12-18T00:00:00 ambiguous stamp'),
          {...docker('E9',grants[0],'unknown',''),status:'failed',error:'offline'},
          item('E10','database.query',grants[3],{table:'orders',columns:['id,secret'],limit:10},{rows:[]}),
          item('E11','database.slow_queries',grants[3],{},{observations:[]}),
        ];
        const action = (id,key,file,permissions=grants) => evidenceAction(evidence.find(item=>item.id===id),permissions,key,file);
        globalThis.fixture = { action, timeline:faultTimeline(evidence), points:trendPoints(sections(evidence[0]).find(([key])=>key==='trend')[1],'cpu'), actions:[] };
        const workspaces = [
          {workspaceId:'east-db',name:'east',endpoints:[{profileId:'db1',name:'DB 1',database:'shop',engine:'mysql'}]},
          {workspaceId:'west-db',name:'west',endpoints:[{profileId:'db2',name:'DB 2',database:'shop',engine:'mysql'}]},
        ];
        function Harness() {
          const [navigation,setNavigation] = useState();
          const comparison = navigation?.kind === 'compare' ? navigation : undefined;
          return <><DiagnosticCards evidence={evidence} grants={grants} remaining={['missing cause']} onNavigate={a=>{
            globalThis.fixture.actions.push(a); setNavigation(a);
          }} />
          {navigation?.kind === 'file' && <React.StrictMode><FileTree workspaceId={navigation.workspaceId}
            serverId={navigation.serverId} homeDir="/logs" diagnosticRequest={navigation}
            onNavigate={()=>{throw Error('unexpected terminal navigation')}}
            onOpenFile={()=>{throw Error('unexpected file open')}} onNotify={()=>{}} /></React.StrictMode>}
          {navigation?.kind === 'logs' && <DockerDashboard serverId={navigation.serverId} diagnosticRequest={navigation} />}
          {navigation?.kind === 'monitor' && <WorkspaceMonitor workspaceId={navigation.workspaceId} diagnosticRequest={navigation} active />}
          {comparison && <DatabaseComparePanel workspaces={workspaces} workspaceId="east-db" profileId="db1" initial={comparison} onSync={()=>{throw Error('unexpected sync')}} />}</>;
        }
        globalThis.act = act;
        globalThis.mount = () => createRoot(document.getElementById('root')).render(
          <ToastProvider><ContextMenuProvider><Harness/></ContextMenuProvider></ToastProvider>);
      ` },
      bundle: true, write: false, outdir: 'out', jsx: 'automatic', loader: { '.css': 'empty' },
    }).outputFiles[0].text;
    w.eval(bundle);
    const f = w.fixture;
    assert.equal(f.action('E5', 'disk', '/private/x.log'), undefined);
    assert.equal(f.action('E5', 'disk', '/logs/../x.log'), undefined);
    assert.equal(f.action('E6', undefined, undefined, []), undefined);
    assert.equal(f.action('E9', 'logs'), undefined);
    assert.equal(f.action('E10'), undefined);
    assert.equal(f.action('E7').query.limit, 10);
    assert.equal(f.points.length, 1);
    assert.equal(f.points[0].value, 0);
    assert.equal(f.points[0].breakBefore, true);
    const logEntries = Array.from(f.timeline).filter(e => /timeout/.test(e.text));
    assert.deepEqual(logEntries.map(e => e.time), [Date.parse('2026-12-18T00:00:01Z'), Date.parse('2026-12-18T00:00:02Z'), Date.parse('2026-12-18T00:00:03Z')]);
    assert.match(logEntries[0].uncertain, /5000 ms/);
    assert.deepEqual(logEntries.map(e => e.role), ['反向代理', '应用', '缓存']);
    assert.match(logEntries[0].source, /west-server.*Docker logs.*nginx/);
    assert.ok(f.timeline.some(e => e.evidence === 'E4' && e.role === '数据库' && /db1\/shop\/shop/.test(e.source)));
    assert.ok(f.timeline.some(e => e.text.includes('missing interval') && e.time === undefined && e.pending));
    assert.ok(f.timeline.some(e => e.text.includes('ambiguous stamp') && e.time === undefined));
    assert.ok(f.timeline.every(e => !e.text.includes('CPU 42%') && !e.text.includes('24 B')));
    assert.ok(f.timeline.some(e => e.text === 'CPU 0%'));
    await w.act(async () => w.mount());
    const timeline = w.document.querySelector('.diagnostic-timeline').textContent;
    assert.match(timeline, /事实 · CPU 0%/);
    assert.match(timeline, /角色推测 · 反向代理/);
    assert.match(timeline, /推测对齐时间/);
    const gap = [...w.document.querySelectorAll('.diagnostic-event span')].find(el => el.textContent.includes('missing interval'));
    assert.match(gap.textContent, /^待验证 · /);
    assert.doesNotMatch(timeline, /CPU 42%/);
    const button = text => [...w.document.querySelectorAll('button')].find(el => el.textContent === text);
    const click = text => w.act(async () => { assert.ok(button(text), text); button(text).click(); });
    await click('定位文件');
    assert.equal(f.actions.at(-1).path, '/logs/a.log');
    assert.deepEqual(directories, [['east', '/logs'], ['east', '/logs']]);
    assert.match(w.document.querySelector('[role="treeitem"][aria-selected="true"]').textContent, /a\.log/);
    await click('打开原始日志');
    assert.equal(f.actions.at(-1).workspaceId, 'west');
    assert.match(w.document.querySelector('.diagnostic-replay pre').textContent, /08:00:01\+08:00 proxy timeout/);
    await click('打开服务器监控');
    assert.equal(f.actions.at(-1).kind, 'monitor');
    assert.match(w.document.querySelector('.diagnostic-replay pre').textContent, /00:10:05Z/);
    await click('打开原始查询或表');
    assert.equal(f.actions.at(-1).endpoint.table, 'orders');
    assert.deepEqual(Array.from(f.actions.at(-1).query.columns), ['id']);
    await click('打开数据库对比');
    assert.equal(calls.length, 0);
    const inputs = [...w.document.querySelectorAll('.db-compare-endpoint input')];
    assert.deepEqual(inputs.map(input => input.value), ['shop', 'orders', 'shop', 'copy']);
    await click('开始比较');
    assert.equal(calls.length, 1);
    assert.equal(calls[0].source.connectionId, 'db1');
    assert.equal(calls[0].target.connectionId, 'db2');
    const row = w.document.querySelector('[aria-label="选择操作 1"]');
    assert.equal(row.checked, false);
    await w.act(async () => row.click());
    assert.equal(row.checked, true);
    await w.act(async () => row.click());
    assert.equal(row.checked, false);
    assert.equal(calls.length, 1);
  } finally {
    w.close();
  }
});
