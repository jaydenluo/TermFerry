import { diagnostic, t } from '../i18n';
import React from 'react';
import PasteSettings from './PasteSettings';
import Dropdown from './Dropdown';
import AIModelSettings from './AIModelSettings';
import MCPSettings from './MCPSettings';
import TeamSettings from './TeamSettings';
import AppUpdateSettings from './AppUpdateSettings';
import ConfigurationBackupSettings from './ConfigurationBackupSettings';
import type { CommandLibrary } from '../workspace/commandLibrary';
import type { useAppUpdate } from './useAppUpdate';
import type { LanguagePreference } from '../i18n';
import type { AppInfo, ScheduleConfig } from '../types';
import type { Theme } from '../theme';

interface Props {
  active?: boolean;
  language: LanguagePreference;
  onLanguageChange(language: LanguagePreference): void;
  theme: Theme;
  onThemeChange(theme: Theme): void;
  info: AppInfo | null;
  update: ReturnType<typeof useAppUpdate>;
  schedule: ScheduleConfig;
  onScheduleChange(cfg: ScheduleConfig): Promise<void>;
  onOpenDataDir(): void;
  onOpenKeyDir(): void;
  commandLibrary: CommandLibrary;
  onCommandLibraryChange(update: (current: CommandLibrary) => CommandLibrary): void;
  onConfigurationImported(): Promise<unknown>;
}

export default function SettingsPanel(p: Props) {
  const [cron, setCron] = React.useState(p.schedule.cron);
  const [enabled, setEnabled] = React.useState(p.schedule.enabled);
  const [saving, setSaving] = React.useState(false);
  const [saved, setSaved] = React.useState(false);
  const [error, setError] = React.useState('');

  React.useEffect(() => {
    setCron(p.schedule.cron);
    setEnabled(p.schedule.enabled);
  }, [p.schedule]);

  const resetFeedback = () => {
    setSaved(false);
    setError('');
  };

  const save = async (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (saving) return;
    setSaving(true);
    resetFeedback();
    try {
      await p.onScheduleChange({ enabled, cron });
      setSaved(true);
    } catch (err) {
      setError(diagnostic(err));
    } finally {
      setSaving(false);
    }
  };

  const directories = [
    { label: t("数据目录"), openLabel: t("打开数据目录"), path: p.info?.dataDir, open: p.onOpenDataDir },
    { label: t("密钥目录"), openLabel: t("打开密钥目录"), path: p.info?.keyDir, open: p.onOpenKeyDir },
  ];

  return (
    <section className="settings-page" aria-labelledby="settings-title">
      <div className="settings-content">
        <h1 id="settings-title">{t("设置")}</h1>

        <section className="settings-card settings-appearance" aria-labelledby="appearance-title">
          <h2 id="appearance-title">{t("外观")}</h2>
          <div className="theme-options" role="radiogroup" aria-labelledby="appearance-title">
            {(['light', 'dark'] as const).map((theme) => (
              <label className="theme-option" key={theme}>
                <input
                  type="radio"
                  name="theme"
                  checked={p.theme === theme}
                  onChange={() => p.onThemeChange(theme)}
                />
                <span className="theme-preview" data-preview={theme} aria-hidden="true" />
                <span>{theme === 'light' ? t("浅色") : t("深色")}</span>
              </label>
            ))}
          </div>
          <div className="settings-language">
            <Dropdown aria-label={t('界面语言')} value={p.language} onValueChange={(value) => {
              if (value === 'system' || value === 'zh-CN' || value === 'en') p.onLanguageChange(value);
            }}>
              <option value="system">{t('跟随系统')}</option>
              <option value="zh-CN">简体中文</option>
              <option value="en">English</option>
            </Dropdown>
          </div>
        </section>

        {p.info && /^(darwin|windows)\//.test(p.info.platform) &&
          <PasteSettings finder={p.info.platform.startsWith('darwin/')} />}
        <AIModelSettings />
        <MCPSettings active={p.active} />
        <TeamSettings />

        <form className="settings-card" aria-labelledby="schedule-title" onSubmit={save}>
          <div className="settings-heading">
            <div>
              <h2 id="schedule-title">{t("定时健康检查")}</h2>
              <p>{t("定期验证所有服务器的密钥登录，并检测密码登录是否被重新开启。")}</p>
            </div>
            <label className="settings-toggle">
              <input type="checkbox" checked={enabled} disabled={saving} onChange={(event) => {
                setEnabled(event.target.checked);
                resetFeedback();
              }} />
              {t("启用定时检查")}
            </label>
          </div>
          <div className="settings-schedule-row">
            <label className="field" htmlFor="settings-cron">
              <span className="field-label">{t("Cron 表达式")}</span>
              <input
                id="settings-cron"
                className="input mono"
                value={cron}
                disabled={saving}
                spellCheck={false}
                aria-describedby="settings-cron-hint"
                onChange={(event) => {
                  setCron(event.target.value);
                  resetFeedback();
                }}
              />
            </label>
            <button className="btn btn-primary" type="submit" disabled={saving}>
              {saving ? t("保存中…") : t("保存检查设置")}
            </button>
            {saved && <span className="tone-ok" role="status">{t("已保存")}</span>}
          </div>
          <p className="settings-cron-hint" id="settings-cron-hint">
            {t("使用标准 5 段格式。")}{' '}<code>0 3 * * *</code>{' '}{t("表示每天凌晨 3 点。")}
          </p>
          {error && <p className="settings-save-error" role="alert">{error}</p>}
        </form>

        <section className="settings-card" aria-labelledby="storage-title">
          <h2 id="storage-title">{t("数据与安全")}</h2>
          <div className="settings-directories">
            {directories.map(({ label, openLabel, path, open }) => (
              <div className="settings-directory" key={label}>
                <div className="settings-directory-info">
                  <div>{label}</div>
                  <code>{path ?? '—'}</code>
                </div>
                <button className="btn btn-ghost" type="button" onClick={open} disabled={!path}>
                  {openLabel}
                </button>
              </div>
            ))}
          </div>
          <p>{t("数据目录包含 SQLite 数据库，可复制备份与迁移。程序只记录私钥的路径。")}</p>

          <details className="settings-security">
            <summary>{t("安全说明")}</summary>
            <ul className="bullet-list">
              <li>{t("私钥仅记录路径，不复制、不导出、不写入数据库。")}</li>
              <li>{t("保存的密码和 API Key 在应用数据目录中加密存储。")}</li>
              <li>{t("关闭密码登录前先验证纯密钥登录，失败时自动回滚。")}</li>
              <li>{t("密钥登录验证只使用密钥认证。")}</li>
              <li>{t("修改远程配置前自动备份，出错时自动恢复并重载服务。")}</li>
            </ul>
          </details>
        </section>

        <ConfigurationBackupSettings commandLibrary={p.commandLibrary}
          onCommandLibraryChange={p.onCommandLibraryChange} onImported={p.onConfigurationImported} />

        <AppUpdateSettings update={p.update} currentVersion={p.info?.version} />

        <section className="settings-card" aria-labelledby="about-title">
          <h2 id="about-title">{t("应用信息")}</h2>
          <dl className="settings-app-info">
            <div><dt>{t("版本")}</dt><dd>{p.info?.version ?? '—'}</dd></div>
            <div><dt>{t("平台")}</dt><dd className="mono">{p.info?.platform ?? '—'}</dd></div>
            <div>
              <dt>{t("本地凭据库")}</dt>
              <dd className={p.info ? (p.info.vaultOk ? 'tone-ok' : 'tone-warn') : undefined}>
                {p.info ? (p.info.vaultOk ? t("可用") : t("不可用")) : '—'}
              </dd>
            </div>
          </dl>
        </section>
      </div>
    </section>
  );
}
