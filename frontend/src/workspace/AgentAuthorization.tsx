import React from 'react';
import type { WorkspaceAIGrant } from '../api';
import { t } from '../i18n';

const labels = { read: '只读', collaborative: '协作', autonomous: '自主' };
type Draft = {
  mode: keyof typeof labels;
  minutes: number;
  shell: boolean;
  write: boolean;
  elevate: boolean;
  release: boolean;
  path: string;
  content: string;
};
export type GrantDrafts = Record<string, Draft>;
const initial: Draft = {
  mode: 'read', minutes: 5, shell: false, write: false, elevate: false, release: false, path: '', content: '',
};

export function authorize(grants: WorkspaceAIGrant[], drafts: GrantDrafts) {
  const now = Date.now();
  return grants.map(grant => {
    const draft = drafts[JSON.stringify(grant)];
    if (!draft) return grant;
    const { minutes, ...permissions } = draft;
    return { ...grant, authorization: { ...permissions, expiresAt: now + minutes * 60000 } };
  });
}

export function AgentAuthorization({ grants, drafts, onChange }: {
  grants: WorkspaceAIGrant[];
  drafts: GrantDrafts;
  onChange(value: GrantDrafts): void;
}) {
  if (!grants.length) return null;
  return <section className="ai-authorization" aria-label={t('本次授权')}>
    <strong>{t('本次授权')}</strong>
    <small>{t('仅在本次运行有效。停止即撤销，已启动的远程作业可能继续。生产和未知环境逐次审批。')}</small>
    {grants.map(grant => {
      const key = JSON.stringify(grant);
      const draft = drafts[key] ?? initial;
      const set = (patch: Partial<Draft>) => onChange({ ...drafts, [key]: { ...draft, ...patch } });
      const host = grant.kind === 'workspace';
      const directory = grant.kind === 'remote_directory' || grant.kind === 'local_directory';
      const root = grant.account === 'root' && (host || directory);
      const capability = (name: 'shell' | 'write' | 'elevate' | 'release', label: string) =>
        <label><input type="checkbox" checked={draft[name]} onChange={event => {
          const checked = event.target.checked;
          set(name === 'write' && !checked ? { write: false, release: false, path: '', content: '' } : { [name]: checked });
        }} /> {t(label)}</label>;
      return <fieldset key={key}>
        <legend>{[grant.account, grant.serverId, grant.resourceId || grant.connectionId].filter(Boolean).join(' · ')}</legend>
        <div className="ai-grant-row">
          {(Object.keys(labels) as Draft['mode'][]).map(mode =>
            <button key={mode} type="button" className="btn btn-sm" aria-pressed={draft.mode === mode}
              onClick={() => set({ ...initial, minutes: draft.minutes, mode })}>{t(labels[mode])}</button>)}
        </div>
        <div className="ai-grant-row">
          {[1, 3, 5].map(minutes => <button key={minutes} type="button" className="btn btn-sm"
            aria-pressed={draft.minutes === minutes} onClick={() => set({ minutes })}>{t('{0} 分钟', minutes)}</button>)}
        </div>
        {draft.mode !== 'read' && <>
          <div className="ai-grant-row">
            {host && capability('shell', 'Shell')}
            {capability('write', '写入')}
            {(host || root) && capability('elevate', '提权')}
            {directory && draft.write && capability('release', '托管发布')}
          </div>
          {draft.release && <small>{t('发布需同时授权该主机的 Shell 和两侧目录的写入与托管发布。')}</small>}
          {grant.kind === 'database' && <small>{t('只读操作请选择只读数据库连接。')}</small>}
          {host && <small>{t('Shell 仅允许 pwd、/usr/bin/id、/usr/bin/uname -a。任意命令需同时勾选写入和提权，并逐次审批。')}</small>}
          {root && <small>{t('root 账号执行命令或写入需明确勾选提权。')}</small>}
          {draft.mode === 'autonomous' && (grant.kind === 'remote_directory' && draft.write && !root ? <>
            <small>{t('仅 test、development、local 分组可免审写入以下文件。留空路径或内容不匹配时仍需审批。')}</small>
            <label>{t('相对路径')}<input className="input" value={draft.path} onChange={e => set({ path: e.target.value })} /></label>
            <label>{t('完整文件内容（空值会清空文件）')}<textarea className="input" value={draft.content} onChange={e => set({ content: e.target.value })} /></label>
          </> : <small>{t('仅指定远程文件的精确写入可免审，其他变更逐次审批。')}</small>)}
        </>}
      </fieldset>;
    })}
  </section>;
}
