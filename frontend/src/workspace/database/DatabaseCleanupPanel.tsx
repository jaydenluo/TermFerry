import { useToolActivity } from './DatabaseToolActivity';
import { useCallback, useEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { CancelDatabaseRequest, ListDatabaseCleanupSchedules, ScheduleDatabaseCleanup, StopDatabaseCleanupSchedule, PickLocalFile, PickSavePath, PreviewDatabaseCleanup, RunDatabaseCleanup } from '../../../wailsjs/go/main/App';
import { service } from '../../../wailsjs/go/models';
import { EventsOn } from '../../../wailsjs/runtime/runtime';
import Dropdown from '../../components/Dropdown';
import { useConfirmation } from '../../components/ConfirmationDialog';
import { diagnostic, t } from '../../i18n';
import { bytes } from '../WorkspaceMonitor';

type Action = 'delete' | 'partition' | 'vacuum' | 'vacuum-full' | 'optimize';
type Props = { visible?: boolean; workspaceId: string; profileId: string; profileName: string; database: string; engine: string };

const actionLabels: Record<Action, string> = {
  delete: '按条件删除历史数据', partition: '移除历史分区', vacuum: '整理库内可重用空间',
  'vacuum-full': '重写表并回收空间', optimize: '优化表空间',
};
const statusLabels: Record<string, string> = {
  verifying: '正在校验本地备份…', missed: '已错过计划时间', running: '正在清理…', backup: '正在写入本地备份…', 'backup-failed': '备份失败，清理已停止',
  failed: '失败', stale: '清理目标发生变化', interrupted: '已中断', complete: '已完成',
};
const recoveryLabels: Record<string, string> = {
  internal: '空间可在数据库内部重用，系统磁盘回收量未知。',
  background: '等待 Doris 后台回收。',
  unknown: '系统磁盘回收量未知。',
};
const size = (value?: number | null) => value == null ? t('不可用') : bytes(value);

export default function DatabaseCleanupPanel({ visible = true, workspaceId, profileId, profileName, database, engine }: Props) {
  const confirm = useConfirmation();
  const [action, setAction] = useState<Action>(engine === 'doris' ? 'partition' : 'delete');
  const [fields, setFields] = useState({ database, schema: '', table: '', column: '', start: '', end: '', partition: '', maxRows: 1000, batchSize: 100 });
  const [backupPath, setBackupPath] = useState('');
  const [toolPath, setToolPath] = useState('');
  const [preview, setPreview] = useState<{ details: service.DatabaseCleanupPreview; input: service.DatabaseCleanupInput }>();
  const [result, setResult] = useState<service.DatabaseCleanupResult>();
  const [busy, setBusy] = useState(false);
  useToolActivity('cleanup', busy, { workspaceId, connectionId: profileId });
  const [canceling, setCanceling] = useState(false);
  const [error, setError] = useState('');
  const running = useRef<string>();
  const revision = useRef(0);
  const cancelled = useRef<string>();
  const listRevision = useRef(0);
  const [schedules, setSchedules] = useState<service.DatabaseCleanupSchedule[]>([]);
  const [at, setAt] = useState('02:00');
  const [listError, setListError] = useState('');
  const refresh = useCallback(async () => {
    const ticket = ++listRevision.current;
    try {
      const items = await ListDatabaseCleanupSchedules(profileId);
      if (ticket === listRevision.current) { setSchedules(items); setListError(''); }
    } catch (failure) {
      if (ticket === listRevision.current) setListError(diagnostic(failure));
    }
  }, [profileId]);
  useEffect(() => {
    if (!visible) return;
    void refresh();
    const timer = setInterval(() => void refresh(), 15000);
    return () => { clearInterval(timer); listRevision.current++; };
  }, [refresh, visible]);
  const valid = !!fields.database.trim() && !!fields.table.trim() && (action !== 'delete' || !!fields.column.trim() && !!fields.end.trim()) &&
    (action !== 'partition' || !!fields.partition.trim());
  const available: Action[] = engine === 'doris' ? ['partition'] : engine === 'postgres' ? ['delete', 'vacuum', 'vacuum-full'] : ['delete', 'optimize'];

  useEffect(() => () => {
    revision.current++;
    if (running.current) void CancelDatabaseRequest(workspaceId, running.current).catch(() => {});
    running.current = undefined;
  }, [workspaceId, profileId, database, engine]);

  function reset() { revision.current++; setPreview(undefined); setResult(undefined); setError(''); }

  function update(key: keyof typeof fields, value: string | number) {
    setFields((current) => ({ ...current, [key]: value }));
    reset();
  }

  async function chooseBackup(tool = false) {
    const ticket = ++revision.current;
    try {
      const selected = tool ? await PickLocalFile(t('选择本机 {0} 工具', engine === 'postgres' ? 'pg_dump' : 'mysqldump'))
        : await PickSavePath('cleanup-' + new Date().toISOString().replace(/[:.]/g, '-') + '.tfbackup', t('选择本地备份位置'));
      if (selected && ticket === revision.current) { if (tool) setToolPath(selected); else setBackupPath(selected); reset(); }
    } catch (failure) { if (ticket === revision.current) setError(diagnostic(failure)); }
  }

  async function run(operation: (id: string) => Promise<void>) {
    if (running.current) return;
    const id = crypto.randomUUID();
    running.current = id;
    setBusy(true);
    setCanceling(false);
    setError('');
    try { await operation(id); }
    catch (failure) { if (running.current === id) setError(diagnostic(failure)); }
    finally {
      if (running.current === id) { running.current = undefined; setBusy(false); setCanceling(false); }
    }
  }

  function buildPreview(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!valid) return;
    reset();
    const input = service.DatabaseCleanupInput.createFrom({ ...fields, action, backup: backupPath ? {
      path: backupPath, toolPath, database: '', schema: '', tables: [], overwrite: false,
      structureOnly: false, allowNonTransactional: false,
    } : undefined });
    void run(async (id) => {
      const details = await PreviewDatabaseCleanup(workspaceId, profileId, input, id);
      if (running.current === id && cancelled.current !== id) setPreview({ details, input });
    });
  }

  const timing = action === 'partition' ? t('仅执行一次 · {0}', at) : t('每天 {0}', at);

  async function execute(schedule = false) {
    if (!preview || busy) return;
    const ticket = revision.current;
    const { details, input } = preview;
    const scope = [profileName, details.database, details.schema, details.table, details.partition,
      details.bounds, details.filter, t(actionLabels[action]), action === 'delete' && t('每次最多 {0} 行', input.maxRows),
      details.backupPath || t('未启用清理前备份'), schedule && timing].filter(Boolean).join(' · ');
    if (!await confirm({ title: t(schedule ? '确认定时清理' : '确认清理数据库'), message: scope,
      actionLabel: t(schedule ? '保存清理计划' : '执行清理'), danger: true }) || ticket !== revision.current) return;
    await run(async (id) => {
      setPreview(undefined);
      if (schedule) {
        await ScheduleDatabaseCleanup(workspaceId, profileId, details.version, input, at, id);
        if (running.current === id) await refresh();
        return;
      }
      const stop = EventsOn('database:cleanup:progress:' + id, (next: service.DatabaseCleanupResult) => {
        if (running.current === id) setResult(next);
      });
      try {
        const final = await RunDatabaseCleanup(workspaceId, profileId, details.version, input, id);
        if (running.current === id) { setResult(final); setPreview(undefined); }
      } finally { stop(); }
    });
  }

  async function stopSchedule(item: service.DatabaseCleanupSchedule) {
    const remove = !item.nextRun;
    const label = t(remove ? '移除清理计划' : '停止清理计划');
    const ticket = revision.current;
    if (!await confirm({ title: label, message: [profileName, item.input.database, item.input.schema, item.input.table,
      item.filter, item.input.partition, remove && t('同时移除执行记录')].filter(Boolean).join(' · '),
      actionLabel: label, danger: true }) || ticket !== revision.current) return;
    try { await StopDatabaseCleanupSchedule(profileId, item.id, remove); await refresh(); }
    catch (failure) { setListError(diagnostic(failure)); }
  }

  function cancel() {
    if (!running.current || canceling) return;
    setCanceling(true);
    const id = running.current;
    cancelled.current = id;
    void CancelDatabaseRequest(workspaceId, id).catch((failure) => {
      if (running.current === id) { setCanceling(false); setError(diagnostic(failure)); }
    });
  }

  const textField = (key: 'database' | 'schema' | 'table' | 'column' | 'start' | 'end' | 'partition', label: string, placeholder = '', required = false) =>
    <label className="field"><span className="field-label">{label}</span><input className="input mono" value={fields[key]} required={required}
      onChange={(event) => update(key, event.target.value)} placeholder={placeholder} /></label>;

  return <section className="db-space" aria-label={t('历史数据清理')}>
    <form className="db-space-form db-backup-form" onSubmit={buildPreview}>
      <fieldset className="db-form-grid" style={{ gridTemplateColumns: 'repeat(auto-fit, minmax(min(100%, 200px), 1fr))' }} disabled={busy}>
        {textField('database', t('数据库名称'), '', true)}
        {engine === 'postgres' && textField('schema', 'Schema', 'public')}
        {textField('table', t('表'), '', true)}
        <label className="field"><span className="field-label">{t('清理操作')}</span><Dropdown inline aria-label={t('清理操作')} disabled={busy} value={action}
          onValueChange={(value) => { setAction(value as Action); reset(); }}>
          {available.map((item) => <option key={item} value={item}>{t(actionLabels[item])}</option>)}
        </Dropdown></label>
        {action === 'delete' && <>
          {textField('column', t('筛选字段'), '', true)}
          {textField('start', t('起始值（含）'))}
          {textField('end', t('截止值（不含）'), '2026-01-01', true)}
          <label className="field"><span className="field-label">{t('本次最多删除行数')}</span><input className="input mono" type="number"
            required min={1} max={10000} value={fields.maxRows || ''} onChange={(event) => update('maxRows', Number(event.target.value))} /></label>
          <label className="field"><span className="field-label">{t('每批行数')}</span><input className="input mono" type="number"
            required min={1} max={500} value={fields.batchSize || ''} onChange={(event) => update('batchSize', Number(event.target.value))} /></label>
        </>}
        {action === 'partition' && textField('partition', t('历史分区名称'), '', true)}
        <div className="db-backup-path db-form-wide">
          <label className="field"><span className="field-label">{t('先备份到本机')}</span><input className="input mono" readOnly value={backupPath} /></label>
          <button type="button" className="btn" onClick={() => void chooseBackup()}>{t('浏览')}</button>
          {backupPath && <button type="button" className="btn btn-ghost" onClick={() => { setBackupPath(''); setToolPath(''); reset(); }}>{t('清空')}</button>}
        </div>
        {engine !== 'doris' && backupPath && <div className="db-backup-path db-form-wide">
          <label className="field"><span className="field-label">{t('本机备份工具')}</span><input className="input mono" readOnly value={toolPath}
            placeholder={t('自动查找 {0}', engine === 'postgres' ? 'pg_dump' : 'mysqldump')} /></label>
          <button type="button" className="btn" onClick={() => void chooseBackup(true)}>{t('浏览')}</button>
        </div>}
      </fieldset>
      <div className="db-space-actions">
        <button type="submit" className="btn" disabled={busy || !valid}>{t('预览清理')}</button>
        {preview && <button type="button" className="btn btn-danger" disabled={busy} onClick={() => void execute()}>{t('执行清理')}</button>}
        {busy && <button type="button" className="btn" disabled={canceling} onClick={cancel}>{t(canceling ? '正在取消…' : '取消作业')}</button>}
      </div>
    </form>
    {error && <p className="alert alert-error" role="alert">{error}</p>}
    {preview && <section className="db-backup-manifest">
      <h3>{t('清理预览')} · {profileName} · <code>{preview.details.schema}.{preview.details.table}</code></h3>
      <p className="mono">{preview.details.statement}</p>
      {preview.details.filter && <p>{preview.details.filter}</p>}
      {preview.details.bounds && <p>{t('分区边界')} · {preview.details.bounds}</p>}
      {(action === 'delete' || action === 'partition') && <p>{t('预计影响 {0} 行', preview.details.expectedRows)}
        {preview.details.atLeast && ' · ' + t('另有匹配记录，本次已达上限')} · {t('预计可回收约 {0}', size(preview.details.estimatedBytes))}</p>}
      {!!preview.details.sampleKeys?.length && <p>{t('主键样本')} · <code>{JSON.stringify(preview.details.sampleKeys)}</code></p>}
      {preview.details.backupPath && <p>{t('本地备份包')} · <code>{preview.details.backupPath}</code></p>}
      {!!preview.details.warnings?.length && <ul>{preview.details.warnings.map((warning) => <li key={warning}>{diagnostic(warning)}</li>)}</ul>}
      <div className="db-space-actions">
        <label>{t('本地时间')} <input className="input" type="time" value={at} disabled={busy}
          onChange={(event) => { revision.current++; setAt(event.target.value); }} /></label>
        <button type="button" className="btn btn-danger" disabled={busy || !at} onClick={() => void execute(true)}>{t('保存清理计划')}</button>
        <span>{timing}</span>
      </div>
      <p>{t('应用运行时按固定条件执行，错过不补跑，失败后停止。')}</p>
      {action === 'delete' && <p>{t('每天重新匹配记录，截止值保持不变。')}</p>}
      {backupPath && <p>{t('每次在同一文件夹内生成新备份包，校验通过后才清理。')}</p>}
    </section>}
    {result && <CleanupResult result={result} />}
    {listError && <p role="alert" className="alert alert-error">{listError}</p>}
    {schedules.map(item => <section className="db-backup-manifest" key={item.id}>
      <h3>{t('定时清理')} · {item.input.database} · {item.input.schema}.{item.input.table}</h3>
      <p>{t(actionLabels[item.input.action as Action])} · {item.filter || item.input.partition} {item.bounds}
        {item.input.action === 'delete' && ' · ' + t('每次最多 {0} 行', item.input.maxRows)}</p>
      <p>{item.input.backup?.path || t('未启用清理前备份')}</p>
      <div className="db-space-actions">
        {item.nextRun ? t('下次运行 {0}', item.nextRun) : t('已停止')}
        <button type="button" className="btn" disabled={!item.nextRun && item.result.status === 'running'}
          onClick={() => void stopSchedule(item)}>{t(item.nextRun ? '停止清理计划' : '移除清理计划')}</button>
      </div>
      {item.lastRun && <><p>{item.lastRun}</p><CleanupResult result={item.result} /></>}
      {item.lastFailure && !item.result.message && <p className="db-history-error">{diagnostic(item.lastFailure)}</p>}
    </section>)}
  </section>;
}

function CleanupResult({ result }: { result: service.DatabaseCleanupResult }) {
  return <section className="db-backup-manifest" role="status">
      <h3>{t(statusLabels[result.status] ?? result.status)}</h3>
      <p>{t('预计影响 {0} 行', result.plannedRows)} · {t('预计可回收约 {0}', size(result.estimatedBytes))}</p>
      <p>{result.droppedPartitions ? t('已移除 {0} 个分区，执行前复核 {1} 行。', result.droppedPartitions, result.plannedRows)
        : t('已删除 {0} 行，已提交 {1} 批，已移除 {2} 个分区。', result.deletedRows, result.committedBatches, result.droppedPartitions)}</p>
      <p>{t('数据库占用 {0} → {1}', size(result.beforeBytes), size(result.afterBytes))} · {t(recoveryLabels[result.recovery] ?? result.recovery)}</p>
      <p>{t('库内空闲 {0} → {1}', size(result.beforeFreeBytes), size(result.afterFreeBytes))}</p>
      {result.backupPath && <p>{t('本地备份包')} · <code>{result.backupPath}</code></p>}
      {result.message && <p>{diagnostic(result.message)}</p>}
  </section>;
}
