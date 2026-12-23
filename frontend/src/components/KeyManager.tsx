import { diagnostic, t } from '../i18n';
import Dropdown from './Dropdown';
import React, { useEffect, useRef, useState } from 'react';
import AppAPI from '../api';
import type { Key } from '../types';
import { Field } from './ServerDialog';
import CopyButton from './CopyButton';
import RevealButton from './RevealButton';
import PrivateKeyCopyButton from './PrivateKeyCopyButton';
import { useConfirmation } from './ConfirmationDialog';

type KeyMode = 'create' | 'import';

interface Props {
  keys: Key[];
  onRefresh(): Promise<void>;
  onShowServers(): void;
}

function KeyDialog({ mode, onClose, onRefresh }: {
  mode: KeyMode;
  onClose(): void;
  onRefresh(): Promise<void>;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [name, setName] = useState('');
  const [comment, setComment] = useState('');
  const [passphrase, setPassphrase] = useState('');
  const [algorithm, setAlgorithm] = useState('ed25519');
  const [options, setOptions] = useState('');
  const [privateKeyPath, setPrivateKeyPath] = useState('');
  const [picking, setPicking] = useState(false);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState('');
  const creating = mode === 'create';

  useEffect(() => {
    const element = dialog.current;
    element?.showModal();
    return () => element?.close();
  }, []);

  async function browsePrivateKey() {
    setPicking(true);
    try {
      const path = await AppAPI.PickLocalPrivateKey();
      if (!path) return;
      setPrivateKeyPath(path);
      setError('');
    } catch (failure) {
      setError(diagnostic(failure));
    } finally {
      setPicking(false);
    }
  }

  async function submit(event: React.FormEvent) {
    event.preventDefault();
    if (pending || picking || !name.trim() || (!creating && !privateKeyPath.trim())) return;
    setPending(true);
    setError('');
    const input = { name: name.trim(), passphrase, note: '', options: options.trim() };
    try {
      if (creating) await AppAPI.CreateKey({ ...input, comment, algorithm });
      else await AppAPI.ImportKey({ ...input, privateKeyPath: privateKeyPath.trim() });
    } catch (failure) {
      setError(diagnostic(failure));
      setPending(false);
      return;
    }
    onClose();
    await onRefresh();
  }

  return (
    <dialog ref={dialog} className="modal key-dialog" aria-labelledby="key-dialog-title"
      onCancel={(event) => { event.preventDefault(); if (!pending) onClose(); }}>
      <form onSubmit={submit}>
        <header className="modal-head">
          <h2 className="modal-title" id="key-dialog-title">{creating ? t("新建密钥") : t("导入私钥")}</h2>
        </header>
        <div className="modal-body">
          <fieldset className="key-dialog-fields" disabled={pending}>
            <div className="key-dialog-grid">
              <Field label={t("名称")}>
                <input className="input" autoFocus required value={name} onChange={(e) => setName(e.target.value)}
                  placeholder={creating ? 'ops-2026' : 'id_ed25519'} />
              </Field>
              {creating && (
                <>
                  <Field label={t("算法")}>
                    <Dropdown className="input" value={algorithm} onValueChange={(value) => setAlgorithm(value)}>
                      <option value="ed25519">{t("Ed25519（推荐）")}</option>
                      <option value="rsa">RSA 4096</option>
                      <option value="ecdsa">ECDSA 521</option>
                    </Dropdown>
                  </Field>
                  <Field label={t("注释（可选）")}>
                    <input className="input" value={comment} onChange={(e) => setComment(e.target.value)} placeholder="ops@company.com" />
                  </Field>
                </>
              )}
              {!creating && (
                <div className="field key-dialog-wide">
                  <label className="field-label" htmlFor="import-private-key-path">{t("私钥路径")}</label>
                  <div className="key-import-path">
                    <input id="import-private-key-path" className="input" required value={privateKeyPath} onChange={(e) => setPrivateKeyPath(e.target.value)}
                      placeholder="~/.ssh/id_ed25519" spellCheck={false} />
                    <button type="button" className="btn btn-ghost" disabled={picking} onClick={browsePrivateKey}>{t("浏览")}</button>
                  </div>
                  <span className="field-hint">{t("应用会从此位置读取私钥。")}</span>
                </div>
              )}
              <Field label={t("私钥口令")} hint={creating ? t("留空时生成未加密私钥。") : t("私钥已加密时填写。")}>
                <input className="input" type="password" value={passphrase} onChange={(e) => setPassphrase(e.target.value)}
                  autoComplete={creating ? 'new-password' : 'off'} />
              </Field>
            </div>
            <details className="key-dialog-options">
              <summary>{t("使用限制（可选）")}</summary>
              <Field label={t("authorized_keys 前置选项")}>
                <input className="input" value={options} onChange={(e) => setOptions(e.target.value)}
                  placeholder={'from="10.0.0.0/8",no-port-forwarding'} spellCheck={false} />
              </Field>
              <p className="hint"><code>from="10.0.0.0/8"</code>{' '}{t("限制来源，")}<code>no-port-forwarding</code>{' '}{t("禁止端口转发，")}<code>no-agent-forwarding</code>{' '}{t("禁止代理转发，")}<code>no-X11-forwarding</code>{' '}{t("禁止 X11 转发，")}<code>no-pty</code>{' '}{t("会禁用交互式终端，")}<code>command="..."</code>{' '}{t("强制执行指定命令。")}</p>
            </details>
          </fieldset>
          {error && <div className="alert alert-error" role="alert">{error}</div>}
          <footer className="modal-footer">
            <button type="button" className="btn btn-ghost" disabled={pending} onClick={onClose}>{t("取消")}</button>
            <button type="submit" className="btn btn-primary" disabled={pending || picking || !name.trim() || (!creating && !privateKeyPath.trim())}>
              {creating ? (pending ? t("生成中…") : t("生成密钥")) : (pending ? t("导入中…") : t("导入密钥"))}
            </button>
          </footer>
        </div>
      </form>
    </dialog>
  );
}

export default function KeyManager({ keys, onRefresh, onShowServers }: Props) {
  const requestConfirmation = useConfirmation();
  const [mode, setMode] = useState<KeyMode>();
  const [error, setError] = useState('');
  const [usage, setUsage] = useState<Record<string, { count: number; servers: string[] }>>({});
  const [editingOptionsFor, setEditingOptionsFor] = useState('');
  const [optionsDraft, setOptionsDraft] = useState('');
  const [savingOptions, setSavingOptions] = useState(false);

  useEffect(() => {
    let active = true;
    void Promise.all(keys.map(async (key) => {
      try {
        const result = await AppAPI.GetKeyUsage(key.id);
        return [[key.id, { count: result.serverCount, servers: (result.servers ?? []).map((server) => server.alias) }]] as const;
      } catch {
        return [];
      }
    })).then((entries) => {
      if (active) setUsage(Object.fromEntries(entries.flat()));
    });
    return () => { active = false; };
  }, [keys]);

  async function saveOptions(event: React.FormEvent, key: Key) {
    event.preventDefault();
    if (savingOptions) return;
    setSavingOptions(true);
    setError('');
    try {
      await AppAPI.UpdateKeyOptions(key.id, optionsDraft.trim());
      setEditingOptionsFor('');
      await onRefresh();
    } catch (failure) {
      setError(diagnostic(failure));
    } finally {
      setSavingOptions(false);
    }
  }

  async function removeKey(key: Key) {
    const use = usage[key.id];
    if (use && use.count > 0) {
      await requestConfirmation({
        title: t("删除密钥"),
        message: t("密钥「{0}」还有 {1} 台服务器在使用。\n{2}\n\n请先解除绑定或执行换钥后再删除。", key.name, use.count, use.servers.join('、')),
      });
      return;
    }
    if (!await requestConfirmation({
      title: t("删除密钥"), message: t("确定删除密钥「{0}」？", key.name),
      actionLabel: t("删除"), danger: true,
    })) return;
    setError('');
    try {
      await AppAPI.DeleteKey(key.id);
      await onRefresh();
    } catch (failure) {
      setError(diagnostic(failure));
    }
  }

  return (
    <section className="server-page key-page" aria-labelledby="key-page-title">
      <header className="server-page-head">
        <h1 id="key-page-title">{t("密钥")}</h1>
        <div className="page-actions">
          <button type="button" className="btn btn-ghost" onClick={() => setMode('import')}>{t("导入私钥")}</button>
          <button type="button" className="btn btn-primary" onClick={() => setMode('create')}>{t("新建密钥")}</button>
        </div>
      </header>
      <div className="key-inventory">
        <div className="key-inventory-head">
          <h2>{t("密钥清单")}{' '}<span>{keys.length}{' '}{t("把")}</span></h2>
          <details className="key-list-help">
            <summary>{t("指纹与公钥")}</summary>
            <p>{t("指纹用来核对密钥。手动配置服务器时，将复制的公钥写入")}{' '}<code>authorized_keys</code>。</p>
          </details>
        </div>
        {error && <div className="alert alert-error" role="alert">{error}</div>}
        {keys.length === 0 ? (
          <div className="key-empty">
            <strong>{t("还没有密钥")}</strong>
            <p>{t("新建一把 SSH 密钥，或导入已有的私钥。")}</p>
          </div>
        ) : (
          <ul className="key-table">
            {keys.map((key) => {
              const use = usage[key.id];
              return (
                <li key={key.id} className="key-row">
                  <div className="key-row-main">
                    <div className="key-row-heading">
                      <h3>{key.name}</h3>
                      <span className="key-algorithm">{key.algorithm}</span>
                      {!key.managed && <span className="tag">{t("导入")}</span>}
                      {key.hasPassphrase && <span className="tag tag-warn">{t("有口令")}</span>}
                      {key.options && (
                        <button type="button" className="tag tag-limit" title={key.options}
                          aria-expanded={editingOptionsFor === key.id} disabled={savingOptions}
                          onClick={() => { setEditingOptionsFor(key.id); setOptionsDraft(key.options); setError(''); }}>
                          {t("使用受限")}
                        </button>
                      )}
                    </div>
                    <dl className="key-row-meta">
                      <dt>{t("指纹")}</dt>
                      <dd title={key.fingerprint}>{key.fingerprint || t("无指纹")}</dd>
                      <dt>{t("私钥")}</dt>
                      <dd title={key.privateKeyPath}>{key.privateKeyPath || '—'}</dd>
                    </dl>
                  </div>
                  <div className="key-row-actions">
                    {use && use.count > 0 ? (
                      <button type="button" className="usage-badge" onClick={onShowServers} title={use.servers.join('、')}>
                        {use.count}{' '}{t("台在用")}
                      </button>
                    ) : (
                      <span className="usage-badge unused">{use ? t("未使用") : t("使用情况未知")}</span>
                    )}
                    <div className="key-row-buttons">
                      <RevealButton path={key.privateKeyPath} label={t("定位私钥")} />
                      <CopyButton text={key.publicKey} label={t("复制公钥")} hint={t("复制公钥")} />
                      <PrivateKeyCopyButton keyId={key.id} disabled={!key.privateKeyPath} onError={setError} />
                      <button type="button" className="btn btn-danger-ghost btn-sm" onClick={() => void removeKey(key)}>{t("删除")}</button>
                    </div>
                  </div>
                  {editingOptionsFor === key.id && (
                    <form className="key-opts-edit" onSubmit={(event) => void saveOptions(event, key)}>
                      <label className="field">
                        <span className="field-label">{t("使用限制")}</span>
                        <input className="input" autoFocus value={optionsDraft} disabled={savingOptions}
                          placeholder={'from="10.0.0.0/8",no-port-forwarding'} onChange={(e) => setOptionsDraft(e.target.value)} />
                      </label>
                      <button type="button" className="btn btn-ghost btn-sm" disabled={savingOptions}
                        onClick={() => setEditingOptionsFor('')}>{t("取消")}</button>
                      <button type="submit" className="btn btn-primary btn-sm" disabled={savingOptions}>{t("保存")}</button>
                      <p className="hint">{t("修改后，在关联服务器上重新执行「开通密钥登录」，即可更新授权限制。")}</p>
                    </form>
                  )}
                </li>
              );
            })}
          </ul>
        )}
      </div>
      {mode && <KeyDialog mode={mode} onClose={() => setMode(undefined)} onRefresh={onRefresh} />}
    </section>
  );
}
