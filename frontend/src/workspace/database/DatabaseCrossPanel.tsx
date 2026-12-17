import { useToolActivity } from './DatabaseToolActivity';
import { useEffect, useRef, useState } from 'react';
import { CancelDatabaseRequest, PreviewDatabaseCross, RunDatabaseCross } from '../../../wailsjs/go/main/App';
import { service } from '../../../wailsjs/go/models';
import { useConfirmation } from '../../components/ConfirmationDialog';
import { diagnostic, t } from '../../i18n';
import { EndpointPanel, makeEndpoint, parseMappings } from './DatabaseComparePanel';
import { DatabaseMappingActions, DatabaseMappingNotes, mappingText, useDatabaseMapping } from './DatabaseMappingActions';
import type { ConnectedDatabaseWorkspace } from './types';

export default function DatabaseCrossPanel({ workspaceId, profileId, workspaces, visible }: {
  workspaceId: string; profileId: string; workspaces: ConnectedDatabaseWorkspace[]; visible: boolean;
}) {
  const confirm = useConfirmation();
  const [source, setSource] = useState(() => makeEndpoint(workspaces, workspaceId, profileId));
  const [target, setTarget] = useState(() => makeEndpoint(workspaces, workspaces.find((entry) => entry.workspaceId !== workspaceId)?.workspaceId || workspaceId));
  const [columnNames, setColumnNames] = useState('');
  const [stamp, setStamp] = useState('');
  const [mappingNotes, setMappingNotes] = useState<string[]>();
  const [skipped, setSkipped] = useState('');
  const [timezone, setTimezone] = useState('UTC');
  const [createTarget, setCreateTarget] = useState(false);
  const [structureOnly, setStructureOnly] = useState(false);
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState('');
  const [preview, setPreview] = useState<service.DatabaseCrossResult>();
  const request = useRef<{ id: string; workspaceId: string }>();
  const engine = (endpoint: service.DatabaseCompareEndpoint) => workspaces.find((entry) => entry.workspaceId === endpoint.workspaceId)
    ?.endpoints.find((entry) => entry.profileId === endpoint.connectionId)?.engine;
  const sourceEngine = engine(source);
  const targetEngine = engine(target);
  const supported = sourceEngine === 'mysql' && targetEngine === 'postgres' || sourceEngine === 'postgres' && targetEngine === 'mysql';
  const mapping = useDatabaseMapping(source, target, 'cross', createTarget, visible);
  const formBusy = busy || mapping.busy;
  useToolActivity('cross', formBusy, source, target);
  const canPreview = supported && source.table.trim() && target.table.trim() && (!stamp || !!columnNames.trim());
  const skipColumns = () => skipped.split('\n').map((line) => line.trim()).filter(Boolean);

  useEffect(() => () => {
    const active = request.current;
    request.current = undefined;
    if (active) void CancelDatabaseRequest(active.workspaceId, active.id).catch(() => {});
  }, []);

  function clear() { setPreview(undefined); setFailure(''); }

  async function run(call: (id: string) => Promise<service.DatabaseCrossResult>, approve?: () => Promise<boolean>) {
    if (request.current) return;
    const current = { id: crypto.randomUUID(), workspaceId: source.workspaceId };
    request.current = current;
    setBusy(true);
    setFailure('');
    try {
      if (approve && (!await approve() || request.current !== current)) return;
      const next = await call(current.id);
      if (request.current === current) setPreview(next);
    } catch (error) {
      if (request.current === current) setFailure(diagnostic(error));
    } finally {
      if (request.current === current) { request.current = undefined; setBusy(false); }
    }
  }

  function buildPreview() {
    if (!canPreview || formBusy) return;
    clear();
    try {
      const input = service.DatabaseCrossInput.createFrom({ source, target, columnMappings: parseMappings(columnNames), createTarget, structureOnly,
        mappingStamp: stamp, skipColumns: skipColumns(), timezone: timezone.trim() });
      void run((id) => PreviewDatabaseCross(input, id));
    } catch (error) { setFailure(diagnostic(error)); }
  }

  async function apply() {
    if (preview?.status !== 'ready' || formBusy) return;
    await run((id) => RunDatabaseCross(source.workspaceId, { id: preview.id }, id), () => confirm({ title: t('确认跨引擎迁移'),
      message: t('将 {0} 迁移到目标表 {1}？', preview.source.table, preview.target.table), actionLabel: t('开始迁移') }));
  }

  function changeScope(update: () => void) {
    update();
    if (stamp) { setColumnNames(''); setSkipped(''); }
    setStamp('');
    setMappingNotes(undefined);
    clear();
  }

  return <section className="db-compare-panel" aria-label={t('跨引擎迁移')}>
    <div className="db-compare-content">
      <div className="db-compare-endpoints">
        <EndpointPanel title={t('源端')} endpoint={source} workspaces={workspaces} engine={sourceEngine} mode="data" busy={formBusy}
          onChange={(next) => changeScope(() => setSource(next))} />
        <EndpointPanel title={t('目标端')} endpoint={target} workspaces={workspaces} engine={targetEngine} mode="data" busy={formBusy}
          onChange={(next) => changeScope(() => setTarget(next))} />
      </div>
      {!supported && <p className="db-message">{t('选择 MySQL 与 PostgreSQL 连接来迁移。')}</p>}
      <DatabaseMappingActions mapping={mapping} disabled={busy || !supported}
        canSave={!!canPreview} onAction={(action) => void mapping.run(action, () => {
          if (action === 'load') return [];
          const pair = { source: source.table.trim(), target: target.table.trim() };
          if (action === 'suggest') return pair.source || pair.target ? [pair] : [];
          return [{ ...pair, stamp, fields: parseMappings(columnNames), skip: skipColumns() }];
        }, ([row]) => {
          setSource({ ...source, table: row.source });
          setTarget({ ...target, table: row.target });
          setColumnNames(mappingText(row.fields));
          setSkipped((row.skip ?? []).join('\n'));
          setStamp(row.stamp);
          setMappingNotes(row.notes);
          clear();
        })} />
      <DatabaseMappingNotes notes={mappingNotes} />
      <fieldset className="db-form-grid db-sync-settings" disabled={formBusy}>
        <label className="field"><span className="field-label">{t('数据字段映射')}</span><textarea className="input mono" rows={3}
          value={columnNames} placeholder={t('每行一个，可写「源 → 目标」')} onChange={(event) => { setColumnNames(event.target.value); clear(); }} /></label>
        <label className="field"><span className="field-label">{t('忽略的源字段')}</span><textarea className="input mono" rows={3}
          value={skipped} onChange={(event) => { setSkipped(event.target.value); clear(); }} /></label>
        <label className="field"><span className="field-label">{t('源时间解释时区')}</span><input className="input mono" value={timezone}
          onChange={(event) => { setTimezone(event.target.value); clear(); }} /></label>
        <label className="db-form-check"><input type="checkbox" checked={createTarget}
          onChange={(event) => changeScope(() => setCreateTarget(event.target.checked))} />{t('目标表缺失时创建')}</label>
        <label className="db-form-check"><input type="checkbox" checked={structureOnly}
          onChange={(event) => { setStructureOnly(event.target.checked); clear(); }} />{t('仅迁移结构')}</label>
      </fieldset>
      <div className="db-compare-actions">
        <button className="btn" type="button" disabled={!canPreview || formBusy} onClick={buildPreview}>{t('预览迁移')}</button>
        {preview?.status === 'ready' && <button type="button" className="btn btn-primary" disabled={formBusy} onClick={() => void apply()}>{t('开始迁移')}</button>}
        {busy && <button type="button" className="btn" onClick={() => {
          const active = request.current;
          if (active) void CancelDatabaseRequest(active.workspaceId, active.id).catch((error) => setFailure(diagnostic(error)));
        }}>{t('取消作业')}</button>}
      </div>
      {failure && <p className="alert alert-error" role="alert">{failure}</p>}
      {preview && <section className="db-compare-results" aria-live="polite">
        <header><h2>{t('迁移结果')}</h2><span>{t({ ready: '等待执行', blocked: '无法执行', applied: '已完成', unknown: '状态未知', failed: '失败' }[preview.status] ?? preview.status)}</span></header>
        <p>{t('预计或已迁移 {0} 行', preview.rows)}</p>
        {preview.error && <p className="alert alert-error">{diagnostic(preview.error)}</p>}
        {!!preview.issues?.length && <ul>{preview.issues.map((issue, index) => <li key={index}>{issue.name} · {diagnostic(issue.message)}</li>)}</ul>}
        {!!preview.columns?.length && <div className="db-grid-wrap" tabIndex={0}>
          <table className="db-grid"><thead><tr>{['源端', '目标端', '类型转换'].map((label) => <th key={label} scope="col">{t(label)}</th>)}</tr></thead>
            <tbody>{preview.columns.map((column) => <tr key={column.source}>
              <td>{column.source} · {column.sourceType}</td><td>{column.target} · {column.targetType}</td><td>{column.conversion}</td>
            </tr>)}</tbody></table>
        </div>}
        {preview.ddl && <details open><summary>{t('结构变更 SQL')}</summary><pre>{preview.ddl}</pre></details>}
      </section>}
    </div>
  </section>;
}
