import { diagnostic, currentLanguage, t } from '../i18n';
import React, { useEffect, useMemo, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { EventsOn } from '../../wailsjs/runtime/runtime';
import { ConnectionChallenge, useConnectionChallenge } from './ConnectionChallenge';
import * as api from '../../wailsjs/go/main/App';
import { filesync } from '../../wailsjs/go/models';
import type { service } from '../../wailsjs/go/models';
import { duration } from './OperationTime';
import ActionMenu from './ActionMenu';
import { FileIcon, FolderIcon } from './FileIcons';
import FileSyncDirection, { getSyncDirection, syncDirectionSettings } from './FileSyncDirection';
import FileSyncTaskDialog, { fileSyncTransportLabel, newTask } from './FileSyncTaskDialog';
import FileSyncUploadTree from './FileSyncUploadTree';
import type { SyncTask } from './FileSyncTaskDialog';
import type { ServerWithKeys } from '../types';
import { useConfirmation } from './ConfirmationDialog';
import RsyncInstallHelp from './RsyncInstallHelp';
import RsyncInstallingDialog from './RsyncInstallingDialog';

const transferMethods: Record<string, string> = {
  local: '本机智能复制', sftp: 'SFTP 加速', relay: 'SFTP 本机中转', server: '服务器内部复制',
  rsync: 'rsync 差量传输', direct: '服务器直传', tar: '打包传输', gzip: '压缩打包传输',
};

function syncStats(p: filesync.Progress) {
  return [
    p.method && t(transferMethods[p.method] ?? p.method),
    p.state === 'running' && !p.paused && !!p.speed && t('当前 {0}/s', sizeLabel(p.speed)),
    !!p.average && t('平均 {0}/s', sizeLabel(p.average)),
    p.state === 'running' && !p.paused && !!p.eta && t('剩余约 {0}', duration(p.eta)),
    !!p.resumed && t('已复用 {0}', sizeLabel(p.resumed)),
  ].filter(Boolean).join(' · ');
}

const resultLabels: Record<string, string> = { running: '运行中', success: '成功', failed: '部分或全部失败', cancelled: '已取消' };
const actionLabels: Record<string, string> = { copy: '新增', replace: '覆盖', delete: '删除', mkdir: '创建文件夹', conflict: '文件冲突' };

type ScanSide = 'left' | 'right';
type DirectoryScan = {
  side: ScanSide;
  phase: 'scanning' | 'complete' | 'failed';
  current: string;
  recent?: string[];
  directories: number;
  files: number;
};
type ScanUpdate = DirectoryScan | { phase: 'comparing' };
type ComparisonScan = Partial<Record<ScanSide, DirectoryScan>> & { matching?: boolean };

function sizeLabel(bytes: number) {
  if (bytes < 1024) return bytes + ' B';
  if (bytes < 1024 ** 2) return (bytes / 1024).toFixed(1) + ' KB';
  if (bytes < 1024 ** 3) return (bytes / 1024 ** 2).toFixed(1) + ' MB';
  return (bytes / 1024 ** 3).toFixed(1) + ' GB';
}

type ChangeTreeNode = {
  path: string;
  name: string;
  change?: filesync.Change;
  children: Map<string, ChangeTreeNode>;
};

function isFolderNode(node: ChangeTreeNode) {
  return node.children.size > 0 || node.change?.action === 'mkdir';
}

function changeDirection(change: filesync.Change, taskDirection: string) {
  return change.direction || (taskDirection === 'left' ? 'right' : 'left');
}

function isPreselectedChange(change: filesync.Change, task?: { policy?: string; deleteTargetOnly?: boolean }) {
  return !change.review && (change.action !== 'delete' ||
    task?.policy === 'mirror' && task.deleteTargetOnly === true);
}

type RowAction = 'left' | 'skip' | 'right';

const rowActions = [
  { value: 'left', icon: '←' },
  { value: 'skip', icon: '○' },
  { value: 'right', icon: '→' },
] as const;

function SyncRowActions({ label, labels, selected, disabled, allowed, onChange, tone }: {
  label: string;
  labels: Record<RowAction, string>;
  selected?: RowAction;
  disabled: boolean;
  allowed: Record<RowAction, boolean>;
  onChange(action: RowAction): void;
  tone?: string;
}) {
  return (
    <div className={`sync-compare-buttons${tone ? ' ' + tone : ''}`} role="group" aria-label={label}>
      {rowActions.map(({ value, icon }) => (
        <button key={value} type="button" aria-label={labels[value]} title={labels[value]}
          aria-pressed={selected === value} disabled={disabled || !allowed[value]}
          onClick={() => onChange(value)}>{icon}</button>
      ))}
    </div>
  );
}

function SyncChangeTable({ changes, directories, taskDirection, renderAction, renderFolderAction }: {
  changes: filesync.Change[];
  directories?: Record<string, filesync.DirectorySize>;
  taskDirection: string;
  renderAction?: (change: filesync.Change) => React.ReactNode;
  renderFolderAction?: (path: string, change?: filesync.Change) => React.ReactNode;
}) {
  const [expanded, setExpanded] = useState(() => new Set<string>());
  const dateFormat = useMemo(() => new Intl.DateTimeFormat(currentLanguage(), {
    dateStyle: 'short', timeStyle: 'short',
  }), [currentLanguage()]);
  const tree = useMemo(() => {
    const roots = new Map<string, ChangeTreeNode>();
    const ordered = [...changes].sort((a, b) => Number(!!b.review) - Number(!!a.review));
    for (const change of ordered) {
      let siblings = roots;
      let path = '';
      const segments = change.path.split('/');
      for (const [index, name] of segments.entries()) {
        path = index === 0 ? name : path + '/' + name;
        let node = siblings.get(name);
        if (!node) {
          node = { path, name, children: new Map() };
          siblings.set(name, node);
        }
        if (index === segments.length - 1) node.change = change;
        siblings = node.children;
      }
    }
    return roots;
  }, [changes]);

  function versionCell(change: filesync.Change, side: 'left' | 'right') {
    const version = change[side];
    const other = change[side === 'left' ? 'right' : 'left'];
    const sourceSide = changeDirection(change, taskDirection);
    const source = side === sourceSide;
    const missing = !version && (change.action === 'conflict' ||
      ((change.action === 'copy' || change.action === 'mkdir') && !source) ||
      (change.action === 'delete' && source));
    if (missing) return <td colSpan={2} className="sync-compare-missing" title={t("文件不存在")} aria-label={t("文件不存在")}>—</td>;
    const bytes = version?.bytes ?? (source && (change.action === 'copy' || change.action === 'replace') ? change.bytes : undefined);
    const modified = version ? Date.parse(version.modified) : NaN;
    const newer = Number.isFinite(modified) && !!other && modified > Date.parse(other.modified);
    return (
      <>
        <td className="sync-compare-size" title={bytes === undefined ? t("未记录") : undefined}>
          {change.action === 'mkdir' ? t("文件夹") : bytes === undefined ? '—' : sizeLabel(bytes)}
        </td>
        <td className={newer ? 'sync-compare-newer' : undefined}>
          {Number.isFinite(modified) && version
            ? <time dateTime={version.modified} title={(newer ? t("修改时间较新") + " · " : "") + new Date(modified).toLocaleString(currentLanguage())}>{dateFormat.format(modified)}</time>
            : <span className="sync-compare-missing" title={t("未记录")}>—</span>}
        </td>
      </>
    );
  }

  function directoryCells(summary: filesync.DirectorySize | undefined, side: 'left' | 'right', knownPresent: boolean) {
    const bytes = summary?.[side];
    const absent = !!summary && bytes == null;
    const title = absent ? t("文件夹不存在") : bytes == null ? t("未记录") : t("{0} 字节", bytes.toLocaleString(currentLanguage()));
    return (
      <>
        <td className="sync-compare-size sync-compare-directory-size" title={title}>{bytes == null ? '—' : sizeLabel(bytes)}</td>
        <td className="sync-compare-missing" title={absent ? title : undefined}>{absent ? '—' : summary || knownPresent ? t("文件夹") : '—'}</td>
      </>
    );
  }

  function renderNodes(nodes: Map<string, ChangeTreeNode>, depth: number): React.ReactNode {
    const siblings = Array.from(nodes.values());
    siblings.sort((a, b) => Number(isFolderNode(b)) - Number(isFolderNode(a)));
    return siblings.map((node) => {
      const { path, name, change, children } = node;
      const expandable = children.size > 0;
      const folder = isFolderNode(node);
      const summary = directories && Object.hasOwn(directories, path) ? directories[path] : undefined;
      const source = change && changeDirection(change, taskDirection);
      const open = expanded.has(path);
      const rowName = <>
        <span className="sync-compare-chevron" aria-hidden="true">{expandable && (open ? '▾' : '▸')}</span>
        <span className="sync-compare-icon">{folder ? <FolderIcon /> : <FileIcon />}</span>
        <span className="sync-compare-filename">{name}</span>
      </>;
      return (
        <React.Fragment key={path}>
          <tr>
            <th scope="row">
              <div className={folder ? "sync-compare-item sync-compare-directory" : "sync-compare-item"} style={{ paddingInlineStart: Math.min(depth, 10) * 14 }}>
                {expandable ? (
                  <button type="button" className="sync-compare-name mono" title={path} aria-expanded={open}
                    onClick={() => setExpanded((current) => {
                      const next = new Set(current);
                      if (next.has(path)) next.delete(path);
                      else next.add(path);
                      return next;
                    })}>
                    {rowName}
                  </button>
                ) : <span className="sync-compare-name mono" title={path}>{rowName}</span>}
              </div>
            </th>
            {folder ? directoryCells(summary, 'left', source === 'left') : change && versionCell(change, 'left')}
            <td className="sync-compare-actions">
              {expandable && renderFolderAction ? renderFolderAction(path, change) : change && (
                renderAction ? renderAction(change)
                  : <span title={t(actionLabels[change.action] ?? '—')} aria-label={t(actionLabels[change.action] ?? '—')}>
                      {change.action === 'conflict' ? '!' : changeDirection(change, taskDirection) === 'right' ? '←' : '→'}
                    </span>
              )}
            </td>
            {folder ? directoryCells(summary, 'right', source === 'right') : change && versionCell(change, 'right')}
          </tr>
          {expandable && open && renderNodes(children, depth + 1)}
        </React.Fragment>
      );
    });
  }

  return (
    <div className="sync-changes">
      <table className="sync-compare-table">
        <colgroup>
          <col /><col className="sync-compare-bytes" /><col className="sync-compare-date" />
          <col className="sync-compare-operation" /><col className="sync-compare-bytes" /><col className="sync-compare-date" />
        </colgroup>
        <thead><tr>
          <th scope="col">{t("名称")}</th>
          <th scope="col" className="sync-compare-size">{t("左侧大小")}</th>
          <th scope="col">{t("左侧时间")}</th>
          <th scope="col" className="sync-compare-actions">{t("操作")}</th>
          <th scope="col" className="sync-compare-size">{t("右侧大小")}</th>
          <th scope="col">{t("右侧时间")}</th>
        </tr></thead>
        <tbody>{tree.size ? renderNodes(tree, 0) : (
          <tr><td colSpan={6} className="sync-compare-missing">{t("没有符合筛选条件的变更。")}</td></tr>
        )}</tbody>
      </table>
    </div>
  );
}

export default function FileSyncPanel({ servers, active, draftTarget, onDraftOpened }: {
  servers: ServerWithKeys[];
  active: boolean;
  draftTarget?: { serverId: string; path: string };
  onDraftOpened?(): void;
}) {
  const requestConfirmation = useConfirmation();
  const [tasks, setTasks] = useState<filesync.Task[]>([]);
  const [selectedId, setSelectedId] = useState('');
  const [editor, setEditor] = useState<SyncTask>();
  const [scan, setScan] = useState<ComparisonScan>();
  const [history, setHistory] = useState<{ taskId: string; result: filesync.Comparison }>();
  const [preview, setPreview] = useState<filesync.Preview>();
  const [selected, setSelected] = useState(new Set<string>());
  const [decisions, setDecisions] = useState<Record<string, string>>({});
  const [progress, setProgress] = useState<filesync.Progress>();
  const [pending, setPending] = useState('');
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [backups, setBackups] = useState<service.FileSyncBackup[]>([]);
  const [backupError, setBackupError] = useState('');
  const backupRuns = useMemo(() => {
    const runs = new Map<string, service.FileSyncBackup[]>();
    for (const backup of backups) {
      const run = runs.get(backup.runId);
      if (run) run.push(backup);
      else runs.set(backup.runId, [backup]);
    }
    return Array.from(runs);
  }, [backups]);
  const [rsyncHelp, setRsyncHelp] = useState<service.RsyncDependency>();
  const [installation, setInstallation] = useState<{ dependency: service.RsyncDependency; flow: string; cancelling: boolean }>();
  const installationCancelled = useRef(false);
  const [showDeletions, setShowDeletions] = useState(false);
  const [previewFilter, setPreviewFilter] = useState<'changes' | 'selected' | 'review'>('changes');
  const [confirmDeletion, setConfirmDeletion] = useState(false);
  const [scanPaused, setScanPaused] = useState(false);
  const [scanStopping, setScanStopping] = useState(false);
  const [changingPause, setChangingPause] = useState(false);
  const scanStopRequested = useRef(false);
  const [cancelRequested, setCancelRequested] = useState(false);
  const auth = useConnectionChallenge();
  const authRun = useRef<{ id: string; flow: string }>();
  const action = useRef(false);
  const selectedTaskId = useRef('');
  const comparisonTaskId = useRef('');
  const previewTaskId = useRef('');
  const lastRun = useRef('');
  const runTask = useRef<string>();
  const listRevision = useRef(0);
  const task = tasks.find(({ id }) => id === selectedId) ?? tasks[0];
  const taskId = task?.id;
  const previous = history?.taskId === taskId ? history?.result : undefined;
  const running = progress?.state === 'running';
  const directUpload = !!(progress?.uploadDirectory || progress?.uploadFiles);
  const disabled = !!pending || running || confirmDeletion;
  const taskBusy = running && progress?.taskId === taskId;
  const twoWay = task?.policy === 'two-way';
  const canUploadDirectory = task && !twoWay && !task.left.needsLocalPath && !task.right.needsLocalPath &&
    (task.direction === 'right' ? !task.left.serverId && !!task.right.serverId : !task.right.serverId && !!task.left.serverId);

  useEffect(() => {
    if (!active || !draftTarget) return;
    setEditor({ ...newTask(), right: { serverId: draftTarget.serverId, path: draftTarget.path } });
    onDraftOpened?.();
  }, [active, draftTarget, onDraftOpened]);

  useEffect(() => {
    setBackups([]);
    setBackupError('');
    if (!active || !taskId) return;
    let current = true;
    void api.ListFileSyncBackups(taskId).then(
      (items) => { if (current) setBackups(items ?? []); },
      (failure) => { if (current) setBackupError(diagnostic(failure)); },
    );
    return () => { current = false; };
  }, [active, taskId, running]);
  const changes = preview?.changes ?? [];
  const unresolved = changes.filter((change) => change.review && !Object.hasOwn(decisions, change.path)).length;
  const chosen = changes.filter((change) => selected.has(change.path));
  const unselectedTransfers = changes.filter((change) => isPreselectedChange(change, task) && !selected.has(change.path));
  const visibleChanges = useMemo(() => (preview?.changes ?? []).filter((change) => {
    if (previewFilter === 'selected') return selected.has(change.path);
    if (previewFilter === 'review') return change.review && !Object.hasOwn(decisions, change.path);
    return showDeletions || change.action !== 'delete';
  }), [preview, previewFilter, showDeletions, selected, decisions]);
  const folderChanges = useMemo(() => {
    const folders = new Map<string, filesync.Change[]>();
    for (const change of preview?.changes ?? []) {
      for (let slash = change.path.indexOf('/'); slash !== -1; slash = change.path.indexOf('/', slash + 1)) {
        const folder = change.path.slice(0, slash);
        const entries = folders.get(folder);
        if (entries) entries.push(change);
        else folders.set(folder, [change]);
      }
    }
    return folders;
  }, [preview]);

  function allowedActions(change: filesync.Change): Record<RowAction, boolean> {
    const source = changeDirection(change, task?.direction ?? 'right');
    return {
      left: change.action === 'conflict' || source === 'right',
      skip: true,
      right: change.action === 'conflict' || source === 'left',
    };
  }

  function currentAction(change: filesync.Change): RowAction | undefined {
    const choice = Object.hasOwn(decisions, change.path) ? decisions[change.path] : undefined;
    if (!selected.has(change.path)) return change.review && !choice ? undefined : 'skip';
    const source = change.action === 'conflict' ? choice : changeDirection(change, task?.direction ?? 'right');
    return source === 'left' ? 'right' : 'left';
  }

  function setRowActions(entries: filesync.Change[], action: RowAction) {
    const nextSelected = new Set(selected);
    const nextDecisions = new Map(Object.entries(decisions));
    for (const change of entries) {
      const option = allowedActions(change)[action] ? action : 'skip';
      if (option === 'skip') nextSelected.delete(change.path);
      else nextSelected.add(change.path);
      if (change.review) {
        nextDecisions.set(change.path, option === 'skip' ? 'skip'
          : change.action === 'conflict' ? (option === 'left' ? 'right' : 'left') : 'overwrite');
      }
    }
    setSelected(nextSelected);
    setDecisions(Object.fromEntries(nextDecisions));
  }

  const transferBytes = chosen.reduce((total, change) => {
    if (change.action !== 'conflict') return total + change.bytes;
    const choice = Object.hasOwn(decisions, change.path) ? decisions[change.path] : undefined;
    return total + (choice === 'left' ? change.left?.bytes ?? 0 : choice === 'right' ? change.right?.bytes ?? 0 : 0);
  }, 0);
  const deletionCount = chosen.filter((change) => {
    if (change.action === 'delete') return true;
    if (change.action !== 'conflict') return false;
    const choice = Object.hasOwn(decisions, change.path) ? decisions[change.path] : undefined;
    return (choice === 'left' && !change.left) || (choice === 'right' && !change.right);
  }).length;

  useEffect(() => {
    if (!active && !running) return;
    let mounted = true;
    let polling = false;
    let timer: number | undefined;
    const loadTasks = async () => {
      const revision = listRevision.current;
      const result = await api.ListFileSyncTasks();
      if (mounted && revision === listRevision.current) {
        setTasks(result ?? []);
        if (!selectedTaskId.current) selectedTaskId.current = result?.[0]?.id ?? '';
      }
    };
    const reportError = (failure: unknown) => { if (mounted) setError(diagnostic(failure)); };
    const poll = async () => {
      if (polling) return;
      polling = true;
      let continuePolling = running;
      try {
        const result = await api.FileSyncProgress();
        continuePolling = result.state === 'running';
        if (!mounted || !result.id) return;
        if (authRun.current && authRun.current.id !== result.id) return;
        setProgress(result);
        if (result.taskId) runTask.current = result.taskId;
        if (result.state !== 'running' && lastRun.current !== result.id) {
          lastRun.current = result.id;
          if (authRun.current?.id === result.id) {
            auth.stop(authRun.current.flow);
            authRun.current = undefined;
          }
          setCancelRequested(false);
          await loadTasks();
        }
      } catch (failure) {
        reportError(failure);
      } finally {
        polling = false;
        if (mounted && continuePolling) timer = window.setTimeout(poll, 500);
      }
    };
    void loadTasks().catch(reportError);
    void poll();
    return () => { mounted = false; window.clearTimeout(timer); };
  }, [active, running]);

  useEffect(() => {
    if (!active || !taskId || preview) return;
    let mounted = true;
    void api.LastFileSyncComparison(taskId).then((result) => {
      if (mounted) setHistory({ taskId, result });
    }).catch((failure: unknown) => {
      if (mounted) setError(diagnostic(failure));
    });
    return () => { mounted = false; };
  }, [active, taskId, preview]);

  function selectTask(id: string) {
    selectedTaskId.current = id;
    previewTaskId.current = '';
    setConfirmDeletion(false);
    setSelectedId(id);
    setScan(undefined);
    setPreview(undefined);
    setSelected(new Set());
    setDecisions({});
    setError('');
    setNotice('');
    setShowDeletions(false);
    setPreviewFilter('changes');
  }

  async function perform(label: string, execute: () => Promise<void>) {
    if (action.current) return;
    action.current = true;
    setError('');
    setNotice('');
    setPending(label);
    try {
      await execute();
    } catch (failure) {
      setError(diagnostic(failure));
    } finally {
      action.current = false;
      setPending('');
    }
  }

  function showPreview(next: filesync.Preview, forTask: { id: string; policy?: string; deleteTargetOnly?: boolean } | undefined = task) {
    previewTaskId.current = forTask?.id ?? '';
    setPreview(next);
    setDecisions({});
    setSelected(new Set((next.changes ?? []).filter((change) => isPreselectedChange(change, forTask)).map((change) => change.path)));
    setShowDeletions(forTask?.policy === 'mirror' && forTask.deleteTargetOnly === true);
    setPreviewFilter('changes');
  }

  async function togglePause(comparison: boolean, paused: boolean) {
    setChangingPause(true);
    try {
      if (!await api.SetFileSyncPaused(comparison, paused)) return;
      if (comparison) setScanPaused(paused);
      else setProgress((current) => current?.state === 'running' ? { ...current, paused } : current);
    } catch (failure) {
      setError(diagnostic(failure));
    } finally {
      setChangingPause(false);
    }
  }

  async function stopComparison() {
    scanStopRequested.current = true;
    setScanStopping(true);
    try {
      if (await api.StopFileSyncComparison()) return;
    } catch (failure) {
      setError(diagnostic(failure));
    }
    scanStopRequested.current = false;
    setScanStopping(false);
  }

  async function compareDirectories(syncTask: filesync.Task) {
    comparisonTaskId.current = syncTask.id;
    setPending("正在比较目录…");
    setPreview(undefined);
    setSelected(new Set());
    setDecisions({});
    setShowDeletions(false);
    setPreviewFilter('changes');
    const flow = auth.begin();
    scanStopRequested.current = false;
    setScanPaused(false);
    setScanStopping(false);
    setScan({});
    const stopScan = EventsOn('filesync:scan:' + flow, (update: ScanUpdate) => {
      if (comparisonTaskId.current !== syncTask.id || selectedTaskId.current !== syncTask.id) return;
      setScan((current) => update.phase === 'comparing'
        ? { ...current, matching: true }
        : { ...current, [update.side]: update });
    });
    try {
      const next = await api.PreviewFileSync(syncTask, flow);
      if (selectedTaskId.current === syncTask.id) showPreview(next, syncTask);
    } catch (failure) {
      if (selectedTaskId.current !== syncTask.id) return;
      if (!scanStopRequested.current || !String(failure).includes('context canceled')) throw failure;
      if (selectedTaskId.current === syncTask.id) {
        setScan(undefined);
        setNotice(t("已停止比较"));
      }
    } finally {
      if (comparisonTaskId.current === syncTask.id) comparisonTaskId.current = '';
      if (selectedTaskId.current === syncTask.id) {
        scanStopRequested.current = false;
        setScanPaused(false);
        setScanStopping(false);
      }
      stopScan();
      auth.stop(flow);
    }
  }

  function endpointName(endpoint: SyncTask['left']) {
    return endpoint.serverId ? servers.find((server) => server.id === endpoint.serverId)?.alias ?? t("主机已移除") : t("本机");
  }

  useEffect(() => {
    if (!installation?.cancelling) return;
    const cancel = () => { void api.CancelRsyncInstallation(installation.flow).then((accepted) => {
      if (accepted) auth.stop(installation.flow);
    }).catch(() => {}); };
    cancel();
    const timer = window.setInterval(cancel, 250);
    return () => window.clearInterval(timer);
  }, [installation?.flow, installation?.cancelling]);

  async function ensureRsync(syncTask: SyncTask, flow: string): Promise<boolean> {
    if (!syncTask.left.serverId && !syncTask.right.serverId) return true;
    if (!['rsync', 'direct'].includes(syncTask.transport)) return true;
    setPending(t('正在检查 rsync…'));
    const missing = await api.CheckFileSyncRsync(new filesync.Task(syncTask), flow);
    for (const dependency of missing ?? []) {
      if (!dependency.canInstall) { setRsyncHelp(dependency); return false; }
      if (!await requestConfirmation({
        title: t('安装 rsync'),
        message: t('「{0}」（{1}）缺少 rsync 3.x。是否安装？将执行：{2}',
          dependency.serverId ? dependency.label : t('本机'), dependency.system, dependency.command),
        actionLabel: t('安装并继续'),
      })) return false;
      setPending(t('正在安装 rsync…'));
      installationCancelled.current = false;
      setInstallation({ dependency, flow, cancelling: false });
      let installed: service.RsyncDependency;
      try {
        installed = await api.InstallFileSyncRsync(dependency.serverId, flow);
      } catch (failure) {
        installed = { ...dependency, error: diagnostic(failure) };
      } finally {
        setInstallation(undefined);
      }
      if (installationCancelled.current) { setNotice(t('已取消安装 rsync')); return false; }
      if (!installed.ready) { setRsyncHelp(installed); return false; }
    }
    return true;
  }

  async function retryTransfer() {
    if (!progress?.retryable || !task) return;
    const retryLabel = t(directUpload ? '正在重试同步更新…' : '正在重新比较并重试…');
    await perform(retryLabel, async () => {
      const flow = auth.begin();
      // Ignore the previous finished result while checking dependencies for this retry.
      authRun.current = { id: 'retry-' + flow, flow };
      let started = false;
      try {
        if (!await ensureRsync(task, flow)) return;
        setPending(retryLabel);
        const next = await api.RetryFileSync(progress.id, flow);
        authRun.current = { id: next.id, flow };
        runTask.current = task.id;
        setProgress(next);
        setPreview(undefined);
        started = next.state === 'running';
      } finally {
        if (!started) { auth.stop(flow); authRun.current = undefined; }
      }
    });
  }

  function startUpload(selection: string | string[]) {
    if (!task || !canUploadDirectory || disabled) return;
    void perform(t('正在启动同步更新…'), async () => {
      const flow = auth.begin();
      let started = false;
      authRun.current = { id: 'upload-' + flow, flow };
      try {
        if (!await ensureRsync(task, flow)) return;
        setPending(t('正在启动同步更新…'));
        const next = typeof selection === 'string'
          ? await api.StartFileSyncUpload(task, selection, flow)
          : await api.StartFileSyncFiles(task, selection, flow);
        authRun.current = { id: next.id, flow };
        runTask.current = task.id;
        setProgress(next);
        setPreview(undefined);
        setScan(undefined);
        started = true;
      } finally {
        if (!started) { auth.stop(flow); authRun.current = undefined; }
      }
    });
  }

  async function restoreBackup(backup: service.FileSyncBackup) {
    if (!task || disabled) return;
    if (!await requestConfirmation({
      title: t('恢复远程文件'),
      message: t('将「{0}」恢复到这次覆盖之前的版本。', backup.path),
      actionLabel: t('恢复文件'),
    })) return;
    await perform(t('正在恢复远程文件…'), async () => {
      const flow = auth.begin();
      try {
        await api.RestoreFileSyncBackup(task, backup.id, flow);
        setPreview(undefined);
        setScan(undefined);
        setNotice(t('已恢复远程文件「{0}」。', backup.path));
      } finally {
        auth.stop(flow);
      }
    });
  }

  function startSelectedSync() {
    if (!preview || action.current || running || previewTaskId.current !== task?.id) return;
    setConfirmDeletion(false);
    void perform(t("正在启动同步…"), async () => {
      const flow = auth.begin();
      authRun.current = { id: preview.id, flow };
      try {
        if (task && chosen.some((change) => change.action === 'copy' || change.action === 'replace' || change.action === 'conflict')
          && !await ensureRsync(task, flow)) {
          auth.stop(flow);
          authRun.current = undefined;
          return;
        }
        setPending(t('正在启动同步…'));
        const started = await api.StartFileSync(preview.id, [...selected], decisions, flow);
        runTask.current = task?.id;
        setProgress(started);
        setPreview(undefined);
      } catch (failure) {
        auth.stop(flow);
        authRun.current = undefined;
        throw failure;
      }
    });
  }

  function endpointLabel(endpoint: SyncTask['left']) {
    return endpointName(endpoint) + ' · ' + endpoint.path;
  }

  const syncSelectedButton = (
    <button type="button" className="btn btn-primary" disabled={disabled || !task || !preview?.id || !chosen.length} onClick={() => {
      if (deletionCount) setConfirmDeletion(true);
      else startSelectedSync();
    }}>{t("同步所选（{0}）", chosen.length)}</button>
  );

  return (
    <section className="sync-page" hidden={!active}>
      <header className="server-page-head"><h1>{t("文件同步")}</h1></header>
      <div className="sync-layout">
        <aside className="panel sync-tasks">
          <div className="sync-task-actions">
            <button className="btn btn-ghost" disabled={confirmDeletion} onClick={() => setEditor(newTask())}>{t("新建任务")}</button>
          </div>
          {tasks.length === 0 && <p className="sync-quiet">{t("保存任务后可在这里再次打开。")}</p>}
          <div className="sync-task-list">
            {tasks.map((item) => {
              const [source, target] = item.policy !== 'two-way' && item.direction === 'left' ? [item.right, item.left] : [item.left, item.right];
              const lastRun = item.lastRun ? new Date(item.lastRun) : undefined;
              const lastRunLabel = lastRun && Number.isFinite(lastRun.getTime())
                ? lastRun.toLocaleString(currentLanguage())
                : '';
              return (
                <button type="button" className="sync-task" key={item.id} aria-pressed={task?.id === item.id}
                  disabled={confirmDeletion} onClick={() => selectTask(item.id)}>
                  <span className="sync-task-heading">
                    <strong title={item.name}>{item.name}</strong>
                    {lastRunLabel && resultLabels[item.lastResult] && (
                      <span className="sync-task-result" data-result={item.lastResult}>{t(resultLabels[item.lastResult])}</span>
                    )}
                  </span>
                  <span className="sync-task-route">
                    {([source, target] as const).map((endpoint, index) => {
                      const role = item.policy === 'two-way' ? (index === 0 ? t("左侧") : t("右侧")) : (index === 0 ? t("源目录") : t("目标目录"));
                      return (
                        <span key={index} className="sync-task-endpoint" title={role + ' · ' + endpointLabel(endpoint)}>
                          <span className="sync-task-marker" aria-label={role}>{index === 0 ? '○' : '↳'}</span>
                          <span className="sync-task-host">{endpointName(endpoint)}</span>
                          <code>{endpoint.path}</code>
                        </span>
                      );
                    })}
                  </span>
                  {lastRunLabel && <time className="sync-task-time" dateTime={item.lastRun}>{lastRunLabel}</time>}
                </button>
              );
            })}
          </div>
        </aside>
        <div className="panel sync-form">
          <div className="sync-content">
            {task ? (
              <section className="sync-overview" aria-labelledby="sync-selected-title">
                <div className="sync-overview-heading">
                  <h2 id="sync-selected-title">{task.name}</h2>
                  <div className="btn-row sync-controls">
                    <button className="btn btn-danger-ghost" disabled={taskBusy || confirmDeletion} onClick={async () => {
                      if (await requestConfirmation({
                        title: t("删除任务"), message: t("删除这个同步任务？"), actionLabel: t("删除"), danger: true,
                      })) void perform(t("删除任务"), async () => {
                        await api.DeleteFileSyncTask(task.id);
                        listRevision.current++;
                        setTasks((current) => current.filter(({ id }) => id !== task.id));
                        selectTask('');
                      });
                    }}>{t("删除任务")}</button>
                    <button className="btn btn-ghost" disabled={taskBusy || confirmDeletion} onClick={() => setEditor(task)}>{t("编辑任务")}</button>
                    <button className="btn btn-primary" disabled={disabled || task.left.needsLocalPath || task.right.needsLocalPath}
                      onClick={() => void perform("正在比较目录…", () => compareDirectories(task))}>{t("比较并预览")}</button>
                    {syncSelectedButton}
                  </div>
                </div>
                {(task.left.needsLocalPath || task.right.needsLocalPath) && (
                  <p className="field-hint">{t("请编辑同步任务并重新指定本机目录")}</p>
                )}
                <div className="sync-route">
                  {([task.left, task.right] as const).map((endpoint, index) => (
                    <div className="sync-route-endpoint" key={index}>
                      <span className="sync-quiet">{twoWay ? (index === 0 ? t("左侧") : t("右侧")) : (index === 0) === (task.direction === 'right') ? t("源目录") : t("目标目录")}</span>
                      <span className="mono">{endpointLabel(endpoint)}</span>
                    </div>
                  ))}
                  <FileSyncDirection value={getSyncDirection(task)} disabled={disabled || !!task.left.needsLocalPath || !!task.right.needsLocalPath}
                    onChange={(direction) => void perform(t("正在保存…"), async () => {
                      const saved = await api.SaveFileSyncTask(new filesync.Task({ ...task, ...syncDirectionSettings(task, direction) }));
                      try {
                        if (preview) {
                          setScan(undefined);
                          setPending(t("正在更新同步预览…"));
                          const flow = auth.begin();
                          try {
                            showPreview(await api.ReplanFileSync(saved, preview.id, flow), saved);
                          } catch (failure) {
                            selectTask(saved.id);
                            throw failure;
                          } finally {
                            auth.stop(flow);
                          }
                        } else {
                          selectTask(saved.id);
                          setNotice(t("同步方向已切换，请重新比较目录。"));
                        }
                      } finally {
                        listRevision.current++;
                        setTasks((current) => current.map((item) => item.id === saved.id ? saved : item));
                      }
                    })} />
                </div>
                <div className="sync-quiet">
                  {twoWay ? t('双向同步') : task.policy === 'mirror' ? t("文件镜像") : t("增量更新")} · {t(fileSyncTransportLabel(task))}
                  {(task.include || task.exclude) && t(" · 已配置过滤规则")}
                  {task.syncEmptyDirectories && t(" · 同步空文件夹")}
                </div>
              </section>
            ) : (
              <div className="sync-empty">
                <div className="btn-row sync-controls">{syncSelectedButton}</div>
                <p className="sync-quiet">{t("新建同步任务后，即可比较目录并执行同步。")}</p>
              </div>
            )}
            {active && task && canUploadDirectory && (
              <FileSyncUploadTree key={JSON.stringify([task.id, task.direction, task.left, task.right, task.include, task.exclude])}
                task={task} disabled={disabled} onUpload={startUpload} onUploadFiles={startUpload} />
            )}
            {pending === '正在比较目录…' && comparisonTaskId.current && comparisonTaskId.current !== task?.id && (
              <section className="sync-preview sync-background-operation" role="status">
                <span>{t('正在后台比较任务「{0}」。你可以切换任务或新建任务。',
                  tasks.find((item) => item.id === comparisonTaskId.current)?.name ?? '')}</span>
                <div className="btn-row">
                  <button type="button" className="btn btn-ghost btn-sm" disabled={changingPause || scanStopping}
                    onClick={() => void togglePause(true, !scanPaused)}>{scanPaused ? t('继续比较') : t('暂停比较')}</button>
                  <button type="button" className="btn btn-danger btn-sm" disabled={scanStopping}
                    onClick={() => void stopComparison()}>{scanStopping ? t('正在停止…') : t('停止比较')}</button>
                </div>
              </section>
            )}
            {scan && task && (pending === "正在比较目录…" || !!error) && (
              <section className="sync-preview sync-scan-panel" aria-labelledby="sync-scan-title">
                <h2 id="sync-scan-title">{t("目录扫描")}</h2>
                {pending === "正在比较目录…" && (
                  <div className="sync-preview-tools">
                    <p role="status" className="sync-scan-stage sync-quiet">
                      {scanStopping ? t("正在停止…") : scanPaused ? t("已暂停") :
                        scan.matching ? t("正在比对文件并生成变更清单…") : t("正在扫描两侧目录…")}
                    </p>
                    <button type="button" className="btn btn-ghost btn-sm" disabled={changingPause || scanStopping}
                      onClick={() => void togglePause(true, !scanPaused)}>{scanPaused ? t("继续") : t("暂停")}</button>
                    <button type="button" className="btn btn-danger btn-sm" disabled={scanStopping}
                      onClick={() => void stopComparison()}>{t("停止比较")}</button>
                  </div>
                )}
                <div className="sync-scan-grid">
                  {(['left', 'right'] as const).map((side) => {
                    const state = scan[side];
                    const failed = state?.phase === 'failed' || (!!error && state?.phase === 'scanning');
                    const status = failed ? t("扫描中断") : state?.phase === 'complete' ? t("扫描完成")
                      : state ? (scanPaused ? t("已暂停") : t("正在扫描")) : error ? t("未开始扫描") : t("等待扫描");
                    return (
                      <div className="sync-scan-side" key={side}>
                        <div className="sync-scan-header">
                          <h3>{side === 'left' ? t("左侧目录") : t("右侧目录")}</h3>
                          <span className="sync-quiet">{status}</span>
                        </div>
                        <div className="mono sync-scan-path">{endpointLabel(task[side])}</div>
                        {state && (
                          <>
                            {state.current && (
                              <div className="sync-scan-path">
                                <span className="sync-quiet">{failed ? t("中断位置") : t("当前目录")} </span>
                                <code>{state.current === '.' ? t("根目录") : state.current}</code>
                              </div>
                            )}
                            <div className="sync-quiet">{t("已扫描")}{' '}{state.directories}{' '}{t("个目录 · 发现")}{' '}{state.files}{' '}{t("个文件")}</div>
                            {!!state.recent?.length && (
                              <ul className="sync-scan-list mono" aria-label={t("最近发现的子目录")}>
                                {state.recent.map((directory) => <li key={directory}>{directory}</li>)}
                              </ul>
                            )}
                          </>
                        )}
                      </div>
                    );
                  })}
                </div>
              </section>
            )}
            {((pending && pending !== "正在比较目录…") || notice) && <div role="status" className="sync-quiet">{t(pending) || notice}</div>}
            {error && <div role="alert" className="alert alert-error">{error}</div>}
            {preview && (
              <section className="sync-preview">
                <div className="sync-compare-heading">
                  <h2>{t("同步预览")}</h2>
                  <div className="sync-resolved mono">
                    <span title={preview.leftRoot}>{preview.leftRoot}</span>
                    <span>{twoWay ? '↔' : task?.direction === 'right' ? '→' : '←'}</span>
                    <span title={preview.rightRoot}>{preview.rightRoot}</span>
                  </div>
                </div>
                {!preview.changes?.length ? <p className="sync-quiet">{t("没有需要同步的变更。")}</p> : (
                  <>
                    <div className="sync-compare-toolbar">
                      <div className="sync-compare-filters" role="group" aria-label={t("筛选变更")}>
                        <button type="button" className="btn btn-ghost btn-sm" aria-pressed={previewFilter === 'changes'}
                          onClick={() => setPreviewFilter('changes')}>{t("变更")} <span>{changes.length}</span></button>
                        <button type="button" className="btn btn-ghost btn-sm" aria-pressed={previewFilter === 'selected'}
                          onClick={() => setPreviewFilter('selected')}>{t("已选")} <span>{selected.size}</span></button>
                        <button type="button" className="btn btn-ghost btn-sm" aria-pressed={previewFilter === 'review'}
                          onClick={() => setPreviewFilter('review')}>{t("待确认")} <span>{unresolved}</span></button>
                        {!!preview.changes.some((change) => change.action === 'delete') && (
                          <button type="button" className="btn btn-danger-ghost btn-sm" disabled={disabled}
                            aria-pressed={showDeletions && previewFilter === 'changes'} onClick={() => {
                              setShowDeletions(previewFilter !== 'changes' || !showDeletions);
                              setPreviewFilter('changes');
                            }}>
                            {showDeletions && previewFilter === 'changes' ? t("收起删除项") : t("查看删除项")}
                          </button>
                        )}
                      </div>
                      <ActionMenu label={t("批量操作")}>
                        <button type="button" disabled={disabled || !unselectedTransfers.length} onClick={() => {
                          setSelected((current) => new Set([...current, ...unselectedTransfers.map((change) => change.path)]));
                        }}>{t("选中剩余传输项（{0}）", unselectedTransfers.length)}</button>
                        <button type="button" disabled={disabled || !chosen.length}
                          onClick={() => setSelected(new Set())}>{t("清空已选（{0}）", chosen.length)}</button>
                      </ActionMenu>
                    </div>
                    <SyncChangeTable key={taskId} taskDirection={task?.direction ?? 'right'} changes={visibleChanges} directories={preview.directories}
                      renderFolderAction={(path, change) => {
                        const descendants = folderChanges.get(path) ?? [];
                        const entries = change ? [change, ...descendants] : descendants;
                        const first = entries.length ? currentAction(entries[0]) : undefined;
                        return <SyncRowActions label={t("处理目录「{0}」", path)} disabled={disabled}
                          labels={{ left: t("目录内向左同步"), skip: t("跳过整个目录"), right: t("目录内向右同步") }}
                          selected={entries.every((entry) => currentAction(entry) === first) ? first : undefined}
                          allowed={{
                            left: entries.some((entry) => allowedActions(entry).left),
                            skip: true,
                            right: entries.some((entry) => allowedActions(entry).right),
                          }}
                          onChange={(action) => setRowActions(entries, action)} />;
                      }}
                      renderAction={(change) => {
                        const choice = Object.hasOwn(decisions, change.path) ? decisions[change.path] : undefined;
                        const conflict = change.action === 'conflict';
                        const pendingReview = change.review && !choice;
                        const deleting = change.action === 'delete' || (conflict &&
                          ((choice === 'left' && !change.left) || (choice === 'right' && !change.right)));
                        const labels = {
                          left: t(conflict ? (change.right ? '保留右侧' : '采用右侧删除')
                            : deleting ? '删除左侧文件' : '向左同步'),
                          skip: t("跳过此文件"),
                          right: t(conflict ? (change.left ? '保留左侧' : '采用左侧删除')
                            : deleting ? '删除右侧文件' : '向右同步'),
                        };
                        const status = pendingReview ? t("待确认") : t(actionLabels[change.action] ?? '—');
                        return <SyncRowActions label={t("处理「{0}」", change.path) + ' · ' + status}
                          labels={labels} selected={currentAction(change)} disabled={disabled}
                          allowed={allowedActions(change)} onChange={(action) => setRowActions([change], action)}
                          tone={deleting ? 'sync-compare-delete' : pendingReview ? 'sync-compare-pending' : undefined} />;
                      }} />
                    {confirmDeletion ? (
                      <div className="sync-delete-confirmation" role="alertdialog" aria-label={t("确认删除")}
                        aria-describedby="sync-delete-confirmation-message">
                        <p id="sync-delete-confirmation-message">{twoWay ? t("将按预览中的方向删除 {0} 个文件。继续同步？", deletionCount)
                          : t("将从目标目录删除 ") + deletionCount + t(" 个选中的文件。继续同步？")}</p>
                        <div className="btn-row">
                          <button type="button" className="btn btn-ghost" disabled={!!pending || running}
                            onClick={() => setConfirmDeletion(false)}>{t("取消")}</button>
                          <button type="button" className="btn btn-danger-ghost" disabled={!!pending || running}
                            onClick={startSelectedSync}>{t("确认删除并同步（{0}）", selected.size)}</button>
                        </div>
                      </div>
                    ) : null}
                  </>
                )}
                {!confirmDeletion && !!selected.size && (
                  <span className="sync-quiet sync-compare-estimate">{t("预计传输 {0}", sizeLabel(transferBytes))}</span>
                )}
              </section>
            )}
            {!preview && !(running && directUpload) && previous?.comparedAt && pending !== "正在比较目录…" && (
              <section className="sync-preview" aria-labelledby="sync-history-title">
                <h2 id="sync-history-title">{t("上次比较结果")}</h2>
                <p className="sync-quiet">
                  {new Date(previous.comparedAt).toLocaleString(currentLanguage())} · {previous.changes?.length ?? 0}{' '}{t("项变更。要执行同步，请先重新比较。")}
                </p>
                <div className="sync-resolved mono">
                  <span title={previous.leftRoot}>{previous.leftRoot}</span>
                  <span>{previous.direction === 'two-way' ? '↔' : previous.direction === 'right' ? '→' : '←'}</span>
                  <span title={previous.rightRoot}>{previous.rightRoot}</span>
                </div>
                {!!previous.changes?.length && (
                  <SyncChangeTable key={previous.comparedAt} changes={previous.changes} directories={previous.directories} taskDirection={previous.direction} />
                )}
              </section>
            )}
            {progress?.id && (running || (task && runTask.current === task.id)) && (
              <section className="sync-preview">
                <h2>{running ? t(directUpload ? "正在同步更新" : "正在同步") : t("最近执行结果")}</h2>
                {progress.uploadDirectory && (
                  <div className="sync-quiet mono">{t('同步目录 {0}', progress.uploadDirectory === '.' ? t('任务根目录') : progress.uploadDirectory)}</div>
                )}
                <div role="status" className="sync-preview-tools">
                  <span>{(progress.paused && running ? t(["rsync", "server", "direct"].includes(progress.method ?? "") ? "暂停中，已开始的文件会先完成" : "已暂停") : t(resultLabels[progress.state] ?? '—'))} · {progress.completed}/{progress.total} · {sizeLabel(progress.bytes)} / {sizeLabel(progress.totalBytes)}</span>
                  {!running && progress.retryable && <button type="button" className="btn btn-primary" disabled={disabled}
                    onClick={() => void retryTransfer()}>{t('重试未完成项')}</button>}
                  {running && <button type="button" className="btn btn-ghost" disabled={changingPause || cancelRequested}
                    onClick={() => void togglePause(false, !progress.paused)}>{progress.paused ? t("继续") : t("暂停")}</button>}
                  {running && <button type="button" className="btn btn-danger" disabled={cancelRequested} onClick={() => {
                    setCancelRequested(true);
                    if (authRun.current) auth.stop(authRun.current.flow);
                    void api.CancelFileSync().catch((failure: unknown) => { setError(diagnostic(failure)); setCancelRequested(false); });
                  }}>{cancelRequested ? t("正在停止…") : t("停止同步")}</button>}
                </div>
                {twoWay && !running && (progress.state === 'failed' || progress.state === 'cancelled') && (
                  <p className="sync-quiet">{t("请重新比较目录，确认尚未完成的变更。")}</p>
                )}
                {progress.method && <div className="sync-quiet">{syncStats(progress)}</div>}
                {progress.current && <div className="sync-quiet mono">{progress.current}</div>}
                {running && <progress max={progress.totalBytes || progress.total || 1}
                  value={progress.total === 0 ? undefined : progress.totalBytes ? progress.bytes : progress.completed} />}
                {progress.errors?.some((failure) => failure.includes('Permission denied (')) && (
                  <p className="alert alert-error">{t('SSH 登录认证失败，请检查登录账号和凭据。此错误发生在远程 rsync 启动之前。')}</p>
                )}
                {!!progress.errors?.length && <ul className="sync-errors">{progress.errors.map((failure, index) => <li key={index}>{diagnostic(failure)}</li>)}</ul>}
              </section>
            )}
            {!!(backups.length || backupError) && (
              <section className="sync-preview" aria-labelledby="sync-backups-title">
                <h2 id="sync-backups-title">{t('覆盖备份记录')}</h2>
                {backupError && <div role="alert">{backupError}</div>}
                {!!backups.length && <div className="sync-backup-list">
                  {backupRuns.map(([run, entries]) => (
                    <details key={run} className="sync-backup-run">
                      <summary>{new Date(entries[0].createdAt).toLocaleString(currentLanguage())}
                        {' · '}{t('{0} 个文件', entries.length)}</summary>
                      <ul>{entries.map((backup) => <li key={backup.id}>
                        <span className="mono">{backup.path}</span>
                        <button type="button" className="btn btn-ghost btn-sm" disabled={disabled}
                          onClick={() => void restoreBackup(backup)}>{t('恢复文件')}</button>
                      </li>)}</ul>
                    </details>
                  ))}
                </div>}
              </section>
            )}
          </div>
        </div>
      </div>
      {installation && <RsyncInstallingDialog dependency={installation.dependency} cancelling={installation.cancelling} onCancel={() => {
        installationCancelled.current = true;
        setInstallation((current) => current ? { ...current, cancelling: true } : current);
      }} />}
      {rsyncHelp && <RsyncInstallHelp dependency={rsyncHelp} onClose={() => setRsyncHelp(undefined)} />}
      {editor && (
        <FileSyncTaskDialog task={editor} servers={servers} onClose={() => setEditor(undefined)} onSaved={(saved, close) => {
          listRevision.current++;
          setTasks((current) => current.some(({ id }) => id === saved.id)
            ? current.map((item) => item.id === saved.id ? saved : item)
            : [...current, saved]);
          selectTask(saved.id);
          setNotice(t("任务已保存"));
          setEditor(close ? undefined : saved);
        }} />
      )}
      {auth.challenge && createPortal(
        <div className="modal-overlay">
          <div className="modal" role="dialog" aria-modal="true" aria-label={t("同步连接认证")}>
            <header className="modal-head"><h2 className="modal-title">{t("同步连接认证")}</h2></header>
            <div className="modal-body"><ConnectionChallenge key={auth.challenge.id} challenge={auth.challenge} answer={auth.answer} /></div>
          </div>
        </div>,
        document.querySelector('.rsync-help-dialog[open]') ?? document.body,
      )}
    </section>
  );
}
