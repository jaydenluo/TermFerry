import { useToolActivity } from './DatabaseToolActivity';
import { useLayoutEffect, useRef, useState } from 'react';
import {
  CancelDatabaseRequest, GetDorisLoadState, GetDorisTable, ProbeDorisStreamLoad, TransferDorisTable,
} from '../../../wailsjs/go/main/App';
import { service } from '../../../wailsjs/go/models';
import { useConfirmation } from '../../components/ConfirmationDialog';
import { diagnostic, t } from '../../i18n';
import { EndpointPanel, makeEndpoint, parseMappings } from './DatabaseComparePanel';
import { DatabaseMappingActions, DatabaseMappingNotes, mappingText, useDatabaseMapping } from './DatabaseMappingActions';
import type { ConnectedDatabaseWorkspace } from './types';

type TransferResult = service.DorisStreamLoadResult & {
  shards?: Array<{ first: number; last: number; bytes: number; label: string; digest: string; state: string; status: string }>;
  strategy?: string; mapping?: string; previewToken?: string; expectedDigest?: string; actualDigest?: string;
};

type HistoryEntry = TransferResult & {
  database: string; table: string; createdAt: string; retryOf?: string; retriedBy?: string;
  rejections?: Array<{ row: number; field: string; reason: string }>;
};
type HistoryBridge = {
  ListDorisHistory: (...args: string[]) => Promise<HistoryEntry[]>;
  CheckDorisHistory: (...args: string[]) => Promise<HistoryEntry>;
};
const historyBridge = () => (window as unknown as { go: { main: { App: HistoryBridge } } }).go.main.App;

type DorisRequest = { id: string; workspaceId: string; kind: 'read' | 'write' };

function cancelRequest(request: DorisRequest) {
  return CancelDatabaseRequest(request.workspaceId, request.id);
}

export default function DatabaseDorisPanel({ workspaceId, profileId, workspaces, visible }: {
  workspaceId: string; profileId: string; workspaces: ConnectedDatabaseWorkspace[]; visible: boolean;
}) {
  const confirm = useConfirmation();
  const [source, setSource] = useState(() => makeEndpoint(workspaces, workspaces.find((item) => item.workspaceId !== workspaceId)?.workspaceId || workspaceId));
  const [target, setTarget] = useState(() => makeEndpoint(workspaces, workspaceId, profileId));
  const [mapping, setMapping] = useState('');
  const [stamp, setStamp] = useState('');
  const [mappingNotes, setMappingNotes] = useState<string[]>();
  const [history, setHistory] = useState<HistoryEntry[]>();
  const [filter, setFilter] = useState('');
  const [retryOf, setRetryOf] = useState('');
  const [batchId, setBatchId] = useState<string>(() => crypto.randomUUID());
  const [label, setLabel] = useState('');
  const [state, setState] = useState('');
  const [probe, setProbe] = useState<service.DorisStreamLoadProbe>();
  const [details, setDetails] = useState<service.DorisTable>();
  const [result, setResult] = useState<TransferResult>();
  const [requestKind, setRequestKind] = useState<DorisRequest['kind']>();
  const [error, setError] = useState('');
  const pending = useRef<DorisRequest>();
  const busy = requestKind !== undefined;
  const writing = requestKind === 'write';
  const profile = (endpoint: service.DatabaseCompareEndpoint) => workspaces.find((entry) => entry.workspaceId === endpoint.workspaceId)
    ?.endpoints.find(({ profileId }) => profileId === endpoint.connectionId);
  const sourceProfile = profile(source);
  const targetProfile = profile(target);
  const autoMapping = useDatabaseMapping(source, target, 'doris', false, visible);
  const formBusy = busy || autoMapping.busy;
  useToolActivity('doris', formBusy, source, target);
  const supported = !!sourceProfile && ['mysql', 'postgres', 'doris'].includes(sourceProfile.engine) && targetProfile?.engine === 'doris';
  const hasTarget = targetProfile?.engine === 'doris' && !!target.database && !!target.table;
  const canLoad = supported && hasTarget && !!sourceProfile && !!source.database && !!source.table && !!batchId.trim()
    && (!stamp || !!mapping.trim()) && JSON.stringify(source) !== JSON.stringify(target);

  function abandonRead() {
    const request = pending.current;
    if (request?.kind !== 'read') return;
    pending.current = undefined;
    setRequestKind(undefined);
    void cancelRequest(request).catch(() => {});
  }

  function clearMapping() {
    if (stamp) setMapping('');
    setStamp('');
    setMappingNotes(undefined);
  }

  function clearVerification() {
    setResult(undefined);
    setState('');
    setError('');
  }

  function changeVerificationInput(update?: () => void, nextLabel = '') {
    if (pending.current?.kind === 'write') return;
    abandonRead();
    clearVerification();
    setLabel(nextLabel);
    update?.();
  }

  // Connection availability can also change outside the form.
  const connectionScope = JSON.stringify([
    workspaceId, profileId, source, target, sourceProfile?.engine, sourceProfile?.database, targetProfile?.engine, targetProfile?.database,
  ]);
  useLayoutEffect(() => {
    setRetryOf('');
  }, [workspaceId, profileId, target.workspaceId, target.connectionId, target.database, target.table]);
  useLayoutEffect(() => {
    setRequestKind(undefined);
    setHistory(undefined);
    clearVerification();
    setLabel('');
    setProbe(undefined);
    setDetails(undefined);
    return () => {
      const request = pending.current;
      pending.current = undefined;
      if (request) void cancelRequest(request).catch(() => {});
    };
  }, [connectionScope]);

  async function call<T>(action: (requestId: string) => Promise<T>, show: (value: T) => void,
    approve?: () => Promise<boolean>) {
    if (pending.current) return;
    const current: DorisRequest = { id: crypto.randomUUID(), workspaceId: target.workspaceId, kind: approve ? 'write' : 'read' };
    pending.current = current;
    setRequestKind(current.kind);
    setError('');
    try {
      if (approve && (!await approve() || pending.current !== current)) return;
      if (approve) { setResult(undefined); setHistory(undefined); }
      const outcome = await action(current.id);
      if (pending.current === current) show(outcome);
    } catch (failure) { if (pending.current === current) setError(diagnostic(failure)); }
    finally {
      if (pending.current === current) {
        pending.current = undefined;
        setRequestKind(undefined);
      }
    }
  }

  async function load(verifyOnly: boolean, preflightOnly = false) {
    if (!canLoad || formBusy || pending.current) return;
    const writingBatch = !verifyOnly && !preflightOnly;
    if (writingBatch && (result?.state !== 'READY' || !result.previewToken)) return;
    if (!writingBatch) clearVerification();
    let columnMap: Record<string, string>;
    try {
      const pairs = parseMappings(mapping);
      columnMap = Object.fromEntries(pairs.map(({ source, target }) => [target, source]));
      if (Object.keys(columnMap).length !== pairs.length) throw new Error(t('目标字段映射重复'));
    } catch (failure) { setError(diagnostic(failure)); return; }
    const input = service.DorisTransferInput.createFrom({ source, database: target.database, table: target.table, batchId: batchId.trim(), columnMap, mappingStamp: stamp, verifyOnly });
    Object.assign(input, { retryOf, preflightOnly, previewToken: writingBatch ? result?.previewToken : undefined });
    await call((id) => TransferDorisTable(target.workspaceId, target.connectionId, input, id), (outcome) => {
      setResult(outcome);
      if (writingBatch || outcome.state === 'VISIBLE') setRetryOf('');
      setState('');
      setLabel(outcome.label);
    }, !writingBatch ? undefined : () => confirm({ title: t('确认 Doris 批量导入'),
      message: t('向 Doris 表「{0}」导入批次 {1}？', target.table, input.batchId), actionLabel: t('导入批次') }));
  }

  return <section className="db-compare-panel" aria-label={t('Doris 导入')} hidden={!visible}>
    <div className="db-compare-content">
      <div className="db-compare-endpoints">
        <EndpointPanel title={t('源端')} endpoint={source} engine={sourceProfile?.engine} workspaces={workspaces} mode="data" busy={writing || autoMapping.busy}
          onChange={(next) => changeVerificationInput(() => { setSource(next); clearMapping(); })} />
        <EndpointPanel title={t('目标端')} endpoint={target} engine={targetProfile?.engine} workspaces={workspaces} mode="data" busy={writing || autoMapping.busy}
          onChange={(next) => changeVerificationInput(() => {
            setTarget(next);
            clearMapping();
            setProbe(undefined);
            setDetails(undefined);
          })} />
      </div>
      {targetProfile && targetProfile.engine !== 'doris' && <p>{t('请选择 Doris 目标连接。')}</p>}
      <DatabaseMappingActions mapping={autoMapping} disabled={busy || !supported}
        canSave={!!source.table.trim() && !!target.table.trim() && !!mapping.trim()}
        onAction={(action) => void autoMapping.run(action, () => {
          if (action === 'load') return [];
          const pair = { source: source.table.trim(), target: target.table.trim() };
          if (action === 'suggest') return pair.source || pair.target ? [pair] : [];
          return [{ ...pair, stamp, fields: parseMappings(mapping) }];
        }, ([row]) => changeVerificationInput(() => {
          setSource({ ...source, table: row.source });
          setTarget({ ...target, table: row.target });
          setMapping(mappingText(row.fields));
          setStamp(row.stamp);
          setMappingNotes(row.notes);
          setProbe(undefined);
          setDetails(undefined);
        }))} />
      <DatabaseMappingNotes notes={mappingNotes} />
      <fieldset className="db-form-grid db-sync-settings" disabled={writing || autoMapping.busy}>
        <label className="field"><span className="field-label">{t('导入批次 ID')}</span><input className="input mono" value={batchId}
          readOnly={!!retryOf} onChange={(event) => changeVerificationInput(() => setBatchId(event.target.value))} /></label>
        <label className="field"><span className="field-label">{t('数据字段映射')}</span><textarea className="input mono" rows={2} value={mapping}
          placeholder={t('每行一个，可写「源 → 目标」')}
          onChange={(event) => changeVerificationInput(() => setMapping(event.target.value))} /></label>
      </fieldset>
      <div className="db-compare-actions">
        <button className="btn" type="button" disabled={!hasTarget || formBusy} onClick={() => void call((id) => GetDorisTable(target.workspaceId, target.connectionId, target.database, target.table, id), setDetails)}>{t('读取 Doris 表结构')}</button>
        <button className="btn" type="button" disabled={!hasTarget || formBusy} onClick={() => void call((id) => ProbeDorisStreamLoad(target.workspaceId, target.connectionId, target.database, target.table, id), setProbe)}>{t('检查导入链路')}</button>
        <button className="btn" type="button" disabled={!canLoad || formBusy || !!retryOf} onClick={() => void load(true)}>{t('核对已提交批次')}</button>
        <button className="btn btn-primary" type="button" disabled={!canLoad || formBusy} onClick={() => void load(false, true)}>{t('写入预检')}</button>
        <button className="btn btn-primary" type="button" disabled={!canLoad || formBusy || result?.state !== 'READY' || !result.previewToken} onClick={() => void load(false)}>{t('导入批次')}</button>
        {busy && <button className="btn" type="button" onClick={() => {
          const current = pending.current;
          if (current?.kind === 'read') {
            abandonRead();
          } else if (current) {
            void cancelRequest(current).catch((failure) => {
              if (pending.current === current) setError(diagnostic(failure));
            });
          }
        }}>{t('取消作业')}</button>}
      </div>
      {retryOf && <p role="status">{t('重试来源')} · {retryOf} <button type="button" className="btn" disabled={formBusy}
        onClick={() => changeVerificationInput(() => { setRetryOf(''); setBatchId(crypto.randomUUID()); })}>{t('取消重试')}</button></p>}
      {targetProfile?.engine === 'doris' && <section className="db-compare-results" style={{ overflowWrap: 'anywhere' }}>
        <div className="db-compare-actions">
          <label className="field"><span className="field-label">{t('导入历史 · 当前连接和已选库表')}</span>
            <input className="input mono" placeholder={t('导入批次 ID')} value={filter} disabled={formBusy}
              onChange={event => { setFilter(event.target.value); setHistory(undefined); }} /></label>
          <button type="button" className="btn" disabled={formBusy} onClick={() => void call(id =>
            historyBridge().ListDorisHistory(target.workspaceId, target.connectionId, target.database || '', target.table || '', filter.trim(), id),
            setHistory)}>{t('查询导入历史')}</button>
        </div>
        {history?.length === 0 && <p>{t('未找到导入记录')}</p>}
        <div style={{ maxHeight: '24rem', overflow: 'auto' }}>
          {history?.map(entry => <details key={JSON.stringify([entry.database, entry.table, entry.batchId])}>
            <summary>{new Date(entry.createdAt).toLocaleString()} · {entry.database}.{entry.table} · {entry.batchId} · {entry.state}</summary>
            {entry.retryOf && <p>{t('重试来源')} · {entry.retryOf}</p>}
            {entry.retriedBy && <p>{t('关联重试批次')} · {entry.retriedBy}</p>}
            <p>{t('输入摘要')} · {entry.digest}</p>
            <p>{t('输入行数')} · {entry.inputRows} · {entry.status} {entry.disposition}</p>
            <p>{t('写入 {0} 行，拒绝 {1} 行，未选中 {2} 行。', entry.loadedRows, entry.filtered, entry.unselected)}</p>
            {entry.shards?.map(part => <p className="mono" key={part.label}>{part.first}–{part.last} · {part.label} · {part.state} {part.status}</p>)}
            {entry.diagnostic && <p>{diagnostic(entry.diagnostic)}</p>}
            {entry.errorUrl && <p className="mono">{entry.errorUrl}</p>}
            {!!entry.rejections?.length && <p>{t('拒绝行明细（最多 100 条，行号按导入顺序）')}</p>}
            {entry.rejections?.map((item, i) => <p key={i}>{t('第 {0} 行 · 字段 {1}', item.row || '?', item.field || '?')} · {item.reason}</p>)}
            {(entry.filtered > 0 || entry.state !== 'VISIBLE') && (!entry.rejections?.length || entry.rejections.some(r => !r.row || !r.field)) &&
              <p>{t('明细不完整。可按原标签查 FE 事务状态，按 ErrorURL 或分片标签查 BE 导入错误日志。')}</p>}
            <div className="db-compare-actions">
              <button type="button" className="btn" disabled={formBusy} onClick={() => void call(id =>
                historyBridge().CheckDorisHistory(target.workspaceId, target.connectionId, entry.database, entry.table, entry.batchId, id),
                updated => setHistory(rows => rows?.map(row => row === entry ? updated : row)))}>{t('核对原标签')}</button>
              {entry.state === 'ABORTED' && !entry.retriedBy && <button type="button" className="btn"
                disabled={formBusy || entry.database !== target.database || entry.table !== target.table}
                onClick={() => changeVerificationInput(() => { setRetryOf(entry.batchId); setBatchId(crypto.randomUUID()); })}>
                {t('重试此批次（修正源数据后重新预检）')}</button>}
            </div>
          </details>)}
        </div>
      </section>}
      {error && <p className="alert alert-error" role="alert">{error}</p>}
      {probe && <p role="status">SQL {probe.sql ? '✓' : '—'} · FE {probe.fe ? '✓' : '—'} · BE {probe.be ? '✓' : '—'} · {diagnostic(probe.message)}</p>}
      {details && <details open><summary>{details.name} · {details.model} · {details.version}</summary>
        <pre>{details.ddl}</pre><p>{details.distribution}</p><p>{t('主键')} · {details.keys?.join(', ')}</p>
        {!!details.partitions?.length && <details><summary>{t('分区')} · {details.partitions.length}</summary><pre>{JSON.stringify(details.partitions, null, 2)}</pre></details>}
      </details>}
      {result && <section className="db-compare-results" aria-live="polite">
        <header><h2>{result.state === 'READY' ? t('写入预检') : t('Doris 导入结果')}</h2><span>{[result.state, result.status, result.disposition].filter(Boolean).join(' · ')}</span></header>
        {result.strategy && <p>{result.strategy}</p>}
        {result.mapping && <pre>{result.mapping}</pre>}
        <dl className="db-compare-summary">
          <div><dt>{t('导入批次 ID')}</dt><dd className="mono">{result.batchId || '—'}</dd></div>
          <div><dt>{t('Doris 导入标签')}</dt><dd className="mono">{result.label || '—'}</dd></div>
          <div><dt>{t('输入摘要')}</dt><dd className="mono">{result.digest || '—'}</dd></div>
          {result.expectedDigest && <div><dt>{t('预期摘要')}</dt><dd className="mono">{result.expectedDigest}</dd></div>}
          {result.actualDigest && <div><dt>{t('回读摘要')}</dt><dd className="mono">{result.actualDigest}</dd></div>}
        </dl>
        {!!result.shards?.length && <details>
          <summary>{t('导入分片')} · {result.shards.length}</summary>
          <div style={{ maxHeight: '16rem', overflow: 'auto', overflowWrap: 'anywhere' }}>
            {result.shards.map(part => <p key={part.label} className="mono">
              {part.first}–{part.last} · {part.bytes} B · {part.state} {part.status}<br />
              {part.label}<br />{part.digest}
            </p>)}
          </div>
        </details>}
        {result.actualDigest && result.actualDigest === result.expectedDigest && <p role="status">{t('回读数据与预期一致')}</p>}
        {result.state === 'READY' ? <p>{t('预检通过，共 {0} 行，已可见的分片将跳过。', result.inputRows)}</p> : <p>{t('写入 {0} 行，拒绝 {1} 行，未选中 {2} 行。', result.loadedRows, result.filtered, result.unselected)}</p>}
        {result.state === 'UNKNOWN' && <p role="alert">{t('分片状态未知，已停止导入。请保留批次 ID 并核对原标签。')}</p>}
        {result.diagnostic && <p>{diagnostic(result.diagnostic)}</p>}
        {result.errorUrl && <p className="mono">{result.errorUrl}</p>}
      </section>}
      <div className="db-compare-actions">
        <label className="field"><span className="field-label">{t('Doris 导入标签')}</span><input className="input mono" value={label} disabled={writing}
          onChange={(event) => changeVerificationInput(undefined, event.target.value)} /></label>
        <button className="btn" type="button" disabled={!hasTarget || !label.trim() || formBusy}
          onClick={() => void call((id) => GetDorisLoadState(target.workspaceId, target.connectionId, target.database, label.trim(), id), setState)}>{t('查询导入状态')}</button>
        {state && <span role="status">{state}</span>}
      </div>
    </div>
  </section>;
}
