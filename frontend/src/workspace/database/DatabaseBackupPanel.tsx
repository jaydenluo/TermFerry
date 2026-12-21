import { useToolActivity } from './DatabaseToolActivity';
import { useEffect, useLayoutEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { EventsOn } from '../../../wailsjs/runtime/runtime';
import {
  CancelDatabaseRequest, CreateDatabaseBackup, CreateEncryptedDatabaseBackup, RestoreSQLiteBackup, VerifyDatabaseBackupWithPassphrase, CreateDatabaseBackupFromPreset, DeleteDatabaseBackupPreset, ListDatabaseBackupJobs,
  ListDatabaseBackupPresets, ListDatabaseCatalog, PickLocalFile, PickLocalFolder, SaveDatabaseBackupPreset,
  PickSavePath, PreviewDatabaseBackupRetention, PreviewDatabaseRestore, RestoreDatabaseBackup, RevealInFolder, VerifyDatabaseBackup,
} from '../../../wailsjs/go/main/App';
import { service } from '../../../wailsjs/go/models';
import Dropdown from '../../components/Dropdown';
import { useConfirmation } from '../../components/ConfirmationDialog';
import { diagnostic, t } from '../../i18n';
import { bytes } from '../WorkspaceMonitor';
import { PathInput, BackupManifest, BackupHistory, retentionLabel } from './DatabaseBackupDetails';
import './DatabaseBackupPanel.css';

type Operation = 'retention' | 'backup' | 'verify' | 'restore-preview' | 'restore' | 'catalog';
type Mode = 'backup' | 'restore' | 'history';
type BackupProgress = { stage: string; bytes: number };

const stageLabels: Record<string, string> = {
  packing: '正在封装备份…', preflight: '正在检查备份条件…', dumping: '正在写入本地备份…', validating: '正在校验备份…',
  publishing: '正在保存备份包…', done: '已完成',
};
const weekdays = ['周一', '周二', '周三', '周四', '周五', '周六', '周日'];

function ScheduleSummary({ item }: { item: service.DatabaseBackupPreset }) {
  if (!item.dailyAt) return null;
  const day = item.scheduleDay ?? 1;
  const rule = item.frequency === 'weekly' ? t('每周 · {0} {1}', t(weekdays[day - 1]), item.dailyAt)
    : item.frequency === 'monthly' ? t('每月 {0} 日 {1}', day, item.dailyAt)
      : t('每天 {0}', item.dailyAt.split(',').join(', '));
  return <span className="db-backup-schedule">{rule}
    {item.nextRun && <strong>{t('下次运行 {0}', item.nextRun)}</strong>}
  </span>;
}

function localBackupName(database: string) {
  const label = database.replace(/[\\/:*?"<>|\u0000-\u001f]/g, '_') || 'database';
  const date = new Date();
  const stamp = `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, '0')}-${String(date.getDate()).padStart(2, '0')}`;
  return `${label}-${stamp}.tfbackup`;
}

export default function DatabaseBackupPanel({ transfer, workspaceId, active, visible, profile, connection, onBrowse, historyRequest }: {
  workspaceId: string;
  transfer?: { mode: 'backup' | 'restore'; database: string };
  active: boolean;
  visible: boolean;
  profile?: service.DatabaseProfile;
  connection?: service.DatabaseConnectionInfo;
  onBrowse(): void;
  historyRequest?: { jobId: string };
}) {
  const confirm = useConfirmation();
  const [mode, setMode] = useState<Mode>('backup');
  const [historyJobId, setHistoryJobId] = useState<string>();
  const [compressionLevel, setCompressionLevel] = useState(0);
  const [encrypt, setEncrypt] = useState(false);
  const [passphrase, setPassphrase] = useState('');
  const [repeat, setRepeat] = useState('');
  const [unlock, setUnlock] = useState('');
  const secretReady = !encrypt || (!!passphrase && passphrase === repeat);
  const [note, setNote] = useState('');
  const [presetId, setPresetId] = useState('');
  const [presetName, setPresetName] = useState('');
  const [presetDirectory, setPresetDirectory] = useState('');
  const [retentionMode, setRetentionMode] = useState('');
  const [retentionValue, setRetentionValue] = useState('7');
  const [retentionPreview, setRetentionPreview] = useState<{ key: string; report: service.DatabaseRetentionReport }>();
  const validRetention = !retentionMode || (Number.isInteger(+retentionValue) && +retentionValue >= 1 && +retentionValue <= 36500);
  const [frequency, setFrequency] = useState('');
  const [scheduleDay, setScheduleDay] = useState('1');
  const presetTarget = useRef(0);
  const [dailyAt, setDailyAt] = useState('');
  const [presets, setPresets] = useState<service.DatabaseBackupPreset[]>([]);
  const [presetSelection, setPresetSelection] = useState<string[]>([]);
  const [presetRevision, setPresetRevision] = useState(0);
  const [presetBusy, setPresetBusy] = useState(false);
  const [historyAll, setHistoryAll] = useState(false);
  const [historyRevision, setHistoryRevision] = useState(0);
  const [catalog, setCatalog] = useState<{ key: string; tables: service.DatabaseCatalogTable[] }>();
  const [backupPath, setBackupPath] = useState('');
  const [sourceDatabase, setSourceDatabase] = useState<string>();
  const [scope, setScope] = useState<'database' | 'schema' | 'tables'>('database');
  const [schema, setSchema] = useState('');
  const [tables, setTables] = useState('');
  const [dumpTool, setDumpTool] = useState('');
  const [structureOnly, setStructureOnly] = useState(false);
  const [allowNonTransactional, setAllowNonTransactional] = useState(false);
  const [restorePath, setRestorePath] = useState('');
  const [targetDatabase, setTargetDatabase] = useState('');
  const [restoreTool, setRestoreTool] = useState('');
  const [error, setError] = useState('');
  const [status, setStatus] = useState('');
  const [progress, setProgress] = useState<BackupProgress>();
  const [operation, setOperation] = useState<Operation>();
  useToolActivity('backup', !!operation || presetBusy, { workspaceId, connectionId: profile?.id ?? '' });
  const [canceling, setCanceling] = useState(false);
  const [manifest, setManifest] = useState<service.DatabaseBackupManifest>();
  const [restoreTables, setRestoreTables] = useState<service.DatabaseBackupObject[]>();
  const restoreScope = useRef<HTMLDivElement>(null);
  const restoreError = useRef<HTMLParagraphElement>(null);
  const restorePreview = useRef<HTMLDivElement>(null);
  const restoreStatus = useRef<HTMLParagraphElement>(null);
  const [preview, setPreview] = useState<{
    result: service.DatabaseRestorePreview; revision: number;
    input: service.DatabaseRestoreInput;
  }>();
  const [jobs, setJobs] = useState<service.DatabaseBackupJob[]>([]);
  const running = useRef<{ id: string; workspaceId: string; canceled: boolean }>();
  // Also changes on reselecting the same path or reconnecting the same profile.
  const restoreRevision = useRef(0);
  const source = sourceDatabase ?? connection?.database ?? profile?.database ?? '';
  const engine = profile?.engine ?? '';
  const sqlite = engine === 'sqlite';
  const doris = engine === 'doris';
  const nativeTools = !sqlite && !doris;
  const restoreAvailable = !!profile && connection?.profileId === profile.id && !sqlite;
  const toolLabel = engine === 'postgres' ? 'pg_dump' : 'mysqldump';
  const archiveTables = manifest?.engine === engine && (engine === 'mysql' || engine === 'postgres')
    ? manifest.objects?.filter(o => o.kind === 'TABLE') ?? [] : [];
  const picking = restoreTables !== undefined;
  const missingUnlock = picking && !!manifest?.salt && !unlock;
  const missingSelection = picking && (!restoreTables.length || !manifest?.files?.[0]?.sha256 || missingUnlock);
  const builtinRestore = picking && engine === 'mysql';
  const restoreToolLabel = engine === 'postgres' ? 'pg_restore' : 'mysql';
  const catalogKey = JSON.stringify([workspaceId, profile?.id, source, schema.trim()]);
  const tableNames = (doris ? [tables.trim()] : tables.split('\n').map((entry) => entry.trim())).filter(Boolean);
  const profilePresets = presets.filter((item) => item.profileId === profile?.id);
  const chosenPresets = profilePresets.filter((item) => presetSelection.includes(item.id));
  const readyForBackup = !!source && (doris || scope === 'tables' ? tableNames.length > 0 : true) &&
    (engine !== 'postgres' || scope === 'database' || !!schema.trim());

  function invalidatePreview() {
    restoreRevision.current++;
    setPreview(undefined);
    setStatus('');
  }

  function changeRestoreTables(next?: service.DatabaseBackupObject[]) {
    invalidatePreview();
    setError('');
    setRestoreTables(next);
  }

  function selectArchive(path: string, next?: service.DatabaseBackupManifest) {
    invalidatePreview();
    setUnlock('');
    setRestoreTables(undefined);
    setRestorePath(path);
    setManifest(next);
  }

  function clearSecrets() {
    setPassphrase('');
    setRepeat('');
    setUnlock('');
  }

  useLayoutEffect(() => {
    if (mode === 'restore' && picking) restoreScope.current?.scrollIntoView({ block: 'nearest' });
  }, [mode, picking]);

  useLayoutEffect(() => {
    if (mode !== 'restore' || !picking || operation) return;
    const message = error ? restoreError : preview ? restorePreview : status && restoreTables.length ? restoreStatus : undefined;
    message?.current?.scrollIntoView({ block: 'nearest' });
  }, [mode, picking, operation, error, preview, status, restoreTables]);

  useLayoutEffect(() => {
    clearSecrets();
    invalidatePreview();
    setManifest(undefined);
    setRestoreTables(undefined);
    setError('');
    return () => { restoreRevision.current++; };
  }, [workspaceId, profile?.id, connection, transfer]);

  useLayoutEffect(() => {
    if (!active || !visible) clearSecrets();
    if ((!active || !visible) && operation !== 'backup' && operation !== 'restore') invalidatePreview();
  }, [active, visible, operation]);

  useLayoutEffect(() => {
    setRetentionPreview(undefined);
    presetTarget.current++;
    setPresetBusy(false);
    return () => { presetTarget.current++; };
  }, [workspaceId, profile?.id, connection, transfer]);

  useLayoutEffect(() => {
    setCompressionLevel(0);
    setEncrypt(false);
    setSourceDatabase(undefined);
    setTargetDatabase('');
    setRestorePath('');
    setDumpTool('');
    setRestoreTool('');
    setScope('database');
    setSchema('');
    setTables('');
    setNote('');
    setBackupPath('');
    setStructureOnly(false);
    setAllowNonTransactional(false);
    setPresetId('');
    setPresetName('');
    setPresetDirectory('');
    setRetentionMode('');
    setRetentionValue('7');
    setFrequency('');
    setScheduleDay('1');
    setDailyAt('');
    setPresets([]);
    setPresetSelection([]);
    setHistoryAll(false);
    setCatalog(undefined);
  }, [workspaceId, profile?.id]);

  useEffect(() => {
    if (!active || !visible || mode !== 'history' || operation) return;
    let alive = true;
    void ListDatabaseBackupJobs().then((rows) => { if (alive) setJobs(rows ?? []); }, (failure) => {
      if (alive) setError(diagnostic(failure));
    });
    return () => { alive = false; };
  }, [active, visible, mode, operation, historyRevision]);

  useEffect(() => {
    if (!active || !visible || mode !== 'backup' || !profile?.id) return;
    let alive = true;
    void ListDatabaseBackupPresets(profile.id).then((next) => { if (alive) setPresets(next ?? []); }, (failure) => {
      if (alive) setError(diagnostic(failure));
    });
    return () => { alive = false; };
  }, [active, visible, mode, workspaceId, profile?.id, presetRevision]);

  useEffect(() => {
    if (!active || !visible || mode !== 'backup' || !presets.some((item) => item.dailyAt)) return;
    const timer = window.setTimeout(() => setPresetRevision((n) => n + 1), 61000 - Date.now() % 60000);
    return () => window.clearTimeout(timer);
  }, [active, visible, mode, presets, presetRevision]);

  useEffect(() => () => {
    const current = running.current;
    running.current = undefined;
    if (current) void CancelDatabaseRequest(current.workspaceId, current.id).catch(() => {});
  }, []);

  function selectMode(next: Mode) {
    if (next === mode) return;
    clearSecrets();
    if (mode === 'restore' && operation !== 'backup' && operation !== 'restore') invalidatePreview();
    setRetentionPreview(undefined);
    setMode(next);
    if (!operation) { setError(''); setStatus(''); }
  }

  useEffect(() => {
    if (!historyRequest) return;
    setHistoryJobId(historyRequest.jobId);
    selectMode('history');
    setHistoryRevision(version => version + 1);
  }, [historyRequest]);

  useEffect(() => {
    if (!transfer || operation) return;
    selectMode(transfer.mode);
    invalidatePreview();
    if (transfer.mode === 'restore') {
      setRestorePath('');
      setManifest(undefined);
      setTargetDatabase(transfer.database);
    } else {
      setBackupPath('');
      loadPreset();
      setStructureOnly(false);
      setAllowNonTransactional(false);
      setSourceDatabase(transfer.database);
      setScope('database');
      setSchema('');
      setTables('');
    }
  }, [transfer]);

  async function browseFile(purpose: 'backup' | 'restore' | 'dump-tool' | 'restore-tool' | 'preset') {
    setError('');
    if (purpose === 'restore' || purpose === 'restore-tool') invalidatePreview();
    const revision = restoreRevision.current;
    const target = presetTarget.current;
    try {
      if (purpose === 'backup') {
        const path = await PickSavePath(localBackupName(source), t('选择本地备份位置'));
        if (path && revision === restoreRevision.current) setBackupPath(path);
      } else if (purpose === 'preset') {
        const path = await PickLocalFolder(t('选择备份配置的本地目录'));
        if (path && target === presetTarget.current) setPresetDirectory(path);
      } else if (purpose === 'restore') {
        const path = await PickLocalFolder(t('选择本地备份包'));
        if (path && revision === restoreRevision.current) selectArchive(path);
      } else {
        const executable = await PickLocalFile(t('选择本机 {0} 工具', purpose === 'dump-tool' ? toolLabel : restoreToolLabel));
        if (executable && revision === restoreRevision.current) {
          if (purpose === 'dump-tool') setDumpTool(executable);
          else if (revision === restoreRevision.current) { setRestoreTool(executable); invalidatePreview(); }
        }
      }
    } catch (failure) {
      if (target === presetTarget.current && revision === restoreRevision.current) setError(diagnostic(failure));
    }
  }

  async function run(kind: Operation, call: (id: string, current: { canceled: boolean; valid(): boolean }) => Promise<void>) {
    if (running.current) return;
    setRetentionPreview(undefined);
    if (kind !== 'catalog') {
      invalidatePreview();
      if (kind !== 'restore-preview' && kind !== 'restore') {
        setManifest(undefined);
        // Keep selective retries fail-closed while re-verifying the archive.
        setRestoreTables(kind === 'verify' && picking ? [] : undefined);
      }
    }
    const revision = restoreRevision.current;
    const current = {
      id: crypto.randomUUID(), workspaceId, canceled: false,
      // Restore may have already committed when cancellation was requested.
      valid: (): boolean => running.current === current && revision === restoreRevision.current &&
        (!current.canceled || kind === 'restore'),
    };
    running.current = current;
    const stop = kind === 'backup' ? EventsOn('database:backup:progress:' + current.id, (next: BackupProgress) => {
      if (current.valid()) setProgress(next);
    }) : undefined;
    setOperation(kind);
    setCanceling(false);
    setError('');
    setStatus('');
    setProgress(undefined);
    // The action already captured its inputs, including any overwrite retry.
    // Keep the unlock field only between successful verification and restore.
    if (kind === 'backup' || kind === 'restore') clearSecrets();
    try {
      await call(current.id, current);
    } catch (failure) {
      if (running.current === current && revision === restoreRevision.current) {
        if (kind === 'verify' || kind === 'restore-preview') setUnlock('');
        if (current.canceled && kind !== 'restore') setStatus(t('已取消'));
        else setError(diagnostic(failure));
      }
    } finally {
      stop?.();
      if (running.current === current) {
        running.current = undefined;
        setOperation(undefined);
        setCanceling(false);
      }
    }
  }

  function cancel() {
    const current = running.current;
    if (!current || canceling) return;
    current.canceled = true;
    if (operation === 'verify' || operation === 'restore-preview') setUnlock('');
    const revision = restoreRevision.current;
    setCanceling(true);
    void CancelDatabaseRequest(current.workspaceId, current.id).catch((failure) => {
      if (running.current !== current) return;
      // Even if cancellation failed, do not accept a late preview.
      setCanceling(false);
      if (revision === restoreRevision.current) setError(diagnostic(failure));
    });
  }

  function backup(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!profile || !connection || !backupPath || !readyForBackup || !secretReady) return;
    void run('backup', async (id, current) => {
      const input = backupInput(backupPath);
      const create = (options: service.DatabaseBackupInput) => encrypt
        ? CreateEncryptedDatabaseBackup(workspaceId, profile.id, options, passphrase, id)
        : CreateDatabaseBackup(workspaceId, profile.id, options, id);
      let result: service.DatabaseBackupResult;
      try {
        result = await create(input);
      } catch (failure) {
        if (!current.valid() || !String(failure).includes('同名备份已存在')) throw failure;
        if (!await confirm({ title: t('替换同名备份'), message: t('要替换本地已有的备份「{0}」吗？', backupPath),
          actionLabel: t('替换'), danger: true }) || !current.valid()) return;
        result = await create({ ...input, overwrite: true });
      }
      if (!current.valid()) return;
      selectArchive(result.path, result.manifest);
      setStatus(t('备份已保存到 {0}', result.path));
    });
  }

  function backupInput(path = '') {
    return service.DatabaseBackupInput.createFrom({
      path, compressionLevel, note: note.trim(), database: source, schema: scope === 'database' ? '' : schema.trim(), toolPath: nativeTools ? dumpTool : '',
      tables: doris || scope === 'tables' ? tableNames : [],
      structureOnly: !sqlite && structureOnly, overwrite: false, allowNonTransactional: engine === 'mysql' && allowNonTransactional,
    });
  }

  function loadCatalog() {
    if (!profile || !source) return;
    void run('catalog', async (id, current) => {
      const result = await ListDatabaseCatalog(workspaceId, { connectionId: profile.id, database: source, schema: schema.trim() }, id);
      if (current.valid()) setCatalog({ key: catalogKey, tables: result.tables ?? [] });
    });
  }

  function loadPreset(item?: service.DatabaseBackupPreset) {
    setRetentionPreview(undefined);
    setRetentionMode(item?.retentionMode ?? '');
    setRetentionValue(String(item?.retentionValue || 7));
    setPresetId(item?.id ?? '');
    setPresetName(item?.name ?? '');
    setPresetDirectory(item?.directory ?? '');
    setFrequency(item?.frequency || (item?.dailyAt ? 'daily' : ''));
    setScheduleDay(String(item?.scheduleDay || 1));
    setDailyAt(item?.dailyAt ?? '');
    if (!item) return;
    const input = item.input;
    clearSecrets();
    setCompressionLevel(input.compressionLevel ?? 0);
    setSourceDatabase(input.database);
    setSchema(input.schema);
    setTables((input.tables ?? []).join('\n'));
    setScope(input.tables?.length ? 'tables' : input.schema ? 'schema' : 'database');
    setDumpTool(input.toolPath);
    setStructureOnly(input.structureOnly);
    setAllowNonTransactional(input.allowNonTransactional);
    setNote(input.note ?? '');
  }

  async function savePreset() {
    if (encrypt || !validRetention || !profile || presetBusy || !presetName.trim() || !presetDirectory || !readyForBackup) return;
    const target = presetTarget.current;
    setRetentionPreview(undefined);
    setPresetBusy(true);
    setError('');
    setStatus('');
    try {
      const saved = await SaveDatabaseBackupPreset(workspaceId, service.DatabaseBackupPreset.createFrom({
        id: presetId, profileId: profile.id, name: presetName, directory: presetDirectory, frequency,
        retentionMode, retentionValue: retentionMode ? Number(retentionValue) : 0,
        dailyAt: frequency ? dailyAt : '', scheduleDay: Number(scheduleDay), input: backupInput(),
      }));
      if (target !== presetTarget.current) return;
      setPresetId(saved.id);
      setPresetRevision((value) => value + 1);
      setStatus(t('已保存备份配置'));
    } catch (failure) { if (target === presetTarget.current) setError(diagnostic(failure)); }
    finally { if (target === presetTarget.current) setPresetBusy(false); }
  }

  async function deletePreset() {
    if (!profile || presetBusy || !presetId) return;
    const target = presetTarget.current;
    if (!await confirm({ title: t('删除备份配置'), message: t('删除备份配置「{0}」？', presetName), actionLabel: t('删除'), danger: true }) || target !== presetTarget.current) return;
    setPresetBusy(true);
    try {
      await DeleteDatabaseBackupPreset(profile.id, presetId);
      if (target !== presetTarget.current) return;
      setPresetSelection((items) => items.filter((item) => item !== presetId));
      loadPreset();
      setPresetRevision((value) => value + 1);
      setStatus(t('已删除备份配置'));
    } catch (failure) { if (target === presetTarget.current) setError(diagnostic(failure)); }
    finally { if (target === presetTarget.current) setPresetBusy(false); }
  }

  function previewRetention(item: service.DatabaseBackupPreset) {
    const target = presetTarget.current;
    void run('retention', async (id, current) => {
      const report = await PreviewDatabaseBackupRetention(workspaceId, item.profileId, item.id, id);
      if (!current.valid() || target !== presetTarget.current) return;
      // Another window can edit the same preset ID, even if the new
      // directory has no expired archives to reveal the change.
      const presets = await ListDatabaseBackupPresets(item.profileId);
      if (!current.valid() || target !== presetTarget.current) return;
      const saved = presets?.find(p => p.id === item.id);
      const separator = item.directory.startsWith('/') ? '/' : '\\';
      const prefix = item.directory.endsWith(separator) ? item.directory : item.directory + separator;
      if (JSON.stringify(saved) !== JSON.stringify(item) ||
        report.mode !== item.retentionMode || report.value !== item.retentionValue ||
        report.expired?.some(path => !path.startsWith(prefix) || path.slice(prefix.length).includes(separator))) {
        setPresetRevision(n => n + 1);
        throw new Error(t('备份配置已变化，请重新预览'));
      }
      setRetentionPreview({ key: JSON.stringify(item), report });
    });
  }

  function runPresets() {
    if (!profile || !connection || !chosenPresets.length) return;
    void run('backup', async (id, current) => {
      let completed = 0;
      let latest: service.DatabaseBackupResult | undefined;
      const failures: string[] = [];
      for (const item of chosenPresets) {
        if (!current.valid()) break;
        try {
          latest = await CreateDatabaseBackupFromPreset(workspaceId, profile.id, item.id, id);
          if (!current.valid()) return;
          completed++;
        } catch (failure) {
          if (!current.canceled) failures.push(item.name + ' · ' + diagnostic(failure));
        }
      }
      if (!current.valid()) return;
      if (latest) selectArchive(latest.path, latest.manifest);
      setStatus(t('本批完成 {0}/{1} 个备份配置。', completed, chosenPresets.length));
      if (failures.length) setError(failures.join('\n'));
    });
  }

  function verify() {
    if (!restorePath) return;
    void run('verify', async (id, current) => {
      const verified = unlock
        ? await VerifyDatabaseBackupWithPassphrase(workspaceId, restorePath, unlock, id)
        : await VerifyDatabaseBackup(workspaceId, restorePath, id);
      if (!current.valid()) return;
      setManifest(verified);
      if (picking) {
        const sameArchive = verified.engine === engine && verified.files?.[0]?.sha256 === manifest?.files?.[0]?.sha256;
        const tables = verified.objects?.filter(o => o.kind === 'TABLE') ?? [];
        if (sameArchive && restoreTables.every(table => tables.some(o => o.schema === table.schema && o.name === table.name))) {
          setRestoreTables(restoreTables);
        }
      }
      setStatus(t('备份文件已校验'));
    });
  }

  async function restoreSQLite() {
    const digest = manifest?.files[0]?.sha256;
    if (!digest || manifest?.engine !== 'sqlite') return;
    const revision = restoreRevision.current;
    try {
      const destination = await PickSavePath('restored.sqlite3', t('恢复到新的 SQLite 文件'));
      if (!destination || revision !== restoreRevision.current) return;
      void run('restore', async (id, current) => {
        await RestoreSQLiteBackup(workspaceId, restorePath, unlock, digest, destination, id);
        if (!current.valid()) return;
        setStatus(t('已恢复到 {0}', destination));
      });
    } catch (failure) {
      if (revision === restoreRevision.current) setError(diagnostic(failure));
    }
  }

  function previewRestore(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!restoreAvailable || !profile || !restorePath || !targetDatabase.trim() || missingSelection) return;
    void run('restore-preview', async (id, current) => {
      const input = new service.DatabaseRestoreInput({
        path: restorePath, database: targetDatabase.trim(), toolPath: builtinRestore ? '' : restoreTool,
        selection: picking ? { sha256: manifest?.files[0].sha256, tables: restoreTables } : undefined,
      });
      const result = await PreviewDatabaseRestore(workspaceId, profile.id, unlock ? new service.DatabaseRestoreInput({ ...input, passphrase: unlock }) : input, id);
      if (!current.valid()) return;
      const expected = input.selection;
      const planned = result.objects?.filter(o => o.kind === 'TABLE') ?? [];
      const digest = result.manifest.files?.[0]?.sha256;
      if (expected && (expected.sha256 !== digest || expected.tables.length !== planned.length ||
        !expected.tables.every(table => planned.some(o => o.schema === table.schema && o.name === table.name)))) {
        throw new Error(t('请重新预览恢复'));
      }
      if (result.ready && (!result.previewToken || !digest || result.database !== input.database)) {
        throw new Error(t('请重新预览恢复'));
      }
      setManifest(result.manifest);
      const confirmed = new service.DatabaseRestoreInput({ ...input, previewToken: result.previewToken });
      setPreview({ result, revision: restoreRevision.current, input: confirmed });
      if (result.ready) setStatus(t('恢复预览通过'));
    });
  }

  async function restore() {
    if (!preview?.result.ready || !restoreAvailable || !profile || preview.revision !== restoreRevision.current) return;
    const { input, result: { manifest, toolVersion } } = preview;
    const message = [
      t('将本地备份恢复到「{0}」连接的「{1}」数据库？', profile.name, input.database),
      t('本地备份包') + ' · ' + input.path,
      t('源数据库') + ' · ' + manifest.database,
      'SHA-256 · ' + manifest.files[0].sha256,
      ...(input.selection ? [t('仅恢复所选表') + ' · ' + input.selection.tables.map(o => o.schema + '.' + o.name).join('、')] : []),
      t('本机恢复工具') + ' · ' + [input.toolPath, toolVersion].filter(Boolean).join(' · '),
    ].join('\n');
    if (!await confirm({ title: t(input.selection ? '确认按表恢复' : '恢复到空数据库'), message, actionLabel: t('开始恢复') })
      || preview.revision !== restoreRevision.current) return;
    void run('restore', async (id, current) => {
      const result = await RestoreDatabaseBackup(workspaceId, profile.id, unlock ? new service.DatabaseRestoreInput({ ...input, passphrase: unlock }) : input, id);
      if (!current.valid()) return;
      setManifest(result.manifest);
      const summary = result.verified ? t('已恢复并核对目标数据库 {0}', result.database) : t('已恢复到 {0}，请核对结果。', result.database);
      setStatus([summary, ...(result.warnings ?? []).map(diagnostic)].join('\n'));
    });
  }

  function showBackup(path: string) {
    selectArchive(path);
    selectMode('restore');
  }

  return <div className="db-backup-panel" hidden={!visible}>
    <div className="db-backup-toolbar" role="group" aria-label={t('备份与恢复')}>
      {(['backup', 'restore', 'history'] as const).map((item) => <button key={item} type="button" aria-pressed={mode === item}
        className="btn btn-sm btn-ghost" onClick={() => {
          setHistoryJobId(undefined);
          selectMode(item);
        }}>{t({ backup: '备份到本机', restore: '校验与恢复', history: '作业历史' }[item])}</button>)}
    </div>
    <div className="db-backup-content">
      {operation && <div className="db-backup-progress" role="status">
        <progress aria-label={t('备份进度')} />
        <span>{canceling ? t('正在取消…') : progress ? t(stageLabels[progress.stage] ?? progress.stage) : t('正在处理…')}
          {progress?.bytes ? ` · ${bytes(progress.bytes)}` : ''}</span>
        <button type="button" className="btn btn-sm" disabled={canceling} onClick={cancel}>{t('取消作业')}</button>
      </div>}
      {error && <p ref={restoreError} className="alert alert-error db-backup-message" role="alert">{error}</p>}
      {status && <p ref={restoreStatus} className="db-backup-message db-status-ok" role="status">{status}</p>}
      {mode === 'backup' && (connection && profile ? <form className="db-backup-form" onSubmit={backup}>
        <h2>{t('备份到本机')}</h2>
        <p>{t('将数据库「{0}」的备份保存在当前电脑上。', profile.name)}</p>
        <fieldset className="db-form-grid" disabled={!!operation || presetBusy}>
          {!sqlite && <label className="field"><span className="field-label">{t('源数据库')}</span>
            <input className="input mono" required value={source} onChange={(event) => setSourceDatabase(event.target.value)} />
          </label>}
          {nativeTools && <label className="field"><span className="field-label">{t('备份范围')}</span>
            <Dropdown disabled={!!operation || presetBusy} aria-label={t('备份范围')} value={scope}
              onValueChange={(value) => setScope(value as typeof scope)}>
              <option value="database">{t('整个数据库')}</option>
              {engine === 'postgres' && <option value="schema">Schema</option>}
              <option value="tables">{t('指定表')}</option>
            </Dropdown>
          </label>}
          {engine === 'postgres' && scope !== 'database' && <label className="field"><span className="field-label">Schema</span>
            <input className="input mono" placeholder="public" required value={schema} onChange={(event) => setSchema(event.target.value)} />
          </label>}
          {doris && <label className="field"><span className="field-label">{t('表')}</span>
            <input className="input mono" required value={tables} onChange={(event) => setTables(event.target.value)} />
          </label>}
          {nativeTools && scope === 'tables' && <label className="field db-form-wide"><span className="field-label">{t('表名，每行一个')}</span>
            <textarea className="input mono" required value={tables} onChange={(event) => setTables(event.target.value)} />
          </label>}
          {(doris || scope === 'tables') && <div className="db-form-wide">
            <button className="btn btn-sm" type="button" disabled={!source || !!operation} onClick={loadCatalog}>{t('读取备份对象')}</button>
            {catalog?.key === catalogKey && <div className="db-backup-object-picker" aria-label={t('选择备份对象')}>
              {catalog.tables.length === 0 && <span>{t('当前库没有表或视图。')}</span>}
              {catalog.tables.filter((item) => !doris || item.kind === 'BASE TABLE').map((item) => <label key={JSON.stringify([item.schema, item.name])} className="db-form-check">
                <input type={doris ? 'radio' : 'checkbox'} name={doris ? 'doris-backup-table' : undefined}
                  checked={tableNames.includes(item.name)} onChange={(event) => setTables(doris ? item.name :
                    (event.target.checked ? [...tableNames, item.name] : tableNames.filter((name) => name !== item.name)).join('\n'))} />
                <span className="mono">{item.name}</span>
              </label>)}
            </div>}
          </div>}
          <label className="field db-form-wide"><span className="field-label">{t('备份备注')}</span>
            <input className="input" value={note} maxLength={1024} onChange={(event) => setNote(event.target.value)} />
          </label>
          {!sqlite && <label className="db-form-check"><input type="checkbox" checked={structureOnly} onChange={(event) => setStructureOnly(event.target.checked)} />
            {t('仅备份结构')}</label>}
          {engine === 'mysql' && !structureOnly && <label className="db-form-check"><input type="checkbox" checked={allowNonTransactional}
            onChange={(event) => setAllowNonTransactional(event.target.checked)} />{t('允许备份非事务表')}</label>}
          <div className="db-form-wide">
            <span className="field-label">{t('本机压缩等级')}</span>
            <div role="group" aria-label={t('本机压缩等级')} className="db-retention-options">
              {([[0, '不压缩'], [1, '快速'], [6, '均衡'], [9, '最小体积']] as const).map(([level, label]) =>
                <label key={level} className="db-form-check">
                  <input type="radio" name="compressionLevel" checked={compressionLevel === level}
                    onChange={() => setCompressionLevel(level)} />{t(label)}
                </label>)}
            </div>
          </div>
          <label className="db-form-check db-form-wide">
            <input type="checkbox" checked={encrypt} onChange={e => { clearSecrets(); setEncrypt(e.target.checked); }} />
            {t('使用口令加密本次备份')}
          </label>
          {encrypt && <>
            <label className="field"><span className="field-label">{t('备份口令')}</span>
              <input className="input" type="password" required autoComplete="new-password" value={passphrase}
                onChange={e => setPassphrase(e.target.value)} />
            </label>
            <label className="field"><span className="field-label">{t('确认口令')}</span>
              <input className="input" type="password" required autoComplete="new-password" value={repeat}
                aria-invalid={!!repeat && !secretReady} onChange={e => setRepeat(e.target.value)} />
            </label>
            <div className="db-form-wide db-backup-message">
              {!!repeat && !secretReady && <div role="alert">{t('两次输入的口令不一致。')}</div>}
              {t('本次手动备份将加密数据、清单和备注。口令不保存，遗失后无法恢复。')}
            </div>
          </>}
          <PathInput label={t('本地保存位置')} path={backupPath} required onBrowse={() => void browseFile('backup')} />
          {nativeTools && <PathInput label={t('本机备份工具')} path={dumpTool} placeholder={t('自动查找 {0}', toolLabel)}
            onBrowse={() => void browseFile('dump-tool')} onClear={() => setDumpTool('')} />}
        </fieldset>
        <footer className="db-form-actions"><button type="submit" className="btn btn-primary" disabled={!!operation || presetBusy || !backupPath || !readyForBackup || !secretReady}>{t('开始备份')}</button></footer>
      </form> : <div className="db-empty">
        <h2>{t('连接数据库后备份')}</h2><button type="button" className="btn" onClick={onBrowse}>{t('浏览数据库')}</button>
      </div>)}
      {mode === 'backup' && !connection && !!profilePresets.length && <ul className="db-preset-list db-backup-form">
        {profilePresets.map((item) => <li key={item.id}>{item.name}<ScheduleSummary item={item} /></li>)}
      </ul>}
      {mode === 'backup' && connection && profile && <section className="db-backup-form">
        <h2>{t('备份配置')}</h2>
        <fieldset className="db-form-grid" disabled={!!operation || presetBusy}>
          {!!profilePresets.length && <ul className="db-preset-list db-form-wide">
            {profilePresets.map((item) => <li key={item.id}>
              <label className="db-form-check"><input type="checkbox" checked={presetSelection.includes(item.id)}
                onChange={(event) => setPresetSelection(event.target.checked ? [...presetSelection, item.id] :
                  presetSelection.filter((id) => id !== item.id))} />{item.name}</label>
              <ScheduleSummary item={item} />
              {item.retentionMode && <span>{retentionLabel(item.retentionMode, item.retentionValue!)}</span>}
              {item.retentionMode && <button className="btn btn-sm" type="button" onClick={() => previewRetention(item)}>{t('预览过期清单')}</button>}
              <button className="btn btn-sm btn-ghost" type="button" onClick={() => loadPreset(item)}>{t('载入配置')}</button>
              {retentionPreview?.key === JSON.stringify(item) && <div className="db-backup-preview db-retention-preview" role="status">
                {t('当前过期 {0} 份，跳过 {1} 份。新备份校验通过后重新计算。', retentionPreview.report.expired?.length ?? 0, retentionPreview.report.skipped)}
                {!!retentionPreview.report.expired?.length && <ul className="mono">{retentionPreview.report.expired.map(path => <li key={path}>{path}</li>)}</ul>}
              </div>}
            </li>)}
            <li><button className="btn btn-sm" type="button" disabled={encrypt || !chosenPresets.length} onClick={runPresets}>{t('运行所选备份')}</button></li>
          </ul>}
          <label className="field"><span className="field-label">{t('配置名称')}</span>
            <input className="input" value={presetName} maxLength={50} onChange={(event) => setPresetName(event.target.value)} />
          </label>
          <label className="field"><span className="field-label">{t('备份周期')}</span>
            <Dropdown aria-label={t('备份周期')} value={frequency} disabled={!!operation || presetBusy}
              onValueChange={(value) => {
                setFrequency(value);
                setScheduleDay('1');
                if (value !== 'custom') setDailyAt(dailyAt.split(/[,，]/)[0].trim());
              }}>
              <option value="">{t('仅手动')}</option>
              <option value="daily">{t('每天')}</option>
              <option value="weekly">{t('每周')}</option>
              <option value="monthly">{t('每月')}</option>
              <option value="custom">{t('自定义时间')}</option>
            </Dropdown>
          </label>
          {frequency === 'weekly' && <label className="field"><span className="field-label">{t('每周备份日')}</span>
            <Dropdown aria-label={t('每周备份日')} value={scheduleDay} disabled={!!operation || presetBusy} onValueChange={setScheduleDay}>
              {weekdays.map((day, i) => <option key={day} value={i + 1}>{t(day)}</option>)}
            </Dropdown>
          </label>}
          {frequency === 'monthly' && <label className="field"><span className="field-label">{t('每月备份日（不足时取月末）')}</span>
            <input className="input" type="number" min="1" max="31" value={scheduleDay} onChange={(e) => setScheduleDay(e.target.value)} />
          </label>}
          {!!frequency && <>
            <label className={frequency === 'custom' ? 'field db-form-wide' : 'field'}>
              <span className="field-label">{t(frequency === 'custom' ? '每天的备份时间，用逗号分隔' : '备份时间')}</span>
              <input className="input" type={frequency === 'custom' ? 'text' : 'time'} placeholder="08:00, 18:30"
                value={dailyAt} onChange={(event) => setDailyAt(event.target.value)} />
            </label>
            <p className="db-form-wide">{t('TermFerry 运行时按本机时间备份。未连接时自动使用已保存的凭据，错过的计划不会补跑。')}</p>
          </>}
          <div className="db-form-wide">
            <span className="field-label">{t('本机备份保留策略')}</span>
            <div className="db-retention-options" role="group" aria-label={t('本机备份保留策略')}>
              {[['', '全部保留'], ['count', '按份数'], ['days', '按天数']].map(([mode, label]) =>
                <label className="db-form-check" key={mode}>
                  <input type="radio" checked={retentionMode === mode} onChange={() => setRetentionMode(mode)} />{t(label)}
                </label>)}
              {retentionMode && <label className="db-form-check">
                {t(retentionMode === 'count' ? '保留份数' : '保留天数')}
                <input className="input" type="number" min="1" max="36500" required value={retentionValue}
                  aria-invalid={!validRetention} onChange={e => setRetentionValue(e.target.value)} />
              </label>}
            </div>
            {retentionMode && <p className="db-backup-message">
              {t('新备份校验通过后自动清理本配置的过期包，至少保留一份可用备份。')}
              {retentionMode === 'days' && t('按本机日期计算，含今天。')}
            </p>}
          </div>
          <PathInput label={t('备份目录')} path={presetDirectory} onBrowse={() => void browseFile('preset')} />
          <div className="db-form-actions db-form-wide">
            {presetId && <><button type="button" className="btn btn-sm" onClick={() => loadPreset()}>{t('新建配置')}</button>
              <button type="button" className="btn btn-sm" onClick={() => void deletePreset()}>{t('删除备份配置')}</button></>}
            <button type="button" className="btn btn-sm btn-primary" onClick={() => void savePreset()}
              disabled={encrypt || !validRetention || !presetName.trim() || !presetDirectory || !readyForBackup || (!!frequency && !dailyAt.trim()) ||
                (frequency === 'monthly' && (!Number.isInteger(+scheduleDay) || +scheduleDay < 1 || +scheduleDay > 31))}>{t('保存备份配置')}</button>
          </div>
        </fieldset>
      </section>}
      {mode === 'restore' && <form className="db-backup-form" onSubmit={previewRestore}>
        <h2>{t('校验与恢复')}</h2>
        <fieldset className="db-form-grid" disabled={!!operation}>
          <PathInput label={t('本地备份包')} path={restorePath} required onBrowse={() => void browseFile('restore')} />
          <label className="field db-form-wide"><span className="field-label">{t('备份口令（仅加密包需要）')}</span>
            <input className="input" type="password" autoComplete="off" value={unlock} disabled={!restorePath}
              onChange={e => {
                invalidatePreview();
                if (!picking) setManifest(undefined);
                setUnlock(e.target.value);
              }} />
          </label>
          <div className="db-form-wide db-form-actions">
            <button type="button" className="btn" disabled={!restorePath} onClick={verify}>{t('校验备份文件')}</button>
            {manifest?.engine === 'sqlite' && (!manifest.salt || unlock) && <button type="button" className="btn" onClick={() => void restoreSQLite()}>
              {t('恢复到新的 SQLite 文件')}
            </button>}
          </div>
          {restoreAvailable && <>
            {(engine === 'mysql' || engine === 'postgres') && <div ref={restoreScope} className="db-form-wide db-restore-scope">
              {(picking || !!archiveTables.length) &&
                <label className="db-form-check"><input type="checkbox" checked={picking}
                  onChange={e => changeRestoreTables(e.target.checked ? [] : undefined)} />
                  {t('仅恢复所选表')}
                </label>}
              {!!archiveTables.length ? picking && <>
                  <p>{t('已选 {0}/{1} 张表。预览时检查外键和同名对象，不覆盖已有表。', restoreTables.length, archiveTables.length)}</p>
                  <div className="db-backup-object-picker" role="group" aria-label={t('归档表')}>
                    {archiveTables.map(o => {
                      const checked = restoreTables.some(table => table.schema === o.schema && table.name === o.name);
                      return <label key={JSON.stringify([o.schema, o.name])} className="db-form-check">
                        <input type="checkbox" checked={checked} onChange={() => changeRestoreTables(checked
                          ? restoreTables.filter(table => table.schema !== o.schema || table.name !== o.name)
                          : [...restoreTables, o])} />
                        <span className="mono">{o.schema}.{o.name}</span>
                      </label>;
                    })}
                  </div>
                  <p>{t(engine === 'mysql' ? '支持标准 mysqldump 的 InnoDB 表。含触发器或存储程序的备份请先恢复到隔离空库。' : '支持可解析依赖的 PostgreSQL 自定义归档，目标 Schema 须已存在。')}</p>
                  {missingUnlock && <p role="status">{t('请重新输入备份口令后预览，已保留选表范围。')}</p>}
                </> : <span>{t(manifest && manifest.engine === engine ? '清单中没有可选表。旧包可先恢复到隔离空库，再导出所需表。' : '校验备份文件后可选择单表或多表恢复。')}</span>}
            </div>}
            <label className="field db-form-wide"><span className="field-label">{t(picking ? '目标数据库' : '目标空数据库')}</span>
              <input className="input mono" required value={targetDatabase} onChange={(event) => {
                setTargetDatabase(event.target.value);
                invalidatePreview();
              }} placeholder={t(picking ? '输入已有数据库名称' : '输入已创建的空数据库')} />
            </label>
            {nativeTools && !builtinRestore && <PathInput label={t('本机恢复工具')} path={restoreTool} placeholder={t('自动查找 {0}', restoreToolLabel)}
              onBrowse={() => void browseFile('restore-tool')} onClear={() => { setRestoreTool(''); invalidatePreview(); }} />}
          </>}
        </fieldset>
        {restoreAvailable ? <footer className="db-form-actions">
          <button type="submit" className="btn" disabled={!restorePath || !targetDatabase.trim() || missingSelection || !!operation}>{t('预览恢复')}</button>
          {preview?.result.ready && <button type="button" className="btn btn-primary" disabled={!!operation} onClick={() => void restore()}>{t('开始恢复')}</button>}
        </footer> : <p className="db-backup-message">{t(sqlite ? '校验后可恢复到新的 SQLite 文件。' : '校验可在本机完成。恢复时请先连接目标数据库。')}</p>}
        {preview && <div ref={restorePreview} className="db-backup-preview">
          <strong>{t('恢复目标 {0}', preview.result.database)} · {preview.result.serverVersion}</strong>
          {!!preview.result.objects?.length && <details>
            <summary>{t('将恢复的对象（{0}）', preview.result.objects.length)}</summary>
            <ul className="mono">{preview.result.objects.map((object, index) =>
              <li key={index}>{object.schema ? object.schema + '.' : ''}{object.name} · {object.kind}</li>)}</ul>
          </details>}
          {preview.result.warnings?.length > 0 && <ul>{preview.result.warnings.map((warning, index) => <li key={index}>{diagnostic(warning)}</li>)}</ul>}
        </div>}
      </form>}
      {mode !== 'history' && manifest && <BackupManifest manifest={manifest} />}
      {mode === 'history' && <>
        <div className="db-compare-actions">
          {historyJobId && <button type="button" className="btn btn-sm" onClick={() => {
            setHistoryJobId(undefined);
            setHistoryAll(true);
          }}>{t('显示全部备份作业')}</button>}
          {profile && !historyJobId && <label className="db-form-check"><input type="checkbox" checked={historyAll}
            onChange={(event) => setHistoryAll(event.target.checked)} />{t('显示所有连接的作业')}</label>}
          <button type="button" className="btn btn-sm" onClick={() => setHistoryRevision((version) => version + 1)}>{t('刷新')}</button>
        </div>
        <BackupHistory jobs={jobs.filter(job => historyJobId ? job.id === historyJobId : !profile || historyAll || job.profileId === profile.id)} onOpen={showBackup} onReveal={(path) => {
        void RevealInFolder(path).catch((failure) => setError(diagnostic(failure)));
      }} /></>}
    </div>
  </div>;
}
