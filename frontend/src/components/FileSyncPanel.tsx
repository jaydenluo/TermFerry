import { diagnostic, currentLanguage, t } from '../i18n';
import React, { useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { EventsOn } from '../../wailsjs/runtime/runtime';
import { ConnectionChallenge, useConnectionChallenge } from './ConnectionChallenge';
import * as api from '../../wailsjs/go/main/App';
import type { filesync } from '../../wailsjs/go/models';
import FileSyncTaskDialog, { newTask } from './FileSyncTaskDialog';
import type { SyncTask } from './FileSyncTaskDialog';
import type { ServerWithKeys } from '../types';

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

  function endpointLabel(endpoint: SyncTask['left']) {
    const name = endpoint.serverId ? servers.find((server) => server.id === endpoint.serverId)?.alias ?? t("主机已移除") : t("本机");
    return name + ' · ' + endpoint.path;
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
          {tasks.map((item) => (
            <button className="sync-task" key={item.id} aria-pressed={task?.id === item.id} disabled={disabled} onClick={() => selectTask(item.id)}>
              <strong title={item.name}>{item.name}</strong>
              <span title={endpointLabel(item.left)}>{endpointLabel(item.left)}</span>
              <span title={endpointLabel(item.right)}>{item.direction === 'right' ? '→ ' : '← '}{endpointLabel(item.right)}</span>
              {item.lastRun && <span>{t(resultLabels[item.lastResult] ?? '—')} · {new Date(item.lastRun).toLocaleString(currentLanguage())}</span>}
            </button>
          ))}
        </aside>
        <div className="panel sync-form">
          <div className="sync-content">
            {task ? (
              <section className="sync-overview" aria-labelledby="sync-selected-title">
                <div className="sync-overview-heading">
                  <h2 id="sync-selected-title">{task.name}</h2>
                  <div className="btn-row sync-controls">
                    <button className="btn btn-danger-ghost" disabled={disabled} onClick={() => {
                      if (window.confirm(t("删除这个同步任务？"))) void perform(t("删除任务"), async () => {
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
                  <span className="sync-route-arrow" aria-label={task.direction === 'right' ? t("向右同步") : t("向左同步")} role="img">
                    {task.direction === 'right' ? '→' : '←'}
                  </span>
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
                    <button className="btn btn-primary" disabled={disabled || !selected.size} onClick={() => {
                      if (counts.delete && !window.confirm(t("将从目标目录删除 ") + counts.delete + t(" 个选中的文件。继续同步？"))) return;
                      void perform(t("正在启动同步…"), async () => {
                        const flow = auth.begin();
                        authRun.current = { id: preview.id, flow };
                        try {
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
                  {running && <button className="btn btn-ghost" disabled={cancelRequested} onClick={() => {
                    setCancelRequested(true);
                    if (authRun.current) auth.stop(authRun.current.flow);
                    void api.CancelFileSync().catch((failure: unknown) => { setError(diagnostic(failure)); setCancelRequested(false); });
                  }}>{cancelRequested ? t("正在取消…") : t("取消同步")}</button>}
                </div>
                {progress.current && <div className="sync-quiet mono">{progress.current}</div>}
                {running && <progress max={progress.totalBytes || progress.total} value={progress.totalBytes ? progress.bytes : progress.completed} />}
                {!!progress.errors?.length && <ul className="sync-errors">{progress.errors.map((failure, index) => <li key={index}>{diagnostic(failure)}</li>)}</ul>}
              </section>
            )}
          </div>
        </div>
      </div>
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
        document.body,
      )}
    </section>
  );
}
