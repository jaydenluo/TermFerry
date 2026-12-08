import { diagnostic, t } from '../i18n';
import Dropdown from './Dropdown';
import React, { useEffect, useRef, useState } from 'react';
import type { Key, ServerWithKeys } from '../types';

const OPERATIONS = [
  { value: 'check', label: '体检' },
  { value: 'provision', label: '开通密钥登录' },
  { value: 'rotate', label: '更换密钥' },
  { value: 'export', label: '导出 SSH 配置' },
] as const;
export type BatchAction = typeof OPERATIONS[number]['value'];

export default function BatchDialog({ servers, keys, initialSelection, onClose, onRun }: {
  servers: ServerWithKeys[];
  keys: Key[];
  initialSelection: string[];
  onClose(): void;
  onRun(kind: BatchAction, serverIds: string[], keyId: string, disablePassword: boolean): Promise<void>;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const submitting = useRef(false);
  const [kind, setKind] = useState<BatchAction>('check');
  const [checked, setChecked] = useState(initialSelection);
  const [keyId, setKeyId] = useState('');
  const [query, setQuery] = useState('');
  const [disablePassword, setDisablePassword] = useState(false);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState('');
  const needle = query.trim().toLowerCase();
  const visible = servers.filter((server) =>
    [server.alias, server.host, server.group, server.user].some((part) => part.toLowerCase().includes(needle)),
  );
  const visibleIds = new Set(visible.map((server) => server.id));
  const selectedIds = servers.filter((server) => checked.includes(server.id)).map((server) => server.id);
  const allVisible = visible.length > 0 && visible.every((server) => checked.includes(server.id));
  const needsKey = kind === 'provision' || kind === 'rotate';
  const canRun = selectedIds.length > 0 && (!needsKey || keys.some((key) => key.id === keyId));
  const actionLabel = OPERATIONS.find((operation) => operation.value === kind)?.label;

  useEffect(() => {
    const element = dialog.current;
    element?.showModal();
    return () => element?.close();
  }, []);

  async function submit(event: React.FormEvent) {
    event.preventDefault();
    if (!canRun || submitting.current) return;
    submitting.current = true;
    setPending(true);
    setError('');
    try {
      await onRun(kind, selectedIds, needsKey ? keyId : '', kind === 'provision' && disablePassword);
      onClose();
    } catch (failure) {
      setError(diagnostic(failure));
      setPending(false);
      submitting.current = false;
    }
  }

  return (
    <dialog
      ref={dialog}
      className="modal batch-dialog"
      aria-labelledby="batch-title"
      onCancel={(event) => {
        event.preventDefault();
        if (!submitting.current) onClose();
      }}
    >
      <form onSubmit={submit}>
        <header className="modal-head">
          <h2 className="modal-title" id="batch-title">{t("批量操作")}</h2>
        </header>
        <div className="modal-body batch-dialog-body">
          <div className="field">
            <label className="field-label" htmlFor="batch-operation">{t("操作")}</label>
            <Dropdown id="batch-operation" className="input" value={kind} disabled={pending} onValueChange={(value) => {
              setKind(value as BatchAction);
              setError('');
            }}>
              {OPERATIONS.map(({ value, label }) => <option key={value} value={value}>{t(label)}</option>)}
            </Dropdown>
          </div>
          {needsKey && (
            <div className="field">
              <label className="field-label" htmlFor="batch-key">{t("目标密钥")}</label>
              <Dropdown id="batch-key" className="input" value={keyId} disabled={pending} onValueChange={(value) => setKeyId(value)}>
                <option value="">{keys.length ? t("选择密钥") : t("请先到「密钥」中添加一把密钥")}</option>
                {keys.map((key) => <option key={key.id} value={key.id}>{key.name} · {key.fingerprint.replace('SHA256:', '').slice(0, 12)}</option>)}
              </Dropdown>
            </div>
          )}
          {kind === 'provision' && (
            <div className="field">
              <label className="checkbox-inline">
                <input type="checkbox" checked={disablePassword} disabled={pending} onChange={(event) => setDisablePassword(event.target.checked)} />
                {t("验证密钥登录后关闭密码登录")}
              </label>
              <span className="field-hint">{t("批量开通使用已保存的服务器密码。未保存密码的服务器可逐台开通。")}</span>
            </div>
          )}
          <div className="field">
            <label className="field-label" htmlFor="batch-search">{t("服务器")}</label>
            <input id="batch-search" className="input" type="search" placeholder={t("搜索名称、地址或分组")} value={query} disabled={pending} onChange={(event) => setQuery(event.target.value)} />
          </div>
          <div className="batch-targets">
            <div className="batch-targets-head">
              <label className="checkbox-inline">
                <input
                  type="checkbox"
                  checked={allVisible}
                  disabled={pending || visible.length === 0}
                  onChange={() => setChecked((current) => allVisible
                    ? current.filter((id) => !visibleIds.has(id))
                    : [...new Set([...current, ...visibleIds])])}
                />
                {needle ? t("全选搜索结果") : t("全选服务器")}
              </label>
              <span aria-live="polite">{t("已选")}{' '}{selectedIds.length}{' '}{t("台")}</span>
            </div>
            <div className="batch-targets-list">
              {visible.map((server) => (
                <label className="batch-target" key={server.id}>
                  <input type="checkbox" aria-label={t("选择 {0}", server.alias)} checked={checked.includes(server.id)} disabled={pending}
                    onChange={() => setChecked((current) => current.includes(server.id)
                      ? current.filter((id) => id !== server.id)
                      : [...current, server.id])}
                  />
                  <strong title={server.alias}>{server.alias}</strong>
                  <span className="mono" title={`${server.user}@${server.host}:${server.port}`}>{server.host}:{server.port}</span>
                  {server.group && <span className="tag" title={server.group}>{server.group}</span>}
                </label>
              ))}
              {visible.length === 0 && <p className="batch-no-results">{t("没有匹配的服务器")}</p>}
            </div>
          </div>
          {error && <div className="alert alert-error" role="alert">{error}</div>}
        </div>
        <footer className="modal-footer">
          <button type="button" className="btn btn-ghost" onClick={onClose} disabled={pending}>{t("取消")}</button>
          <button type="submit" className="btn btn-primary" disabled={!canRun || pending}>
            {pending ? t("正在提交…") : t("{0}（{1} 台）", t(actionLabel ?? ''), selectedIds.length)}
          </button>
        </footer>
      </form>
    </dialog>
  );
}
