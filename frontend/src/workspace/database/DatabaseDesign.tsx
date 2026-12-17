import { useLayoutEffect, useRef, useState } from 'react';
import { CancelDatabaseRequest } from '../../../wailsjs/go/main/App';
import type { service } from '../../../wailsjs/go/models';
import { diagnostic, t } from '../../i18n';
import type { TableTarget } from './DatabaseTabs';
import './DatabaseDesign.css';

type Kind = 'addColumn' | 'editColumn' | 'primary' | 'addIndex' | 'dropIndex' | 'dropForeignKey';
type Change = { kind: Kind; name: string; type: string; nullable: boolean; default: string | null; preserveDefault: boolean; columns: string[]; unique: boolean };
type Step = { sql: string; before: string; after: string; status: string; error?: string };
type Result = { original: service.DatabaseTableStructure; actual?: service.DatabaseTableStructure; steps: Step[]; dependencies?: string[]; warnings?: string[]; blockers?: string[]; token: string; error?: string };
type DesignInput = TableTarget & { changes: Change[]; token: string };
type Bridge = { PreviewDatabaseDesign(workspace: string, input: DesignInput, request: string): Promise<Result>; ApplyDatabaseDesign(workspace: string, input: DesignInput, request: string): Promise<Result> };
const statuses: Record<string, string> = { pending: '待执行', committed: '已提交', failed: '失败', unknown: '状态待确认' };
const backend = () => (window as unknown as { go: { main: { App: Bridge } } }).go.main.App;
const labels: Record<Kind, string> = { addColumn: '新增字段', editColumn: '修改字段', primary: '变更主键', addIndex: '新增索引', dropIndex: '删除索引', dropForeignKey: '删除外键' };
const fresh = (kind: Kind): Change => ({ kind, name: '', type: 'varchar(100)', nullable: true, default: null, preserveDefault: false, columns: [], unique: false });

export default function DatabaseDesign({ workspaceId, target, structure, refresh, visible }: {
  workspaceId: string; target: TableTarget; structure: service.DatabaseTableStructure; refresh(): void; visible: boolean;
}) {
  const [open, setOpen] = useState(false);
  const [draft, setDraft] = useState<Change>(fresh('addColumn'));
  const [changes, setChanges] = useState<Change[]>([]);
  const [result, setResult] = useState<Result>();
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [executed, setExecuted] = useState(false);
  const pending = useRef<string>();
  useLayoutEffect(() => () => {
    const id = pending.current;
    pending.current = undefined;
    if (id) void CancelDatabaseRequest(workspaceId, id).catch(() => {});
  }, [workspaceId]);
  const columns = [...(structure.columns ?? []).map(c => c.name), ...changes.filter(c => c.kind === 'addColumn').map(c => c.name)];
  const columnMode = draft.kind === 'addColumn' || draft.kind === 'editColumn';
  const keyMode = draft.kind === 'primary' || draft.kind === 'addIndex';
  const update = (value: Partial<Change>) => setDraft(old => ({ ...old, ...value }));
  function selectColumn(name: string) {
    const column = structure.columns.find(c => c.name === name);
    if (column) {
      setDraft({ ...fresh('editColumn'), name, type: column.type.replace(/^character varying/, 'varchar').replace(/^character\(/, 'char('), nullable: column.nullable, preserveDefault: true });
    }
  }
  function queue() {
    setChanges(old => [...old, draft]);
    setDraft(fresh(draft.kind));
    setResult(undefined);
    setExecuted(false);
    setError('');
  }
  async function run(apply: boolean) {
    if (pending.current || !visible || (apply && (!result || executed))) return;
    const id = crypto.randomUUID();
    pending.current = id;
    setBusy(true);
    setError('');
    try {
      const input = { ...target, changes, token: apply ? result!.token : '' };
      const response = await (apply ? backend().ApplyDatabaseDesign(workspaceId, input, id) : backend().PreviewDatabaseDesign(workspaceId, input, id));
      if (pending.current !== id) return;
      setResult(response);
      if (apply) {
        setExecuted(true);
        refresh();
      }
    } catch (failure) {
      if (pending.current !== id) return;
      setError(diagnostic(failure));
      setResult(undefined);
      if (apply) { setExecuted(true); refresh(); }
    } finally {
      if (pending.current === id) { pending.current = undefined; setBusy(false); }
    }
  }
  function remaining() {
    if (!result) return;
    // Unknown steps require manual reconciliation against the freshly read structure.
    setChanges(changes.filter((_, i) => ['pending', 'failed'].includes(result.steps[i]?.status)));
    setResult(undefined);
    setExecuted(false);
  }
  return <section className="db-design">
    <button type="button" className="btn btn-ghost" disabled={busy} onClick={() => setOpen(!open)}>{t(open ? '收起表结构设计' : '设计表结构')}</button>
    {open && <>
      <fieldset disabled={busy || executed} className="db-design-form">
        <legend>{t('添加变更步骤')}</legend>
        <div className="db-design-options">{(Object.keys(labels) as Kind[]).map(kind => <button type="button" key={kind} className={draft.kind === kind ? 'btn btn-primary' : 'btn btn-ghost'} onClick={() => setDraft(fresh(kind))}>{t(labels[kind])}</button>)}</div>
        {draft.kind === 'editColumn' && <div className="db-design-options">{(structure.columns ?? []).map(c => <button key={c.name} type="button" disabled={c.generated || c.autoIncrement} className={draft.name === c.name ? 'btn btn-primary' : 'btn btn-ghost'} onClick={() => selectColumn(c.name)}>{c.name}</button>)}</div>}
        {(draft.kind === 'addColumn' || draft.kind === 'addIndex') && <label className="field"><span className="field-label">{t('名称')}</span><input value={draft.name} onChange={e => update({ name: e.target.value })} /></label>}
        {columnMode && <><label className="field"><span className="field-label">{t('类型')}</span><input value={draft.type} onChange={e => update({ type: e.target.value })} /></label>
          <label><input type="checkbox" checked={draft.nullable} onChange={e => update({ nullable: e.target.checked })} /> {t('可为空')}</label>
          {draft.kind === 'editColumn' && <label><input type="checkbox" checked={draft.preserveDefault} onChange={e => update({ preserveDefault: e.target.checked, default: null })} /> {t('保留原默认值')}</label>}
          {!draft.preserveDefault && <label><input type="checkbox" checked={draft.default !== null} onChange={e => update({ default: e.target.checked ? '' : null })} /> {t('设置默认值（字面量）')}</label>}
          {draft.default !== null && <input aria-label={t('默认值')} value={draft.default} onChange={e => update({ default: e.target.value })} />}
          {draft.kind === 'editColumn' && !draft.preserveDefault && draft.default === null && <small>{t('将移除原默认值。')}</small>}
        </>}
        {keyMode && <><div>{t('按顺序选择字段')}</div><div className="db-design-options">{columns.map(name => <button type="button" key={name} className={draft.columns.includes(name) ? 'btn btn-primary' : 'btn btn-ghost'} onClick={() => update({ columns: draft.columns.includes(name) ? draft.columns.filter(c => c !== name) : [...draft.columns, name] })}>{name}</button>)}</div>
          <div>{draft.columns.join(' → ') || t(draft.kind === 'primary' ? '移除主键' : '请选择字段')}</div>
          {draft.kind === 'addIndex' && <label><input type="checkbox" checked={draft.unique} onChange={e => update({ unique: e.target.checked })} /> {t('唯一')}</label>}
        </>}
        {draft.kind === 'dropIndex' && <div className="db-design-options">{(structure.indexes ?? []).filter(i => !i.primary).map(i => <button type="button" key={i.name} className={draft.name === i.name ? 'btn btn-primary' : 'btn btn-ghost'} onClick={() => update({ name: i.name })}>{i.name}</button>)}</div>}
        {draft.kind === 'dropForeignKey' && <div className="db-design-options">{(structure.constraints ?? []).filter(c => c.kind === 'FOREIGN KEY').map(c => <button type="button" key={c.name} className={draft.name === c.name ? 'btn btn-primary' : 'btn btn-ghost'} onClick={() => update({ name: c.name })}>{c.name}</button>)}</div>}
        <button type="button" className="btn btn-ghost" disabled={draft.kind !== 'primary' && !draft.name.trim() || draft.kind === 'addIndex' && !draft.columns.length} onClick={queue}>{t('加入步骤')}</button>
      </fieldset>
      <ol>{changes.map((change, i) => <li key={i}>{t(labels[change.kind])} {change.name} {change.columns.join(', ')} {!executed && <button type="button" className="btn btn-ghost" disabled={busy} onClick={() => { setChanges(old => old.filter((_, j) => j !== i)); setResult(undefined); }}>{t('移除')}</button>}</li>)}</ol>
      <div className="db-design-options">
        <button type="button" className="btn btn-primary" disabled={!changes.length || busy || executed} onClick={() => void run(false)}>{t('预览 DDL')}</button>
        {result && !executed && <button type="button" className="btn btn-danger-ghost" disabled={busy || !!result.blockers?.length} onClick={() => void run(true)}>{t('确认执行 DDL')}</button>}
        {busy && <button type="button" className="btn btn-ghost" onClick={() => pending.current && void CancelDatabaseRequest(workspaceId, pending.current)}>{t('取消')}</button>}
        {executed && <button type="button" className="btn btn-ghost" onClick={() => { setChanges([]); setResult(undefined); setExecuted(false); }}>{t('新建计划')}</button>}
        {executed && result && !result.steps.some(s => s.status === 'unknown') && result.steps.some(s => ['pending','failed'].includes(s.status)) && <button type="button" className="btn btn-primary" onClick={remaining}>{t('载入剩余步骤')}</button>}
      </div>
      {error && <p role="alert" className="alert alert-error">{error}</p>}
      {result && <div className="db-design-result">
        {result.warnings?.map((warning, i) => <p key={i}>{warning}</p>)}
        {result.blockers?.map((blocker, i) => <p key={i} role="alert" className="alert alert-error">{blocker}</p>)}
        {!!result.dependencies?.length && <><h3>{t('引用依赖')}</h3><ul>{result.dependencies.map(dependency => <li key={dependency}>{dependency}</li>)}</ul></>}
        {result.steps.map((step, i) => <article key={i}><strong>{i+1}. {t(statuses[step.status] ?? step.status)}</strong><dl><dt>{t('原定义')}</dt><dd>{step.before}</dd><dt>{t('新定义')}</dt><dd>{step.after}</dd></dl><pre>{step.sql}</pre>{step.error && <p className="alert alert-error">{step.error}</p>}</article>)}
        {result.error && <p role="alert" className="alert alert-error">{result.error}</p>}
        {executed && result.actual && <details open><summary>{t('执行后实际结构')}</summary><pre>{JSON.stringify(result.actual, null, 2)}</pre></details>}
        {executed && !result.actual && <p role="alert">{t('无法确认实际结构，请刷新后检查。')}</p>}
      </div>}
    </>}
  </section>;
}
