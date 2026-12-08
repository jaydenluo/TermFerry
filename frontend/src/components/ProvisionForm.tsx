import { diagnostic, t } from '../i18n';
import Dropdown from './Dropdown';
import React, { useEffect, useState } from 'react';
import type { Key, ServerWithKeys } from '../types';
import { Field } from './ServerDialog';
import AppAPI from '../api';

interface Props {
  server: ServerWithKeys;
  keys: Key[];
  onClose(): void;
  onSubmit(keyId: string, password: string): Promise<void>;
}

export default function ProvisionForm(p: Props) {
  const [keyId, setKeyId] = useState(p.server.primaryKeyId || p.keys[0]?.id || '');
  const [password, setPassword] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  // 这台服务器的密码是否已存在系统钥匙串里
  // null = 还在查询；true = 已有，开通时可以不填密码
  const [hasSavedPw, setHasSavedPw] = useState<boolean | null>(null);

  useEffect(() => {
    let alive = true;
    void (async () => {
      try {
        const ok = await AppAPI.HasPassword(p.server.id);
        if (alive) setHasSavedPw(ok);
      } catch {
        if (alive) setHasSavedPw(false);
      }
    })();
    return () => { alive = false; };
  }, [p.server.id]);

  const submit = async () => {
    setError('');
    if (!keyId || (hasSavedPw === null && !password)) return;
    if (!password && !hasSavedPw) {
      setError(t("请输入服务器登录密码。"));
      return;
    }

    setBusy(true);
    try {
      await p.onSubmit(keyId, password);
    } catch (failure) {
      setError(diagnostic(failure));
    } finally {
      setBusy(false);
    }
  };

  return (
    <form className="server-user-form provision-form" aria-label={t("开通密钥登录")}
      onSubmit={(event) => { event.preventDefault(); if (!busy) void submit(); }}>
      <fieldset disabled={busy}>
        <header className="provision-form-heading">
          <h4>{t("开通密钥登录")}</h4>
          <p className="hint">{t("为登录账号")}{' '}<code>{p.server.user}</code>{' '}{t("写入公钥，并验证能否登录。")}</p>
        </header>

        <Field label={t("绑定密钥")}>
          <Dropdown value={keyId} onValueChange={setKeyId}>
            <option value="">{t("选择密钥…")}</option>
            {p.keys.map((key) => (
              <option key={key.id} value={key.id}>
                {key.name}{key.id === p.server.primaryKeyId ? t("（当前主密钥）") : ''}
              </option>
            ))}
          </Dropdown>
        </Field>

        {p.keys.length === 0 && (
          <p className="hint">{t("请先在「密钥管理」中创建或导入私钥。")}</p>
        )}

        <Field label={t("登录密码")} hint={hasSavedPw ? t("已存入系统钥匙串，可留空。") : undefined}>
          <input className="input" type="password" autoComplete="off"
            value={password} placeholder={t("输入服务器登录密码")} onChange={(event) => setPassword(event.target.value)} />
        </Field>

        {error && <div className="alert alert-error" role="alert">{error}</div>}

        <div className="page-actions">
          <button type="button" className="btn btn-ghost" onClick={p.onClose}>{t("取消")}</button>
          <button type="submit" className="btn btn-primary" disabled={!keyId || (hasSavedPw === null && !password)}>
            {busy ? t("执行中…") : t("开始开通")}
          </button>
        </div>
      </fieldset>
    </form>
  );
}
