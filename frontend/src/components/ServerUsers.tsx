import { diagnostic, t } from '../i18n';
import Dropdown from './Dropdown';
import React, { useEffect, useId, useRef, useState } from 'react';
import AppAPI from '../api';
import { service } from '../../wailsjs/go/models';
import type { Key, ServerWithKeys } from '../types';
import { ConnectionChallenge, useConnectionChallenge } from './ConnectionChallenge';
import PrivateKeyCopyButton from './PrivateKeyCopyButton';
import ProvisionForm from './ProvisionForm';
import RevealButton from './RevealButton';
import { useToast } from './Toast';
import { useConfirmation } from './ConfirmationDialog';

const roles: Record<string, string> = { standard: '普通用户', admin: '管理员组', existing: '沿用远端权限' };
const forwardingRestrictions = ['no-port-forwarding', 'no-agent-forwarding', 'no-X11-forwarding'];
type Form = { action: 'create' | 'adopt' | 'bind'; username: string; keyId: string; role: string; source: string; disableForwarding: boolean; disablePty: boolean };

export default function ServerUsers({ server, keys, onRefresh }: {
  server: ServerWithKeys;
  keys: Key[];
  onRefresh(): Promise<void>;
}) {
  const [users, setUsers] = useState<service.ServerUser[]>([]);
  const [selectedUsername, setSelectedUsername] = useState('');
  const [loading, setLoading] = useState(true);
  const [form, setForm] = useState<Form>();
  const [showProvision, setShowProvision] = useState(false);
  const [passwordLoginAction, setPasswordLoginAction] = useState<boolean>();
  const [pending, setPending] = useState(false);
  const [readVersion, setReadVersion] = useState(0);
  const [remote, setRemote] = useState<{ username: string; fingerprints?: string[]; error?: string }>();
  const restrictionHintId = useId();
  const usernameId = useId();
  const auth = useConnectionChallenge();
  const passwordLoginDialog = useRef<HTMLDialogElement>(null);
  const { challenge: readChallenge, answer: answerRead, begin: beginRead, stop: stopRead } = useConnectionChallenge();
  const toast = useToast();
  const requestConfirmation = useConfirmation();
  const refresh = async () => setUsers((await AppAPI.ListServerUsers(server.id)) ?? []);

  useEffect(() => {
    void refresh().catch((failure) => toast.error(diagnostic(failure))).finally(() => setLoading(false));
  }, [server.id, toast]);

  const start = (action: Form['action'], username = '') => {
    setShowProvision(false);
    setForm({ action, username, role: 'standard', keyId: '', source: '', disableForwarding: true, disablePty: false });
  };

  const provision = async (keyId: string, password: string) => {
    setPending(true);
    try {
      const result = await AppAPI.Provision({
        serverId: server.id,
        keyId,
        password,
        disablePasswordLogin: false,
        setPrimary: true,
      });
      if (!result.success) {
        toast.error(diagnostic(result.message));
        return;
      }
      toast.success(t("密钥登录已开通"));
      setShowProvision(false);
      await onRefresh();
    } catch (error) {
      toast.error(diagnostic(error));
    } finally {
      setPending(false);
    }
  };

  const requestPasswordLoginChange = (enabled: boolean) => {
    if (pending) return;
    setPasswordLoginAction(enabled);
    passwordLoginDialog.current?.showModal();
  };

  const closePasswordLoginDialog = () => {
    passwordLoginDialog.current?.close();
    setPasswordLoginAction(undefined);
  };

  const setPasswordLogin = async () => {
    const enabled = passwordLoginAction;
    if (enabled === undefined || pending) return;
    closePasswordLoginDialog();
    setPending(true);
    let flow: string | undefined;
    try {
      flow = auth.begin();
      const result = await AppAPI.SetServerPasswordLogin(server.id, enabled, flow);
      if (result.success) toast.success(diagnostic(result.message));
      else toast.error(diagnostic(result.message));
      await onRefresh();
    } catch (error) {
      toast.error(diagnostic(error));
    } finally {
      if (flow) auth.stop(flow);
      setPending(false);
    }
  };

  const run = async (action: string, username = '', keyId = '', changes?: Form) => {
    if (pending) return;
    setPending(true);
    let flow: string | undefined;
    try {
      if (action === 'clear-default') {
        await AppAPI.ClearDefaultServerUser(server.id);
      } else {
        flow = auth.begin();
        const input = service.ServerUserInput.createFrom({ ...changes, serverId: server.id, action, username, keyId });
        await AppAPI.ApplyServerUser(input, flow);
      }
      if (username) setSelectedUsername(username);
      await refresh();
      await onRefresh();
      if (changes) setForm(undefined);
      if (action === 'verify' || action === 'verify-existing') toast.success(t("SSH 公钥认证成功"));
      else if (action === 'default' || action === 'default-existing') toast.success(t("已设为默认登录密钥"));
      else if (action === 'adopt') toast.success(t("已纳管用户 {0}", username));
      else if (action === 'revoke' || action === 'revoke-existing') toast.success(t("已移除密钥授权"));
      else toast.success(t("已保存"));
    } catch (failure) {
      toast.error(diagnostic(failure));
    } finally {
      if (flow) auth.stop(flow);
      setPending(false);
    }
  };

  const accounts = new Map(users.map((user) => [user.username, user]));
  const usernames = [...new Set([server.user, ...users.map((user) => user.username)].filter(Boolean))];
  const username = usernames.includes(selectedUsername)
    ? selectedUsername : users.find((user) => user.defaultKeyId)?.username ?? usernames[0];
  const selectedUser = accounts.get(username);
  const bindings = selectedUser?.keys ?? [];
  const addingUser = form && form.action !== 'bind';
  const readUsername = !loading && !pending && !form && !showProvision ? username : '';

  useEffect(() => {
    if (!readUsername) return;
    let active = true;
    const flow = beginRead();
    setRemote({ username: readUsername });
    const input = service.ServerUserInput.createFrom({ serverId: server.id, username: readUsername, action: 'inspect' });
    void AppAPI.ApplyServerUser(input, flow).then((fingerprints) => {
      if (active) setRemote({ username: readUsername, fingerprints: fingerprints ?? [] });
    }).catch((error) => {
      if (active) setRemote({ username: readUsername, error: diagnostic(error) });
    }).finally(() => stopRead(flow));
    return () => {
      active = false;
      stopRead(flow);
    };
  }, [server.id, readUsername, readVersion, beginRead, stopRead]);

  const currentRemote = remote?.username === username ? remote : undefined;
  const remoteFingerprints = currentRemote?.fingerprints;
  const registeredFingerprints = new Set(bindings.map((binding) => keys.find((key) => key.id === binding.keyId)?.fingerprint));
  const remoteOnlyKeys = [...new Set(remoteFingerprints ?? [])].filter((fingerprint) => !registeredFingerprints.has(fingerprint));

  const selectUser = (name: string) => {
    setShowProvision(false);
    setSelectedUsername(name);
    setForm(undefined);
    setReadVersion((version) => version + 1);
  };
  const removeKey = async (username: string, keyId: string, name: string, existing = false) => {
    if (await requestConfirmation({
      title: t("移除"), message: t("移除 {0} 的密钥「{1}」的服务器登录授权？", username, name),
      actionLabel: t("移除"), danger: true,
    })) {
      void run(existing ? 'revoke-existing' : 'revoke', username, keyId);
    }
  };
  return (
    <section className="server-users" aria-label={t("服务器账号")}>
      <aside className="server-user-sidebar">
        <h3>{t("用户")}</h3>
        {loading ? <p className="hint" role="status">{t("正在读取账号…")}</p> : (
          <div className="server-user-list" role="group" aria-label={t("登录账号")}>
            {usernames.map((name) => {
              const account = accounts.get(name);
              return (
                <button type="button" key={name} className="server-user-choice" title={name}
                  aria-pressed={!addingUser && name === username} disabled={pending}
                  onClick={() => selectUser(name)}>
                  <strong>{name}</strong>
                  <span>{account?.defaultKeyId ? t("默认连接") : name === server.user ? t("登录账号") : t("{0} 把密钥", account?.keys.length ?? 0)}</span>
                </button>
              );
            })}
          </div>
        )}
        <div className="server-user-add">
          <button type="button" className="btn btn-primary btn-sm" aria-pressed={form?.action === 'create'}
            disabled={pending || loading} onClick={() => start('create')}>{t("＋ 新建用户")}</button>
          <button type="button" className="btn btn-ghost btn-sm" aria-pressed={form?.action === 'adopt'}
            disabled={pending || loading} onClick={() => start('adopt')}>{t("纳管已有用户")}</button>
        </div>
      </aside>
      <section className="server-user" aria-label={!addingUser && username ? t("{0} 的密钥", username) : t("用户管理")}>
        {!showProvision && !addingUser && !loading && username && (
          <header className="server-user-head">
            <div className="server-user-identity">
              <h3>{username}</h3>
              <span>{selectedUser ? t(roles[selectedUser.role] ?? selectedUser.role) : t("尚未纳管")}</span>
            </div>
            <div className="page-actions">
              {selectedUser ? (
                <button type="button" className="btn btn-primary btn-sm" disabled={pending || !!form}
                  onClick={() => start('bind', username)}>{t("绑定密钥")}</button>
              ) : (
                <button type="button" className="btn btn-primary btn-sm" disabled={pending}
                  onClick={() => start('adopt', username)}>{t("纳管此用户")}</button>
              )}
              {selectedUser?.defaultKeyId && <button type="button" className="btn btn-ghost btn-sm"
                disabled={pending} onClick={() => run('clear-default', username)}>{t("恢复原登录账号")}</button>}
            </div>
          </header>
        )}
        {auth.challenge && <ConnectionChallenge key={auth.challenge.id} challenge={auth.challenge} answer={auth.answer} />}
        {readChallenge && readUsername && <ConnectionChallenge key={readChallenge.id} challenge={readChallenge} answer={answerRead} />}
        {pending && !form && !showProvision && !auth.challenge && <p className="hint" role="status">{t("正在处理…")}</p>}
        {form && (
          <form className="server-user-form" onSubmit={(event) => {
            event.preventDefault();
            void run(form.action, form.username.trim(), form.keyId, form);
          }}>
            <fieldset disabled={pending}>
              <h4>{form.action === 'create' ? t("新建用户") : form.action === 'adopt' ? t("纳管已有用户") : t("绑定密钥 · {0}", form.username)}</h4>
              {form.action !== 'bind' && <div className="field">
                <label className="field-label" htmlFor={usernameId}>{t("用户名")}</label>
                <input id={usernameId} className="input" required maxLength={32} autoComplete="off" spellCheck={false} value={form.username}
                  aria-describedby={form.action === 'adopt' ? usernameId + '-hint' : undefined}
                  onChange={(event) => setForm({ ...form, username: event.target.value })} />
                {form.action === 'adopt' && (
                  <span className="field-hint" id={usernameId + '-hint'}>
                    {t("常见账号有")}{' '}<code>root</code>{t("、Ubuntu 云镜像的")}{' '}<code>ubuntu</code>{t("、Debian 云镜像的")}{' '}<code>debian</code>{' '}{t("和 Amazon Linux 的")}{' '}<code>ec2-user</code>{t("。实际用户名以服务器配置为准。")}
                  </span>
                )}
              </div>}
              {form.action === 'create' && <label className="field">{t("账号权限")}
                <Dropdown className="input" aria-label={t("账号权限")} value={form.role} onValueChange={(value) => setForm({ ...form, role: value })}>
                  <option value="standard">{t("普通用户")}</option>
                  <option value="admin">{t("加入管理员组")}</option>
                </Dropdown>
                {form.role === 'admin' && <span className="field-hint">{t("加入服务器上的 sudo 或 wheel 组。sudo 权限由服务器的授权规则决定。")}</span>}
              </label>}
              {form.action !== 'adopt' && <>
                <label className="field">{t("登录密钥")}
                  <Dropdown className="input" aria-label={t("登录密钥")} required value={form.keyId} onValueChange={(value) => setForm({ ...form, keyId: value })}>
                    <option value="">{t("选择已登记的公钥")}</option>
                    {keys.filter((key) => key.publicKey).map((key) => <option key={key.id} value={key.id}>{key.name}</option>)}
                  </Dropdown>
                </label>
                <label className="field">{t("允许的来源")}
                  <input className="input" value={form.source} placeholder={t("IP 或 CIDR，留空不限")}
                    onChange={(event) => setForm({ ...form, source: event.target.value })} />
                </label>
                <div className="server-user-restriction">
                  <label className="checkbox-inline">
                    <input type="checkbox" checked={form.disableForwarding} aria-describedby={restrictionHintId + '-forwarding'}
                      onChange={(event) => setForm({ ...form, disableForwarding: event.target.checked })} />
                    {t("禁用转发")}{' '}<span className="server-user-help" aria-hidden="true">?</span>
                  </label>
                  <span className="server-user-tooltip" role="tooltip" id={restrictionHintId + '-forwarding'}>
                    {t("默认勾选。使用这把密钥时，关闭 SSH 端口转发、认证代理转发和 X11 图形转发。例如，无法通过 SSH 隧道访问内网数据库。日常打开终端和执行命令仍可用。")}
                  </span>
                </div>
                <div className="server-user-restriction">
                  <label className="checkbox-inline">
                    <input type="checkbox" checked={form.disablePty} aria-describedby={restrictionHintId + '-terminal'}
                      onChange={(event) => setForm({ ...form, disablePty: event.target.checked })} />
                    {t("禁止分配终端")}{' '}<span className="server-user-help" aria-hidden="true">?</span>
                  </label>
                  <span className="server-user-tooltip" role="tooltip" id={restrictionHintId + '-terminal'}>
                    {t("默认不勾选。勾选后，使用这把密钥无法打开 TermFerry 的交互式终端。直接执行单条远程命令或使用 SFTP 通常仍可用。")}
                  </span>
                </div>
              </>}
              <div className="page-actions">
                <button type="button" className="btn btn-ghost btn-sm" onClick={() => setForm(undefined)}>{t("取消")}</button>
                <button type="submit" className="btn btn-primary btn-sm">
                  {pending ? t("处理中…") : form.action === 'create' ? t("创建并绑定") : form.action === 'adopt' ? t("纳管用户") : t("绑定公钥")}
                </button>
              </div>
            </fieldset>
          </form>
        )}
        {!showProvision && !addingUser && !loading && !username && (
          <p className="hint">{t("新建用户或纳管已有用户后，可在这里查看该账号的密钥。")}</p>
        )}
        {!showProvision && !addingUser && !loading && username && (
          <section className="server-user-keys" aria-label={t("绑定的密钥")}>
            <h4>{t("绑定的密钥")}{' '}<span>{bindings.length + remoteOnlyKeys.length}</span></h4>
            {readUsername && !remoteFingerprints && !currentRemote?.error && (
              <p className="hint" role="status">{t("正在读取服务器公钥…")}</p>
            )}
            {currentRemote?.error && <p className="hint" role="status">{t("无法读取服务器公钥，当前显示本地登记。")}{currentRemote.error}</p>}
            {remoteFingerprints?.length === 0 && bindings.length === 0 && <p className="hint server-user-empty">{t("此账号暂无已绑定的密钥。")}</p>}
            {bindings.map((binding) => {
              const key = keys.find((item) => item.id === binding.keyId);
              const privateKeyPath = key?.privateKeyPath ?? '';
              const isDefault = selectedUser?.defaultKeyId === binding.keyId;
              const removalHint = username === server.user ? t("当前管理账号的密钥受保护")
                : isDefault ? t("请先恢复原登录账号") : t("移除此用户在服务器上的公钥授权");
              const options = binding.options?.split(',').map((option) => option.trim()) ?? [];
              const forwardingDisabled = forwardingRestrictions.every((restriction) => options.includes(restriction));
              return (
                <div key={binding.keyId} className="server-user-key">
                  <div className="server-user-key-label">
                    <strong>{key?.name ?? binding.keyId}</strong>
                    {remoteFingerprints && key?.fingerprint && !remoteFingerprints.includes(key.fingerprint)
                      ? <span className="tag">{t("服务器未发现")}</span>
                      : <span className={binding.verified ? 'tag tag-primary' : 'tag'}>{binding.verified ? t("已验证") : t("已下发")}</span>}
                    {isDefault && <span className="tag">{t("默认密钥")}</span>}
                    {forwardingDisabled && <span className="tag">{t("已禁用转发")}</span>}
                  </div>
                  <div className="page-actions">
                    <button type="button" className="btn btn-ghost btn-sm" disabled={pending || !privateKeyPath}
                      onClick={() => run('verify', username, binding.keyId)}>{t("验证")}</button>
                    <button type="button" className="btn btn-ghost btn-sm" disabled={pending || !privateKeyPath || isDefault}
                      onClick={() => run('default', username, binding.keyId)}>{t("设为默认")}</button>
                    <PrivateKeyCopyButton keyId={binding.keyId} disabled={pending || !privateKeyPath}
                      onError={(message) => { if (message) toast.error(message); }} />
                    <RevealButton path={privateKeyPath} label={t("定位密钥")} />
                    <button type="button" className="btn btn-danger-ghost btn-sm" title={removalHint}
                      disabled={pending || isDefault || username === server.user}
                      onClick={() => void removeKey(username, binding.keyId, key?.name ?? binding.keyId)}>{t("移除")}</button>
                  </div>
                </div>
              );
            })}
            {remoteOnlyKeys.map((fingerprint) => {
              const key = keys.find((item) => item.fingerprint === fingerprint && item.privateKeyPath)
                ?? keys.find((item) => item.fingerprint === fingerprint);
              return (
                <div key={fingerprint} className="server-user-key">
                  <div className="server-user-key-label">
                    <strong title={fingerprint}>{key?.name ?? t("公钥 · {0}", fingerprint.replace('SHA256:', '').slice(0, 12))}</strong>
                    <span className="tag">{t("服务器已授权")}</span>
                    {!key && <span className="tag">{t("本地无对应密钥")}</span>}
                  </div>
                  {key && <div className="page-actions">
                    <button type="button" className="btn btn-ghost btn-sm" disabled={pending || !key.privateKeyPath}
                      onClick={() => run('verify-existing', username, key.id)}>{t("验证")}</button>
                    <button type="button" className="btn btn-ghost btn-sm" disabled={pending || !key.privateKeyPath}
                      onClick={() => run('default-existing', username, key.id)}>{t("设为默认")}</button>
                    <PrivateKeyCopyButton keyId={key.id} disabled={pending || !key.privateKeyPath}
                      onError={(message) => { if (message) toast.error(message); }} />
                    <RevealButton path={key.privateKeyPath} label={t("定位密钥")} />
                    <button type="button" className="btn btn-danger-ghost btn-sm"
                      title={username === server.user ? t("当前管理账号的密钥受保护") : t("移除此用户在服务器上的公钥授权")}
                      disabled={pending || username === server.user}
                      onClick={() => void removeKey(username, key.id, key.name, true)}>{t("移除")}</button>
                  </div>}
                </div>
              );
            })}
          </section>
        )}
        {showProvision && <ProvisionForm server={server} keys={keys}
          onClose={() => setShowProvision(false)} onSubmit={provision} />}
        <footer className="server-login-actions page-actions" aria-label={t("服务器登录设置")}>
          <button type="button" className="btn btn-ghost btn-sm" disabled={pending}
            aria-pressed={showProvision} onClick={() => {
              setForm(undefined);
              setShowProvision((open) => !open);
            }}>{t("开通密钥登录")}</button>
          {server.passwordAuthState !== 'enabled' && (
            <button type="button" className="btn btn-ghost btn-sm" disabled={pending || showProvision || !!form}
              onClick={() => requestPasswordLoginChange(true)}>{t("开启密码登录")}</button>
          )}
          {server.passwordAuthState !== 'disabled' && (
            <button type="button" className="btn btn-ghost btn-sm" disabled={pending || showProvision || !!form}
              onClick={() => requestPasswordLoginChange(false)}>{t("关闭密码登录")}</button>
          )}
          {pending && <span className="hint" role="status">{t("处理中…")}</span>}
        </footer>
      </section>
      <dialog ref={passwordLoginDialog} className="modal file-action-dialog password-login-confirm-dialog"
        aria-labelledby="password-login-confirm-title" aria-describedby="password-login-confirm-description"
        onCancel={(event) => {
          event.preventDefault();
          event.stopPropagation();
          closePasswordLoginDialog();
        }}>
        <header className="modal-head"><h2 className="modal-title" id="password-login-confirm-title">{t("确认修改登录策略")}</h2></header>
        <div className="modal-body">
          {passwordLoginAction !== undefined && <p id="password-login-confirm-description">{t("确定为「{0}」{1}？此操作会修改该服务器的 SSH 登录策略。", server.alias,
            passwordLoginAction ? t("开启密码登录") : t("关闭密码登录"))}</p>}
          <footer className="modal-footer">
            <button type="button" className="btn btn-ghost" autoFocus onClick={closePasswordLoginDialog}>{t("取消")}</button>
            <button type="button" className="btn btn-primary" onClick={() => void setPasswordLogin()}>{t("确定")}</button>
          </footer>
        </div>
      </dialog>
    </section>
  );
}
