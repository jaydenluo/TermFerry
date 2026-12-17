import type { service } from '../../../wailsjs/go/models';
import { diagnostic, t } from '../../i18n';
import { bytes } from '../WorkspaceMonitor';
import { databaseEngines } from './types';

const statusLabels: Record<string, string> = {
  missed: '已错过', running: '运行中', succeeded: '已完成', failed: '失败', canceled: '已取消', 'restore-verified': '已试恢复',
};

export function retentionLabel(mode: string, value: number) {
  return t(mode === 'count' ? '保留最近 {0} 份' : '保留最近 {0} 天', value);
}

export function PathInput({ label, path, placeholder = '', required, onBrowse, onClear }: {
  label: string; path: string; placeholder?: string; required?: boolean; onBrowse(): void; onClear?(): void;
}) {
  return <div className="db-backup-path db-form-wide">
    <label className="field"><span className="field-label">{label}</span>
      <input className="input mono" value={path} placeholder={placeholder} readOnly aria-required={required} title={path} />
    </label>
    <button type="button" className="btn" onClick={onBrowse}>{t('浏览')}</button>
    {path && onClear && <button type="button" className="btn btn-ghost" onClick={onClear}>{t('清空')}</button>}
  </div>;
}

export function BackupManifest({ manifest }: { manifest: service.DatabaseBackupManifest }) {
  return <section className="db-backup-manifest">
    <h3>{t('备份清单')}</h3>
    <dl>
      <dt>{t('数据库')}</dt><dd>{manifest.database} · {databaseEngines[manifest.engine] || manifest.engine} · {manifest.serverVersion}</dd>
      {manifest.note && <><dt>{t('备份备注')}</dt><dd>{manifest.note}</dd></>}
      <dt>{t('本机压缩等级')}</dt><dd>{manifest.compressionLevel ? 'gzip · ' + manifest.compressionLevel : t('不压缩')}</dd>
      <dt>{t('数据加密')}</dt><dd>{manifest.salt ? 'AES-256-GCM' : t('未加密')}</dd>
      <dt>{t('工具版本')}</dt><dd>{manifest.toolVersion}</dd>
      <dt>{t('快照')}</dt><dd>{manifest.snapshot}</dd>
      <dt>{t('备份范围')}</dt><dd>{manifest.structureOnly ? t('仅备份结构') : t('结构和数据')}{manifest.schema && ` · ${manifest.schema}`}</dd>
    </dl>
    {manifest.warnings?.length > 0 && <ul>{manifest.warnings.map((warning, index) => <li key={index}>{diagnostic(warning)}</li>)}</ul>}
    {!!manifest.objects?.length && <details><summary>{t('备份对象（{0}）', manifest.objects.length)}</summary><ul className="mono">
      {manifest.objects.map((object, index) => <li key={index}>{object.schema ? object.schema + '.' : ''}{object.name} · {object.kind}</li>)}
    </ul></details>}
    {!!manifest.files?.length && <details><summary>{t('备份文件（{0}）', manifest.files.length)}</summary><ul>
      {manifest.files.map((file) => <li key={file.name}><span className="mono">{file.name}</span> · {bytes(file.size)}<br /><code>{file.sha256}</code></li>)}
    </ul></details>}
  </section>;
}

export function BackupHistory({ jobs, onOpen, onReveal }: {
  jobs: service.DatabaseBackupJob[];
  onOpen(path: string): void;
  onReveal(path: string): void;
}) {
  return <section className="db-backup-history">
    <h2>{t('作业历史')}</h2>
    {!jobs.length ? <p className="db-message">{t('还没有备份或恢复作业。')}</p> : <div className="db-grid-wrap" tabIndex={0}>
      <table className="db-grid">
        <thead><tr>{['作业', '数据库', '状态', '本地文件', '开始时间'].map((label) => <th key={label} scope="col">{t(label)}</th>)}</tr></thead>
        <tbody>{jobs.map((job) => <tr key={job.id}>
          <td>{t(job.kind === 'backup' ? '备份' : '恢复')}
            {!job.scheduledAt && job.presetName && <div className="db-backup-schedule">{job.presetName}</div>}
            {job.scheduledAt && <div className="db-backup-schedule">
              <strong>{job.presetName}</strong>{job.scheduledAt}
              {job.sessionMode && <span>{t(job.sessionMode === 'temporary' ? '临时连接' : '复用连接')}</span>}
              {job.scheduleReason && <span>{diagnostic(job.scheduleReason)}</span>}
            </div>}
          </td>
          <td>{job.database} · {databaseEngines[job.engine] || job.engine}{job.note && <p title={job.note}>{job.note}</p>}</td>
          <td title={job.error || undefined}>{t(statusLabels[job.status] ?? job.status)}{job.error && <p className="db-history-error">{diagnostic(job.error)}</p>}</td>
          <td title={job.partialPath || job.path}>
            <div className="db-history-path">{job.partialPath || job.path}</div>
            {job.retention && <div className="db-backup-schedule">
              {retentionLabel(job.retention.mode, job.retention.value)}
              <span>{t('已清理 {0} 份，跳过 {1} 份', job.retention.removed, job.retention.skipped)}</span>
              {job.retention.error && <span className="db-history-error">{diagnostic(job.retention.error)}</span>}
            </div>}
            {job.cleanupState && <span>{job.cleanupState === 'removed'
              ? t('已于 {0} 清理', new Date(job.cleanupAt!).toLocaleString()) : t('清理未完成，等待重试')}</span>}
            {!job.cleanupState && job.status === 'succeeded' && job.path && <button type="button" className="btn btn-sm btn-ghost" onClick={() => onOpen(job.path)}>{t('校验与恢复')}</button>}
            {!job.cleanupState && (job.partialPath || job.path) && <button type="button" className="btn btn-sm btn-ghost" onClick={() => onReveal(job.partialPath || job.path)}>{t('打开所在文件夹')}</button>}
          </td>
          <td>{job.startedAt ? new Date(job.startedAt).toLocaleString() : '—'}</td>
        </tr>)}</tbody>
      </table>
    </div>}
  </section>;
}
