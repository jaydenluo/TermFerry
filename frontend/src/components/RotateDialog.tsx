import { diagnostic, t } from '../i18n';
import Dropdown from './Dropdown';
import React, { useState } from 'react';
import type { Key, ServerWithKeys } from '../types';
import { Field, Modal } from './ServerDialog';

interface Props {
  servers: ServerWithKeys[];
  selectedIds: string[];
  keys: Key[];
  onClose(): void;
  onSubmit(ids: string[], keyId: string, passwords: Record<string, string>): Promise<void>;
}

export default function RotateDialog(p: Props) {
  const [keyId, setKeyId] = useState(p.keys[0]?.id || '');
  const [ids, setIds] = useState<string[]>(p.selectedIds);
  const [passwords, setPasswords] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');

  const toggle = (id: string) => {
    setIds((prev) => (prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]));
  };

  const submit = async () => {
    setError('');
    if (!keyId) {
      setError(t("请选择新密钥"));
      return;
    }
    if (ids.length === 0) {
      setError(t("请至少选择一台服务器"));
      return;
    }
    setBusy(true);
    try {
      await p.onSubmit(ids, keyId, passwords);
    } catch (e) {
      setError(diagnostic(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal title={t("换钥 / 轮换")} onClose={p.onClose} width={620}>
      {error && <div className="alert alert-error">{error}</div>}

      <div className="hint hint-block">
        {t("遵循「先加后减」：先写入新公钥 → 用新私钥验证登录成功 → 才移除旧公钥。\n        新密钥验证失败时旧公钥会原样保留，机器始终可用。")}
      </div>

      <Field label={t("新密钥")}>
        <Dropdown className="input" value={keyId} onValueChange={(value) => setKeyId(value)}>
          <option value="">{t("选择新密钥…")}</option>
          {p.keys.map((k) => (
            <option key={k.id} value={k.id}>
              {k.name} · {k.fingerprint.replace('SHA256:', '').slice(0, 16)}
            </option>
          ))}
        </Dropdown>
      </Field>

      <div className="section">
        <div className="section-title">
          {t("目标服务器")}
          <span className="section-hint">{t("已选")}{' '}{ids.length}{' '}{t("台")}</span>
        </div>
        <div className="picker">
          {p.servers.map((s) => {
            const checked = ids.includes(s.id);
            return (
              <div key={s.id} className={`picker-row ${checked ? 'on' : ''}`} onClick={() => toggle(s.id)}>
                <input type="checkbox" checked={checked} readOnly />
                <span className="picker-alias">{s.alias}</span>
                <span className="picker-sub">
                  {s.user}@{s.host}
                </span>
                <span className="picker-fp">{s.primaryFingerprint || '--------'}</span>
                <input
                  className="picker-pass"
                  type="password"
                  placeholder={t("密码（可选）")}
                  value={passwords[s.id] ?? ''}
                  onClick={(e) => e.stopPropagation()}
                  onChange={(e) => setPasswords((prev) => ({ ...prev, [s.id]: e.target.value }))}
                />
              </div>
            );
          })}
        </div>
      </div>

      <div className="modal-footer">
        <button className="btn btn-ghost" onClick={p.onClose}>
          {t("取消")}
        </button>
        <button className="btn btn-primary" onClick={submit} disabled={busy || p.keys.length === 0}>
          {busy ? t("执行中…") : t("开始换钥（{0} 台）", ids.length)}
        </button>
      </div>
    </Modal>
  );
}
