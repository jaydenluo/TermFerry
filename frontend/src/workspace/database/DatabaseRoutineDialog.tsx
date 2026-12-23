import { useId, useLayoutEffect, useRef, useState } from 'react';
import { CancelDatabaseRequest, ExecuteDatabaseRoutine } from '../../../wailsjs/go/main/App';
import { service } from '../../../wailsjs/go/models';
import Dropdown from '../../components/Dropdown';
import { useToast } from '../../components/Toast';
import { diagnostic, t } from '../../i18n';
import { trackDatabaseActivity } from './DatabaseActivity';
import { GridTool } from './DatabaseGridTools';
import { Grid } from './DatabaseResultGrid';
import DatabaseSQLEditor from './DatabaseSQLEditor';

export type RoutineAction = 'create' | 'edit' | 'drop' | 'run';
type Parameter = { mode: string; name: string; type: string; defaultValue: string };

function quote(name: string) { return '"' + name.replaceAll('"', '""') + '"'; }

function hasOutput(params: Parameter[]) {
  return params.some(p => p.mode === 'OUT' || p.mode === 'INOUT');
}

function createDefinition(target: service.DatabaseRoutineInput, name: string, params: Parameter[], returns: string, language: string) {
  const args = params.map(p => (p.mode === 'IN' ? '' : p.mode + ' ') + (p.name.trim() ? quote(p.name.trim()) + ' ' : '') + p.type.trim() +
    (p.mode !== 'OUT' && p.defaultValue.trim() ? ' DEFAULT ' + p.defaultValue.trim() : ''));
  const fn = target.kind === 'FUNCTION';
  const output = hasOutput(params);
  const body = language === 'sql' ? (fn ? 'SELECT NULL;' : 'SELECT 1;') :
    'BEGIN\n  ' + (fn && !output ? 'RETURN NULL;' : 'NULL;') + '\nEND;';
  return 'CREATE ' + target.kind + ' ' + quote(target.schema) + '.' + quote(name) + '(' + args.join(', ') + ')\n' +
    (fn && !output ? 'RETURNS ' + returns.trim() + '\n' : '') + 'LANGUAGE ' + language + '\nAS $body$\n' + body + '\n$body$;';
}

export default function DatabaseRoutineDialog({ action, target, signature, info, workspaceId, onClose, onChanged }: {
  action: RoutineAction; target: service.DatabaseRoutineInput; signature?: string; info?: service.DatabaseRoutineDetail;
  workspaceId: string; onClose(): void; onChanged(createdName?: string): void;
}) {
  const id = useId();
  const dialog = useRef<HTMLDialogElement>(null);
  const pending = useRef<string>();
  const toast = useToast();
  const create = action === 'create';
  const proc = target.kind === 'PROCEDURE';
  const title = create ? t(proc ? '新建存储过程' : '新建函数') : action === 'edit' ? t('编辑定义') :
    action === 'drop' ? t(proc ? '删除存储过程' : '删除函数') : t(proc ? '运行存储过程' : '运行函数');
  const inputs = (info?.parameters ?? []).filter(p => p.mode !== 'OUT' && p.mode !== 'TABLE');
  const [values, setValues] = useState(() => inputs.map(() => ({ text: '', isNull: false })));
  const [result, setResult] = useState<service.DatabaseQueryResult>();
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [name, setName] = useState('');
  const [params, setParams] = useState<Parameter[]>([]);
  const [returns, setReturns] = useState('text');
  const [language, setLanguage] = useState('plpgsql');
  const [designer, setDesigner] = useState(create);
  const [ddl, setDDL] = useState(create ? '' : info?.ddl ?? '');
  const [template, setTemplate] = useState('');
  const [discard, setDiscard] = useState(false);
  const modified = action === 'edit' ? ddl !== info?.ddl : create && !!(name || params.length || ddl);
  useLayoutEffect(() => {
    const element = dialog.current!;
    element.showModal();
    return () => {
      element.close();
      const request = pending.current;
      pending.current = undefined;
      if (request) void CancelDatabaseRequest(workspaceId, request).catch(() => {});
    };
  }, [workspaceId]);
  function close() {
    if (busy) return;
    if (modified) setDiscard(true);
    else onClose();
  }
  function updateValue(index: number, change: Partial<typeof values[number]>) {
    setResult(undefined);
    setError('');
    setValues(values.map((v, i) => i === index ? { ...v, ...change } : v));
  }
  function changeParam(index: number, change: Partial<Parameter>) {
    setParams(params.map((p, i) => i === index ? { ...p, ...change } : p));
  }
  async function submit() {
    if (!valid || pending.current || discard) return;
    if (designer) {
      const next = createDefinition(target, name.trim(), params, returns, language);
      setDDL(next);
      setTemplate(next);
      setDesigner(false);
      return;
    }
    const request = crypto.randomUUID();
    pending.current = request;
    setError('');
    setResult(undefined);
    setBusy(true);
    const release = trackDatabaseActivity({ workspaceId, profileId: target.connectionId, tabId: id, kind: 'saving' });
    try {
      const response = await ExecuteDatabaseRoutine(workspaceId, service.DatabaseRoutineAction.createFrom({
        action, target: create ? { ...target, rawName: name.trim(), oid: '' } : target,
        ddl: create || action === 'edit' ? ddl : '', originalDDL: create ? '' : info?.ddl ?? '',
        values: action === 'run' ? values.map(v => v.isNull ? null : v.text) : [],
      }), request);
      if (pending.current !== request) return;
      if (action === 'run') setResult(response);
      else {
        toast.success(t(action === 'drop' ? '已删除' : '已保存'));
        onChanged(create ? name.trim() : undefined);
      }
    } catch (failure) {
      if (pending.current === request) setError(diagnostic(failure));
    } finally {
      release();
      if (pending.current === request) { pending.current = undefined; setBusy(false); }
    }
  }
  const valid = designer ? name.trim() && (proc || hasOutput(params) || returns.trim()) && params.every(p => p.type.trim())
    : create || action === 'edit' ? ddl.trim() && (create || modified) : true;
  return <dialog className="file-action-dialog db-routine-dialog" data-action={action} ref={dialog} aria-labelledby={id}
    onCancel={e => { e.preventDefault(); close(); }}>
    <header className="modal-head"><strong className="modal-title" id={id}>{title}</strong>
      <span>{[target.database, target.schema !== target.database && target.schema, !create && signature].filter(Boolean).join(' / ')}</span>
    </header>
    <form onSubmit={e => { e.preventDefault(); void submit(); }}>
      <fieldset disabled={busy || discard}>
        {designer ? <>
          <label><span>{t('名称')}</span><input autoFocus className="input" required value={name} onChange={e => setName(e.target.value)} /></label>
          {!proc && !hasOutput(params) && <label><span>{t('返回类型')}</span><input className="input" required value={returns} onChange={e => setReturns(e.target.value)} /></label>}
          <div className="db-routine-language"><span>{t('语言')}</span>
            {['plpgsql', 'sql'].map(item => <button key={item} type="button" className="btn btn-sm btn-ghost"
              aria-pressed={language === item} onClick={() => setLanguage(item)}>{item === 'sql' ? 'SQL' : 'PL/pgSQL'}</button>)}
          </div>
          <div className="db-routine-params">
            {params.map((param, index) => <div key={index}>
              <Dropdown aria-label={t('参数模式')} value={param.mode} onValueChange={mode => changeParam(index, { mode })}>
                {['IN', 'OUT', 'INOUT', 'VARIADIC'].map(mode => <option key={mode} value={mode}>{mode}</option>)}
              </Dropdown>
              <input className="input" aria-label={t('参数名')} placeholder={t('参数名')} value={param.name} onChange={e => changeParam(index, { name: e.target.value })} />
              <input className="input" aria-label={t('参数类型')} placeholder={t('参数类型')} required value={param.type} onChange={e => changeParam(index, { type: e.target.value })} />
              <input className="input" aria-label={t('默认值')} placeholder={t('默认值')} disabled={param.mode === 'OUT'} value={param.mode === 'OUT' ? '' : param.defaultValue} onChange={e => changeParam(index, { defaultValue: e.target.value })} />
              <GridTool icon="remove" label={t('移除参数')} onClick={() => setParams(params.filter((_, i) => i !== index))} />
            </div>)}
            <GridTool icon="add" text label={t('新增参数')} onClick={() => setParams([...params, { mode: 'IN', name: '', type: 'text', defaultValue: '' }])} />
          </div>
        </> : action === 'run' ? <>
          {inputs.map((p, i) => <div className="db-routine-value" key={i}>
            <label htmlFor={id + i}>{p.name || '$' + (i + 1)} <small>{p.mode} · {p.type}</small></label>
            <input id={id + i} autoFocus={i === 0} className="input" disabled={values[i].isNull}
              placeholder={p.mode === 'VARIADIC' ? '{1,2}' : p.type} value={values[i].text} onChange={e => updateValue(i, { text: e.target.value })} />
            <label><input type="checkbox" checked={values[i].isNull} onChange={e => updateValue(i, { isNull: e.target.checked })} /> NULL</label>
          </div>)}
          <small>{t('运行可能修改数据，成功后将自动提交。')}</small>
          {result && <section className="db-routine-result" aria-label={t('运行结果')}>
            <strong role="status">{t('执行成功')} · {result.durationMs} ms</strong>
            {result.columns?.length > 0 && <Grid columns={result.columns.map(c => c.name)}
              rows={(result.rows ?? []).map(row => row.map(cell => cell === null ? <i>NULL</i> : cell))} />}
            {(result.hasMore || result.truncated) && <p>{t('仅显示部分结果。')}</p>}
          </section>}
        </> : action === 'drop' ? <>
          <strong>{t('删除后无法撤销。')}</strong>
          <pre>{'DROP ' + target.kind + ' ' + quote(target.schema) + '.' + quote(target.rawName) + '(' + info?.identityArguments + ') RESTRICT;'}</pre>
        </> : <>
          <small>{t(create ? '检查参数并填写主体，再保存定义。' : '保留名称和参数签名，修改定义后保存。')}</small>
          <div ref={node => node?.toggleAttribute('inert', busy || discard)} className="db-routine-code">
            <DatabaseSQLEditor work={workspaceId} profile={target.connectionId} engine="postgres"
              catalog={{ database: target.database, schema: target.schema, tables: [] }} visible value={ddl}
              onChange={setDDL} onRun={() => {}} />
          </div>
        </>}
      </fieldset>
      {error && <p role="alert" className="alert alert-error">{error}</p>}
      <footer className="db-form-actions">
        {discard ? <>
          <span>{t('放弃未保存的定义？')}</span>
          <button type="button" className="btn btn-ghost" onClick={() => setDiscard(false)}>{t('继续编辑')}</button>
          <button type="button" className="btn btn-danger" onClick={onClose}>{t('放弃修改')}</button>
        </> : busy ? <>
          <span role="status">{t('正在执行…')}</span>
          <button type="button" className="btn" onClick={() => pending.current && void CancelDatabaseRequest(workspaceId, pending.current).catch(e => setError(diagnostic(e)))}>{t('取消执行')}</button>
        </> : <>
          {create && !designer && ddl === template && <button type="button" className="btn btn-ghost" onClick={() => setDesigner(true)}>{t('上一步')}</button>}
          <button type="button" className="btn btn-ghost" onClick={close}>{t(result ? '关闭' : '取消')}</button>
          <button type="submit" disabled={!valid} className={action === 'drop' ? 'btn btn-danger' : 'btn btn-primary'}>
            {t(designer ? '编辑定义' : action === 'run' ? '运行' : action === 'drop' ? '确认删除' : '保存定义')}
          </button>
        </>}
      </footer>
    </form>
  </dialog>;
}
