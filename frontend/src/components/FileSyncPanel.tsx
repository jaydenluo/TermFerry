import { diagnostic, currentLanguage, t } from '../i18n';
import React, { useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { EventsOn } from '../../wailsjs/runtime/runtime';
import { ConnectionChallenge, useConnectionChallenge } from './ConnectionChallenge';
import * as api from '../../wailsjs/go/main/App';
import { filesync } from '../../wailsjs/go/models';
import type { service } from '../../wailsjs/go/models';
import FileSyncTaskDialog, { newTask } from './FileSyncTaskDialog';
import type { SyncTask } from './FileSyncTaskDialog';
import type { ServerWithKeys } from '../types';
import { useConfirmation } from './ConfirmationDialog';
import RsyncInstallHelp from './RsyncInstallHelp';
import RsyncInstallingDialog from './RsyncInstallingDialog';

const transportLabels: Record<string, string> = { sftp: 'SFTP 加速', rsync: 'rsync 差量传输', direct: '服务器直传' };
const resultLabels: Record<string, string> = { running: '运行中', success: '成功', failed: '部分或全部失败', cancelled: '已取消' };
const actionLabels: Record<string, string> = { copy: '新增', replace: '覆盖', delete: '删除', mkdir: '创建文件夹' };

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

export default function FileSyncPanel({ servers, active }: { servers: ServerWithKeys[]; active: boolean }) {
  const requestConfirmation = useConfirmation();
  const [tasks, setTasks] = useState<filesync.Task[]>([]);
  const [selectedId, setSelectedId] = useState('');
  const [editor, setEditor] = useState<SyncTask>();
  const [scan, setScan] = useState<ComparisonScan>();
  const [history, setHistory] = useState<{ taskId: string; result: filesync.Comparison }>();
  const [preview, setPreview] = useState<filesync.Preview>();
  const [selected, setSelected] = useState(new Set<string>());
  const [progress, setProgress] = useState<filesync.Progress>();
  const [pending, setPending] = useState('');
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [rsyncHelp, setRsyncHelp] = useState<service.RsyncDependency>();
  const [installation, setInstallation] = useState<{ dependency: service.RsyncDependency; flow: string; cancelling: boolean }>();
  const installationCancelled = useRef(false);
  const [showDeletions, setShowDeletions] = useState(false);
  const [cancelRequested, setCancelRequested] = useState(false);
  const auth = useConnectionChallenge();
  const authRun = useRef<{ id: string; flow: string }>();
  const action = useRef(false);
  const lastRun = useRef('');
  const runTask = useRef<string>();
  const listRevision = useRef(0);
  const task = tasks.find(({ id }) => id === selectedId) ?? tasks[0];
  const taskId = task?.id;
  const previous = history?.taskId === taskId ? history?.result : undefined;
  const running = progress?.state === 'running';
  const disabled = !!pending || running;
  const chosen = (preview?.changes ?? []).filter((change) => selected.has(change.path));
  const counts = { copy: 0, replace: 0, delete: 0, mkdir: 0 };
  let bytes = 0;
  for (const change of chosen) {
    counts[change.action as keyof typeof counts]++;
    bytes += change.bytes;
  }

  useEffect(() => {
    if (!active && !running) return;
    let mounted = true;
    let polling = false;
    const loadTasks = async () => {
      const revision = listRevision.current;
      const result = await api.ListFileSyncTasks();
      if (mounted && revision === listRevision.current) setTasks(result ?? []);
    };
    const reportError = (failure: unknown) => { if (mounted) setError(diagnostic(failure)); };
    const poll = async () => {
      if (polling) return;
      polling = true;
      try {
        const result = await api.FileSyncProgress();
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
      }
    };
    void loadTasks().catch(reportError);
    void poll();
    const timer = window.setInterval(poll, 500);
    return () => { mounted = false; window.clearInterval(timer); };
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
    setSelectedId(id);
    setScan(undefined);
    setPreview(undefined);
    setSelected(new Set());
    setError('');
    setNotice('');
    setShowDeletions(false);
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
    await perform(t('正在重新比较并重试…'), async () => {
      const flow = auth.begin();
      // Ignore the previous finished result while checking dependencies for this retry.
      authRun.current = { id: 'retry-' + flow, flow };
      let started = false;
      try {
        if (!await ensureRsync(task, flow)) return;
        setPending(t('正在重新比较并重试…'));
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

  function endpointLabel(endpoint: SyncTask['left']) {
    return endpointName(endpoint) + ' · ' + endpoint.path;
  }


  return (
    <section className="sync-page" hidden={!active}>
      <header className="server-page-head"><h1>{t("文件同步")}</h1></header>
      <div className="sync-layout">
        <aside className="panel sync-tasks">
          <div className="sync-task-actions">
            <button className="btn btn-ghost" disabled={disabled} onClick={() => setEditor(newTask())}>{t("新建任务")}</button>
          </div>
          {tasks.length === 0 && <p className="sync-quiet">{t("保存任务后可在这里再次打开。")}</p>}
          <div className="sync-task-list">
            {tasks.map((item) => {
              const [source, target] = item.direction === 'left' ? [item.right, item.left] : [item.left, item.right];
              const lastRun = item.lastRun ? new Date(item.lastRun) : undefined;
              const lastRunLabel = lastRun && Number.isFinite(lastRun.getTime())
                ? lastRun.toLocaleString(currentLanguage())
                : '';
              return (
                <button type="button" className="sync-task" key={item.id} aria-pressed={task?.id === item.id}
                  disabled={disabled} onClick={() => selectTask(item.id)}>
                  <span className="sync-task-heading">
                    <strong title={item.name}>{item.name}</strong>
                    {lastRunLabel && resultLabels[item.lastResult] && (
                      <span className="sync-task-result" data-result={item.lastResult}>{t(resultLabels[item.lastResult])}</span>
                    )}
                  </span>
                  <span className="sync-task-route">
                    {([source, target] as const).map((endpoint, index) => {
                      const role = index === 0 ? t("源目录") : t("目标目录");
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
                    <button className="btn btn-danger-ghost" disabled={disabled} onClick={async () => {
                      if (await requestConfirmation({
                        title: t("删除任务"), message: t("删除这个同步任务？"), actionLabel: t("删除"), danger: true,
                      })) void perform(t("删除任务"), async () => {
                        await api.DeleteFileSyncTask(task.id);
                        listRevision.current++;
                        setTasks((current) => current.filter(({ id }) => id !== task.id));
                        selectTask('');
                      });
                    }}>{t("删除任务")}</button>
                    <button className="btn btn-ghost" disabled={disabled} onClick={() => setEditor(task)}>{t("编辑任务")}</button>
                    <button className="btn btn-primary" disabled={disabled || task.left.needsLocalPath || task.right.needsLocalPath} onClick={() => void perform("正在比较目录…", async () => {
                      setPreview(undefined);
                      setSelected(new Set());
                      const flow = auth.begin();
                      setScan({});
                      const stopScan = EventsOn('filesync:scan:' + flow, (update: ScanUpdate) => {
                        setScan((current) => update.phase === 'comparing'
                          ? { ...current, matching: true }
                          : { ...current, [update.side]: update });
                      });
                      try {
                        const next = await api.PreviewFileSync(task, flow);
                        setPreview(next);
                        setSelected(new Set((next.changes ?? []).filter((change) => change.action !== 'delete').map((change) => change.path)));
                        setShowDeletions(false);
                      } finally {
                        stopScan();
                        auth.stop(flow);
                      }
                    })}>{t("比较并预览")}</button>
                  </div>
                </div>
                {(task.left.needsLocalPath || task.right.needsLocalPath) && (
                  <p className="field-hint">{t("请编辑同步任务并重新指定本机目录")}</p>
                )}
                <div className="sync-route">
                  {([task.left, task.right] as const).map((endpoint, index) => (
                    <div className="sync-route-endpoint" key={index}>
                      <span className="sync-quiet">{(index === 0) === (task.direction === 'right') ? t("源目录") : t("目标目录")}</span>
                      <span className="mono">{endpointLabel(endpoint)}</span>
                    </div>
                  ))}
                  <button type="button" className="sync-route-arrow sync-route-toggle" disabled={disabled}
                    aria-label={task.direction === 'right' ? t("向右同步，点击改为向左") : t("向左同步，点击改为向右")}
                    title={task.direction === 'right' ? t("向右同步，点击改为向左") : t("向左同步，点击改为向右")}
                    onClick={() => void perform(t("正在保存…"), async () => {
                      const saved = await api.SaveFileSyncTask(new filesync.Task({ ...task, direction: task.direction === 'right' ? 'left' : 'right' }));
                      listRevision.current++;
                      setTasks((current) => current.map((item) => item.id === saved.id ? saved : item));
                      setPreview(undefined);
                      setSelected(new Set());
                      setScan(undefined);
                      setShowDeletions(false);
                      setNotice(t("同步方向已切换，请重新比较目录。"));
                    })}>
                    {task.direction === 'right' ? '→' : '←'}
                  </button>
                </div>
                <div className="sync-quiet">
                  {task.policy === 'mirror' ? t("文件镜像") : t("增量更新")} · {t(transportLabels[task.transport] ?? transportLabels.sftp ?? '—')}
                  {(task.include || task.exclude) && t(" · 已配置过滤规则")}
                  {task.syncEmptyDirectories && t(" · 同步空文件夹")}
                </div>
              </section>
            ) : (
              <div className="sync-empty">
                <p className="sync-quiet">{t("新建同步任务后，即可比较目录并执行同步。")}</p>
              </div>
            )}
            {scan && task && (pending === "正在比较目录…" || !!preview || !!error) && (
              <section className="sync-preview" aria-labelledby="sync-scan-title">
                <h2 id="sync-scan-title">{t("目录扫描")}</h2>
                {pending === "正在比较目录…" && (
                  <p role="status" className="sync-scan-stage sync-quiet">
                    {scan.matching ? t("正在比对文件并生成变更清单…") : t("正在扫描两侧目录…")}
                  </p>
                )}
                <div className="sync-scan-grid">
                  {(['left', 'right'] as const).map((side) => {
                    const state = scan[side];
                    const failed = state?.phase === 'failed' || (!!error && state?.phase === 'scanning');
                    const status = failed ? t("扫描中断") : state?.phase === 'complete' ? t("扫描完成")
                      : state ? t("正在扫描") : error ? t("未开始扫描") : t("等待扫描");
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
                <h2>{t("同步预览")}</h2>
                <div className="sync-resolved mono">
                  <span title={preview.leftRoot}>{preview.leftRoot}</span>
                  <span>{task?.direction === 'right' ? '→' : '←'}</span>
                  <span title={preview.rightRoot}>{preview.rightRoot}</span>
                </div>
                {!preview.changes?.length ? <p className="sync-quiet">{t("没有需要同步的变更。")}</p> : (
                  <>
                    <div className="sync-preview-tools">
                      <span>{t("已选新增")}{' '}{counts.copy}{' '}{t("· 覆盖")}{' '}{counts.replace}{' '}{t("· 删除")}{' '}{counts.delete}{task?.syncEmptyDirectories && t(" · 文件夹 {0}", counts.mkdir)} · {sizeLabel(bytes)}</span>
                      <button className="btn btn-ghost btn-sm" disabled={disabled} onClick={() => setSelected(new Set())}>{t("取消全选")}</button>
                      <button className="btn btn-ghost btn-sm" disabled={disabled} onClick={() => setSelected(new Set(preview.changes.filter((change) => change.action !== 'delete').map((change) => change.path)))}>{t("选中传输项")}</button>
                      {!!preview.changes.some((change) => change.action === 'delete') && (
                        <button className="btn btn-danger-ghost btn-sm" disabled={disabled} aria-expanded={showDeletions} onClick={() => setShowDeletions(!showDeletions)}>
                          {showDeletions ? t("收起删除项") : t("查看删除项")}
                        </button>
                      )}
                    </div>
                    <div className="sync-changes">
                      {preview.changes.filter((change) => showDeletions || change.action !== 'delete').map((change) => (
                        <label key={change.path} className="sync-change">
                          <input type="checkbox" checked={selected.has(change.path)} disabled={disabled} onChange={(event) => {
                            const next = new Set(selected);
                            if (event.target.checked) next.add(change.path);
                            else next.delete(change.path);
                            setSelected(next);
                          }} />
                          <span className={change.action === 'delete' ? 'sync-delete' : ''}>{t(actionLabels[change.action] ?? '—')}</span>
                          <span className="mono sync-change-path" title={change.path}>{change.path}</span>
                          <span>{(change.action === 'copy' || change.action === 'replace') && sizeLabel(change.bytes)}</span>
                        </label>
                      ))}
                    </div>
                    <button className="btn btn-primary" disabled={disabled || !selected.size} onClick={async () => {
                      if (counts.delete && !await requestConfirmation({
                        title: t("文件同步"),
                        message: t("将从目标目录删除 ") + counts.delete + t(" 个选中的文件。继续同步？"),
                        actionLabel: t("同步所选（{0}）", selected.size), danger: true,
                      })) return;
                      void perform(t("正在启动同步…"), async () => {
                        const flow = auth.begin();
                        authRun.current = { id: preview.id, flow };
                        try {
                          if (task && chosen.some((change) => change.action === 'copy' || change.action === 'replace')
                            && !await ensureRsync(task, flow)) {
                            auth.stop(flow);
                            authRun.current = undefined;
                            return;
                          }
                          setPending(t('正在启动同步…'));
                          const started = await api.StartFileSync(preview.id, [...selected], flow);
                          runTask.current = task?.id;
                          setProgress(started);
                          setPreview(undefined);
                        } catch (failure) {
                          auth.stop(flow);
                          authRun.current = undefined;
                          throw failure;
                        }
                      });
                    }}>{t("同步所选（{0}）", selected.size)}</button>
                  </>
                )}
              </section>
            )}
            {!preview && previous?.comparedAt && pending !== "正在比较目录…" && (
              <section className="sync-preview" aria-labelledby="sync-history-title">
                <h2 id="sync-history-title">{t("上次比较结果")}</h2>
                <p className="sync-quiet">
                  {new Date(previous.comparedAt).toLocaleString(currentLanguage())} · {previous.changes?.length ?? 0}{' '}{t("项变更。要执行同步，请先重新比较。")}
                </p>
                <div className="sync-resolved mono">
                  <span title={previous.leftRoot}>{previous.leftRoot}</span>
                  <span>{previous.direction === 'right' ? '→' : '←'}</span>
                  <span title={previous.rightRoot}>{previous.rightRoot}</span>
                </div>
                {!!previous.changes?.length && (
                  <div className="sync-changes">
                    {previous.changes.map((change) => (
                      <div key={change.path} className="sync-change">
                        <span className={change.action === 'delete' ? 'sync-delete' : ''}>{t(actionLabels[change.action] ?? '—')}</span>
                        <span className="mono sync-change-path" title={change.path}>{change.path}</span>
                        <span>{(change.action === 'copy' || change.action === 'replace') && sizeLabel(change.bytes)}</span>
                      </div>
                    ))}
                  </div>
                )}
              </section>
            )}
            {progress?.id && (running || (task && runTask.current === task.id)) && (
              <section className="sync-preview">
                <h2>{running ? t("正在同步") : t("最近执行结果")}</h2>
                <div role="status" className="sync-preview-tools">
                  <span>{t(resultLabels[progress.state] ?? '—')} · {progress.completed}/{progress.total} · {sizeLabel(progress.bytes)} / {sizeLabel(progress.totalBytes)}</span>
                  {!running && progress.retryable && <button type="button" className="btn btn-primary" disabled={disabled}
                    onClick={() => void retryTransfer()}>{t('重试未完成项')}</button>}
                  {running && <button className="btn btn-ghost" disabled={cancelRequested} onClick={() => {
                    setCancelRequested(true);
                    if (authRun.current) auth.stop(authRun.current.flow);
                    void api.CancelFileSync().catch((failure: unknown) => { setError(diagnostic(failure)); setCancelRequested(false); });
                  }}>{cancelRequested ? t("正在取消…") : t("取消同步")}</button>}
                </div>
                {progress.current && <div className="sync-quiet mono">{progress.current}</div>}
                {running && <progress max={progress.totalBytes || progress.total} value={progress.totalBytes ? progress.bytes : progress.completed} />}
                {progress.errors?.some((failure) => failure.includes('Permission denied (')) && (
                  <p className="alert alert-error">{t('SSH 登录认证失败，请检查登录账号和凭据。此错误发生在远程 rsync 启动之前。')}</p>
                )}
                {!!progress.errors?.length && <ul className="sync-errors">{progress.errors.map((failure, index) => <li key={index}>{diagnostic(failure)}</li>)}</ul>}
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
        <FileSyncTaskDialog task={editor} servers={servers} onClose={() => setEditor(undefined)} onSaved={(saved) => {
          listRevision.current++;
          setTasks((current) => current.some(({ id }) => id === saved.id)
            ? current.map((item) => item.id === saved.id ? saved : item)
            : [...current, saved]);
          selectTask(saved.id);
          setNotice(t("任务已保存"));
          setEditor(undefined);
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
