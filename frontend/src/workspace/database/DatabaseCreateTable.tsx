import Dropdown from '../../components/Dropdown';
import { useId, useLayoutEffect, useRef, useState } from 'react';
import { CancelDatabaseRequest, CreateDatabaseTable } from '../../../wailsjs/go/main/App';
import { service } from '../../../wailsjs/go/models';
import { diagnostic, t } from '../../i18n';
import type { TableTarget } from './DatabaseTabs';
import './DatabaseCreateTable.css';

export default function DatabaseCreateTable({ workspaceId, target, onClose, onCreated }: {
  workspaceId: string; target: Omit<TableTarget, 'table'>;
  onClose(): void; onCreated(table: TableTarget): void;
}) {
  const title = useId();
  const dialog = useRef<HTMLDialogElement>(null);
  const pending = useRef<string>();
  const [busy, setBusy] = useState(false);
  const [table, setTable] = useState('');
  const [columns, setColumns] = useState<service.DatabaseCreateColumn[]>([
    { name: 'id', type: 'bigint', nullable: false, primary: true },
  ]);
  const [plan, setPlan] = useState<service.DatabaseCreateTablePlan>();
  const [error, setError] = useState('');
  useLayoutEffect(() => {
    const element = dialog.current;
    element?.showModal();
    return () => {
      element?.close();
      const id = pending.current;
      pending.current = undefined;
      if (id) void CancelDatabaseRequest(workspaceId, id).catch(() => {});
    };
  }, [workspaceId]);

  function invalidate() { setPlan(undefined); setError(''); }
  function update(i: number, change: Partial<service.DatabaseCreateColumn>) {
    invalidate();
    setColumns(current => current.map((column, index) => index === i ? { ...column, ...change } : column));
  }
  async function run(apply: boolean) {
    if (pending.current || (apply && !plan?.token)) return;
    const id = crypto.randomUUID();
    pending.current = id;
    setBusy(true);
    setError('');
    try {
      const input = service.DatabaseCreateTableInput.createFrom({
        ...target, table: table.trim(), columns: columns.map(c => ({...c, name:c.name.trim()})), token: plan?.token ?? '',
      });
      const result = await CreateDatabaseTable(workspaceId, input, apply, id);
      if (pending.current !== id) return;
      if (apply) onCreated({ ...target, schema: result.schema, table: input.table });
      else setPlan(result);
    } catch (failure) {
      if (pending.current === id) {
        setPlan(undefined);
        setError(diagnostic(failure));
      }
    } finally {
      if (pending.current === id) { pending.current = undefined; setBusy(false); }
    }
  }
  return <dialog className="file-action-dialog db-create-table" ref={dialog} aria-labelledby={title}
    onCancel={event => { event.preventDefault(); if (!busy) onClose(); }}>
    <header className="modal-head"><strong className="modal-title" id={title}>{t('新建表')} · {[target.database,
      target.database !== target.schema && target.schema].filter(Boolean).join(' / ')}</strong></header>
    <form onSubmit={event => { event.preventDefault(); void run(false); }}>
      <fieldset disabled={busy}>
        <label className="field db-create-table-name"><span className="field-label">{t('表名')}</span><input autoFocus required className="input" value={table}
          onChange={e => { invalidate(); setTable(e.target.value); }} /></label>
        <div className="db-create-design-head">
          <div className="db-create-tabs" role="tablist" aria-label={t('表设计')}>
            <span role="tab" aria-selected="true">{t('字段')}</span>
            <span role="tab" aria-selected="false" aria-disabled="true">{t('索引')}</span>
            <span role="tab" aria-selected="false" aria-disabled="true">{t('选项')}</span>
          </div>
          <span className="db-create-column-count">{t('{0} 个字段', columns.length)}</span>
        </div>
        <div className="db-create-grid" role="table" aria-label={t('字段定义')}>
          <div className="db-create-grid-row db-create-grid-head" role="row">
            <span role="columnheader">{t('字段名')}</span><span role="columnheader">{t('类型')}</span>
            <span role="columnheader">{t('主键')}</span><span role="columnheader">{t('可为空')}</span><span role="columnheader">{t('操作')}</span>
          </div>
          {columns.map((column, i) => <div className="db-create-grid-row" role="row" key={i}>
            <input aria-label={t('字段名')} className="input" required value={column.name}
              onChange={e => update(i, {name:e.target.value})} />
            <Dropdown aria-label={t('类型')} className="input" required value={column.type} placeholder="varchar(100)"
              suggestions={['bigint', 'integer', 'varchar(100)', 'text', 'boolean', 'timestamp', 'date', 'json']}
              onValueChange={type => update(i, {type})} />
            <label className="db-create-check"><input aria-label={t('主键')} type="checkbox" checked={column.primary} onChange={e => update(i,
              {primary:e.target.checked, nullable:e.target.checked ? false : column.nullable})} /><span>{t('主键')}</span></label>
            <label className="db-create-check"><input aria-label={t('可为空')} type="checkbox" checked={column.nullable} disabled={column.primary}
              onChange={e => update(i, {nullable:e.target.checked})} /><span>{t('可为空')}</span></label>
            <button className="btn btn-sm btn-ghost" type="button" disabled={columns.length === 1}
              onClick={() => { invalidate(); setColumns(columns.filter((_, j) => i !== j)); }}>{t('移除')}</button>
          </div>)}
        </div>
        <button type="button" className="btn btn-sm db-create-add" disabled={columns.length >= 256} onClick={() => {
          invalidate();
          setColumns([...columns, {name:'', type:'varchar(100)', primary:false, nullable:true}]);
        }}><span aria-hidden="true">＋</span>{t('新增字段')}</button>
      </fieldset>
      {plan && <section className="db-create-sql" aria-label={t('SQL 预览')}><div className="db-create-sql-head"><strong>{t('SQL 预览')}</strong><span>{t('预览已生成，可确认建表')}</span></div><pre>{plan.sql}</pre></section>}
      {error && <p role="alert" className="alert alert-error">{error}</p>}
      <footer className="db-form-actions">
        <button type="button" className="btn btn-ghost" disabled={busy} onClick={onClose}>{t('取消')}</button>
        <button type="submit" className="btn" disabled={busy || !table.trim() || columns.some(c => !c.name.trim() || !c.type.trim())}>{t('预览 SQL')}</button>
        {plan && <button type="button" className="btn btn-primary" disabled={busy} onClick={() => void run(true)}>{t('确认建表')}</button>}
      </footer>
    </form>
  </dialog>;
}
