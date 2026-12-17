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
        <label className="field">{t('表名')}<input autoFocus required className="input" value={table}
          onChange={e => { invalidate(); setTable(e.target.value); }} /></label>
        {columns.map((column, i) => <div className="db-create-column" key={i}>
          <label className="field">{t('字段名')}<input className="input" required value={column.name}
            onChange={e => update(i, {name:e.target.value})} /></label>
          <label className="field">{t('类型')}<input className="input" required value={column.type} placeholder="varchar(100)"
            onChange={e => update(i, {type:e.target.value})} /></label>
          <label><input type="checkbox" checked={column.primary} onChange={e => update(i,
            {primary:e.target.checked, nullable:e.target.checked ? false : column.nullable})} />{t('主键')}</label>
          <label><input type="checkbox" checked={column.nullable} disabled={column.primary}
            onChange={e => update(i, {nullable:e.target.checked})} />{t('可为空')}</label>
          <button className="btn btn-sm btn-ghost" type="button" disabled={columns.length === 1}
            onClick={() => { invalidate(); setColumns(columns.filter((_, j) => i !== j)); }}>{t('移除')}</button>
        </div>)}
        <button type="button" className="btn btn-sm" disabled={columns.length >= 256} onClick={() => {
          invalidate();
          setColumns([...columns, {name:'', type:'varchar(100)', primary:false, nullable:true}]);
        }}>{t('新增字段')}</button>
      </fieldset>
      {plan && <pre>{plan.sql}</pre>}
      {error && <p role="alert" className="alert alert-error">{error}</p>}
      <footer className="db-form-actions">
        <button type="button" className="btn btn-ghost" disabled={busy} onClick={onClose}>{t('取消')}</button>
        <button type="submit" className="btn" disabled={busy || !table.trim() || columns.some(c => !c.name.trim() || !c.type.trim())}>{t('预览 SQL')}</button>
        {plan && <button type="button" className="btn btn-primary" disabled={busy} onClick={() => void run(true)}>{t('确认建表')}</button>}
      </footer>
    </form>
  </dialog>;
}
