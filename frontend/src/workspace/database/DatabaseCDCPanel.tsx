import { useToolActivity } from './DatabaseToolActivity';
import { useEffect, useRef, useState } from 'react';
import { CancelDatabaseRequest, InitializeDatabaseCDC, PollDatabaseCDC } from '../../../wailsjs/go/main/App';
import { service } from '../../../wailsjs/go/models';
import { useConfirmation } from '../../components/ConfirmationDialog';
import { diagnostic, t } from '../../i18n';
import { EndpointPanel, makeEndpoint } from './DatabaseComparePanel';
import type { ConnectedDatabaseWorkspace } from './types';

const statuses: Record<string, string> = {
  ready: '等待增量读取', paused: '已暂停', conflict: '冲突', failed: '失败', unknown: '状态未知', reinitialize: '需要重新初始化',
};

export default function DatabaseCDCPanel({ workspaceId, profileId, workspaces }: {
  workspaceId: string; profileId: string; workspaces: ConnectedDatabaseWorkspace[];
}) {
  const confirm = useConfirmation();
  const mysqlWorkspaces = workspaces.map((entry) => ({ ...entry, endpoints: entry.endpoints.filter((item) => item.engine === 'mysql') }))
    .filter((entry) => entry.endpoints.length > 0);
  const [source, setSource] = useState(() => makeEndpoint(mysqlWorkspaces, workspaceId, profileId));
  const [target, setTarget] = useState(() => makeEndpoint(mysqlWorkspaces, mysqlWorkspaces.find((entry) => entry.workspaceId !== workspaceId)?.workspaceId || workspaceId));
  const [jobId, setJobId] = useState('');
  const [result, setResult] = useState<service.DatabaseCDCResult>();
  const [error, setError] = useState('');
  const [running, setRunning] = useState(false);
  useToolActivity('cdc', running, source, target);
  const pending = useRef<{ id: string; workspaceId: string }>();
  const active = (endpoint: service.DatabaseCompareEndpoint) => mysqlWorkspaces.some((entry) =>
    entry.workspaceId === endpoint.workspaceId && entry.endpoints.some((item) => item.profileId === endpoint.connectionId));
  const connected = active(source) && active(target);
  const canInitialize = connected && source.table.trim() && target.table.trim() && JSON.stringify(source) !== JSON.stringify(target);

  useEffect(() => () => {
    const current = pending.current;
    pending.current = undefined;
    if (current) void CancelDatabaseRequest(current.workspaceId, current.id).catch(() => {});
  }, []);

  async function run(call: (id: string) => Promise<service.DatabaseCDCResult>) {
    if (pending.current) return;
    const current = { id: crypto.randomUUID(), workspaceId: source.workspaceId };
    pending.current = current;
    setRunning(true);
    setError('');
    try {
      const response = await call(current.id);
      if (pending.current === current) { setResult(response); setJobId(response.id); }
    } catch (failure) { if (pending.current === current) setError(diagnostic(failure)); }
    finally { if (pending.current === current) { pending.current = undefined; setRunning(false); } }
  }

  async function initialize() {
    if (!canInitialize || running || !await confirm({ title: t('初始化增量同步'),
      message: t('从 {0} 复制初始快照到空目标表 {1}？', source.table, target.table), actionLabel: t('初始化') })) return;
    await run((id) => InitializeDatabaseCDC(service.DatabaseCDCInput.createFrom({ source, target }), id));
  }

  function poll() {
    if (!jobId.trim() || !connected) return;
    void run((id) => PollDatabaseCDC({ id: jobId.trim(), sourceWorkspaceId: source.workspaceId, targetWorkspaceId: target.workspaceId,
      maxTransactions: 100, waitSeconds: 3 }, id));
  }

  return <section className="db-compare-panel" aria-label={t('增量同步试点')}>
    <div className="db-compare-content">
      <p>{t('此试点支持在两个 MySQL 连接间同步一张表。首次初始化需要空目标表。')}</p>
      <div className="db-compare-endpoints">
        <EndpointPanel title={t('源端')} endpoint={source} workspaces={mysqlWorkspaces} engine="mysql" mode="data" busy={running} onChange={setSource} />
        <EndpointPanel title={t('目标端')} endpoint={target} workspaces={mysqlWorkspaces} engine="mysql" mode="data" busy={running} onChange={setTarget} />
      </div>
      <div className="db-compare-actions">
        <button className="btn btn-primary" type="button" disabled={!canInitialize || running} onClick={() => void initialize()}>{t('初始化增量同步')}</button>
        {running && <button className="btn" type="button" onClick={() => {
          const current = pending.current;
          if (current) void CancelDatabaseRequest(current.workspaceId, current.id).catch((failure) => setError(diagnostic(failure)));
        }}>{t('暂停增量读取')}</button>}
      </div>
      <div className="db-compare-actions">
        <label className="field"><span className="field-label">{t('增量同步任务 ID')}</span><input className="input mono" value={jobId} disabled={running}
          onChange={(event) => { setJobId(event.target.value); setResult(undefined); }} /></label>
        <button className="btn" type="button" disabled={!connected || !jobId.trim() || running} onClick={poll}>{t('从检查点读取增量')}</button>
      </div>
      {error && <p className="alert alert-error" role="alert">{error}</p>}
      {result && <section className="db-compare-results" aria-live="polite">
        <header><h2>{t('增量同步状态')}</h2><span>{t(statuses[result.status] ?? result.status)}</span></header>
        <p>{result.source.table} → {result.target.table}</p>
        <p>{t('日志位置')} <code>{result.file}:{result.position}</code></p>
        <p>{t('快照 {0} 行，已应用 {1} 个事务、{2} 行。', result.snapshotRows, result.appliedTransactions, result.appliedRows)}</p>
        <p>{t('最近应用的事务延迟 {0} 秒', result.lagSeconds)}</p>
        {result.error && <p className="alert alert-error">{diagnostic(result.error)}</p>}
      </section>}
    </div>
  </section>;
}
