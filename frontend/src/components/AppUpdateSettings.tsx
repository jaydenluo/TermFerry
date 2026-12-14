import React from 'react';
import { t } from '../i18n';
import { bytes } from '../workspace/WorkspaceMonitor';
import type { useAppUpdate } from './useAppUpdate';

const progressLabels = {
  downloading: '正在下载更新…',
  verifying: '正在校验更新文件…',
  staging: '正在准备安装…',
};

export default function AppUpdateSettings({ update, currentVersion }: {
  update: ReturnType<typeof useAppUpdate>;
  currentVersion: string | undefined;
}) {
  const busy = update.status === 'checking' || update.status === 'preparing' || update.status === 'restarting';
  const progress = update.progress;
  return (
    <section className="settings-card" aria-labelledby="updates-title">
      <div className="settings-heading">
        <div>
          <div className="settings-update-title">
            <h2 id="updates-title">{t('软件更新')}</h2>
            <p>{t('检查更新需要访问 GitHub Pages。安装包可从官网或 GitHub 下载。')}</p>
          </div>
          <p>{t('当前版本 {0}', currentVersion ?? '—')}</p>
        </div>
        {update.supported && (
          <label className="settings-toggle">
            <input type="checkbox" checked={update.automatic} onChange={(event) => update.changeAutomatic(event.target.checked)} />
            {t('自动更新（每天检查一次）')}
          </label>
        )}
      </div>
      <div className="btn-row">
        {update.supported && (
          <>
            <button type="button" className="btn btn-ghost" disabled={busy} onClick={() => void update.check(true)}>
              {update.status === 'checking' ? t('正在检查…') : t('检查更新')}
            </button>
            {update.ready && (
              <button type="button" className="btn btn-primary" disabled={busy} onClick={() => void update.restart()}>
                {t('重启以更新')}
              </button>
            )}
          </>
        )}
        <button type="button" className="btn btn-ghost" onClick={() => void update.openDownloads()}>{t('查看发布说明与下载')}</button>
      </div>
      {update.status === 'preparing' && (
        <div className="settings-update-progress">
          <p role="status">{t(progress ? progressLabels[progress.stage] : '正在准备更新…')}</p>
          {progress && (
            <span className="settings-update-progress-size">
              {progress.source && <>{t(progress.source === 'website' ? '官网线路' : 'GitHub 线路')} · </>}
              {Math.floor(100 * progress.bytes / progress.total)}% · {bytes(progress.bytes)} / {bytes(progress.total)}
            </span>
          )}
          <progress aria-label={t('更新下载进度')} max={progress?.total} value={progress?.bytes} />
        </div>
      )}
      {update.status === 'restarting' && <p role="status">{t('正在重启以完成更新…')}</p>}
      {update.status === 'current' && !update.version && <p role="status">{t('当前已是最新版本。')}</p>}
      {!update.error && update.version && update.status === 'idle' && (
        <p role="status">{t(update.ready ? '版本 {0} 已准备好安装。' : '发现新版本 {0}。', update.version)}</p>
      )}
      {update.error && <p role="alert" className="settings-save-error">{update.error}</p>}
    </section>
  );
}
