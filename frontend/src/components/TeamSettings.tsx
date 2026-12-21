import { useEffect, useRef, useState } from 'react';
import * as WailsApp from '../../wailsjs/go/main/App';
import { team } from '../../wailsjs/go/models';
import type { service } from '../../wailsjs/go/models';
import { App, OpsMemory } from '../api';
import { diagnostic, t } from '../i18n';
import type { ServerWithKeys } from '../types';
import { useConfirmation } from './ConfirmationDialog';
import CopyButton from './CopyButton';
import Dropdown from './Dropdown';
import './teamSettings.css';

const view = 1, operate = 2, approve = 4, audit = 8;
const permissions = [[view, '查看知识'], [operate, '操作共享'], [approve, '审批共享'], [audit, '查看审计']] as const;
const actions: Record<string, string> = {
  knowledge: '查看知识', 'knowledge-versions': '查看共享版本', publish: '发布或申请共享', stop: '停止共享', execute: '执行已批准的发布',
  approve: '批准', reject: '拒绝', 'create-project': '新建共享项目', 'set-member': '更新成员权限', 'set-policy': '更新分权策略',
};
const results: Record<string, string> = {
  ok: '成功', forbidden: '权限不足', conflict: '版本冲突', self_approval: '禁止自批',
  invalid_approval: '审批失效', invalid: '请求无效',
};

function request(input: Partial<team.Request>) {
  return WailsApp.TeamRequest(new team.Request(input));
}

export default function TeamSettings() {
  const [connection, setConnection] = useState<service.TeamConnection>();
  const [endpoint, setEndpoint] = useState('');
  const [projects, setProjects] = useState<team.Project[]>([]);
  const [owner, setOwner] = useState(false);
  const [selected, setSelected] = useState('');
  const [name, setName] = useState('');
  const [busy, setBusy] = useState(true);
  const [error, setError] = useState('');
  const project = projects.find(item => item.id === selected) ?? projects[0];

  async function refresh(preferred?: string) {
    const response = await request({ action: 'projects' });
    setOwner(response.owner);
    setProjects(response.projects ?? []);
    if (preferred) setSelected(preferred);
  }

  useEffect(() => {
    let current = true;
    WailsApp.GetTeamConnection(false).then(async value => {
      if (!current) return;
      setConnection(value);
      setEndpoint(value.endpoint);
      if (!value.endpoint || !value.identity) return;
      const response = await request({ action: 'projects' });
      if (current) {
        setProjects(response.projects ?? []);
        setOwner(response.owner);
      }
    }).catch(err => { if (current) setError(diagnostic(err)); })
      .finally(() => { if (current) setBusy(false); });
    return () => { current = false; };
  }, []);

  async function run(action: () => Promise<void>) {
    setBusy(true);
    setError('');
    try { await action(); } catch (err) { setError(diagnostic(err)); } finally { setBusy(false); }
  }

  return <section className="settings-card team-settings" aria-labelledby="team-settings-title">
    <div className="settings-heading">
      <div>
        <h2 id="team-settings-title">{t('团队知识与审批')}</h2>
        <p>{t('连接团队自管的 HTTPS 服务，按项目共享脱敏摘要。')}</p>
      </div>
      {connection?.endpoint && <button className="btn btn-sm" disabled={busy} onClick={() => void run(async () => {
        await WailsApp.DisconnectTeam();
        setConnection({ endpoint: '', identity: connection.identity });
        setProjects([]);
        setSelected('');
        setOwner(false);
      })}>{t('断开连接')}</button>}
    </div>
    {error && <p role="alert" className="settings-save-error">{error}</p>}
    {connection?.identity ? <div className="team-identity">
      <span>{t('我的公开身份')}</span><code>{connection.identity}</code>
      <CopyButton text={connection.identity} />
    </div> : <div className="team-actions">
      <button className="btn btn-sm" disabled={busy} onClick={() => void run(async () => {
        setConnection(await WailsApp.GetTeamConnection(true));
      })}>{t('生成公开身份')}</button><p>{t('请将公开身份交给团队管理员。')}</p>
    </div>}
    {!connection?.endpoint ? <form className="team-line" onSubmit={event => {
      event.preventDefault();
      void run(async () => { setConnection(await WailsApp.ConnectTeam(endpoint)); await refresh(); });
    }}>
      <label className="field"><span className="field-label">{t('团队服务地址')}</span>
        <input className="input" value={endpoint} required placeholder="https://team.example.com"
          onChange={event => setEndpoint(event.target.value)} />
      </label>
      <button className="btn btn-primary" disabled={busy || !connection?.identity}>{t('连接团队服务')}</button>
    </form> : <>
      <div className="team-actions"><code>{connection.endpoint}</code>
        <button className="btn btn-sm" disabled={busy} onClick={() => void run(() => refresh())}>{t('刷新项目')}</button>
      </div>
      {owner && <form className="team-line" onSubmit={event => {
        event.preventDefault();
        void run(async () => { const response = await request({ action: 'create-project', name: name.trim() }); setName(''); await refresh(response.id); });
      }}>
        <label className="field"><span className="field-label">{t('共享项目名称')}</span>
          <input className="input" required maxLength={240} value={name} onChange={event => setName(event.target.value)} />
        </label>
        <button className="btn" disabled={busy}>{t('新建共享项目')}</button>
      </form>}
      {project ? <>
        <label className="field team-project-field"><span className="field-label">{t('共享项目')}</span>
          <Dropdown aria-label={t('共享项目')} disabled={busy} value={project.id} onValueChange={setSelected}>
            {projects.map(item => <option key={item.id} value={item.id}>{item.name}</option>)}
          </Dropdown>
        </label>
        <TeamProject key={project.id + ':' + project.permissions} project={project} identity={connection.identity} owner={owner} refreshProject={refresh} />
      </> : !busy && <p>{t('当前身份没有可访问的共享项目。')}</p>}
    </>}
  </section>;
}

type Draft = { target: string; revision: number; title: string; summary: string };

function TeamProject({ project, identity, owner, refreshProject }: {
  project: team.Project; identity: string; owner: boolean; refreshProject(): Promise<void>;
}) {
  const { permissions: allowed } = project;
  const send = (input: Partial<team.Request>) => request({ ...input, project: project.id });
  const [knowledge, setKnowledge] = useState<team.Knowledge[]>([]);
  const [proposals, setProposals] = useState<team.Proposal[]>([]);
  const [members, setMembers] = useState<team.Member[]>([]);
  const [events, setEvents] = useState<team.AuditEvent[]>([]);
  const [member, setMember] = useState(new team.Member({ id: '', name: '', permissions: view, version: 0 }));
  const [actor, setActor] = useState('');
  const [auditLoaded, setAuditLoaded] = useState(false);
  const [editor, setEditor] = useState<Draft | 'local'>();
  const [busy, setBusy] = useState(true);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const confirm = useConfirmation();

  async function refresh(current = () => true) {
    const [shared, pending, roster] = await Promise.all([
      allowed & view ? send({ action: 'knowledge' }) : allowed & operate ? send({ action: 'knowledge-versions' }) : undefined,
      allowed & (operate | approve) ? send({ action: 'proposals' }) : undefined,
      owner ? send({ action: 'members' }) : undefined,
    ]);
    if (!current()) return;
    setKnowledge(shared?.knowledge ?? []);
    setProposals(pending?.proposals ?? []);
    setMembers(roster?.members ?? []);
  }

  useEffect(() => {
    let current = true;
    refresh(() => current).catch(err => { if (current) setError(diagnostic(err)); })
      .finally(() => { if (current) setBusy(false); });
    return () => { current = false; };
  }, []);

  async function mutate(input: Partial<team.Request>, success = '已保存') {
    setBusy(true);
    setError('');
    setNotice('');
    try {
      const result = await send(input);
      setNotice(t(result.id && input.action === 'publish' ? '已提交分权审批' : success));
      setEditor(undefined);
      if (input.action === 'set-member') setMember(new team.Member({ id: '', name: '', permissions: view, version: 0 }));
      if (input.action === 'set-policy') await refreshProject();
      await refresh();
    } catch (err) {
      setError(diagnostic(err));
    } finally { setBusy(false); }
  }

  async function queryAudit(before = 0) {
    setBusy(true);
    setError('');
    try {
      const response = await send({ action: 'audit', actor: actor.trim(), before });
      setEvents(response.audit ?? []);
      setAuditLoaded(true);
    } catch (err) { setError(diagnostic(err)); } finally { setBusy(false); }
  }

  return <div className="team-project">
    <div className="team-actions">
      <span className="team-policy">{t(project.separation ? '分权审批已开启' : '分权审批已关闭')}</span>
      {owner && <button className="btn btn-sm" disabled={busy} onClick={async () => {
        const label = project.separation ? '关闭分权审批' : '开启分权审批';
        if (await confirm({ title: t(label), actionLabel: t(label), message: t('策略变更会撤销当前未执行的申请与批准。') }))
          void mutate({ action: 'set-policy', separation: !project.separation, revision: project.version });
      }}>{t(project.separation ? '关闭分权审批' : '开启分权审批')}</button>}
      <button className="btn btn-sm" disabled={busy} onClick={async () => {
        setBusy(true); setError('');
        try { await refreshProject(); await refresh(); } catch (err) { setError(diagnostic(err)); } finally { setBusy(false); }
      }}>{t('刷新共享项目')}</button>
    </div>
    {error && <p className="settings-save-error" role="alert">{error}</p>}
    {notice && <p role="status">{notice}</p>}
    {!!(allowed & (view | operate)) && <div className="team-block">
      <div className="settings-heading"><h3>{t('共享知识')}</h3>
        {!!(allowed & operate) && <button className="btn btn-primary btn-sm" disabled={busy}
          onClick={() => { setError(''); setEditor('local'); }}>{t('选择本地知识')}</button>}
      </div>
      <>
        {!knowledge.some(item => !item.stopped) && <p>{t('这个项目还没有共享知识。')}</p>}
        {knowledge.filter(item => !item.stopped).map(item => <article key={item.id} className="team-record">
          <div className="settings-heading"><strong>{item.title || item.id}</strong><code>v{item.revision}</code></div>
          {item.summary && <p className="team-summary">{item.summary}</p>}
          {!!(allowed & operate) && <div className="team-actions">
            <button className="btn btn-sm" disabled={busy} onClick={() => {
              setError(''); setEditor({ target: item.id, revision: item.revision, title: item.title, summary: item.summary });
            }}>{t('修订摘要')}</button>
            <button className="btn btn-sm" disabled={busy} onClick={async () => {
              if (await confirm({ title: t('停止共享'), actionLabel: t('停止共享'), danger: true,
                message: t('停止共享“{0}”后，成员将无法再从团队服务读取这份摘要。', item.title || item.id) }))
                void mutate({ action: 'stop', target: item.id, revision: item.revision }, '已停止共享');
            }}>{t('停止共享')}</button>
          </div>}
        </article>)}
      </>
    </div>}
    {!!(allowed & (operate | approve)) && (project.separation || proposals.length > 0) && <div className="team-block">
      <h3>{t('分权审批')}</h3>
      {!proposals.length && <p>{t('当前没有待处理的共享申请。')}</p>}
      {proposals.map(item => {
        const own = item.requester === identity;
        const target = { target: item.target, revision: item.revision, proposal: item.id };
        return <article key={item.id} className="team-record">
          <div className="settings-heading"><strong>{item.title}</strong><span>{t(item.status === 'approved' ? '已批准' : '待审批')}</span></div>
          <p className="team-summary">{item.summary}</p>
          <div className="team-proof"><span>{t('目标与版本')}</span><code>{item.target} · v{item.revision}</code></div>
          <div className="team-proof"><span>{t('申请人')}</span><code>{item.requester}</code></div>
          {item.approver && <div className="team-proof"><span>{t('审批人')}</span><code>{item.approver}</code></div>}
          <p>{t('有效期至 {0}', new Date(item.expires * 1000).toLocaleString())}</p>
          <div className="team-actions">
            {!own && item.status === 'pending' && !!(allowed & approve) && <>
              <button className="btn btn-primary btn-sm" disabled={busy} onClick={() => void mutate({ action: 'approve', ...target }, '已批准')}>{t('批准')}</button>
              <button className="btn btn-sm" disabled={busy} onClick={() => void mutate({ action: 'reject', ...target }, '已拒绝申请')}>{t('拒绝')}</button>
            </>}
            {own && item.status === 'approved' && !!(allowed & operate) && <button className="btn btn-primary btn-sm" disabled={busy}
              onClick={() => void mutate({ action: 'execute', ...target }, '已发布共享摘要')}>{t('执行已批准的发布')}</button>}
          </div>
        </article>;
      })}
    </div>}
    {owner && <div className="team-block">
      <h3>{t('成员与权限')}</h3>
      {members.map(row => <div className="team-member" key={row.id}>
        <div><strong>{row.name}</strong><code>{row.id}</code><p>{permissions.filter(([bit]) => (row.permissions & bit) !== 0).map(([, label]) => t(label)).join(' · ') || t('已撤权')}</p></div>
        <button className="btn btn-sm" disabled={busy} onClick={() => setMember(row)}>{t('编辑权限')}</button>
      </div>)}
      <form className="team-form" onSubmit={event => {
        event.preventDefault();
        void mutate({ action: 'set-member', target: member.id.trim(), revision: member.version,
          member: new team.Member({ ...member, id: member.id.trim(), name: member.name.trim() }) });
      }}>
        <label className="field"><span className="field-label">{t('成员公开身份')}</span>
          <input className="input mono" required maxLength={43} readOnly={member.version > 0} value={member.id}
            onChange={event => setMember({ ...member, id: event.target.value })} />
        </label>
        <label className="field"><span className="field-label">{t('成员名称')}</span>
          <input className="input" required maxLength={120} value={member.name} onChange={event => setMember({ ...member, name: event.target.value })} />
        </label>
        <div className="team-actions" role="group" aria-label={t('项目权限')}>
          {permissions.map(([bit, label]) => <label className="settings-toggle" key={bit}>
            <input type="checkbox" checked={!!(member.permissions & bit)} onChange={() => setMember({ ...member, permissions: member.permissions ^ bit })} />{t(label)}
          </label>)}
        </div>
        <div className="team-actions">
          <button className="btn btn-sm" disabled={busy}>{t('保存成员权限')}</button>
          {member.version > 0 && <>
            <button type="button" className="btn btn-sm" disabled={busy || !member.permissions} onClick={() => void mutate({
              action: 'set-member', target: member.id, revision: member.version, member: new team.Member({ ...member, permissions: 0 }),
            }, '已撤权')}>{t('撤销全部权限')}</button>
            <button type="button" className="btn btn-sm" disabled={busy} onClick={() => setMember(new team.Member({ id: '', name: '', permissions: view, version: 0 }))}>{t('添加另一名成员')}</button>
          </>}
        </div>
      </form>
    </div>}
    {!!(allowed & audit) && <div className="team-block">
      <h3>{t('项目审计')}</h3>
      <form className="team-line" onSubmit={event => { event.preventDefault(); void queryAudit(); }}>
        <label className="field"><span className="field-label">{t('按成员公开身份筛选')}</span>
          <input className="input mono" value={actor} onChange={event => { setActor(event.target.value); setAuditLoaded(false); setEvents([]); }} />
        </label>
        <button className="btn" disabled={busy}>{t('查询审计')}</button>
      </form>
      {auditLoaded && events.length === 0 && <p>{t('没有匹配的审计记录。')}</p>}
      {events.map(event => <article className="team-record" key={event.id}>
        <div className="settings-heading"><strong>{t(actions[event.action] ?? event.action)} · {t(results[event.result] ?? event.result)}</strong>
          <time>{new Date(event.time * 1000).toLocaleString()}</time></div>
        <div className="team-proof"><span>{t('操作人')}</span><code>{event.actor}</code></div>
        {event.target && <div className="team-proof"><span>{t('目标与版本')}</span><code>{event.target} · v{event.revision}</code></div>}
        {event.proposal && <div className="team-proof"><span>{t('申请编号')}</span><code>{event.proposal}</code></div>}
      </article>)}
      {events.length === 100 && <button className="btn btn-sm" disabled={busy} onClick={() => void queryAudit(events[99].id)}>{t('较早的记录')}</button>}
    </div>}
    {editor && <TeamKnowledgeEditor projectName={project.name} knowledge={knowledge} draft={editor} busy={busy} error={error}
      close={() => setEditor(undefined)} publish={value => void mutate({ action: 'publish', ...value }, '已发布共享摘要')}
      separates={project.separation} />}
  </div>;
}

function TeamKnowledgeEditor({ projectName, knowledge, draft, busy, error, close, publish, separates }: {
  projectName: string; knowledge: team.Knowledge[]; draft: Draft | 'local'; busy: boolean; error: string;
  close(): void; publish(value: Draft): void; separates: boolean;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [servers, setServers] = useState<ServerWithKeys[]>([]);
  const [server, setServer] = useState('');
  const [localProject, setLocalProject] = useState(projectName);
  const [matches, setMatches] = useState<Awaited<ReturnType<typeof OpsMemory.search>>>([]);
  const [value, setValue] = useState<Draft>(draft === 'local' ? { target: '', revision: 0, title: '', summary: '' } : draft);
  const [preview, setPreview] = useState<Draft>();
  const [localError, setLocalError] = useState('');
  const [loading, setLoading] = useState(false);
  const [searched, setSearched] = useState(false);
  const editable = !busy && !loading;

  useEffect(() => { if (!dialog.current?.open) dialog.current?.showModal(); }, []);
  useEffect(() => {
    if (draft !== 'local') return;
    let current = true;
    App.ListServers().then(rows => { if (current) setServers(rows); }).catch(err => { if (current) setLocalError(diagnostic(err)); });
    return () => { current = false; };
  }, [draft]);

  function changeSource() {
    setMatches([]);
    setSearched(false);
    setValue({ target: '', revision: 0, title: '', summary: '' });
  }

  async function loadMemories() {
    setLoading(true);
    setLocalError('');
    try {
      const entries = await OpsMemory.search({ project: localProject.trim(), serverId: server }, '');
      setMatches(entries);
      setSearched(true);
    } catch (err) { setLocalError(diagnostic(err)); } finally { setLoading(false); }
  }

  async function showPreview() {
    setLoading(true);
    setLocalError('');
    try {
      const [title, summary] = await Promise.all([WailsApp.PreviewTeamText(value.title), WailsApp.PreviewTeamText(value.summary)]);
      setPreview({ ...value, title, summary });
    } catch (err) { setLocalError(diagnostic(err)); } finally { setLoading(false); }
  }

  return <dialog className="file-action-dialog team-editor" ref={dialog} aria-labelledby="team-editor-title"
    onCancel={event => { event.preventDefault(); if (editable) close(); }}>
    <form className="team-form" onSubmit={event => {
      event.preventDefault();
      if (preview) publish(preview);
      else void showPreview();
    }}>
      <h2 id="team-editor-title">{t(draft === 'local' ? '从本地知识准备共享摘要' : '修订摘要')}</h2>
      <p>{t('共享到 {0}。请只填写可共享的标题和摘要。', projectName)}</p>
      {(localError || error) && <p role="alert" className="settings-save-error">{localError || error}</p>}
      {!preview && draft === 'local' && <>
        <label className="field"><span className="field-label">{t('本地运维记忆项目')}</span>
          <input className="input" required value={localProject} disabled={!editable} onChange={event => { setLocalProject(event.target.value); changeSource(); }} />
        </label>
        <label className="field"><span className="field-label">{t('本地主机')}</span>
          <Dropdown aria-label={t('本地主机')} value={server} disabled={!editable} onValueChange={id => { setServer(id); changeSource(); }}>
            <option value="" disabled>{t('选择本地主机')}</option>
            {servers.map(item => <option value={item.id} key={item.id}>{item.alias}</option>)}
          </Dropdown>
        </label>
        <div><button type="button" className="btn btn-sm" disabled={!editable || !server || !localProject.trim()} onClick={() => void loadMemories()}>{t('查找本地知识')}</button></div>
        {searched && matches.length === 0 && <p>{t('这个项目和主机没有本地运维记忆。')}</p>}
        {matches.length > 0 && <label className="field"><span className="field-label">{t('本地知识')}</span>
          <Dropdown aria-label={t('本地知识')} value={value.target} disabled={!editable} onValueChange={id => {
            const entry = matches.find(item => item.id === id);
            if (entry) setValue({ target: id, title: entry.title, summary: '', revision: knowledge.find(item => item.id === id)?.revision ?? 0 });
          }}>
            <option value="" disabled>{t('选择要共享的条目')}</option>
            {matches.map(item => <option key={item.id} value={item.id}>{item.title}</option>)}
          </Dropdown>
        </label>}
        {value.target && <details><summary>{t('查看本地条目')}</summary>
          <p className="team-summary">{matches.find(item => item.id === value.target)?.content}</p></details>}
      </>}
      {!preview && value.target && <>
        <label className="field"><span className="field-label">{t('共享标题')}</span>
          <input className="input" required maxLength={240} value={value.title} disabled={!editable}
            onChange={event => setValue({ ...value, title: event.target.value })} />
        </label>
        <label className="field"><span className="field-label">{t('共享摘要')}</span>
          <textarea className="input" required maxLength={4096} rows={4} value={value.summary} disabled={!editable}
            onChange={event => setValue({ ...value, summary: event.target.value })} />
        </label>
      </>}
      {preview && <article className="team-record" aria-label={t('发布预览')}>
        <strong>{preview.title}</strong><p className="team-summary">{preview.summary}</p>
        <div className="team-proof"><span>{t('目标与版本')}</span><code>{preview.target} · v{preview.revision}</code></div>
      </article>}
      <div className="team-actions">
        <button type="button" className="btn" disabled={!editable} onClick={close}>{t('取消')}</button>
        {preview && <button type="button" className="btn" disabled={!editable} onClick={() => setPreview(undefined)}>{t('返回编辑')}</button>}
        <button type="submit" className="btn btn-primary" disabled={!editable || !value.target || !value.title.trim() || !value.summary.trim()}>
          {t(preview ? (separates ? '提交审批' : '发布共享摘要') : '预览脱敏摘要')}
        </button>
      </div>
    </form>
  </dialog>;
}
