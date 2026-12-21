import { useAnchoredPopup } from '../components/useAnchoredPopup';
import PasswordToggle from '../components/PasswordToggle';
import { diagnostic, t } from '../i18n';
import { useEffect, useId, useRef, useState } from 'react';
import { CanDownloadCodexInstaller, CancelCodexInstallation, DeleteCodexAPIKey, GetCodexInstallation, InstallCodex, ReadCodexAPIKey, RemoveCodex, RepairCodexCommand, SetCodexCopyPatch, SaveCodexAPIKey } from '../../wailsjs/go/main/App';
import { BrowserOpenURL, EventsOn } from '../../wailsjs/runtime/runtime';
import type { WorkspaceInfo } from '../types';

const defaultAddress = 'https://www.tokenfls.com';
const tokenFlsKeysURL = `${defaultAddress}/keys`;
const addressHistoryKey = 'termferry.codex-api-addresses';

function readAddressHistory(): string[] {
  try {
    const value = JSON.parse(localStorage.getItem(addressHistoryKey) ?? '[]');
    return Array.isArray(value) ? value.filter((address): address is string => typeof address === 'string' && address !== '') : [];
  } catch {
    return [];
  }
}

export default function CodexInstallDialog({ info, open, onClose, onInstallingChange }: {
  info: WorkspaceInfo;
  open: boolean;
  onClose(): void;
  onInstallingChange(installing: boolean): void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [installation, setInstallation] = useState<Awaited<ReturnType<typeof GetCodexInstallation>>>();
  const version = installation?.version;
  const source = installation?.source;
  const [methodChoice, setMethodChoice] = useState<'official' | 'npm'>();
  const [officialReachable, setOfficialReachable] = useState<boolean>();
  const method = methodChoice ?? (officialReachable === undefined ? undefined : officialReachable ? 'official' : 'npm');
  const [addresses, setAddresses] = useState(readAddressHistory);
  const [baseURL, setBaseURL] = useState(() => addresses[0] ?? defaultAddress);
  const [apiKey, setAPIKey] = useState('');
  const [showAPIKey, setShowAPIKey] = useState(false);
  const [showAddresses, setShowAddresses] = useState(false);
  const addressField = useRef<HTMLDivElement>(null);
  const addressOptions = useRef<HTMLUListElement>(null);
  useAnchoredPopup(showAddresses, addressField, addressOptions, { maxHeight: 180 });

  useEffect(() => {
    if (!showAddresses) return;
    function dismissOutside(event: PointerEvent) {
      if (event.target instanceof Node && !addressField.current?.contains(event.target) &&
          !addressOptions.current?.contains(event.target)) setShowAddresses(false);
    }
    document.addEventListener('pointerdown', dismissOutside);
    return () => document.removeEventListener('pointerdown', dismissOutside);
  }, [showAddresses]);
  const [deletingAddress, setDeletingAddress] = useState<string>();
  const keyRequest = useRef(0);
  const addressId = useId();
  const apiKeyId = useId();
  const [model, setModel] = useState('');
  const [changingKey, setChangingKey] = useState(false);
  const [confirmingRemoval, setConfirmingRemoval] = useState(false);
  const [busy, setBusy] = useState(false);
  const [installing, setInstalling] = useState(false);
  const [stopping, setStopping] = useState(false);
  const canClose = !busy || installing;
  const [stage, setStage] = useState('');
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');

  function loadKey(address: string) {
    const request = ++keyRequest.current;
    setShowAPIKey(false);
    setAPIKey('');
    void ReadCodexAPIKey(address).then((key) => {
      if (request === keyRequest.current) setAPIKey(key);
    }).catch(() => {
      if (request === keyRequest.current) setError(t("无法读取已保存的 API Key"));
    });
  }

  function selectAddress(address: string) {
    setBaseURL(address);
    setShowAddresses(false);
    loadKey(address);
  }

  function persistAddresses(next: string[]) {
    localStorage.setItem(addressHistoryKey, JSON.stringify(next));
    setAddresses(next);
  }

  async function deleteAddress(address: string) {
    setDeletingAddress(address);
    setError('');
    try {
      await DeleteCodexAPIKey(address);
      persistAddresses(readAddressHistory().filter((saved) => saved !== address));
      if (baseURL.trim().replace(/\/+$/, '') === address) selectAddress(defaultAddress);
    } catch {
      setError(t("无法删除 API 地址记录"));
    } finally {
      setDeletingAddress(undefined);
    }
  }

  useEffect(() => {
    const element = dialog.current;
    if (open && element && !element.open) element.showModal();
    else if (!open && element?.open) element.close();
  }, [open]);

  useEffect(() => {
    loadKey(readAddressHistory()[0] ?? defaultAddress);
    let active = true;
    GetCodexInstallation(info.workspaceId).then((installed) => {
      if (active) setInstallation(installed);
    }).catch((failure) => {
      if (active) setError(diagnostic(failure));
    });
    const unsubscribe = EventsOn('codex:install:' + info.workspaceId, (message: string) => setStage(t(message)));
    return () => { active = false; keyRequest.current++; unsubscribe(); };
  }, [info.workspaceId]);

  useEffect(() => {
    if (version !== '') return;
    let active = true;
    setOfficialReachable(undefined);
    void CanDownloadCodexInstaller(info.workspaceId).catch(() => false).then((reachable) => {
      if (active) setOfficialReachable(reachable);
    });
    return () => { active = false; };
  }, [version, info.workspaceId]);

  async function save() {
    const installMethod = version ? 'configure' : method;
    if (!installMethod) return;
    setError('');
    setNotice('');
    setShowAddresses(false);
    setShowAPIKey(false);
    setStage(version ? t("正在更新 API Key…") : t("正在准备安装…"));
    setBusy(true);
    setInstalling(!version);
    if (!version) onInstallingChange(true);
    try {
      const address = baseURL.trim().replace(/\/+$/, '');
      const key = apiKey.trim();
      const installedVersion = await InstallCodex(info.workspaceId, installMethod, address, key, version ? '' : model.trim());
      const detected = await GetCodexInstallation(info.workspaceId).catch(() => undefined);
      setInstallation(detected?.version ? detected : { version: installedVersion, source: source ?? 'unknown' });
      setChangingKey(false);
      setNotice(version ? t("API Key 已更新") : t("Codex 已安装并配置。请在新终端运行 codex。"));
      if (address) {
        try {
          await SaveCodexAPIKey(address, key);
          persistAddresses([address, ...readAddressHistory().filter((saved) => saved !== address)]);
        } catch {
          setError(t("无法记住 API 地址和 API Key"));
        }
      }
    } catch (failure) {
      if ((failure instanceof Error ? failure.message : String(failure)) === "已停止 Codex 安装") {
        setNotice(t("已停止 Codex 安装"));
      }
      else setError(diagnostic(failure));
      try {
        const installed = await GetCodexInstallation(info.workspaceId);
        if (installed.version) {
          setInstallation(installed);
          setChangingKey(true);
        }
      } catch { /* Keep the installation error visible. */ }
    } finally {
      setStage('');
      setInstalling(false);
      setStopping(false);
      if (!version) onInstallingChange(false);
      setBusy(false);
    }
  }

  async function stopInstallation() {
    if (stopping) return;
    setStopping(true);
    try {
      if (!await CancelCodexInstallation(info.workspaceId)) setStopping(false);
    } catch (failure) {
      setError(diagnostic(failure));
      setStopping(false);
    }
  }

  async function toggleCopyPatch() {
    if (busy) return;
    setBusy(true);
    setError('');
    setNotice('');
    const enabled = !installation?.copyPatched;
    setStage(enabled ? t("正在关闭 Codex 备用屏幕模式…") : t("正在撤销复制补丁…"));
    try {
      await SetCodexCopyPatch(info.workspaceId, enabled);
      setInstallation((current) => current && { ...current, copyPatched: enabled });
      setNotice(enabled ? t("已关闭 Codex 备用屏幕模式。请退出并重新运行 Codex，再用鼠标选中输出文字复制。")
        : t("已撤销复制补丁。请退出并重新运行 Codex。"));
    } catch (failure) {
      setError(diagnostic(failure));
    } finally {
      setStage('');
      setBusy(false);
    }
  }

  async function repairCommand() {
    if (busy) return;
    setError('');
    setNotice('');
    setStage(t("正在检查终端中的 codex 命令…"));
    setBusy(true);
    try {
      const version = await RepairCodexCommand(info.workspaceId);
      setNotice(t("已验证新终端可运行 {0}。", version));
    } catch (failure) {
      setError(diagnostic(failure));
    } finally {
      setStage('');
      setBusy(false);
    }
  }

  async function remove() {
    if (busy) return;
    setError('');
    setNotice('');
    setStage(t("正在删除 Codex…"));
    setBusy(true);
    try {
      await RemoveCodex(info.workspaceId);
      const installed = await GetCodexInstallation(info.workspaceId);
      setInstallation(installed);
      setMethodChoice(undefined);
      setChangingKey(false);
      setConfirmingRemoval(false);
      setNotice(installed.version ? t("已移除当前安装，服务器上还有另一份 Codex。") : t("Codex 已删除"));
    } catch (failure) {
      setError(diagnostic(failure));
    } finally {
      setStage('');
      setBusy(false);
    }
  }

  return (
    <dialog ref={dialog} className="file-action-dialog codex-install-dialog" aria-label={t("安装 Codex")}
      onCancel={(event) => {
        event.preventDefault();
        if (!canClose) return;
        if (confirmingRemoval) setConfirmingRemoval(false);
        else onClose();
      }}>
      <header className="modal-head">
        <h2 className="modal-title">{t("安装 Codex")}</h2>
        <button type="button" className="btn btn-ghost btn-sm" disabled={!canClose} onClick={onClose}>
          {installing ? t("后台安装") : t("关闭")}
        </button>
      </header>
      <div className="modal-body codex-install-body">
        <div className="codex-install-target">
          <code>{info.user}@{info.host}</code>
          {version && <span className="tag tag-primary">{version}</span>}
          {version && <span className="tag">
            {source === 'official' ? t("官方安装脚本") : source === 'npm' ? t("npm 安装") : t("安装来源未知")}
          </span>}
        </div>
        {version === undefined && !error && <p className="hint" role="status">{t("正在检测 Codex…")}</p>}
        {confirmingRemoval && (
          <>
            <p>{t("删除 {0}@{1} 上的 Codex？配置和会话会保留。", info.user, info.host)}</p>
            <div className="page-actions">
              <button type="button" className="btn btn-ghost" autoFocus disabled={busy}
                onClick={() => setConfirmingRemoval(false)}>{t("取消")}</button>
              <button type="button" className="btn btn-danger" disabled={busy}
                onClick={() => void remove()}>{t("确认删除")}</button>
            </div>
          </>
        )}
        {!confirmingRemoval && !changingKey && version && (
          <div className="page-actions">
            <button type="button" className="btn btn-primary" disabled={busy} onClick={() => {
              setChangingKey(true);
              setNotice('');
              setError('');
              selectAddress(readAddressHistory()[0] ?? defaultAddress);
            }}>{t("换 API Key")}</button>
            <button type="button" className="btn btn-ghost" disabled={busy}
              onClick={() => void repairCommand()}>{t("检查并修复命令")}</button>
            <button type="button" className="btn btn-ghost" disabled={busy} onClick={() => void toggleCopyPatch()}>
              {installation?.copyPatched ? t("撤销复制补丁") : t("修复复制补丁")}
            </button>
            <button type="button" className="btn btn-danger" disabled={busy} onClick={() => {
              setNotice('');
              setError('');
              setConfirmingRemoval(true);
            }}>{t("删除 Codex")}</button>
          </div>
        )}
        {(version === '' || changingKey) && (
          <form onSubmit={(event) => { event.preventDefault(); if (!busy) void save(); }}>
            <fieldset disabled={busy || !!deletingAddress}>
              {!version && (
                <div className="codex-install-methods" role="group" aria-label={t("安装方式")}>
                  <label><input type="radio" name="codex-install-method" checked={method === 'official'}
                    onChange={() => setMethodChoice('official')} /><span>{t("官方安装脚本")}<small>{t("适合能访问 OpenAI 官方安装地址的服务器")}</small></span></label>
                  <label><input type="radio" name="codex-install-method" checked={method === 'npm'}
                    onChange={() => setMethodChoice('npm')} /><span>{t("npm 安装")}<small>{t("官方脚本不可达时使用，自动补齐 Node.js 和 npm。")}</small></span></label>
                </div>
              )}
              {!version && <p className="hint" role="status">
                {officialReachable === undefined ? t("正在从服务器检测 OpenAI 官方安装地址…")
                  : officialReachable ? t("服务器可访问官方安装地址，建议使用官方脚本。")
                    : t("服务器未能下载官方安装脚本，建议使用 npm。")}
              </p>}
              <div className="field" onKeyDown={(event) => {
                if (event.key === 'Escape' && showAddresses) {
                  event.preventDefault();
                  event.stopPropagation();
                  setShowAddresses(false);
                  document.getElementById(addressId)?.focus();
                }
              }}>
                <label className="field-label" htmlFor={addressId}>{t("API 地址")}</label>
                <div className="dropdown" ref={addressField}>
                  <input id={addressId} className="input dropdown-control" type="url" required={!version} value={baseURL}
                    placeholder={version ? t("留空沿用现有地址") : defaultAddress}
                    onChange={(event) => {
                      keyRequest.current++;
                      setBaseURL(event.target.value);
                      setShowAPIKey(false);
                      setAPIKey('');
                    }} />
                  <button className="dropdown-toggle" type="button" aria-label={t("API 地址历史")} aria-expanded={showAddresses}
                    aria-controls={addressId + '-history'} onClick={() => setShowAddresses(!showAddresses)}>
                    <span className="dropdown-arrow" aria-hidden="true" />
                  </button>
                </div>
                {showAddresses && (
                  <ul ref={addressOptions} id={addressId + '-history'} className="codex-address-history anchored-popup" aria-label={t("API 地址历史")}>
                    {[defaultAddress, ...addresses.filter((address) => address !== defaultAddress)].map((address) => (
                      <li key={address}>
                        <button type="button" className="codex-address-option" aria-current={address === baseURL || undefined}
                          onClick={() => selectAddress(address)}>{address}</button>
                        {address !== defaultAddress && (
                          <button type="button" className="btn btn-danger-ghost btn-sm" aria-label={t("删除 API 地址 {0}", address)}
                            onClick={() => void deleteAddress(address)}>×</button>
                        )}
                      </li>
                    ))}
                  </ul>
                )}
              </div>
              <div className="field">
                <label className="field-label" htmlFor={apiKeyId}>API Key</label>
                <div className="pw-field">
                  <input id={apiKeyId} className="input" type={showAPIKey ? 'text' : 'password'} required
                    autoComplete="off" spellCheck={false} value={apiKey}
                    onChange={(event) => { keyRequest.current++; setAPIKey(event.target.value); }} />
                  <PasswordToggle inputId={apiKeyId} visible={showAPIKey}
                    label={t(showAPIKey ? "隐藏 API Key" : "显示 API Key")}
                    onToggle={() => setShowAPIKey(visible => !visible)} />
                </div>
              </div>
              {!version && <label className="field"><span className="field-label">{t("模型 ID（可选）")}</span>
                <input className="input" value={model} onChange={(event) => setModel(event.target.value)} />
              </label>}
              <div className="codex-key-footer">
                <a className="codex-key-link" href={tokenFlsKeysURL} onClick={(event) => {
                  event.preventDefault();
                  BrowserOpenURL(tokenFlsKeysURL);
                }}>{t("去TokenFls申请ApiKey")}</a>
                <div className="page-actions">
                  {changingKey && <button type="button" className="btn btn-ghost" onClick={() => {
                    setChangingKey(false);
                    setAPIKey('');
                  }}>{t("取消")}</button>}
                  <button className="btn btn-primary" type="submit" disabled={!apiKey.trim() || (!version && !method)}>
                    {version ? t("保存 API Key") : t("安装并配置")}
                  </button>
                </div>
              </div>
            </fieldset>
          </form>
        )}
        {stage && <p className="hint" role="status">{stage}</p>}
        {installing && <div className="page-actions">
          <button type="button" className="btn btn-danger-ghost" disabled={stopping} onClick={() => void stopInstallation()}>
            {stopping ? t("正在停止安装…") : t("停止安装")}
          </button>
        </div>}
        {notice && <p role="status">{notice}</p>}
        {error && <p className="alert alert-error" role="alert">{error}</p>}
      </div>
    </dialog>
  );
}
