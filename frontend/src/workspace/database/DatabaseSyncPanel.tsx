import { useToolActivity } from './DatabaseToolActivity';
import { useEffect, useRef, useState } from 'react';
import { CancelDatabaseRequest, GetDatabaseSync, GetDatabaseSyncGroup, PreviewDatabaseSync, RunDatabaseSync, SaveDatabaseSyncSelection } from '../../../wailsjs/go/main/App';
import { service } from '../../../wailsjs/go/models';
import { useConfirmation } from '../../components/ConfirmationDialog';
import Dropdown from '../../components/Dropdown';
import { diagnostic, t } from '../../i18n';
import { DatabaseRowDifferences, DifferenceCounts, differenceChangedMessage, differenceKinds } from './DatabaseRowDifferences';
import type { DatabaseCompareHandoff } from './DatabaseComparePanel';
import { DatabaseDirection, endpointLabel, EndpointPanel, makeEndpoint, MappingInput, parseMappings } from './DatabaseComparePanel';
import { DatabaseMappingActions, DatabaseMappingNotes, mappingText, useDatabaseMapping } from './DatabaseMappingActions';
import type { ConnectedDatabaseWorkspace } from './types';

type SyncMode = 'difference' | 'schema' | 'full';
type TableMapping = { id: string; source: string; target: string; keys: string; fields: string; stamp?: string; notes?: string[];
  comparison?: Omit<DatabaseCompareHandoff['tables'][number], 'approved'> & { approved?: string[] };
};
type Batch = { canceled: boolean; cancelable?: boolean; applying?: boolean; request?: { id: string; workspaceId: string } };
type SyncProgress = {
  phase: string;
  totalRows: number;
  completedRows: number;
  totalBatches: number;
  checkedBatches: number;
  doneBatches: number;
  batchRows: number;
  concurrency: number;
  rowsPerSecond: number;
  bytesPerSecond: number;
  etaSeconds?: number;
};
type SyncJob = service.DatabaseSyncJob & {
  includedDifferenceIds?: string[];
  progress?: SyncProgress;
  retryIds?: string[];
  failures?: { id: string; batch: number; key: string[]; reason: string }[];
  review?: { sourceRows: number; targetRows: number; matched: number; skipped: number; conflicts: number; unfinished: number };
};
type Preview = { mapping: TableMapping; job?: SyncJob; liveProgress?: SyncProgress; error?: string; selected: boolean; stale?: boolean };
const modes: Record<SyncMode, string> = { difference: '同步数据差异', schema: '同步缺失字段', full: '全量复制到空表' };
const states: Record<string, string> = {
  ready: '等待执行', blocked: '无法执行', running: '正在同步…', paused: '已暂停', complete: '已完成', conflict: '冲突',
  stale: '需要重新预览', failed: '失败', pending: '待处理', applying: '正在写入…', unknown: '状态未知', verified: '已核对', committed: '已提交', skipped: '已跳过',
};
const newMapping = (source = '', target = '') => ({ id: crypto.randomUUID(), source, target, keys: '', fields: '' });
const runnable = (job?: service.DatabaseSyncJob) => !!job && !job.needsPreview && ['ready', 'paused', 'failed', 'running'].includes(job.status);
const pending = (job: service.DatabaseSyncJob) => job.pending ?? job.planned;
const hasPending = (job: service.DatabaseSyncJob) => {
  const { inserts, updates, deletes, ddl } = pending(job);
  return inserts + updates + deletes + ddl > 0 || job.status !== 'ready';
};
const formatMappings = (items: service.DatabaseCompareMapping[] = [], separator = ', ') => items.map(({ source, target }) =>
  source === target ? source : source + ' → ' + target).join(separator);

export default function DatabaseSyncPanel({ workspaces, workspaceId, profileId, visible, handoff }: {
  workspaces: ConnectedDatabaseWorkspace[]; workspaceId: string; profileId: string; visible: boolean; handoff?: DatabaseCompareHandoff;
}) {
  const confirm = useConfirmation();
  const [source, setSource] = useState(() => makeEndpoint(workspaces, workspaceId, profileId));
  const [target, setTarget] = useState(() => makeEndpoint(workspaces, workspaces.find((item) => item.workspaceId !== workspaceId)?.workspaceId || workspaceId));
  const [mode, setMode] = useState<SyncMode>('difference');
  const [mappings, setMappings] = useState<TableMapping[]>(() => [newMapping()]);
  const [update, setUpdate] = useState(false);
  const [remove, setRemove] = useState(false);
  const [results, setResults] = useState<Preview[]>([]);
  const [appliedHandoff, setAppliedHandoff] = useState<DatabaseCompareHandoff>();
  const resumeKey = 'database-sync:' + JSON.stringify([workspaceId, profileId]);
  const [resumeId, setResumeId] = useState('');
  useEffect(() => {
    try { setResumeId(localStorage.getItem(resumeKey) || ''); } catch { setResumeId(''); }
  }, [resumeKey]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const batch = useRef<Batch>();
  const profile = (endpoint: service.DatabaseCompareEndpoint) => workspaces.find((entry) => entry.workspaceId === endpoint.workspaceId)
    ?.endpoints.find(({ profileId }) => profileId === endpoint.connectionId);
  const sourceProfile = profile(source);
  const targetProfile = profile(target);
  const sameEndpoint = source.workspaceId === target.workspaceId && source.connectionId === target.connectionId &&
    source.database.trim() === target.database.trim() && source.schema.trim() === target.schema.trim();
  const mapping = useDatabaseMapping(source, target, mode, false, visible);
  const importing = visible && !!handoff && handoff !== appliedHandoff;
  const formBusy = busy || mapping.busy || importing;
  useToolActivity('sync', formBusy, source, target);
  const supported = !!sourceProfile && !!targetProfile && sourceProfile.engine === targetProfile.engine && ['mysql', 'postgres'].includes(sourceProfile.engine);
  const targetTables = mappings.map(({ target }) => target.trim()).filter(Boolean);
  const duplicateTargets = new Set(targetTables).size !== targetTables.length;
  const hasApproval = mappings.some((row) => !!row.comparison?.approved);
  const completeTables = !duplicateTargets && mappings.every((row) => row.source.trim() && row.target.trim() && (!sameEndpoint || row.source.trim() !== row.target.trim()));
  const canPreview = supported && completeTables && mappings.every((row) =>
    !row.stamp || mode === 'schema' || (!!row.fields.trim() && (mode !== 'difference' || !!row.keys.trim())));
  const selected = results.filter((row) => !row.stale && row.selected && row.job && runnable(row.job) && hasPending(row.job));

  // A saved job may have reconnected in a new session. Use the active session and
  // the database/schema resolved during preview, including connection defaults.
  function direction(job?: SyncJob) {
    const from = endpointLabel(workspaces, job?.source ? { ...job.source, workspaceId: source.workspaceId } : source);
    const to = endpointLabel(workspaces, job?.target ? { ...job.target, workspaceId: target.workspaceId } : target);
    return { from, to, text: `${from} → ${to}` };
  }
  const route = direction(selected[0]?.job);

  const selectionTotals = selected.reduce((total, row) => {
    const counts = pending(row.job!);
    return { inserts: total.inserts + counts.inserts, updates: total.updates + counts.updates,
      deletes: total.deletes + counts.deletes, ddl: total.ddl + counts.ddl };
  }, { inserts: 0, updates: 0, deletes: 0, ddl: 0 });

  useEffect(() => () => {
    const active = batch.current;
    batch.current = undefined;
    if (active?.request) void CancelDatabaseRequest(active.request.workspaceId, active.request.id).catch(() => {});
  }, []);

  useEffect(() => {
    if (!handoff || !importing || busy || mapping.busy) return;
    const { source: from, target: to } = handoff.tables[0].input;
    setSource(from);
    setTarget(to);
    setMode('difference');
    setUpdate(handoff.update);
    setRemove(handoff.remove);
    setMappings(handoff.tables.map((comparison) => {
      const { source, target, keyColumns, columnMappings } = comparison.input;
      return { ...newMapping(source.table, target.table), keys: formatMappings(keyColumns, '\n'),
        fields: formatMappings(columnMappings, '\n'), comparison: { ...comparison, approved: Object.keys(comparison.approved) } };
    }));
    setResults([]);
    setError('');
    setAppliedHandoff(handoff);
  }, [handoff, importing, busy, mapping.busy]);

  function reset() { setResults([]); setError(''); }
  function invalidatePreview() {
    setResults((rows) => rows.map((row) => ({ ...row, stale: true })));
    setError('');
  }
  function changeMapping(id: string, patch: Partial<TableMapping>) {
    if (mappings.find((row) => row.id === id)?.comparison?.approved) return;
    setMappings((rows) => rows.map((row) => row.id === id ? { ...row, ...patch, comparison: undefined, ...(row.stamp && (patch.source !== undefined || patch.target !== undefined) ? { stamp: undefined, notes: undefined, keys: '', fields: '' } : {}) } : row));
    reset();
  }
  function updateResult(id: string, patch: Partial<Preview>) {
    setResults((rows) => rows.map((row) => row.mapping.id === id ? { ...row, ...patch } : row));
  }

  function beginAction() {
    if (batch.current) return;
    const active: Batch = { canceled: false };
    batch.current = active;
    setBusy(true);
    setError('');
    return active;
  }

  function endAction(active: Batch) {
    if (batch.current === active) {
      batch.current = undefined;
      setBusy(false);
    }
  }

  async function saveSelection(row: Preview, selected: boolean, excluded: string[]) {
    if (row.stale) return;
    if (!row.job?.selection) {
      updateResult(row.mapping.id, { selected });
      return;
    }
    const active = beginAction();
    if (!active) return;
    try {
      const job = await SaveDatabaseSyncSelection({ jobId: row.job.id, revision: row.job.selection.revision, selected, excluded });
      if (batch.current === active) {
        if (job.comparison && row.job.comparison) job.comparison = row.job.comparison;
        updateResult(row.mapping.id, { job, selected: job.selection?.selected ?? false, error: undefined });
      }
    } catch (failure) {
      if (batch.current === active) setError(diagnostic(failure));
    } finally {
      endAction(active);
    }
  }

  async function runBatch(active: Batch, rows: Preview[], apply: boolean, options: { retryIds?: string[]; reviewOnly?: boolean } = {}) {
    active.applying = apply && !options.reviewOnly;
    const groupId = crypto.randomUUID();
    active.cancelable = true;
    for (const row of rows) {
      if (active.canceled || batch.current !== active) break;
      const request = { id: crypto.randomUUID(), workspaceId: source.workspaceId };
      active.request = request;
      updateResult(row.mapping.id, { error: undefined, liveProgress: undefined });
      const runningJob = apply ? row.job : undefined;
      let timer: ReturnType<typeof setTimeout> | undefined;
      const isCurrent = () => batch.current === active && active.request === request && !active.canceled;
      async function poll() {
        if (!runningJob || !isCurrent()) return;
        const snapshot: SyncJob | undefined = await GetDatabaseSync(runningJob.id).catch(() => undefined);
        if (!isCurrent()) return;
        if (snapshot?.id === runningJob.id && snapshot.status === 'running' && snapshot.progress) {
          updateResult(row.mapping.id, { liveProgress: snapshot.progress });
        }
        timer = setTimeout(() => void poll(), 1000);
      }
      if (runningJob?.mode === 'difference') timer = setTimeout(() => void poll(), 500);
      try {
        const requestId = request.id;
        const job = apply && row.job
          ? await RunDatabaseSync({ jobId: row.job.id, sourceWorkspaceId: source.workspaceId, targetWorkspaceId: target.workspaceId,
            selectionRevision: row.job.selection?.revision, ...options }, requestId)
          : await PreviewDatabaseSync(Object.assign(service.DatabaseSyncInput.createFrom({
            groupId,
            comparisonFingerprint: row.mapping.comparison?.fingerprint || row.job?.comparisonFingerprint,
            selected: row.job?.selection?.selected,
            excludedDifferenceIds: row.mapping.comparison?.approved ? undefined : row.job?.selection?.excluded,
            comparison: {
              source: { ...source, table: row.mapping.source.trim(), database: source.database.trim(), schema: source.schema.trim() },
              target: { ...target, table: row.mapping.target.trim(), database: target.database.trim(), schema: target.schema.trim() },
              keyColumns: parseMappings(row.mapping.keys), columnMappings: parseMappings(row.mapping.fields),
              ignoreColumns: row.mapping.comparison?.input.ignoreColumns ?? [],
              filter: row.mapping.comparison?.input.filter, offset: 0, limit: 0,
            },
            mode, mappingStamp: row.mapping.stamp, update: mode === 'difference' && update, delete: mode === 'difference' && remove && (row.mapping.comparison?.remove ?? true),
          }), { includedDifferenceIds: row.mapping.comparison?.approved }), requestId);
        if (batch.current === active && (!active.canceled || apply)) {
          updateResult(row.mapping.id, { job, liveProgress: undefined, stale: false, selected: (job.selection?.selected ?? row.selected) && runnable(job) });
          setResumeId(job.id);
          try { localStorage.setItem(resumeKey, job.id); } catch { /* The journal remains available by ID. */ }
          if (job.needsPreview) setRemove(false);
          if (apply && job.status !== 'complete') break;
        }
      } catch (failure) {
        const persisted = apply && row.job ? await GetDatabaseSync(row.job.id).catch(() => undefined) : undefined;
        if (batch.current === active) {
          updateResult(row.mapping.id, { liveProgress: undefined, error: active.canceled ? t('已取消') : diagnostic(failure),
            ...(persisted ? { job: persisted, selected: (persisted.selection?.selected ?? row.selected) && runnable(persisted) } : {}) });
        }
        if (apply) break;
      } finally {
        active.request = undefined;
        clearTimeout(timer);
      }
    }
  }

  async function preview() {
    if (!canPreview || formBusy) return;
    const active = beginAction();
    if (!active) return;
    const rows = mappings.map((mapping) => ({
      mapping, selected: false, job: results.find((row) => row.mapping.id === mapping.id)?.job,
    }));
    setResults(rows.map(({ mapping, selected }) => ({ mapping, selected })));
    try {
      await runBatch(active, rows, false);
    } finally {
      endAction(active);
    }
  }

  async function recover(row: Preview, retryIds?: string[]) {
    if (row.stale || !row.job || !sourceProfile || !targetProfile || formBusy) return;
    const active = beginAction();
    if (!active) return;
    try {
      if (retryIds && !await confirm({ title: t('重试所选失败行'),
        message: direction(row.job).text + '\n' + row.mapping.target + ' · ' + t('仅重试所选的 {0} 行', retryIds.length),
        actionLabel: t('重试所选失败行'), danger: row.job.delete })) return;
      if (batch.current === active) await runBatch(active, [row], true, retryIds ? { retryIds } : { reviewOnly: true });
    } finally {
      endAction(active);
    }
  }

  async function execute() {
    if (!selected.length || !sourceProfile || !targetProfile) return;
    // A lost retry receipt belongs to one table. Even if reconciliation
    // finishes it, do not fall through to other tables in this group.
    const interrupted = selected.find(({ job }) => job?.retryIds?.length);
    const active = beginAction();
    if (!active) return;
    try {
      if (interrupted?.job?.retryIds) {
        const accepted = await confirm({ title: t('重试所选失败行'),
          message: direction(interrupted.job).text + '\n' + interrupted.mapping.target + ' · ' +
            t('继续时仅核对并重试上次所选的 {0} 行', interrupted.job.retryIds.length),
          actionLabel: t('继续同步'), danger: interrupted.job.delete });
        if (accepted && batch.current === active) await runBatch(active, [interrupted], true);
        return;
      }
      const lines = [route.text, t('同步 {0} 张表，每张表独立提交。', selected.length)];
      for (const { mapping, job } of selected) {
        const { inserts, updates, deletes, ddl } = pending(job!);
        lines.push(mapping.source.trim() + ' → ' + mapping.target.trim() + ' · ' + t('新增 {0}、更新 {1}、删除 {2}、结构变更 {3}', inserts, updates, deletes, ddl));
        if (job?.keyColumns?.length) lines.push(t('匹配键字段') + ' · ' + formatMappings(job.keyColumns));
      }
      if (selected.some(({ job }) => job?.failures?.length && !job.retryIds?.length)) {
        lines.push(t('继续同步将执行全部待处理行。只重试部分失败行时，请在对应表内勾选。'));
      }
      if (selected.some(({ job }) => job?.batches?.some(({ status }) => status === 'applying' || status === 'unknown'))) {
        lines.push(t('状态未知的批次会先核对，已提交的行会跳过。'));
      }
      const accepted = await confirm({ title: t('确认执行同步'), message: lines.join('\n'),
        actionLabel: t('开始同步'), danger: selected.some(({ job }) => job && pending(job).deletes > 0) });
      if (accepted && batch.current === active) await runBatch(active, selected, true);
    } finally {
      endAction(active);
    }
  }

  async function loadPrevious() {
    if (!resumeId.trim()) return;
    const active = beginAction();
    if (!active) return;
    try {
      const jobs = await GetDatabaseSyncGroup(resumeId.trim());
      if (batch.current !== active || !jobs.length) return;
      const job = jobs.find(({ id }) => id === resumeId.trim()) ?? jobs[0];
      const restore = (endpoint: service.DatabaseCompareEndpoint) => {
        const candidates = workspaces.filter((entry) => entry.endpoints.some((item) => item.profileId === endpoint.connectionId));
        const exact = candidates.find((entry) => entry.workspaceId === endpoint.workspaceId);
        return { ...endpoint, workspaceId: exact?.workspaceId ?? (candidates.length === 1 ? candidates[0].workspaceId : '') };
      };
      const restored = jobs.map((item: SyncJob) => ({
        job: item.comparison ? {
          ...item, comparison: { ...item.comparison, source: restore(item.source), target: restore(item.target) },
        } as SyncJob : item,
        selected: (item.selection?.selected ?? true) && runnable(item),
        mapping: {
          id: item.id, source: item.source.table, target: item.target.table,
          keys: formatMappings(item.requestedKeys ?? (item.selection ? [] : item.keyColumns), '\n'),
          fields: formatMappings(item.requestedFields ?? (item.selection ? [] : item.columnMappings), '\n'),
          comparison: item.comparison && item.comparisonFingerprint ? {
            input: item.comparison, fingerprint: item.comparisonFingerprint, approved: item.includedDifferenceIds,
          } : undefined,
        },
      }));
      setSource(restore(job.source));
      setTarget(restore(job.target));
      setMappings(restored.map(({ mapping }) => mapping));
      setMode((job.mode || 'difference') as SyncMode);
      setUpdate(job.update);
      setRemove(job.delete && !jobs.some(({ needsPreview }) => needsPreview));
      setResults(restored);
    } catch (failure) {
      if (batch.current === active) setError(diagnostic(failure));
    } finally {
      endAction(active);
    }
  }

  function changeScope(update: () => void) {
    update();
    if (mappings.some((row) => row.stamp || row.comparison)) setMappings([newMapping()]);
    else setMappings((rows) => rows.map((row) => ({ ...row, comparison: undefined })));
    reset();
  }

  return <section className="db-compare-panel" hidden={!visible} aria-label={t('数据库同步')}>
    <div className="db-compare-content">
      <form onSubmit={(event) => { event.preventDefault(); void preview(); }}>
        <div className="db-compare-endpoints">
          <EndpointPanel hideTable title={t('源端')} endpoint={source} workspaces={workspaces} engine={sourceProfile?.engine} mode="data" busy={formBusy}
            onChange={(next) => changeScope(() => setSource(next))} />
          <EndpointPanel hideTable title={t('目标端')} endpoint={target} workspaces={workspaces} engine={targetProfile?.engine} mode="data" busy={formBusy}
            onChange={(next) => changeScope(() => setTarget(next))} />
        </div>
        <fieldset className="db-form-grid db-sync-settings db-sync-mode" disabled={formBusy}>
          <label className="field"><span className="field-label">{t('同步方式')}</span>
            <Dropdown disabled={formBusy} aria-label={t('同步方式')} value={mode} onValueChange={(value) => changeScope(() => setMode(value as SyncMode))}>
              {Object.entries(modes).map(([value, label]) => <option key={value} value={value}>{t(label)}</option>)}
            </Dropdown>
          </label>
          {mode === 'difference' && <div className="db-sync-changes">
            <label className="db-form-check"><input type="checkbox" checked={update} disabled={hasApproval} onChange={(event) => { setUpdate(event.target.checked); invalidatePreview(); }} />{t('更新目标端变化的行')}</label>
            <label className="db-form-check"><input type="checkbox" checked={remove} disabled={hasApproval} onChange={(event) => { setRemove(event.target.checked); invalidatePreview(); }} />{t('删除仅存在于目标端的行')}</label>
          </div>}
        </fieldset>
        <DatabaseMappingActions mapping={mapping} disabled={busy || !supported || hasApproval} canSave={canPreview}
          onAction={(action) => void mapping.run(action, () => {
            const rows = mappings.map((row) => ({ source: row.source.trim(), target: row.target.trim(), stamp: row.stamp }));
            if (action === 'suggest') return rows.filter((row) => row.source || row.target)
              .map(({ source, target }) => ({ source, target }));
            if (action === 'load') return [];
            return rows.map((row, index) => ({ ...row, keys: mode === 'difference' ? parseMappings(mappings[index].keys) : [],
              fields: mode === 'schema' ? [] : parseMappings(mappings[index].fields) }));
          }, (rows) => {
            setMappings(rows.map((row) => ({ ...newMapping(row.source, row.target), keys: mappingText(row.keys),
              fields: mappingText(row.fields), stamp: row.stamp, notes: row.notes })));
            reset();
          })} />
        <fieldset className="db-sync-mappings" disabled={formBusy}>
          <legend>{t('表名映射')}</legend>
          {mappings.map((row) => <div className="db-sync-mapping" key={row.id}>
            <label className="field"><span className="field-label">{t('源表')}</span><input className="input mono" required readOnly={!!row.comparison?.approved} value={row.source}
              onChange={(event) => changeMapping(row.id, { source: event.target.value })} /></label>
            <label className="field"><span className="field-label">{t('目标表')}</span><input className="input mono" required readOnly={!!row.comparison?.approved} value={row.target}
              onChange={(event) => changeMapping(row.id, { target: event.target.value })} /></label>
            <div className="db-sync-mapping-actions">
              {!sameEndpoint && row.source.trim() && !row.target.trim() &&
                <button type="button" className="btn btn-sm btn-ghost"
                  onClick={() => changeMapping(row.id, { target: row.source.trim() })}>{t('同名填入')}</button>}
              {mappings.length > 1 && <button type="button" className="btn btn-sm"
                onClick={() => { setMappings(mappings.filter(({ id }) => id !== row.id)); reset(); }}>{t('移除')}</button>}
            </div>
            <DatabaseMappingNotes notes={row.notes} />
            {mode !== 'schema' && <details className="db-compare-options db-form-wide">
              <summary>{t('键与字段映射')}</summary>
              <fieldset className="db-form-grid" disabled={!!row.comparison?.approved}>
                {mode === 'difference' && <MappingInput label={t('匹配键字段')} text={row.keys} onChange={(keys) => changeMapping(row.id, { keys })} />}
                <MappingInput label={t('数据字段映射')} text={row.fields} onChange={(fields) => changeMapping(row.id, { fields })} />
              </fieldset>
            </details>}
          </div>)}
          <button type="button" className="btn btn-sm" disabled={hasApproval || mappings.length >= 50}
            onClick={() => { setMappings([...mappings, newMapping()]); reset(); }}>{t('添加表映射')}</button>
          {duplicateTargets && <p role="status">{t('每张目标表只能出现一次。')}</p>}
        </fieldset>
        <div className="db-compare-actions">
          <button className="btn" type="submit" disabled={!canPreview || formBusy}>{t('预览同步')}</button>
          <button className="btn btn-primary" type="button" disabled={formBusy || !selected.length || !sourceProfile || !targetProfile} onClick={() => void execute()}>{t(selected.some(({ job }) => job?.status !== 'ready') ? '继续同步' : '开始同步')}</button>
          {busy && batch.current?.cancelable && <button className="btn" type="button" onClick={() => {
            const active = batch.current;
            if (!active) return;
            active.canceled = true;
            if (active.request) void CancelDatabaseRequest(active.request.workspaceId, active.request.id).catch((failure) => {
              if (batch.current === active) setError(diagnostic(failure));
            });
          }}>{t(batch.current.applying ? '暂停同步' : '取消作业')}</button>}
          <DatabaseDirection label={t('同步方向')} source={route.from} target={route.to} />
        </div>
      </form>
      {error && <p className="alert alert-error" role="alert">{error}</p>}
      {results.length > 0 && <section className="db-compare-results" aria-live="polite">
        <header><h2>{t('同步作业')}</h2><span>{t('已选 {0} 张表', selected.length)} · {t('待执行新增 {0}、更新 {1}、删除 {2}、结构变更 {3}',
          selectionTotals.inserts, selectionTotals.updates, selectionTotals.deletes, selectionTotals.ddl)}</span></header>
        {results.map((row) => <SyncTableResult key={row.mapping.id} row={row} busy={formBusy}
          onRecover={(ids) => void recover(row, ids)} connected={!!sourceProfile && !!targetProfile}
          onStale={() => updateResult(row.mapping.id, { stale: true, selected: false })}
          onChange={(checked, excluded) => void saveSelection(row, checked, excluded)} />)}
      </section>}
      <details className="db-compare-options">
        <summary>{t('读取已保存的作业')}</summary>
        <div className="db-compare-actions">
          <label className="field"><span className="field-label">{t('同步作业 ID')}</span><input className="input mono" disabled={formBusy} value={resumeId}
            onChange={(event) => setResumeId(event.target.value)} /></label>
          <button className="btn" type="button" disabled={formBusy || !resumeId.trim()} onClick={() => void loadPrevious()}>{t('读取')}</button>
        </div>
      </details>
    </div>
  </section>;
}

function SyncFailures({ job, disabled, onRetry }: { job: SyncJob; disabled: boolean; onRetry(ids: string[]): void }) {
  const [ids, setIds] = useState<string[]>([]);
  const locked = disabled || !!job.retryIds?.length || job.batches.some(({ status }) => ['unknown', 'applying'].includes(status));
  return <fieldset disabled={locked}>
    <legend>{job.target.table} · {t('失败行')}</legend>
    <div style={{ maxHeight: 240, overflow: 'auto', overflowWrap: 'anywhere' }}>
      {job.failures?.map((failure) => <label key={failure.id} style={{ display: 'block' }}>
        <input type="checkbox" checked={ids.includes(failure.id)} onChange={(event) =>
          setIds(event.target.checked ? [...ids, failure.id] : ids.filter((id) => id !== failure.id))} />
        #{failure.batch} · {JSON.stringify(failure.key)} · {diagnostic(failure.reason)}
      </label>)}
    </div>
    <button className="btn btn-sm" type="button" disabled={!ids.length} onClick={() => onRetry(ids)}>{t('重试所选失败行')}</button>
  </fieldset>;
}

function SyncTableResult({ row, busy, onChange, onStale, connected, onRecover }: {
  connected: boolean; onRecover(ids?: string[]): void;
  row: Preview; busy: boolean; onChange(selected: boolean, excluded: string[]): void; onStale(): void;
}) {
  const { job, mapping } = row;
  const progress = row.liveProgress ?? job?.progress;
  const excluded = job?.selection?.excluded ?? [];
  const operations = new Map(job?.operations?.map((item) => [item.id, item]));
  const comparison = job?.status === 'ready' || job?.status === 'blocked' ? job.comparison : undefined;
  const operationSelection = (operation: Pick<service.DatabaseSyncOperation, 'id' | 'editable'>) => ({
    checked: !excluded.includes(operation.id), editable: operation.editable && runnable(job),
    toggle: (checked: boolean) => onChange(row.selected, checked
      ? excluded.filter((id) => id !== operation.id) : [...excluded, operation.id]),
  });
  return <div className="db-sync-result">
    <input type="checkbox" className="db-sync-result-check" aria-label={t('同步 {0}', mapping.target)}
      checked={row.selected && !row.stale} disabled={busy || row.stale || !runnable(job) || !!job?.retryIds?.length}
      onChange={(event) => onChange(event.target.checked, excluded)} />
    <details className="db-compare-difference">
      <summary>{mapping.source} → {mapping.target} · {t(row.error ? '失败' : row.liveProgress ? states.running : job ? states[job.status] ?? job.status : '待处理')}
        {job && <span>{t('待执行新增 {0}、更新 {1}、删除 {2}、结构变更 {3}',
          row.selected && !row.stale ? pending(job).inserts : 0, row.selected && !row.stale ? pending(job).updates : 0,
          row.selected && !row.stale ? pending(job).deletes : 0, row.selected && !row.stale ? pending(job).ddl : 0)}</span>}
      </summary>
      {row.error && <p className="alert alert-error" role="alert">{row.error}</p>}
      {job && <>
        {job.mode === 'difference' && <p>{t('全量差异')} · <DifferenceCounts summary={job.summary} /></p>}
        <p>{t('已纳入计划的新增 {0}、更新 {1}、删除 {2}', job.planned.inserts, job.planned.updates, job.planned.deletes)}</p>
        {job.comparisonChanged && <p role="alert" className="alert alert-error">
          {t('差异已变化，请核对新预览并重新勾选此表。')}
        </p>}
        {row.stale && <p role="alert">{t(differenceChangedMessage)}</p>}
        <p className="mono">{t('同步作业 ID')} · {job.id}</p>
        {!!job.keyColumns?.length && <p>{t('匹配键字段')} · {formatMappings(job.keyColumns)}</p>}
        {!!job.columnMappings?.length && <p>{t('数据字段映射')} · {formatMappings(job.columnMappings)}</p>}
        {!!job.retryIds?.length && <p>{t('继续时仅核对并重试上次所选的 {0} 行', job.retryIds.length)}</p>}
        {!!job.failures?.length && <SyncFailures key={job.id + ':' + job.selection?.revision} job={job}
          disabled={busy || !connected || !!row.stale || !row.selected || !runnable(job)} onRetry={onRecover} />}
        {job.mode === 'difference' && job.progress && !job.needsPreview && job.selection?.selected && job.status !== 'blocked' &&
          <button className="btn btn-sm" type="button" disabled={busy || !connected || row.stale} onClick={() => onRecover()}>{t('复核已选范围')}</button>}
        {job.review && <p role="status">
          {t('已选键复核：源端 {0} 行、目标端 {1} 行，键值一致 {2}，主动跳过 {3}，冲突 {4}，未完成 {5}',
            job.review.sourceRows, job.review.targetRows, job.review.matched, job.review.skipped, job.review.conflicts, job.review.unfinished)}
        </p>}
        {job.error && <p className="alert alert-error">{diagnostic(job.error)}</p>}
        {!!job.warnings?.length && <ul>{job.warnings.map((warning, i) => <li key={i}>{diagnostic(warning)}</li>)}</ul>}
        {comparison ? <DatabaseRowDifferences key={job.id} input={comparison} fingerprint={job.comparisonFingerprint}
          disabled={busy || row.stale === true} onStale={onStale} selection={(difference) => {
            const operation = operations.get(difference.id);
            if (operation) return operationSelection(operation);
            const eligible = difference.kind === 'sourceOnly' || (difference.kind === 'changed' && job.update) ||
              (difference.kind === 'targetOnly' && job.delete);
            if (job.progress && job.status === 'ready' && eligible &&
              (!job.includedDifferenceIds || job.includedDifferenceIds.includes(difference.id))) {
              return operationSelection({ id: difference.id, editable: true });
            }
          }} /> : !!job.operations?.length && <SavedSyncOperations key={job.id} operations={job.operations}
            busy={busy || row.stale === true} selection={operationSelection} />}
        {job.mode === 'schema' && !!job.ddl?.length && <details><summary>{t('结构变更 SQL')}</summary><pre>{job.ddl.join('\n')}</pre></details>}
        {!!job.statements?.length && <details><summary>{t('数据变更 SQL')}</summary><pre>{job.statements.join('\n')}</pre></details>}
        {!!job.batches?.length && <ul>{job.batches.map((batch) => <li key={batch.number}>
          {t('批次 {0}', batch.number)} · {t(states[batch.status] ?? batch.status)}{batch.error && ` · ${diagnostic(batch.error)}`}
        </li>)}</ul>}
        {job.remaining && <p>{t('全表差异（含跳过项）：仅源端 {0}、仅目标端 {1}、已变更 {2}', job.remaining.sourceOnly, job.remaining.targetOnly, job.remaining.changed)}</p>}
      </>}
    </details>
    {progress && !row.stale && <SyncProgressView progress={progress} />}
  </div>;
}

function SyncProgressView({ progress }: { progress: SyncProgress }) {
  const fmt = (value: number) => value.toLocaleString(undefined, { maximumFractionDigits: 1 });
  const rate = progress.bytesPerSecond;
  const eta = progress.etaSeconds;
  return <div className="db-sync-progress">
    <progress aria-label={t('同步进度')} max={Math.max(progress.totalRows, 1)}
      value={progress.phase === 'complete' && progress.totalRows === 0 ? 1 : progress.completedRows} />
    <span>{t('已处理 {0} / {1} 行', fmt(progress.completedRows), fmt(progress.totalRows))}</span>
    {progress.phase === 'checking' && <span>{t('已预检 {0} / {1} 批，并发 {2}', progress.checkedBatches, progress.totalBatches, progress.concurrency)}</span>}
    {progress.phase === 'writing' && <span>{t('已处理 {0} / {1} 批', progress.doneBatches, progress.totalBatches)}</span>}
    {progress.phase === 'verifying' && <span>{t('正在复查差异')}</span>}
    {progress.phase !== 'ready' && progress.phase !== 'blocked' && <>
      <span>{t('{0} 行/秒', fmt(progress.rowsPerSecond))} · {t('{0} KiB/秒', fmt(rate / 1024))}</span>
      {progress.phase !== 'complete' && <span>{progress.phase === 'writing' && eta != null && Number.isFinite(eta) && eta >= 0
        ? t('预计剩余 {0} 秒', Math.ceil(eta)) : t('剩余时间无法估计')}</span>}
    </>}
  </div>;
}

// A resumed job may include committed batches, so its original comparison no longer matches the live rows.
function SavedSyncOperations({ operations, busy, selection }: {
  operations: service.DatabaseSyncOperation[];
  busy: boolean;
  selection(operation: service.DatabaseSyncOperation): { checked: boolean; editable: boolean; toggle(checked: boolean): void };
}) {
  const [page, setPage] = useState(0);
  const size = 50;
  return <>
    <ul className="db-saved-sync-operations">
      {operations.slice(page * size, (page + 1) * size).map((operation) => {
        const check = selection(operation);
        const label = differenceKinds[operation.kind as keyof typeof differenceKinds] ?? operation.kind;
        return <li key={operation.id}><label>
          <input type="checkbox" checked={check.checked} disabled={busy || !check.editable}
            onChange={(event) => check.toggle(event.target.checked)} />
          {t(label)} · <code>{JSON.stringify(operation.key)}</code>
        </label></li>;
      })}
    </ul>
    {operations.length > size && <div className="db-grid-footer">
      <button type="button" className="btn btn-sm" disabled={busy || page === 0}
        onClick={() => setPage(page - 1)}>{t('上一页')}</button>
      <button type="button" className="btn btn-sm" disabled={busy || (page + 1) * size >= operations.length}
        onClick={() => setPage(page + 1)}>{t('下一页')}</button>
    </div>}
  </>;
}
