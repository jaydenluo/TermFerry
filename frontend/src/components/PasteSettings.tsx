import React from 'react';
import App from '../api';
import { diagnostic, t } from '../i18n';
import type { paste } from '../../wailsjs/go/models';

export default function PasteSettings({ finder }: { finder: boolean }) {
  const [prefs, setPrefs] = React.useState<paste.Preferences>();
  const [saving, setSaving] = React.useState(false);
  const [error, setError] = React.useState('');

  React.useEffect(() => {
    App.GetPastePreferences().then(setPrefs).catch(e => setError(diagnostic(e)));
  }, []);

  async function change(key: keyof paste.Preferences, value: boolean) {
    if (saving || !prefs) return;
    setSaving(true);
    setError('');
    try {
      const next = { ...prefs, [key]: value };
      await App.SetPastePreferences(next);
      setPrefs(next);
    } catch (e) {
      setError(diagnostic(e));
    } finally {
      setSaving(false);
    }
  }

  const toggle = (key: keyof paste.Preferences, label: string) => (
    <label className="settings-toggle">
      <input type="checkbox" disabled={!prefs || saving} checked={!!prefs?.[key]}
        onChange={e => change(key, e.target.checked)} />
      {label}
    </label>
  );

  return (
    <section className="settings-card" aria-labelledby="paste-title">
      <div className="settings-heading">
        <h2 id="paste-title">{t('系统集成')}</h2>
        {toggle('enabled', t('使用 TermFerry 粘贴'))}
      </div>
      <p>{finder
        ? t('复制文件后，右键点击 Finder 中的目标文件夹，在「快速操作」或「服务」中选择「使用 TermFerry 粘贴」。')
        : t('复制文件后，右键点击目标文件夹或目录空白处。Windows 11 中可在「显示更多选项」找到粘贴命令。')}</p>
      {prefs?.enabled && <>
        <div className="settings-schedule-row">
          {toggle('autoClose', t('复制成功后自动关闭窗口'))}
          {toggle('verify', t('复制后校验文件内容（会增加读取时间）'))}
        </div>
        <p>{t('连续粘贴会自动排队。仅复制文件，不会删除源文件。')}</p>
      </>}
      {error && <p className="settings-save-error" role="alert">{error}</p>}
    </section>
  );
}
