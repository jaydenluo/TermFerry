import { useEffect, useState } from 'react';
import { CancelWorkspaceTransfer, ClearWorkspaceTransfers, ListWorkspaceTransfers, RetryWorkspaceTransfer } from '../../wailsjs/go/main/App';
import type { main } from '../../wailsjs/go/models';
import { diagnostic, t } from '../i18n';
import { bytes } from './WorkspaceMonitor';
import './TransferQueuePanel.css';

const statusLabels: Record<string, string> = {
  queued: '等待传输', running: '传输中', cancelling: '正在取消…',
  completed: '传输完成', failed: '传输失败', cancelled: '已取消',
};

export default function TransferQueuePanel({ active = true }: { active?: boolean } = {}) {
  const [jobs, setJobs] = useState<main.WorkspaceTransfer[]>([]);
  const [error, setError] = useState('');

  useEffect(() => {
    if (!active) return;
    let disposed = false;
    let pending: number | undefined;
    const poll = async () => {
      try {
        const result = await ListWorkspaceTransfers();
        if (disposed) return;
        setJobs(result ?? []);
      } catch (failure) {
        if (!disposed) setError(diagnostic(failure));
      } finally {
        if (!disposed) pending = window.setTimeout(poll, 400);
      }
    };
    void poll();
    return () => { disposed = true; window.clearTimeout(pending); };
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
    <section className="transfer-queue" aria-label={t("传输队列")}>
      <div className="transfer-queue-toolbar">
        <strong>{t("传输队列")}</strong>
        <button type="button" className="btn btn-ghost btn-sm" onClick={() => void action(ClearWorkspaceTransfers)}
          disabled={!jobs.some(({ status }) => ['completed', 'cancelled', 'failed'].includes(status))}>{t("清除已结束")}</button>
      </div>
      {error && <p className="transfer-queue-error" role="alert">{error}</p>}
      {jobs.length === 0 && !error && <p className="transfer-queue-empty">{t("暂无文件传输任务")}</p>}
      {jobs.length > 0 && (
        <ul className="transfer-queue-list">
          {jobs.map((job) => {
            const upload = job.direction === 'upload';
            const file = upload ? job.localPath.split(/[\\/]/).at(-1) : job.remotePath.split('/').at(-1);
            const running = job.status === 'running' || job.status === 'cancelling';
            const retryable = job.status === 'failed' || job.status === 'cancelled';
            return (
              <li className="transfer-queue-item" key={job.id}>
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
