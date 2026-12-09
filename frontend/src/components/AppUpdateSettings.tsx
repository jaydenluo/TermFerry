import React from 'react';
import { t } from '../i18n';
import type { useAppUpdate } from './useAppUpdate';

export default function AppUpdateSettings({ update, currentVersion }: {
  update: ReturnType<typeof useAppUpdate>;
  currentVersion: string | undefined;
}) {
  const busy = update.status === 'checking' || update.status === 'installing';
  return (
    <section className="settings-card" aria-labelledby="updates-title">
      <div className="settings-heading">
        <div>
          <h2 id="updates-title">{t('软件更新')}</h2>
          <p>{t('当前版本 {0}', currentVersion ?? '—')}</p>
        </div>
        {update.supported && (
          <label className="settings-toggle">
            <input type="checkbox" checked={update.automatic} onChange={(event) => update.changeAutomatic(event.target.checked)} />
            {t('自动检查更新')}
          </label>
        )}
      </div>
      <div className="btn-row">
        {update.supported && (
          <>
            <button type="button" className="btn btn-ghost" disabled={busy} onClick={() => void update.check(true)}>
              {update.status === 'checking' ? t('正在检查…') : t('检查更新')}
            </button>
            {update.version && (
              <button type="button" className="btn btn-primary" disabled={busy} onClick={() => void update.install()}>
                {update.status === 'installing' ? t('正在下载并校验…') : t('安装 {0} 并重启', update.version)}
              </button>
            )}
          </>
        )}
        <button type="button" className="btn btn-ghost" onClick={() => void update.openDownloads()}>{t('查看发布说明与下载')}</button>
      </div>
      {update.status === 'current' && !update.version && <p role="status">{t('当前已是最新版本。')}</p>}
      {!update.error && update.version && update.status === 'idle' && <p role="status">{t('发现新版本 {0}。', update.version)}</p>}
      {update.error && <p role="alert" className="settings-save-error">{update.error}</p>}
    </section>
  );
}
