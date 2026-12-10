import { diagnostic, currentLanguage, t } from '../i18n';
import React from 'react';
import AppAPI from '../api';
import type { ServerWithKeys } from '../types';
import { serverStatus } from './ServerList';
import ActionMenu from './ActionMenu';
import KeyTestButton from './KeyTestButton';
import RevealButton from './RevealButton';
import { useConfirmation } from './ConfirmationDialog';

interface Props {
  server: ServerWithKeys | null;
  busy: boolean;
  onProvision(): void;
  onRotate(): void;
  onCheck(): void;
  onConnect(id: string): void;
  onDelete(id: string): void;
  onRefresh(): void;
  onNotify(kind: 'success' | 'error', msg: string): void;
}

function fmtTime(v: string | null): string {
  if (!v) return t("从未");
  const d = new Date(v);
  if (Number.isNaN(d.getTime())) return t("从未");
  return d.toLocaleString(currentLanguage(), { hour12: false });
}

export default function DetailPanel(p: Props) {
  const requestConfirmation = useConfirmation();
  const s = p.server;
  const st = s ? serverStatus(s) : null;

  if (!s || !st) {
    return (
      <section className="panel detail-panel">
        <div className="empty-state tall">
          <div className="empty-icon" aria-hidden="true">
            <svg viewBox="0 0 24 24" width="34" height="34" fill="none" stroke="currentColor" strokeWidth="1.5">
              <path d="M12 2l8 4v6c0 5-3.4 8.6-8 10-4.6-1.4-8-5-8-10V6l8-4z" />
              <path d="M9 12l2 2 4-4" />
            </svg>
          </div>
          <div className="empty-text">{t("选择左侧的服务器查看详情")}</div>
        </div>
      </section>
    );
  }

  return (
    <section className="panel detail-panel">
      <div className="detail-head">
        <div className="detail-identity">
          <div className="detail-title">
            <h1 title={s.alias}>{s.alias}</h1>
            <span className={`status-pill pill-${st.level}`}>{st.label}</span>
          </div>
          <div className="detail-sub">
            <span className="detail-address" title={`${s.user}@${s.host}:${s.port}`}>
              {s.user}@{s.host}:{s.port}
            </span>
            {s.group && <span className="tag">{s.group}</span>}
          </div>
        </div>
      </div>
      <div className="detail-actions">
        <ActionMenu label={t("管理")}>
          <button onClick={p.onCheck} disabled={p.busy}>{t("体检")}</button>
          <button onClick={p.onProvision} disabled={p.busy}>{t("开通密钥登录")}</button>
          <button onClick={p.onRotate} disabled={p.busy}>{t("更换密钥")}</button>
          {s.passwordAuthState === 'disabled' && (
            <button disabled={p.busy} onClick={async () => {
              try {
                const res = await AppAPI.EnablePasswordLogin({ serverId: s.id });
                p.onNotify(res.success ? 'success' : 'error', diagnostic(res.message));
                await p.onRefresh();
              } catch (error) {
                p.onNotify('error', diagnostic(error));
              }
            }}>
              {t("开启密码登录")}
            </button>
          )}
          <button className="menu-danger" onClick={async () => {
            if (await requestConfirmation({
              title: t("删除服务器记录"), message: t("删除服务器「{0}」的本地记录？", s.alias),
              actionLabel: t("删除"), danger: true,
            })) p.onDelete(s.id);
          }}>
            {t("删除服务器记录")}
          </button>
        </ActionMenu>
        <button className="btn btn-primary connect-btn" onClick={() => p.onConnect(s.id)}>
          <span aria-hidden="true">&gt;_</span>
          {t("连接 SSH")}
        </button>
      </div>

      {s.lastCheckStatus === 'password_reopened' && (
        <div className="alert alert-error">
          <strong>{t("安全告警")}</strong>
          <div>{diagnostic(s.lastCheckMessage)}</div>
        </div>
      )}

      <div className="detail-body">
        <div className="info-grid">
          <InfoItem
            label={t("密码登录")}
            value={
              s.passwordAuthState === 'disabled'
                ? t("已关闭")
                : s.passwordAuthState === 'enabled'
                  ? s.passwordLoginDisabled
                    ? t("已被重新开启")
                    : t("仍开启")
                  : t("未知")
            }
            tone={
              s.passwordAuthState === 'enabled'
                ? s.passwordLoginDisabled
                  ? 'error'
                  : 'warn'
                : s.passwordAuthState === 'disabled'
                  ? 'ok'
                  : undefined
            }
          />
          <InfoItem label={t("最近验证")} value={fmtTime(s.lastVerifiedAt)} />
          <InfoItem label={t("最近体检")} value={fmtTime(s.lastCheckAt)} />
        </div>

        {s.note && (
          <div className="note-block">
            <div className="note-label">{t("备注")}</div>
            <div className="note-text">{s.note}</div>
          </div>
        )}

        <div className="section">
          <div className="section-title">{t("绑定密钥（{0}）", s.keys.length)}</div>
          {s.keys.length === 0 ? (
            <div className="empty-inline">{t("尚未绑定任何密钥。执行「开通密钥登录」可为这台机器下发公钥。")}</div>
          ) : (
            <div className="key-list">
              {s.keys.map((k) => (
                <div key={k.id} className="key-item">
                  <div className="key-main">
                    <div className="key-name">
                      {k.name}
                      {k.id === s.primaryKeyId && <span className="tag tag-primary">{t("主密钥")}</span>}
                      {!k.managed && <span className="tag">{t("外部导入")}</span>}
                    </div>
                    <div className="key-fp" title={k.fingerprint}>
                      <span className="key-fp-label">{t("指纹")}</span>
                      <span className="key-fp-value">{k.fingerprint || t("无指纹")}</span>
                      <RevealButton
                        path={k.privateKeyPath}
                        hint={t("在文件管理器中打开这把密钥所在的文件夹：{0}", k.privateKeyPath || t("（无路径）"))}
                      />
                    </div>
                  </div>
                  <div className="key-path" title={k.privateKeyPath}>
                    {k.privateKeyPath || '—'}
                  </div>
                  <KeyTestButton serverId={s.id} keyId={k.id} />
                </div>
              ))}
            </div>
          )}
        </div>

        <details className="server-technical" key={s.id}>
          <summary>{t("主机密钥指纹")}</summary>
          <div className="mono">{s.hostKeyFingerprint || t("未记录")}</div>
        </details>
      </div>
    </section>
  );
}

function InfoItem({
  label,
  value,
  tone,
}: {
  label: string;
  value: string;
  tone?: 'ok' | 'warn' | 'error';
}) {
  return (
    <div className="info-item">
      <div className="info-label">{label}</div>
      <div className={`info-value ${tone ? `tone-${tone}` : ''}`}>
        {value}
      </div>
    </div>
  );
}
