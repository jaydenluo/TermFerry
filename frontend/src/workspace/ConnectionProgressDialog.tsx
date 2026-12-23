import React, { useLayoutEffect, useRef } from 'react';
import { createPortal } from 'react-dom';
import { t } from '../i18n';
import CopyButton from '../components/CopyButton';
import './connectionProgress.css';

const stages = [
  ['初始化配置', 'config'],
  ['网络连接', 'network', 'proxy', 'jump'],
  ['SSH 握手', 'handshake', 'hostkey'],
  ['身份验证', 'auth'],
  ['文件服务', 'sftp', 'directory'],
  ['初始化工作台', 'restore'],
];
const labels: Record<string, string> = {
  config: '读取服务器配置与登录凭据',
  proxy: '建立代理连接',
  jump: '连接跳板机并建立转发',
  network: '解析地址并连接服务器端口',
  handshake: '进行 SSH 握手',
  hostkey: '校验服务器主机密钥',
  auth: '验证 SSH 登录身份',
  sftp: '打开 SFTP 文件通道',
  directory: '确定远程工作目录',
  restore: '恢复工作台标签和文件',
};

function suggestion(step: string, error: string) {
  if (/ECONNREFUSED|connection refused|拒绝连接/i.test(error))
    return t("连接被拒绝，请检查 SSH 服务是否启动、端口是否正确。");
  if (/no such host|ENOTFOUND/i.test(error)) return t("无法解析地址，请检查主机名和 DNS 设置。");
  if (step === 'hostkey') return t("请与管理员核对服务器主机密钥指纹。");
  if (step === 'auth') return t("请检查登录用户名、密码或密钥，以及服务器允许的登录方式。");
  if (step === 'sftp') return t("请检查 SSH 服务是否启用 SFTP，以及当前账号是否有访问权限。");
  if (step === 'config') return t("请检查服务器配置和本机保存的登录凭据。");
  return t("请检查服务器地址、端口和登录配置，确认网络可达。如需使用 VPN，请确认 VPN 已连接。");
}

function redact(message: string) {
  return message.replace(/-----BEGIN [^-]*PRIVATE KEY-----[\s\S]*?(?:-----END [^-]*PRIVATE KEY-----|$)/gi, '***')
    .replace(/(\w+:\/\/)[^/\s]+@/g, '$1***@')
    .replace(/((?:password|passphrase|token|api[_-]?key|authorization|密码|口令)["']?\s*[:=]\s*).*/gi, '$1***');
}

interface Props {
  alias: string;
  address: string;
  steps: { step: string; at: number }[];
  error: string;
  children: React.ReactNode;
  cancel(): void;
  edit(): void;
  retry(): void;
}

export default function ConnectionProgressDialog({ alias, address, steps, error, children, cancel, edit, retry }: Props) {
  const dialog = useRef<HTMLDialogElement>(null);
  const log = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const node = dialog.current!;
    node.showModal();
    return () => node.close();
  }, []);
  useLayoutEffect(() => {
    const node = log.current!;
    node.scrollTop = node.scrollHeight;
  }, [steps, error]);
  const current = [...steps].reverse().find(item => item.step !== 'failed')!.step;
  const indexOf = (step: string) => stages.findIndex(group => group.includes(step));
  const active = indexOf(current);
  const rows = steps.map(({ step, at }, i) => {
    const next = steps[i + 1];
    const time = new Date(at).toTimeString().slice(0, 8);
    const text = step === 'failed' ? redact(error) : t(labels[step] ?? step);
    const duration = next ? Math.max(0, next.at - at) + ' ms' : '';
    return { time, text, duration, step };
  });
  const copy = [address, ...rows.map(row => [row.time, row.text, row.duration].filter(Boolean).join('  '))].join('\n');
  return createPortal(
    <dialog ref={dialog} className="file-action-dialog ssh-progress" aria-labelledby="ssh-progress-title"
      onCancel={event => { event.preventDefault(); cancel(); }}>
      <header>
        <div><h2 id="ssh-progress-title">{error ? t("连接失败") : t("正在连接")} · {alias}</h2>
          <code>{address}</code></div>
        <button type="button" aria-label={t("关闭")} onClick={cancel}>×</button>
      </header>
      <form onSubmit={event => { event.preventDefault(); if (error) retry(); }}>
        <section className="ssh-trace">
          <ol>
            {stages.map(([label], index) => {
              const state = index < active ? 'done' : index > active ? 'waiting' : error ? 'failed' : 'running';
              return <li key={label} className={state}>
                <b aria-hidden="true" className={state === 'running' ? 'workspace-connecting-icon' : ''}>
                  {state === 'done' ? '✓' : state === 'failed' ? '×' : ''}
                </b>{t(label)}
              </li>;
            })}
          </ol>
          <div className="ssh-trace-log" role="log" ref={log} tabIndex={0}>
            {rows.map(({ time, text, duration, step }, i) =>
              <div key={i} className={step === 'failed' ? 'failed' : ''}>
                <time>{time}</time><span>{text}</span><small>{duration}</small>
              </div>)}
          </div>
        </section>
        {error && <div className="ssh-progress-error" role="alert">
          <strong>{t("失败步骤：{0}", t(labels[current] ?? current))}</strong>
          <div>{suggestion(current, error)}</div>
        </div>}
        {children}
        <footer>
          <CopyButton text={redact(copy)} label={t("复制日志")} hint={t("复制日志")} />
          {error ? <>
            <button className="btn btn-ghost" type="button" onClick={edit}>{t("编辑服务器")}</button>
            <button className="btn btn-primary" type="submit">{t("重试连接")}</button>
          </> : <button className="btn btn-ghost" type="button" onClick={cancel}>{t("取消连接")}</button>}
        </footer>
      </form>
    </dialog>, document.body);
}
