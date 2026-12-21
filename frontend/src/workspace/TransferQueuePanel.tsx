import { useEffect, useRef, useState } from 'react';
import { CancelWorkspaceTransfer, ClearWorkspaceTransfers, ListWorkspaceTransfers, RetryWorkspaceTransfer } from '../../wailsjs/go/main/App';
import type { workspace } from '../../wailsjs/go/models';
import { diagnostic, t } from '../i18n';
import { bytes } from './WorkspaceMonitor';
import { EventsOn } from '../../wailsjs/runtime/runtime';
import './TransferQueuePanel.css';

const statusLabels: Record<string, string> = {
  queued: '等待传输', running: '传输中', cancelling: '正在取消…',
  completed: '传输完成', failed: '传输失败', cancelled: '已取消',
};

export default function TransferQueuePanel({ active = true, jobId, target }: {
  active?: boolean;
  jobId?: string;
  target?: { id: string };
} = {}) {
  const [jobs, setJobs] = useState<workspace.WorkspaceTransfer[]>([]);
  const [error, setError] = useState('');
  const [loaded, setLoaded] = useState(false);
  const targetRow = useRef<HTMLLIElement>(null);
  const shown = jobId ? jobs.filter(job => job.id === jobId) : jobs;
  const hasTarget = jobs.some(job => job.id === target?.id);
  useEffect(() => {
    if (active && hasTarget && target) {
      targetRow.current?.focus({ preventScroll: true });
      targetRow.current?.scrollIntoView({ block: 'nearest' });
    }
  }, [active, target, hasTarget]);

  useEffect(() => {
    if (!active) return;
    let disposed = false;
    let revision = 0;
    let eventRevision = 0;
    const updates = new Map<string, { revision: number; job: workspace.WorkspaceTransfer }>();
    const refresh = async () => {
      const current = ++revision;
      const beforeEvents = eventRevision;
      try {
        const result = await ListWorkspaceTransfers();
        if (disposed || current !== revision) return;
        const snapshot = new Map((result ?? []).map((job) => [job.id, job]));
        for (const [id, update] of updates) {
          if (update.revision > beforeEvents) snapshot.set(id, update.job);
        }
        setJobs([...snapshot.values()]);
        setLoaded(true);
      } catch (failure) {
        if (!disposed) setError(diagnostic(failure));
      }
    };
    const stop = EventsOn('workspace:transfer', (job: workspace.WorkspaceTransfer) => {
      if (disposed) return;
      updates.set(job.id, { revision: ++eventRevision, job });
      setJobs((current) => current.some(({ id }) => id === job.id)
        ? current.map((item) => item.id === job.id ? job : item) : [job, ...current]);
      if (['completed', 'failed', 'cancelled'].includes(job.status)) void refresh();
    });
    void refresh();
    window.addEventListener('focus', refresh);
    window.addEventListener('online', refresh);
    return () => {
      disposed = true;
      stop();
      window.removeEventListener('focus', refresh);
      window.removeEventListener('online', refresh);
    };
  }, [active]);

  async function action(update: () => Promise<void>) {
    setError('');
    try {
      await update();
      setJobs((await ListWorkspaceTransfers()) ?? []);
    } catch (failure) {
      setError(diagnostic(failure));
    }
  }

  return (
    <section className="transfer-queue" aria-label={t("文件传输队列")}>
      <div className="transfer-queue-toolbar">
        <strong>{t("文件传输队列")}</strong>
        {!jobId && <button type="button" className="btn btn-ghost btn-sm" onClick={() => void action(ClearWorkspaceTransfers)}
          disabled={!jobs.some(({ status }) => ['completed', 'cancelled', 'failed'].includes(status))}>{t("清除已结束")}</button>}
      </div>
      {error && <p className="transfer-queue-error" role="alert">{error}</p>}
      {shown.length === 0 && !error && <p className="transfer-queue-empty">{t(loaded ? "暂无文件传输任务" : "加载中…")}</p>}
      {shown.length > 0 && (
        <ul className="transfer-queue-list">
          {shown.map((job) => {
            const upload = job.direction === 'upload';
            const file = upload ? job.localPath.split(/[\\/]/).at(-1) : job.remotePath.split('/').at(-1);
            const running = job.status === 'running' || job.status === 'cancelling';
            const retryable = job.status === 'failed' || job.status === 'cancelled';
            return (
              <li className="transfer-queue-item" key={job.id} ref={job.id === target?.id ? targetRow : undefined}
                tabIndex={job.id === target?.id ? -1 : undefined}>
                <div className="transfer-queue-item-top">
                  <strong title={file}>{file}</strong>
                  {job.status === 'running' || job.status === 'queued'
                    ? <button type="button" className="btn btn-ghost btn-sm" onClick={() => void action(() => CancelWorkspaceTransfer(job.id))}>{t("取消")}</button>
                    : retryable && <button type="button" className="btn btn-ghost btn-sm" disabled={!job.retryable}
                      title={job.retryable ? undefined : t("请连接原服务器后重试传输")}
                      onClick={() => void action(() => RetryWorkspaceTransfer(job.id))}>{t("重试")}</button>}
                </div>
                <div className="transfer-queue-meta" data-status={job.status}>
                  <span title={job.server}>{job.server} · {upload ? t("上传") : t("下载")} · {t(statusLabels[job.status] ?? job.status)}</span>
                  {job.rate > 0 && <span>{bytes(job.rate)}/s</span>}
                </div>
                <div className="transfer-queue-path" title={job.remotePath}>{job.remotePath}</div>
                {running && <progress aria-label={t("传输进度")} max={job.total || undefined} value={job.total ? job.bytes : undefined} />}
                {(job.total > 0 || job.bytes > 0) && <div className="transfer-queue-size">{bytes(job.bytes)} / {bytes(job.total)}</div>}
                {job.error && <p className="transfer-queue-error">{diagnostic(job.error)}</p>}
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}
