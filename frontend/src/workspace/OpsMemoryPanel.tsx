import { useEffect, useRef, useState } from 'react';
import type { service, store } from '../../wailsjs/go/models';
import { OpsMemory } from '../api';
import { diagnostic, t } from '../i18n';
import './OpsMemoryPanel.css';

const kinds = {
  environment: '环境', relationship: '服务关系', incident: '历史故障', procedure: '常用步骤', note: '备注',
};

function newEntry(): store.OpsMemory {
  const now = new Date();
  const observedOn = new Date(now.getTime() - now.getTimezoneOffset() * 60_000).toISOString().slice(0, 10);
  return { id: '', title: '', kind: 'incident', source: '', content: '', observedOn, reviewOn: '', revision: 0, needsReview: false };
}

export function isBackupRuleRequest(goal: string) {
  return /^(?:(?:请|帮我)?(?:记住|设置)[：:\s]*)?在?生产(?:环境)?(?:发布|部署)(?:前|之前)[，,\s]*(?:必须|务必|一定要|要)先?(?:完成)?备份[。！!\s]*$/.test(goal.trim()) ||
    /^(?:remember[: ,]+)?(?:production (?:releases?|deployments?) must be backed up|(?:require )?(?:a )?(?:verified )?backup before production (?:releases?|deployments?))[.!]?$/i.test(goal.trim());
}

export function OpsMemoryPanel({ scope, host, selected, onSelect, onProject, requestRule, onBack }: {
  scope: store.OpsMemoryScope;
  host: string;
  selected: string[];
  onSelect(ids: string[]): void;
  onProject(project: string): void;
  requestRule: boolean;
  onBack(): void;
}) {
  const [project, setProject] = useState(scope.project);
  const [query, setQuery] = useState('');
  const [search, setSearch] = useState('');
  const [version, setVersion] = useState(0);
  const [entries, setEntries] = useState<store.OpsMemory[]>([]);
  const [draft, setDraft] = useState<store.OpsMemory>();
  const [forgetting, setForgetting] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [loading, setLoading] = useState(true);
  const [localOnly, setLocalOnly] = useState<boolean>();
  const [rule, setRule] = useState<store.OpsReleaseBackupRule | null>();
  const [preview, setPreview] = useState<service.OpsReleaseBackupPreview>();
  const startedPreview = useRef(false);
  const alive = useRef(true);
  const policy = useRef<HTMLElement>(null);
  const editor = useRef<HTMLFormElement>(null);

  useEffect(() => {
    alive.current = true;
    return () => { alive.current = false; };
  }, []);

  useEffect(() => {
    let current = true;
    setLoading(true);
    OpsMemory.search(scope, search).then(items => {
      if (current) setEntries(items ?? []);
    }).catch(err => { if (current) setError(diagnostic(err)); })
      .finally(() => { if (current) setLoading(false); });
    return () => { current = false; };
  }, [scope.project, scope.serverId, search, version]);

  useEffect(() => {
    let current = true;
    OpsMemory.rule(scope.serverId).then(active => {
      if (current) setRule(active ?? null);
    }).catch(err => { if (current) setError(diagnostic(err)); });
    return () => { current = false; };
  }, [scope.serverId]);

  useEffect(() => {
    let current = true;
    setLocalOnly(undefined);
    OpsMemory.localOnly(scope).then(value => {
      if (current) setLocalOnly(value);
    }).catch(err => { if (current) setError(diagnostic(err)); });
    return () => { current = false; };
  }, [scope.project, scope.serverId]);

  useEffect(() => {
    if (!requestRule || rule !== null || startedPreview.current) return;
    startedPreview.current = true;
    void run(async () => {
      const proposal = await OpsMemory.preview(scope, true);
      if (alive.current) setPreview(proposal);
    });
  }, [requestRule, rule]);

  useEffect(() => {
    if (preview) policy.current?.scrollIntoView?.({ block: 'nearest' });
  }, [preview]);

  useEffect(() => {
    if (draft) editor.current?.querySelector('input')?.focus();
  }, [draft?.id]);

  async function run(action: () => Promise<void>) {
    setError('');
    setBusy(true);
    try { await action(); }
    catch (err) { if (alive.current) setError(diagnostic(err)); }
    finally { if (alive.current) setBusy(false); }
  }

  return <section className="ai-conversation" aria-label={t('运维记忆')}>
    <header className="ai-heading">
      <strong>{t('运维记忆')}</strong>
      <button type="button" className="btn btn-sm btn-ghost" onClick={onBack}>{t('返回会话')}</button>
    </header>
    <div className="ops-memory-body">
      <form className="ops-memory-fields" onSubmit={event => {
        event.preventDefault();
        if (project.trim()) onProject(project.trim());
      }}>
        <strong>{host} · {scope.project}</strong>
        <label>{t('运维项目')} <input className="input" value={project} maxLength={80} required onChange={event => setProject(event.target.value)} /></label>
        <button className="btn btn-sm" disabled={busy || !project.trim() || project.trim() === scope.project}>{t('打开项目')}</button>
      </form>
      {error && <p role="alert" className="ai-error">{error}</p>}
      <section className="ops-memory-fields" aria-label={t('项目外发限制')}>
        <strong>{t('项目外发限制')}</strong>
        <p>{t('任一项目锁定后，整台主机仅可使用本机模型，现有 MCP 授权将撤销。解除后需重新授权。')}</p>
        <button type="button" className="btn btn-sm" aria-pressed={localOnly}
          disabled={busy || localOnly === undefined} onClick={() => void run(async () => {
            await OpsMemory.setLocalOnly(scope, !localOnly);
            if (alive.current) setLocalOnly(!localOnly);
          })}>{t(localOnly ? '解除本项目锁定' : '锁定本项目仅用本机模型')}</button>
      </section>
      <section className="ops-memory-fields" ref={policy} aria-label={t('生产发布规则')}>
        <strong>{t('生产发布规则')}</strong>
        {rule && <p>{t('发布前必须验证备份 · 已生效')} · <time dateTime={rule.confirmedAt}>{new Date(rule.confirmedAt).toLocaleString()}</time></p>}
        {rule !== undefined && !preview && <button type="button" className="btn btn-sm" disabled={busy} onClick={() => void run(async () => {
          const proposal = await OpsMemory.preview(scope, !rule);
          if (alive.current) setPreview(proposal);
        })}>{t(rule ? '预览撤销规则' : '预览生产发布备份规则')}</button>}
        {preview && <div className="ops-memory-fields ops-memory-preview" role="group" aria-label={t('规则预览')}>
          <strong>{t(preview.enable ? '发布前必须验证备份' : '撤销生产发布备份规则')}</strong>
          <p>{preview.scope.project} · {preview.alias} · {preview.host}:{preview.port}</p>
          <p>{t(preview.enable ? '规则对该主机的托管发布生效。Agent 任意命令执行将被停用。'
            : '将移除此主机的生产发布规则，Agent 命令恢复逐次审批。')}</p>
          <div className="ops-memory-actions">
            <button type="button" className="btn btn-sm btn-primary" disabled={busy} onClick={() => void run(async () => {
              const active = await OpsMemory.confirm(scope, preview.token);
              if (alive.current) { setRule(active ?? null); setPreview(undefined); }
            })}>{t(preview.enable ? '确认启用规则' : '确认撤销规则')}</button>
            <button type="button" className="btn btn-sm" disabled={busy} onClick={() => setPreview(undefined)}>{t('取消')}</button>
          </div>
        </div>}
      </section>
      <form className="ops-memory-fields" onSubmit={event => {
        event.preventDefault();
        const next = query.trim();
        if (next === search) setVersion(value => value + 1);
        else setSearch(next);
      }}>
        <label>{t('搜索运维记忆')} <input className="input" type="search" maxLength={150} value={query} onChange={event => setQuery(event.target.value)} /></label>
        <div className="ops-memory-actions">
          <button className="btn btn-sm">{t('搜索')}</button>
          <button type="button" className="btn btn-sm" disabled={busy || !!draft} onClick={() => setDraft(newEntry())}>{t('记住一条')}</button>
        </div>
      </form>
      {draft && <form ref={editor} className="ops-memory-fields ops-memory-preview" onSubmit={event => {
        event.preventDefault();
        void run(async () => {
          await OpsMemory.save(scope, draft);
          if (alive.current) { setDraft(undefined); setVersion(value => value + 1); }
        });
      }}>
        <label>{t('标题')} <input className="input" required maxLength={80} value={draft.title} onChange={event => setDraft({ ...draft, title: event.target.value })} /></label>
        <fieldset>
          <legend>{t('记忆类型')}</legend>
          <div className="ops-memory-actions">{Object.entries(kinds).map(([kind, label]) => <label key={kind}>
            <input type="radio" name="ops-memory-kind" value={kind} checked={kind === draft.kind} onChange={() => setDraft({ ...draft, kind })} />{' '}{t(label)}
          </label>)}</div>
        </fieldset>
        <label>{t('内容')} <textarea className="input" required maxLength={4096} value={draft.content} onChange={event => setDraft({ ...draft, content: event.target.value })} /></label>
        <label>{t('出处')} <input className="input" required maxLength={170} value={draft.source} onChange={event => setDraft({ ...draft, source: event.target.value })} /></label>
        <label>{t('记录日期')} <input className="input" type="date" required value={draft.observedOn} onChange={event => setDraft({ ...draft, observedOn: event.target.value })} /></label>
        <label>{t('复核日期（可选）')} <input className="input" type="date" min={draft.observedOn} value={draft.reviewOn} onChange={event => setDraft({ ...draft, reviewOn: event.target.value })} /></label>
        <div className="ops-memory-actions">
          <button className="btn btn-sm btn-primary" disabled={busy}>{t('保存')}</button>
          <button type="button" className="btn btn-sm" disabled={busy} onClick={() => setDraft(undefined)}>{t('取消')}</button>
        </div>
      </form>}
      {loading ? <p role="status">{t('正在读取运维记忆…')}</p> : !entries.length ? <p>{t('没有匹配的运维记忆')}</p> : entries.map(entry =>
        <article className="ops-memory-fields ops-memory-preview" key={entry.id}>
          <strong>{entry.title}</strong>
          <small>{t(kinds[entry.kind as keyof typeof kinds])} · <time dateTime={entry.observedOn}>{entry.observedOn}</time> · {entry.source}</small>
          {entry.needsReview && <strong>{t('待复核')}</strong>}
          <p className="ai-answer">{entry.content}</p>
          <div className="ops-memory-actions">
            <button type="button" className="btn btn-sm" aria-pressed={selected.includes(entry.id)} disabled={busy || (!selected.includes(entry.id) && selected.length >= 5)}
              onClick={() => onSelect(selected.includes(entry.id) ? selected.filter(id => id !== entry.id) : [...selected, entry.id])}>
              {t(selected.includes(entry.id) ? '移除记忆引用' : '引用到会话')}
            </button>
            <button type="button" className="btn btn-sm" disabled={busy || !!draft} onClick={() => setDraft(entry)}>{t('修订')}</button>
            <button type="button" className="btn btn-sm" disabled={busy || !!draft} onClick={() => setForgetting(entry.id)}>{t('遗忘')}</button>
          </div>
          {forgetting === entry.id && <div className="ops-memory-actions">
            <button type="button" className="btn btn-sm btn-danger" disabled={busy} onClick={() => void run(async () => {
              await OpsMemory.forget(scope, entry.id, entry.revision);
              if (alive.current) {
                onSelect(selected.filter(id => id !== entry.id));
                setEntries(current => current.filter(item => item.id !== entry.id));
                setForgetting('');
                setVersion(value => value + 1);
              }
            })}>{t('确认遗忘')}</button>
            <button type="button" className="btn btn-sm" disabled={busy} onClick={() => setForgetting('')}>{t('取消')}</button>
          </div>}
        </article>)}
    </div>
  </section>;
}
