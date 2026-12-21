import PasswordToggle from './PasswordToggle';
import { diagnostic, t } from '../i18n';
import Dropdown from './Dropdown';
import React, { useCallback, useEffect, useId, useRef, useState } from 'react';
import AppAPI from '../api';
import ExpiryDateField, { normalizeExpiryDate } from './ExpiryDateField';
import type { ConnectionSettings, Key, ServerInput, ServerWithKeys } from '../types';
import { ConnectionChallenge, useConnectionChallenge } from './ConnectionChallenge';
import { ToastProvider } from './Toast';

interface Props {
  mode: 'add' | 'edit';
  server: ServerWithKeys | null;
  servers: ServerWithKeys[];
  groups: string[];
  initialGroup: string;
  keys: Key[];
  vaultOk: boolean;
  details?: React.ReactNode;
  openDetails?: boolean;
  onClose(): void;
  onSaved(id: string, action: SaveAction, password: string): Promise<ServerWithKeys | undefined>;
}

const pages = [
  ['basic', '基本信息'],
  ['details', '用户密钥'],
  ['connection', '连接设置'],
  ['startup', '初始化'],
  ['jumps', '跳板机'],
  ['proxy', '代理设置'],
] as const;

const methods = [
  ['password', '密码'],
  ['key', '密钥'],
  ['credential', '登录凭证'],
  ['interactive', '交互认证'],
  ['ask', '每次询问'],
] as const;

const emptyConnection: ConnectionSettings = {
  authMode: 'password', keyId: '', credentialServerId: '',
  timeoutMs: 0, defaultPath: '', startupScript: '', jumpIds: [],
  proxyDisabled: false, proxyUrl: '',
};

type Page = typeof pages[number][0];
type SaveAction = 'save' | 'save-close' | 'save-connect';

function parseServerClipboard(text: string) {
  const fields = new Map<string, string>();
  const labels = new Map([
    ['名称', 'alias'], ['name', 'alias'],
    ['地址', 'host'], ['host', 'host'], ['ip', 'host'],
    ['端口', 'port'], ['port', 'port'],
    ['用户', 'user'], ['用户名', 'user'], ['登录用户', 'user'], ['user', 'user'], ['username', 'user'],
    ['密码', 'password'], ['登录密码', 'password'], ['password', 'password'],
  ]);
  for (const line of text.split(/\r\n?|\n/)) {
    const match = /^\s*([^:：]+)[:：][ \t]*(.*)$/.exec(line);
    if (!match) continue;
    const field = labels.get(match[1].trim().toLowerCase());
    const value = match[2].trim();
    if (field && value) fields.set(field, value);
  }
  return fields.has('host') && fields.size > 1 ? fields : undefined;
}

export default function ServerDialog({ mode, server, servers, groups, initialGroup, keys, vaultOk, details, openDetails, onClose, onSaved }: Props) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [savedId, setSavedId] = useState(server?.id ?? '');
  const [page, setPage] = useState<Page>(openDetails && details ? 'details' : 'basic');
  const [alias, setAlias] = useState(server?.alias ?? '');
  const [host, setHost] = useState(server?.host ?? '');
  const [port, setPort] = useState(String(server?.port ?? 22));
  const [user, setUser] = useState(server?.user ?? 'root');
  const [group, setGroup] = useState(server?.group ?? initialGroup);
  const [note, setNote] = useState(server?.note ?? '');
  const [expiryDate, setExpiryDate] = useState(server?.expiryDate ?? '');
  const [connection, setConnection] = useState<ConnectionSettings>(() => ({
    ...emptyConnection, authMode: server ? '' : 'password', ...server?.connection,
    heartbeatMs: server?.connection?.heartbeatMs ?? undefined,
    jumpIds: server?.connection?.jumpIds ?? [],
  }));
  const proxyId = useId();
  const [proxyPassword, setProxyPassword] = useState<string>();
  const [readingProxy, setReadingProxy] = useState(false);
  const proxyInput = useRef<HTMLInputElement>(null);
  const [proxyDraft, setProxyDraft] = useState<string>();
  const proxyValue = proxyDraft ?? connection.proxyUrl;
  const [password, setPassword] = useState('');
  const [passwordEdited, setPasswordEdited] = useState(false);
  const [hasPassword, setHasPassword] = useState(false);
  const [reveal, setReveal] = useState(false);
  const [readingPassword, setReadingPassword] = useState(false);
  const [operation, setOperation] = useState<SaveAction>();
  const [testing, setTesting] = useState(false);
  const [stopped, setStopped] = useState(false);
  const testFlow = useRef<string>();
  const [pickingKey, setPickingKey] = useState(false);
  const [showKeyPaste, setShowKeyPaste] = useState(false);
  const [privateKeyText, setPrivateKeyText] = useState('');
  const busy = !!operation || pickingKey;
  const [error, setError] = useState<{ message: string; connection?: boolean }>();
  const [testResult, setTestResult] = useState<Awaited<ReturnType<typeof AppAPI.TestServerConnection>>>();
  const [saved, setSaved] = useState(false);
  const { begin, stop, challenge, answer } = useConnectionChallenge();
  const cancelTest = useCallback(() => {
    const flow = testFlow.current;
    if (!flow) return;
    testFlow.current = undefined;
    void AppAPI.CancelServerConnectionTest(flow).catch(() => {});
    return flow;
  }, []);
  const stopTest = useCallback(() => {
    const flow = cancelTest();
    if (!flow) return;
    stop(flow);
    setTesting(false);
  }, [cancelTest, stop]);
  useEffect(() => () => { cancelTest(); }, [cancelTest]);

  useEffect(() => {
    const element = dialog.current;
    element?.showModal();
    return () => element?.close();
  }, []);

  useEffect(() => {
    if (!server || !vaultOk) return;
    let active = true;
    void AppAPI.HasPassword(server.id).then((stored) => {
      if (active) setHasPassword(stored);
    }).catch(() => {});
    return () => { active = false; };
  }, [server?.id, vaultOk]);

  useEffect(() => {
    stopTest();
    setTestResult(undefined);
    setStopped(false);
  }, [stopTest, alias, host, port, user, connection, proxyDraft, passwordEdited, password, privateKeyText]);

  const change = (patch: Partial<ConnectionSettings>) => setConnection((current) => ({ ...current, ...patch }));
  const candidates = servers.filter((candidate) => candidate.id !== savedId);
  const localKeys = keys.filter((key) => key.privateKeyPath);
  const passwordMode = connection.authMode === 'password' || connection.authMode === '';
  const legacy = server && !server.connection?.authMode;
  const fail = (message: string, target: Page) => { setError({ message }); setPage(target); };

  const pasteServer = (event: React.ClipboardEvent<HTMLDialogElement>) => {
    if (mode !== 'add' || busy || event.defaultPrevented) return;
    const fields = parseServerClipboard(event.clipboardData.getData('text/plain'));
    if (!fields) return;
    event.preventDefault();
    const setters = { alias: setAlias, host: setHost, port: setPort, user: setUser };
    for (const [field, setValue] of Object.entries(setters)) {
      const value = fields.get(field);
      if (value !== undefined) setValue(value);
    }
    const pastedPassword = fields.get('password');
    if (pastedPassword !== undefined) {
      change({ authMode: 'password' });
      setPassword(pastedPassword);
      setPasswordEdited(true);
      setReveal(false);
    }
    setError(undefined);
    setTestResult(undefined);
    setPage('basic');
  };

  const chooseKey = (keyId: string, privateKeyPath = '') => {
    setPrivateKeyText('');
    setShowKeyPaste(false);
    change({ keyId, privateKeyPath });
  };

  const pickKey = async () => {
    setPickingKey(true);
    setError(undefined);
    try {
      const path = await AppAPI.PickLocalPrivateKey();
      if (path) chooseKey('', path);
    } catch (error) {
      setError({ message: diagnostic(error) });
    } finally {
      setPickingKey(false);
    }
  };

  const revealPassword = async () => {
    if (reveal) {
      setReveal(false);
      if (!passwordEdited) setPassword('');
    } else if (passwordEdited || password) {
      setReveal(true);
    } else if (hasPassword && savedId) {
      setReadingPassword(true);
      try {
        setPassword(await AppAPI.RevealPassword(savedId));
        setReveal(true);
      } catch (error) {
        setError({ message: diagnostic(error) });
      } finally {
        setReadingPassword(false);
      }
    }
  };

  async function revealProxyPassword() {
    if (proxyPassword !== undefined) {
      setProxyPassword(undefined);
      return;
    }
    setReadingProxy(true);
    try {
      setProxyPassword(await AppAPI.RevealProxyPassword(savedId));
    } catch (error) {
      setError({ message: diagnostic(error) });
    } finally {
      setReadingProxy(false);
    }
  }

  const runTest = async (input: ServerInput) => {
    const flow = begin();
    testFlow.current = flow;
    setTesting(true);
    try {
      const result = await AppAPI.TestServerConnection(input, flow);
      if (testFlow.current === flow) setTestResult(result);
    } catch (error) {
      if (testFlow.current === flow) setError({ message: diagnostic(error), connection: true });
    } finally {
      if (testFlow.current === flow) {
        testFlow.current = undefined;
        stop(flow);
        setTesting(false);
      }
    }
  };

  const run = async (action: SaveAction | 'test') => {
    if (action === 'test' && testFlow.current) {
      stopTest();
      setStopped(true);
      return;
    }
    setError(undefined);
    setTestResult(undefined);
    setStopped(false);
    setSaved(false);
    const numberPort = Number(port);
    if (!alias.trim() || !host.trim() || !user.trim() || !Number.isInteger(numberPort) || numberPort < 1 || numberPort > 65535) {
      return fail(t("请填写名称、地址、登录用户和有效端口（1–65535）"), 'basic');
    }
    const renewalDate = normalizeExpiryDate(expiryDate);
    if (action !== 'test' && renewalDate === undefined) {
      return fail(t("请输入有效的到期日期，例如 20271208 或 2027-12-08"), 'basic');
    }
    const pastedKey = connection.authMode === 'key' ? privateKeyText.trim() : '';
    if (connection.authMode === 'key' && !pastedKey && !connection.privateKeyPath && !localKeys.some((key) => key.id === connection.keyId)) {
      return fail(t("请选择已登记的密钥、本地私钥文件，或粘贴私钥"), 'basic');
    }
    if (connection.authMode === 'credential' && !candidates.some((item) => item.id === connection.credentialServerId)) {
      return fail(t("请选择另一台服务器的登录凭证"), 'basic');
    }
    if ([connection.timeoutMs, connection.heartbeatMs ?? 0].some((value) => !Number.isSafeInteger(value) || value < 0 || value > 2147483647)) {
      return fail(t("超时和心跳间隔必须在 0 到 2147483647 毫秒之间"), 'connection');
    }
    const proxyURL = proxyValue.trim();
    if (proxyURL && !/^(https?|socks|socks5h?):\/\//i.test(proxyURL)) {
      return fail(t("请输入有效的 HTTP、HTTPS 或 SOCKS5 代理地址和端口"), 'proxy');
    }
    const draftConnection = proxyDraft === undefined ? connection : {
      ...connection, proxyUrl: proxyURL,
      proxyAuth: connection.proxyAuth && proxyURL === connection.proxyUrl,
    };
    if (connection.jumpIds.some((id) => !candidates.some((candidate) => candidate.id === id))) {
      return fail(t("请选择链路中的每一台跳板机"), 'jumps');
    }
    const input: ServerInput = {
      id: savedId, alias: alias.trim(), host: host.trim(), user: user.trim(),
      port: numberPort, group: group.trim(), note, expiryDate: renewalDate,
      connection: draftConnection,
      privateKeyText: pastedKey || undefined,
      password: passwordMode && (passwordEdited || action === 'test' || action === 'save-connect') ? password : '',
      passwordEdited: passwordMode && passwordEdited,
      rememberPassword: passwordMode,
    };

    if (action === 'test') {
      await runTest(input);
      return;
    }
    stopTest();
    setOperation(action);
    try {
      let id = savedId;
      let persistedConnection: ConnectionSettings | undefined;
      if (id) {
        await AppAPI.UpdateServer(input);
      } else {
        const created = await AppAPI.AddServer(input);
        id = created.id;
        setSavedId(id);
        persistedConnection = created.connection;
      }
      const profile = await onSaved(id, action, passwordMode ? password : '');
      if (action === 'save') {
        const savedConnection: ConnectionSettings | undefined = profile?.connection ?? persistedConnection;
        if (savedConnection) {
          const { proxyUrl, proxyDisabled, proxyAuth } = savedConnection;
          change({ proxyUrl, proxyDisabled, proxyAuth });
          setProxyDraft(undefined);
          setProxyPassword(undefined);
        }
        const keyPath = savedConnection?.privateKeyPath;
        if (pastedKey && keyPath) chooseKey('', keyPath);
        if (mode === 'edit' && passwordEdited && passwordMode) {
          setHasPassword(!!password);
          setPasswordEdited(false);
          setReveal(false);
        }
        setSaved(true);
      }
    } catch (error) {
      setError({ message: diagnostic(error) });
    } finally {
      setOperation(undefined);
    }
  };

  const setJump = (index: number, id: string) => change({ jumpIds: connection.jumpIds.map((value, i) => i === index ? id : value) });
  const moveJump = (index: number, step: number) => {
    const jumpIds = [...connection.jumpIds];
    [jumpIds[index], jumpIds[index + step]] = [jumpIds[index + step], jumpIds[index]];
    change({ jumpIds });
  };

  return (
    <dialog ref={dialog} className="modal server-dialog" aria-labelledby="server-dialog-title"
      onPaste={pasteServer}
      onCancel={(event) => { event.preventDefault(); if (!busy) onClose(); }}>
      <ToastProvider>
      <header className="modal-head">
        <h2 className="modal-title" id="server-dialog-title">{savedId ? alias : t("添加服务器")}</h2>
        <button type="button" className="server-close" aria-label={t("关闭")} onClick={onClose} disabled={busy}>×</button>
      </header>
      <div className="server-settings">
        <nav className="server-settings-nav" aria-label={t("服务器设置")}>
          {pages.filter(([id]) => id !== 'details' || details).map(([id, label]) => (
            <button type="button" key={id} aria-current={id === page ? 'page' : undefined}
              disabled={busy} onClick={() => {
                if (id === 'details') stopTest();
                setPage(id);
              }}>
              {t(label)}
            </button>
          ))}
        </nav>
        {page === 'details' ? (
          <div className="server-settings-content server-users-content" aria-label={t("用户密钥")}>{details}</div>
        ) : (
        <div className="server-settings-content" aria-label={t(pages.find(([id]) => id === page)?.[1] ?? '')}>
          <fieldset disabled={busy}>
            {page === 'basic' && <>
              <Field label={t("分组")}>
                <Dropdown aria-label={t("分组")} suggestions={groups} value={group} onValueChange={setGroup} placeholder={t("未分组")} />
              </Field>
              <Field label={t("名称")}><input className="input" autoFocus={mode === 'add'} value={alias} onChange={(event) => setAlias(event.target.value)} placeholder="web-01" required /></Field>
              <div className="server-address">
                <Field label={t("地址")}><input className="input" value={host} onChange={(event) => setHost(event.target.value)} placeholder={t("IP 地址或域名")} required /></Field>
                <Field label={t("端口")}><input className="input" type="number" min="1" max="65535" value={port} onChange={(event) => setPort(event.target.value)} required /></Field>
              </div>
              <div className="field">
                <span className="field-label" id="server-auth-label">{t("验证方式")}</span>
                <div className="server-auth" role="group" aria-labelledby="server-auth-label">
                  {legacy && <button type="button" aria-pressed={!connection.authMode} onClick={() => change({ authMode: '' })}>{t("自动")}</button>}
                  {methods.map(([method, label]) => <button type="button" key={method}
                    aria-pressed={connection.authMode === method} onClick={() => change({ authMode: method })}>{t(label)}</button>)}
                </div>
              </div>
              <Field label={t("登录用户")}><input className="input" value={user} onChange={(event) => setUser(event.target.value)} required /></Field>
              {passwordMode && <div className="field">
                <label className="field-label" htmlFor="server-password">{t("登录密码")}</label>
                <div className="pw-field">
                  <input id="server-password" className="input" type={reveal ? 'text' : 'password'} value={password} readOnly={readingPassword}
                    autoComplete="new-password" placeholder={hasPassword && !passwordEdited ? '**********' : t("可选")}
                    onChange={(event) => { setPasswordEdited(true); setPassword(event.target.value); }} />
                  <PasswordToggle inputId="server-password" visible={reveal} onToggle={() => void revealPassword()}
                    disabled={readingPassword || (!password && (!hasPassword || passwordEdited))} />
                </div>
                {mode === 'edit' && vaultOk && hasPassword && !passwordEdited && !readingPassword && <button type="button" className="server-clear-password"
                  onClick={() => { setPassword(''); setPasswordEdited(true); setReveal(false); }}>{t("清除已保存密码")}</button>}
              </div>}
              {connection.authMode === 'key' && <div className="field">
                <label className="field-label" htmlFor="server-login-key">{t("登录密钥")}</label>
                <div className="server-key-source">
                  <Dropdown id="server-login-key" className="input" value={connection.keyId}
                    onValueChange={(value) => chooseKey(value)}>
                    <option value="">{privateKeyText.trim() ? t("已粘贴私钥") : connection.privateKeyPath ? t("已选择本地文件") : t("选择已登记的密钥")}</option>
                    {localKeys.map((key) => <option key={key.id} value={key.id}>{key.name}</option>)}
                  </Dropdown>
                  <button type="button" className="btn btn-ghost" onClick={pickKey}>{t("选择本地文件")}</button>
                  <button type="button" className="btn btn-ghost" aria-expanded={showKeyPaste}
                    aria-controls={showKeyPaste ? 'server-private-key-text' : undefined}
                    onClick={() => setShowKeyPaste(!showKeyPaste)}>{t("粘贴密钥")}</button>
                </div>
                {showKeyPaste && <textarea id="server-private-key-text" className="input textarea" rows={4}
                  aria-label={t("SSH 私钥内容")} placeholder={t("在此粘贴完整的 SSH 私钥")} value={privateKeyText}
                  autoFocus spellCheck={false} autoComplete="off" autoCorrect="off" autoCapitalize="off"
                  onChange={(event) => {
                    setPrivateKeyText(event.target.value);
                    if (event.target.value.trim() && (connection.keyId || connection.privateKeyPath)) {
                      change({ keyId: '', privateKeyPath: '' });
                    }
                  }} />}
                {!privateKeyText.trim() && connection.privateKeyPath && <span className="field-hint server-key-path">{connection.privateKeyPath}</span>}
              </div>}
              {connection.authMode === 'credential' && <Field label={t("登录凭证")} hint={t("使用所选服务器在本机保存的密码。登录用户使用上方设置。")}>
                <Dropdown className="input" value={connection.credentialServerId} onValueChange={(value) => change({ credentialServerId: value })}>
                  <option value="">{t("选择凭证来源")}</option>
                  {candidates.map((item) => <option key={item.id} value={item.id}>{item.alias}</option>)}
                </Dropdown>
              </Field>}
              {connection.authMode === 'interactive' && <p className="hint">{t("连接时回答 SSH 服务器发来的认证提示。")}</p>}
              {connection.authMode === 'ask' && <p className="hint">{t("每次建立连接时输入登录密码。")}</p>}
              <ExpiryDateField value={expiryDate} onChange={setExpiryDate} />
              <Field label={t("主机备注")}><textarea className="input" rows={3} value={note} onChange={(event) => setNote(event.target.value)} /></Field>
            </>}
            {page === 'connection' && <>
              <Field label={t("超时时间（毫秒）")}>
                <input className="input" type="number" min="0" max="2147483647" placeholder={t("自动")} value={connection.timeoutMs || ''}
                  onChange={(event) => change({ timeoutMs: Number(event.target.value) })} />
              </Field>
              <Field label={t("心跳间隔（毫秒）")} hint={t("填 0 关闭心跳。")}>
                <input className="input" type="number" min="0" max="2147483647" placeholder="5000" value={connection.heartbeatMs ?? ''}
                  onChange={(event) => change({ heartbeatMs: event.target.value === '' ? undefined : Number(event.target.value) })} />
              </Field>
            </>}
            {page === 'startup' && <>
              <Field label={t("默认路径")} hint={t("为远程文件和终端设置起始目录。")}>
                <input className="input" value={connection.defaultPath} placeholder="~" spellCheck={false}
                  onChange={(event) => change({ defaultPath: event.target.value })} />
              </Field>
              <Field label={t("初始执行")} hint={t("每个新终端打开时在远程主机执行。")}>
                <textarea className="input server-startup-script" rows={9} value={connection.startupScript} placeholder="#!/bin/bash"
                  spellCheck={false} onChange={(event) => change({ startupScript: event.target.value })} />
              </Field>
            </>}
            {page === 'jumps' && <>
              <div className="server-settings-notice">{t("从列表顶部开始逐跳转发，最后连接目标主机。")}</div>
              <ol className="server-jumps">
                {connection.jumpIds.map((id, index) => (
                  <li key={index}>
                    <span className="server-jump-number" aria-hidden="true">{index + 1}</span>
                    <Dropdown className="input" aria-label={t("第 {0} 跳", index + 1)} value={id} onValueChange={(value) => setJump(index, value)}>
                      <option value="">{t("选择服务器")}</option>
                      {id && !candidates.some((item) => item.id === id) && <option value={id}>{t("服务器已删除")}</option>}
                      {candidates.filter((item) => item.id === id || !connection.jumpIds.includes(item.id))
                        .map((item) => <option key={item.id} value={item.id}>{item.alias} · {item.host}</option>)}
                    </Dropdown>
                    <button type="button" className="btn btn-ghost" aria-label={t("上移第 {0} 跳", index + 1)} disabled={index === 0} onClick={() => moveJump(index, -1)}>↑</button>
                    <button type="button" className="btn btn-ghost" aria-label={t("下移第 {0} 跳", index + 1)} disabled={index === connection.jumpIds.length - 1} onClick={() => moveJump(index, 1)}>↓</button>
                    <button type="button" className="btn btn-ghost" aria-label={t("移除第 {0} 跳", index + 1)}
                      onClick={() => change({ jumpIds: connection.jumpIds.filter((_, i) => index !== i) })}>×</button>
                  </li>
                ))}
              </ol>
              <button type="button" className="btn btn-ghost server-add-hop" disabled={candidates.length === connection.jumpIds.length || connection.jumpIds.includes('')}
                onClick={() => change({ jumpIds: [...connection.jumpIds, ''] })}>{t("＋ 添加跳板机")}</button>
              {candidates.length === 0 && <p className="hint">{t("先添加一台可用作跳板机的服务器。")}</p>}
            </>}
            {page === 'proxy' && <>
              <ol className="server-settings-notice server-proxy-help">
                <li>{t("先连接代理，再按顺序连接已配置的跳板机。")}</li>
                <li>{t("填写代理地址后，SSH 流量将通过代理转发。")}</li>
                {([
                  ['SOCKS5', 'socks5', 10808],
                  ['HTTP CONNECT', 'http', 10809],
                  ['HTTPS CONNECT', 'https', 10810],
                ] as const).map(([label, scheme, port]) => (
                  <li key={scheme}>
                    {label}
                    <div>{t("无认证")} <code>{scheme}://127.0.0.1:{port}</code></div>
                    <div>{t("账号密码认证")} <code>{scheme}://user:psw@127.0.0.1:{port}</code></div>
                  </li>
                ))}
              </ol>
              <label className="server-proxy-switch">
                <input type="checkbox" role="switch" checked={connection.proxyDisabled}
                  onChange={(event) => change({ proxyDisabled: event.target.checked })} />
                {t("禁用代理")}
              </label>
              <div className="field server-proxy-address">
                <label className="field-label" htmlFor={proxyId}>{t("代理地址")}</label>
                <div className="pw-field">
                  <input ref={proxyInput} id={proxyId} className="input" type="text" value={proxyValue}
                    placeholder="socks5://127.0.0.1:1080" spellCheck={false} autoComplete="off" disabled={connection.proxyDisabled || readingProxy}
                    aria-describedby={proxyId + '-hint'} onChange={(event) => { setProxyPassword(undefined); setProxyDraft(event.target.value); }} />
                  {proxyValue && <button type="button" className="pw-eye" aria-label={t("清空代理地址")}
                    disabled={connection.proxyDisabled || readingProxy} onClick={() => {
                      setProxyPassword(undefined);
                      setProxyDraft('');
                      proxyInput.current?.focus();
                    }}>×</button>}
                </div>
                <span className="field-hint" id={proxyId + '-hint'}>
                  {connection.proxyAuth && proxyValue.trim() === connection.proxyUrl
                    ? t("已保存代理凭据。粘贴带账号密码的新链接可替换。")
                    : t("留空则不使用代理。")}
                </span>
              </div>
              {savedId && connection.proxyAuth && proxyValue.trim() === connection.proxyUrl &&
                <div className="field">
                  <label className="field-label" htmlFor={proxyId + '-password'}>{t('代理密码')}</label>
                  <div className="pw-field">
                    <input id={proxyId + '-password'} className="input"
                      type={proxyPassword === undefined ? 'password' : 'text'} readOnly
                      value={proxyPassword ?? ''} placeholder="**********" autoComplete="off" />
                    <PasswordToggle inputId={proxyId + '-password'} visible={proxyPassword !== undefined}
                      disabled={readingProxy} onToggle={() => void revealProxyPassword()} />
                  </div>
                </div>}
            </>}
          </fieldset>
          {challenge && <ConnectionChallenge key={challenge.id} challenge={challenge} answer={answer} />}
        </div>
        )}
      </div>
      {page !== 'details' && error?.connection && (
        <p className="hint server-test-connection-hint">{t("请检查服务器地址、端口和登录配置，确认网络可达。如需使用 VPN，请确认 VPN 已连接。")}</p>
      )}
      {page !== 'details' && (
      <footer className="modal-footer server-dialog-footer">
        <div className="server-test-controls">
          {testResult && (
            <details className="server-test-result" open>
              <summary>
                <span role="status">{t("SSH 连接成功")}</span>
                <span className="server-test-time">{t("总耗时")} {testResult.totalMillis} ms</span>
              </summary>
              <ul className="server-test-stages">
                {testResult.stages.map(({ stage, hop, address, millis }) => (
                  <li key={`${stage}-${hop ?? 0}`}>
                    <span className="server-test-stage">
                      {stage === 'proxy' ? t("代理连接") : stage === 'jump' ? t("跳板机 {0}", hop) : t("目标 SSH 连接")}
                      <code>{address}</code>
                    </span>
                    <span className="server-test-time">{millis} ms</span>
                  </li>
                ))}
              </ul>
            </details>
          )}
          <button type="button" className="btn btn-ghost" disabled={busy && !testing} onClick={() => run('test')}>
            {testing ? t("停止测试") : t("测试连接")}
          </button>
        </div>
        <div className={error ? 'server-test-error' : 'server-test-success'} role={error ? 'alert' : 'status'}>
          {error?.message || (testing ? t("测试中…") : stopped ? t("已停止测试") : saved ? t("已保存") : '')}
        </div>
        <button type="button" className="btn btn-ghost" disabled={busy} onClick={onClose}>{t("取消")}</button>
        <button type="button" className="btn btn-ghost" disabled={busy} onClick={() => run('save')}>
          {operation === 'save' ? t("保存中…") : t("仅保存")}
        </button>
        <button type="button" className="btn btn-ghost" disabled={busy} onClick={() => run('save-close')}>
          {operation === 'save-close' ? t("保存中…") : t("保存并关闭")}
        </button>
        <button type="button" className="btn btn-primary" disabled={busy} onClick={() => run('save-connect')}>
          {operation === 'save-connect' ? t("保存中…") : t("保存并连接")}
        </button>
      </footer>
      )}
      </ToastProvider>
    </dialog>
  );
}

export function Field({
  label,
  hint,
  children,
}: {
  label: string;
  hint?: string;
  children: React.ReactNode;
}) {
  return (
    <label className="field">
      <span className="field-label">{label}</span>
      {children}
      {hint && <span className="field-hint">{hint}</span>}
    </label>
  );
}

export function Modal({
  title,
  children,
  onClose,
  width,
}: {
  title: string;
  children: React.ReactNode;
  onClose(): void;
  width?: number;
}) {
  return (
    <div className="modal-overlay" onClick={onClose}>
      <div className="modal" style={width ? { width } : undefined} onClick={(e) => e.stopPropagation()}>
        <div className="modal-head">
          <div className="modal-title">{title}</div>
        </div>
        <div className="modal-body">{children}</div>
      </div>
    </div>
  );
}
