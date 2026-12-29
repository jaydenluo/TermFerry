import { useEffect, useState } from 'react';
import * as Wails from '../../wailsjs/go/main/App';
import { diagnostic, t } from '../i18n';
import type { AuditLog } from '../types';
import Dropdown from './Dropdown';
import './mcpSettings.css';

type Resource = { handle: string; serverId: string; account: string; kind: string; resourceId: string; tools?: string[]; expiresAt?: string; writable?: boolean; release?: boolean; elevate?: boolean; pairedWith?: string };
type Session = { client?: { name: string; version: string }; id: string; started: string; resources: Resource[] };
type Workspace = { id: string; serverId: string; alias: string; account: string };
type Database = { id: string; workspaceId: string; connectionId: string; name: string; account: string; engine: string; database: string; readOnly: boolean };
type Status = { databases?: Database[]; enabled: boolean; sessions: Session[]; workspaces: Workspace[]; audit: AuditLog[] };
type Preview = { client: string; path: string; before: string; after: string; revision: string; remove: boolean };
const clients = [{ id: 'codex', label: 'Codex' }, { id: 'claude', label: 'Claude Code' }, { id: 'cursor', label: 'Cursor' }];

export default function MCPSettings({ active = true }: { active?: boolean }) {
  const [status, setStatus] = useState<Status>();
  const [preview, setPreview] = useState<Preview>();
  const [sessionId, setSessionId] = useState('');
  const [selection, setSelection] = useState('');
  const [schema, setSchema] = useState('');
  const [release, setRelease] = useState(false);
  const database = status?.databases?.find(db => db.id + '/' + db.database === selection);

  function toggleForm(key: string) {
    setSessionId(sessionId === key ? '' : key);
    setWorkspaceId(''); setSelection(''); setSchema(''); setDirectory(''); setWrite(false); setRelease(false);
  }
  const [workspaceId, setWorkspaceId] = useState('');
  const [directory, setDirectory] = useState('');
  const [write, setWrite] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [message, setMessage] = useState('');

  useEffect(() => {
    if (!active) return;
    let mounted = true;
    const refresh = async () => {
      try { const result = await Wails.GetMCPStatus(); if (mounted) setStatus(result); }
      catch (err) { if (mounted) setError(diagnostic(err)); }
    };
    void refresh();
    const timer = window.setInterval(refresh, 2000);
    return () => { mounted = false; window.clearInterval(timer); };
  }, [active]);

  async function run(action: () => Promise<unknown>, feedback = '') {
    setBusy(true); setError(''); setMessage('');
    try { await action(); setStatus(await Wails.GetMCPStatus()); setMessage(feedback); }
    catch (err) { setError(diagnostic(err)); }
    finally { setBusy(false); }
  }

  return <section className="settings-card mcp-settings" aria-labelledby="mcp-title">
    <div className="settings-heading">
      <div><h2 id="mcp-title">{t('本地 MCP Server')}</h2><p>{t('桌面运行时提供 STDIO 工具。每个会话需单独授权，变更仍需桌面审批。')}</p></div>
      <label className="settings-toggle"><input type="checkbox" checked={status?.enabled ?? false} disabled={!status || busy}
        onChange={e => void run(() => Wails.SetMCPEnabled(e.target.checked))} />{t('启用本地 MCP')}</label>
    </div>
    <h3>{t('客户端配置')}</h3>
    {clients.map(client => <div className="mcp-row" key={client.id}>
      <strong>{client.label}</strong>
      <div className="mcp-actions">
        <button className="btn btn-ghost" disabled={busy} onClick={() => { setPreview(undefined); void run(async () => setPreview(await Wails.PreviewMCPConfig(client.id, false))); }}>{t('预览写入')}</button>
        <button className="btn btn-ghost" disabled={busy} onClick={() => { setPreview(undefined); void run(async () => setPreview(await Wails.PreviewMCPConfig(client.id, true))); }}>{t('预览撤回')}</button>
      </div>
    </div>)}
    <button className="btn btn-ghost" disabled={busy} onClick={() => void run(Wails.CopyMCPConfig, t('配置已复制'))}>{t('复制通用配置')}</button>
    {preview && <div className="mcp-preview">
      <strong>{preview.path}</strong>
      <div className="mcp-diff"><div><span>{t('变更前')}</span><pre>{preview.before}</pre></div><div><span>{t('变更后')}</span><pre>{preview.after}</pre></div></div>
      <div className="mcp-actions"><button className="btn btn-primary" disabled={busy} onClick={() => void run(async () => { await Wails.ApplyMCPConfig(preview); setPreview(undefined); }, t('已保存'))}>{preview.remove ? t('确认撤回') : t('确认写入')}</button>
        <button className="btn btn-ghost" disabled={busy} onClick={() => setPreview(undefined)}>{t('取消')}</button></div>
    </div>}
    {status?.enabled && <>
      <h3>{t('活动会话')}</h3>
      {!status.sessions.length && <p>{t('等待客户端连接。请重新加载客户端 MCP 配置。')}</p>}
      {status.sessions.map(session => <div key={session.id} className="mcp-session">
        <div className="mcp-row"><div>{session.client?.name && <strong>{session.client.name} {session.client.version}</strong>}<p><code>{session.id}</code></p><p>{new Date(session.started).toLocaleString()}</p></div><button className="btn btn-ghost" disabled={busy} onClick={() => void run(() => Wails.RevokeMCPSession(session.id))}>{t('撤销会话')}</button></div>
        <strong>{t('已授权资源')}</strong>
        {!session.resources?.length && <p>{t('未授权')}</p>}
        {(session.resources ?? []).map(resource => <div key={resource.handle} className="mcp-resource">
          <div className="mcp-row">
            <div>{status.workspaces.find(w => w.serverId === resource.serverId)?.alias ?? resource.serverId} · {resource.account}
              <p>{resource.kind === 'workspace' ? t('服务器') : resource.resourceId}</p>
              {resource.pairedWith && <p>{t('配对远程目录')} · {session.resources.find(r => r.handle === resource.pairedWith)?.resourceId}</p>}
              <small>{resource.kind === 'mcp_job' ? t('仅查看日志和申请取消') :
                resource.kind === 'mcp_shell' ? (resource.elevate ? t('Shell · 任意命令与提权需分别审批') : t('Shell · 仅固定命令')) :
                resource.writable ? t('变更需审批') : t('只读模式')}{resource.release && ' · ' + t('受管发布')}
                {resource.expiresAt && ' · ' + t('到期时间') + ' ' + new Date(resource.expiresAt).toLocaleString()}</small>
              <p><small>{resource.tools?.join(', ')}</small></p>
            </div>
            <div className="mcp-actions">
              {resource.kind === 'remote_directory' && <button className="btn btn-ghost" disabled={busy} aria-expanded={sessionId === resource.handle}
                onClick={() => toggleForm(resource.handle)}>{t('配对本机目录')}</button>}
              <button className="btn btn-ghost" disabled={busy} onClick={() => void run(() => Wails.RevokeMCPResource(session.id, resource.handle))}>{t('撤销授权')}</button>
            </div>
          </div>
          {resource.kind === 'remote_directory' && sessionId === resource.handle && <div className="mcp-grant">
            <p>{t('仅与此远程目录比较文件。配对随远程授权到期或撤销。')}</p>
            {resource.writable && <label className="settings-toggle"><input type="checkbox" checked={write} onChange={e => { setWrite(e.target.checked); setRelease(false); }} />{t('允许申请双向同步（逐次审批）')}</label>}
            {resource.release && write && <ReleaseOption checked={release} onChange={setRelease} />}
            <button className="btn btn-primary" disabled={busy} onClick={() => void run(async () => {
              await Wails.PickAndGrantMCPLocalDirectory(session.id, resource.handle, write, release); setSessionId('');
            })}>{t('选择并授权本机目录')}</button>
          </div>}
        </div>)}
        <div className="mcp-actions">
          <button className="btn btn-ghost" disabled={busy} aria-expanded={sessionId === session.id} onClick={() => toggleForm(session.id)}>{t('授权服务器')}</button>
          <button className="btn btn-ghost" disabled={busy} aria-expanded={sessionId === 'shell-' + session.id} onClick={() => toggleForm('shell-' + session.id)}>{t('授权 Shell 与后台作业')}</button>
          <button className="btn btn-ghost" disabled={busy} aria-expanded={sessionId === 'db-' + session.id} onClick={() => toggleForm('db-' + session.id)}>{t('授权数据库')}</button>
        </div>
        {sessionId === 'shell-' + session.id && <ProcessGrant workspaces={status.workspaces} busy={busy}
          onGrant={(workspace, job, elevate) => void run(async () => {
            await Wails.GrantMCPProcess(session.id, workspace, job, elevate);
            setSessionId('');
          })} />}
        {sessionId === session.id && <form className="mcp-grant" onSubmit={e => {
          e.preventDefault();
          void run(async () => { await Wails.GrantMCPDirectory(session.id, workspaceId, directory.trim(), write, release); setSessionId(''); });
        }}>
          <p>{t('选择已连接的服务器，授权有效期为一小时。')}</p>
          {!status.workspaces.length && <p>{t('请先连接服务器。')}</p>}
          {status.workspaces.map(workspace => <label className="mcp-workspace" key={workspace.id}><input type="radio" name="mcp-workspace" checked={workspaceId === workspace.id}
            onChange={() => { setWorkspaceId(workspace.id); setDirectory(''); setWrite(false); setRelease(false); }} />{workspace.alias} · {workspace.account} <small>{workspace.id}</small></label>)}
          <label className="field"><span className="field-label">{t('远程目录（可选）')}</span><input className="input" value={directory} onChange={e => { setDirectory(e.target.value); setWrite(false); setRelease(false); }} placeholder="/var/log" /></label>
          {directory.trim() && directory.trim() !== '/' && <label className="settings-toggle"><input type="checkbox" checked={write} onChange={e => { setWrite(e.target.checked); setRelease(false); }} />{t('允许申请目录变更（逐次审批）')}</label>}
          {write && <ReleaseOption checked={release} onChange={setRelease} />}
          <button className="btn btn-primary" type="submit" disabled={busy || !status.workspaces.some(w => w.id === workspaceId)}>{t('授予权限')}</button>
        </form>}
        {sessionId === 'db-' + session.id && <form className="mcp-grant" onSubmit={e => {
          e.preventDefault();
          if (!database || !schema || database.readOnly === write) return;
          void run(async () => {
            await Wails.GrantMCPDatabase(session.id, database.workspaceId, database.connectionId, database.id, database.database, schema, write);
            setSessionId('');
          });
        }}>
          <p>{t('选择已打开的 PostgreSQL 或 MySQL 8 数据库，授权有效期为一小时。')}</p>
          <Dropdown aria-label={t('数据库连接')} value={database ? selection : ''} disabled={!status.databases?.length} onValueChange={value => {
            setSelection(value); setSchema(''); setWrite(false);
          }}>
            <option value="" disabled>{t('选择数据库')}</option>
            {(status.databases ?? []).map(db => <option key={db.id + '/' + db.database} value={db.id + '/' + db.database}>
              {db.name} · {db.engine} · {db.database} · {db.account} · {db.workspaceId}
            </option>)}
          </Dropdown>
          {database && <p>{database.name} · {database.database} · {database.account} · {database.workspaceId}</p>}
          <label className="field"><span className="field-label">{t('数据库范围（Schema）')}</span>
            <input className="input" required disabled={!database} value={schema} pattern="[A-Za-z_][A-Za-z0-9_]{0,62}" onChange={e => { setSchema(e.target.value); setWrite(false); }} />
          </label>
          {database?.engine === 'mysql' && <p>{t('MySQL 的 Schema 必须与数据库名相同。')}</p>}
          {database && (database.readOnly ? <p>{t('只读连接')}</p> : <label className="settings-toggle">
            <input type="checkbox" checked={write} onChange={e => setWrite(e.target.checked)} />{t('允许申请数据库变更（逐次审批）。仅查询请改选只读连接。')}
          </label>)}
          <button className="btn btn-primary" type="submit" disabled={busy || !database || !schema || database.readOnly === write || (database.engine === 'mysql' && schema !== database.database)}>{t('授予权限')}</button>
        </form>}
      </div>)}
    </>}
    <details className="mcp-audit"><summary>{t('MCP 审计')} ({status?.audit?.length ?? 0})</summary>
      {(status?.audit ?? []).map(row => <div key={row.id}><strong>{row.action} · {row.result}</strong><small>{new Date(row.time).toLocaleString()} · {row.serverName}</small><pre>{row.detail}</pre></div>)}
    </details>
    {!!error && <p role="alert" className="settings-save-error">{error}</p>}
    {!!message && <p role="status" className="tone-ok">{message}</p>}
  </section>;
}

function ReleaseOption({ checked, onChange }: { checked: boolean; onChange: (value: boolean) => void }) {
  return <label className="settings-toggle"><input type="checkbox" checked={checked} onChange={e => onChange(e.target.checked)} />
    {t('允许申请受管发布（可重载 Nginx 或重启容器，逐次审批）')}
  </label>;
}

function ProcessGrant({ workspaces, busy, onGrant }: {
  workspaces: Workspace[];
  busy: boolean;
  onGrant: (workspace: string, job: string, elevate: boolean) => void;
}) {
  const [workspace, setWorkspace] = useState('');
  const [resume, setResume] = useState(false);
  const [job, setJob] = useState('');
  const [elevate, setElevate] = useState(false);
  const selected = workspaces.find(w => w.id === workspace);
  const needsElevation = selected?.account === 'root' && !resume;
  const ready = selected && (!needsElevation || elevate) && (!resume || /^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/.test(job.trim()));
  return <form className="mcp-grant" onSubmit={e => {
    e.preventDefault();
    if (ready && !busy) onGrant(workspace, resume ? job.trim() : '', !resume && elevate);
  }}>
    <p>{t('授权有效期一小时。撤权会阻止后续操作，已启动的后台作业可能继续运行。')}</p>
    {!workspaces.length && <p>{t('请先连接服务器。')}</p>}
    {workspaces.map(w => <label className="mcp-workspace" key={w.id}>
      <input type="radio" name="mcp-shell-workspace" checked={workspace === w.id} onChange={() => {
        setWorkspace(w.id); setJob(''); setElevate(false);
      }} />{w.alias} · {w.account} <small>{w.id}</small>
    </label>)}
    <label className="settings-toggle"><input type="checkbox" checked={resume} onChange={e => {
      setResume(e.target.checked); setJob(''); setElevate(false);
    }} />{t('仅重连指定后台作业')}</label>
    {resume ? <>
      <p>{t('核对原会话的审计记录后，填写启动时的作业 ID。新会话仅可查看该作业日志和申请取消。')}</p>
      <label className="field"><span className="field-label">{t('作业 ID')}</span>
        <input className="input" required value={job} onChange={e => setJob(e.target.value)} placeholder="UUID" />
      </label>
    </> : <>
      <p>{t('默认仅允许 pwd、/usr/bin/id、/usr/bin/uname -a。每次执行和取消都需审批。')}</p>
      {needsElevation && <p>{t('root 账号执行任何命令均需单独审批提权风险。')}</p>}
      <label className="settings-toggle"><input type="checkbox" checked={elevate} disabled={!workspace}
        onChange={e => setElevate(e.target.checked)} />{t('允许申请任意命令、写入与提权（逐次单独审批）')}</label>
    </>}
    <button className="btn btn-primary" type="submit" disabled={busy || !ready}>{resume ? t('授权重连') : t('授予权限')}</button>
  </form>;
}
