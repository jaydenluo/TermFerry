import { diagnostic, t } from '../i18n';
import { useEffect, useRef, useState } from 'react';
import { CodexVersion, InstallCodex, RemoveCodex } from '../../wailsjs/go/main/App';
import { EventsOn } from '../../wailsjs/runtime/runtime';
import type { WorkspaceInfo } from '../types';

export default function CodexInstallDialog({ info, onClose }: { info: WorkspaceInfo; onClose(): void }) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [version, setVersion] = useState<string>();
  const [method, setMethod] = useState<'official' | 'npm'>('official');
  const [baseURL, setBaseURL] = useState('');
  const [apiKey, setAPIKey] = useState('');
  const [model, setModel] = useState('');
  const [changingKey, setChangingKey] = useState(false);
  const [busy, setBusy] = useState(false);
  const [stage, setStage] = useState('');
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');

  useEffect(() => {
    dialog.current?.showModal();
    let active = true;
    CodexVersion(info.workspaceId).then((installed) => {
      if (active) setVersion(installed);
    }).catch((failure) => {
      if (active) setError(diagnostic(failure));
    });
    const unsubscribe = EventsOn('codex:install:' + info.workspaceId, setStage);
    return () => { active = false; unsubscribe(); };
  }, [info.workspaceId]);

  async function save() {
    setError('');
    setNotice('');
    setStage(version ? t("正在更新 API Key…") : t("正在准备安装…"));
    setBusy(true);
    try {
      setVersion(await InstallCodex(info.workspaceId, version ? 'configure' : method, baseURL.trim(), apiKey.trim(), version ? '' : model.trim()));
      setAPIKey('');
      setChangingKey(false);
      setNotice(version ? t("API Key 已更新") : t("Codex 已安装并配置。请在新终端运行 codex。"));
    } catch (failure) {
      setError(diagnostic(failure));
      try {
        const installed = await CodexVersion(info.workspaceId);
        if (installed) {
          setVersion(installed);
          setChangingKey(true);
        }
      } catch { /* Keep the installation error visible. */ }
    } finally {
      setStage('');
      setBusy(false);
    }
  }

  async function remove() {
    if (!window.confirm(t("删除 {0}@{1} 上的 Codex？配置和会话会保留。", info.user, info.host))) return;
    setError('');
    setNotice('');
    setStage(t("正在删除 Codex…"));
    setBusy(true);
    try {
      await RemoveCodex(info.workspaceId);
      const installed = await CodexVersion(info.workspaceId);
      setVersion(installed);
      setChangingKey(false);
      setNotice(installed ? t("已移除当前安装，服务器上还有另一份 Codex。") : t("Codex 已删除"));
    } catch (failure) {
      setError(diagnostic(failure));
    } finally {
      setStage('');
      setBusy(false);
    }
  }

  return (
    <dialog ref={dialog} className="file-action-dialog codex-install-dialog" aria-label={t("安装 Codex")}
      onCancel={(event) => { event.preventDefault(); if (!busy) onClose(); }}>
      <header className="modal-head">
        <h2 className="modal-title">{t("安装 Codex")}</h2>
        <button type="button" className="btn btn-ghost btn-sm" disabled={busy} onClick={onClose}>{t("关闭")}</button>
      </header>
      <div className="modal-body codex-install-body">
        <div className="codex-install-target">
          <code>{info.user}@{info.host}</code>
          {version && <span className="tag tag-primary">{version}</span>}
        </div>
        {version === undefined && !error && <p className="hint" role="status">{t("正在检测 Codex…")}</p>}
        {!changingKey && version && (
          <div className="page-actions">
            <button type="button" className="btn btn-primary" disabled={busy} onClick={() => {
              setChangingKey(true);
              setNotice('');
              setError('');
            }}>{t("换 API Key")}</button>
            <button type="button" className="btn btn-danger-ghost" disabled={busy} onClick={() => void remove()}>{t("删除 Codex")}</button>
          </div>
        )}
        {(version === '' || changingKey) && (
          <form onSubmit={(event) => { event.preventDefault(); if (!busy) void save(); }}>
            <fieldset disabled={busy}>
              {!version && (
                <div className="codex-install-methods" role="group" aria-label={t("安装方式")}>
                  <label><input type="radio" name="codex-install-method" checked={method === 'official'}
                    onChange={() => setMethod('official')} /><span>{t("官方安装脚本")}<small>{t("适合未安装 Node.js 的服务器")}</small></span></label>
                  <label><input type="radio" name="codex-install-method" checked={method === 'npm'}
                    onChange={() => setMethod('npm')} /><span>{t("npm 安装")}<small>{t("使用服务器已有的 Node.js 和 npm")}</small></span></label>
                </div>
              )}
              <label className="field"><span className="field-label">{t("API 地址")}</span>
                <input className="input" type="url" required={!version} value={baseURL}
                  placeholder={version ? t("留空沿用现有地址") : 'https://api.example.com/v1'}
                  onChange={(event) => setBaseURL(event.target.value)} />
              </label>
              <label className="field"><span className="field-label">API Key</span>
                <input className="input" type="password" required autoComplete="off" value={apiKey}
                  onChange={(event) => setAPIKey(event.target.value)} />
              </label>
              {!version && <label className="field"><span className="field-label">{t("模型 ID（可选）")}</span>
                <input className="input" value={model} onChange={(event) => setModel(event.target.value)} />
              </label>}
              <div className="page-actions">
                {changingKey && <button type="button" className="btn btn-ghost" onClick={() => {
                  setChangingKey(false);
                  setAPIKey('');
                }}>{t("取消")}</button>}
                <button className="btn btn-primary" type="submit" disabled={!apiKey.trim()}>
                  {version ? t("保存 API Key") : t("安装并配置")}
                </button>
              </div>
            </fieldset>
          </form>
        )}
        {stage && <p className="hint" role="status">{stage}</p>}
        {notice && <p role="status">{notice}</p>}
        {error && <p className="alert alert-error" role="alert">{error}</p>}
      </div>
    </dialog>
  );
}
