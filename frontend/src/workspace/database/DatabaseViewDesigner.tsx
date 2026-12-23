import { useId, useLayoutEffect, useRef, useState } from 'react';
import { CancelDatabaseRequest, ChangeDatabaseView, RunDatabaseQuery } from '../../../wailsjs/go/main/App';
import { service } from '../../../wailsjs/go/models';
import { copyMenuText } from '../../components/ContextMenu';
import { useToast } from '../../components/Toast';
import { diagnostic, t } from '../../i18n';
import { trackDatabaseActivity } from './DatabaseActivity';
import { DatabaseExplainPlan } from './DatabaseExplainPlan';
import { GridTool } from './DatabaseGridTools';
import { Grid } from './DatabaseResultGrid';
import DatabaseSQLEditor from './DatabaseSQLEditor';

export type ViewAction = 'create' | 'copy' | 'edit' | 'drop' | 'refresh';
type Request = 'preview' | 'explain' | 'plan' | 'apply';

export default function DatabaseViewDesigner({ workspaceId, connectionId, catalog, engine, kind, action, item, detail, onClose, onChanged }: {
  workspaceId: string; connectionId: string; catalog: service.DatabaseCatalog; engine: string; kind: string;
  action: ViewAction; item?: service.DatabaseView; detail?: service.DatabaseViewDetail;
  onClose(): void; onChanged(name: string): void;
}) {
  const { database, schema } = catalog;
  const pg = engine === 'postgres';
  const mat = kind === 'MATERIALIZED VIEW';
  const creating = action === 'create' || action === 'copy';
  const dropping = action === 'drop';
  const refreshing = action === 'refresh';
  const designing = !dropping && !refreshing;
  const settingsOnly = mat && action === 'edit';
  const title = t(dropping ? '删除视图' : refreshing ? '刷新物化视图' : action === 'copy' ? '另存为' :
    creating ? mat ? '新建物化视图' : '新建视图' : mat ? '物化视图设置' : '设计视图');
  const id = useId();
  const toast = useToast();
  const dialog = useRef<HTMLDialogElement>(null);
  const pending = useRef<string>();
  const [busy, setBusy] = useState<Request>();
  const [discard, setDiscard] = useState(false);
  const [error, setError] = useState('');
  const [tab, setTab] = useState(settingsOnly ? 'advanced' : 'sql');
  const [result, setResult] = useState<{ data: service.DatabaseQueryResult; explain: boolean }>();
  const [plan, setPlan] = useState<service.DatabaseViewPlan>();
  const [name, setName] = useState(action === 'copy' ? item!.name + '_copy' : item?.name ?? '');
  const [definition, setDefinition] = useState(detail?.definition ?? '');
  const [comment, setComment] = useState(item?.comment ?? '');
  const [fillfactor, setFillfactor] = useState(item?.fillfactor ?? '');
  const [checkOption, setCheckOption] = useState(detail?.checkOption ?? '');
  const [securityBarrier, setBarrier] = useState(!!detail?.securityBarrier);
  const [withData, setWithData] = useState(true);
  const [concurrent, setConcurrent] = useState(false);
  const [dirty, setDirty] = useState(false);
  const valid = !!name.trim() && (!designing || settingsOnly || !!definition.trim()) && (action !== 'edit' || dirty);
  const target = { connectionId, database, schema, kind, name: creating ? name.trim() : name };
  const tabs = [
    ...(!settingsOnly ? [['sql', t('SQL 编辑器')]] : []),
    ...(pg && !mat && action === 'edit' ? [['rules', t('规则')]] : []),
    ['advanced', t('高级')], ...(pg ? [['comment', t('注释')]] : []), ['plan', t('SQL 预览')],
  ];
  function changed() {
    setError('');
    setPlan(undefined);
    setDirty(true);
  }
  function close() {
    if (busy) return;
    if (dirty && designing) setDiscard(true);
    else onClose();
  }
  useLayoutEffect(() => {
    const element = dialog.current!;
    element.showModal();
    return () => {
      element.close();
      const current = pending.current;
      pending.current = undefined;
      if (current) void CancelDatabaseRequest(workspaceId, current).catch(() => {});
    };
  }, [workspaceId]);

  async function request(mode: Request) {
    const apply = mode === 'apply';
    const query = mode === 'preview' || mode === 'explain';
    if (pending.current || discard || (query ? !definition.trim() : !valid) || (apply && !plan?.token)) return;
    const requestId = crypto.randomUUID();
    pending.current = requestId;
    setBusy(mode);
    setError('');
    const release = apply ? trackDatabaseActivity({ workspaceId, profileId: connectionId, tabId: id, kind: 'saving' }) : undefined;
    try {
      if (query) {
        setResult(undefined);
        const explain = mode === 'explain';
        const prefix = pg ? 'EXPLAIN (FORMAT JSON, ANALYZE FALSE) ' : 'EXPLAIN FORMAT=JSON ';
        // Use the read-only single-statement path. Preview never runs a selection or batch.
        const data = await RunDatabaseQuery(workspaceId, {
          connectionId, database, schema, sql: (explain ? prefix : '') + definition, limit: 100,
        }, requestId);
        if (pending.current === requestId) setResult({ data, explain });
        return;
      }
      const commentOnly = action === 'edit' && pg && definition === detail?.definition &&
        comment !== item?.comment && fillfactor === item?.fillfactor && checkOption === detail.checkOption &&
        securityBarrier === detail.securityBarrier;
      const next = await ChangeDatabaseView(workspaceId, service.DatabaseViewChange.createFrom({
        target, action: creating ? 'create' : commentOnly ? 'comment' : action,
        definition: designing && !settingsOnly ? definition : '', comment, fillfactor, checkOption, securityBarrier,
        withData, concurrent, version: creating ? '' : detail!.version, token: apply ? plan!.token : '',
      }), apply, requestId);
      if (pending.current !== requestId) return;
      if (apply) {
        toast.success(t(dropping ? '已删除' : refreshing ? '物化视图已刷新' : '已保存'));
        onChanged(target.name);
      } else {
        setPlan(next);
        setTab('plan');
      }
    } catch (failure) {
      if (pending.current === requestId) {
        if (!query) setPlan(undefined);
        setError(diagnostic(failure));
      }
    } finally {
      release?.();
      if (pending.current === requestId) { pending.current = undefined; setBusy(undefined); }
    }
  }

  const populate = <div className="db-view-choice" role="group" aria-label={t('填充数据')}>
    {[true, false].map(value => <button key={String(value)} type="button" aria-pressed={withData === value}
      onClick={() => { changed(); setWithData(value); if (!value) setConcurrent(false); }}>{t(value ? '填充数据' : '不填充数据')}</button>)}
  </div>;
  const sql = plan && <div className="db-view-script">
    <GridTool icon="copy" label={t('复制 SQL')} onClick={() => void copyMenuText(plan.sql).then(() => toast.success(t('已复制')), e => setError(diagnostic(e)))} />
    <pre>{plan.sql}</pre>
  </div>;
  return <dialog className="file-action-dialog db-view-designer" ref={dialog} data-design={designing} aria-labelledby={id}
    onCancel={e => { e.preventDefault(); close(); }}>
    <header className="modal-head"><strong className="modal-title" id={id}>{title}</strong>
      <span>{[database, schema !== database && schema, !creating && name].filter(Boolean).join(' / ')}</span></header>
    <div className="db-view-body" ref={node => node?.toggleAttribute('inert', !!busy || discard)}>
      {creating && <label className="db-view-name">{t('视图名称')}<input autoFocus className="input" value={name}
        onChange={e => { changed(); setName(e.target.value); if (tab === 'plan') setTab('sql'); }} /></label>}
      {designing ? <>
        <div className="db-structure-tabs" role="group" aria-label={t('视图设计')}>
          {tabs.map(([key, label]) => <button type="button" key={key} aria-pressed={tab === key} disabled={key === 'plan' && !valid}
            onClick={() => key === 'plan' && !plan ? void request('plan') : setTab(key)}>{label}</button>)}
        </div>
        {!settingsOnly && <div className="db-view-definition" hidden={tab !== 'sql'}>
          <DatabaseSQLEditor work={workspaceId} profile={connectionId} engine={engine} catalog={catalog} visible={tab === 'sql'}
            value={definition} onChange={value => { changed(); setDefinition(value); setResult(undefined); }} onRun={() => void request('preview')}>
            <GridTool icon="run" text label={t('预览数据')} disabled={!definition.trim()} onClick={() => void request('preview')} />
            <GridTool icon="plan" text label={t('执行计划')} disabled={!definition.trim()} onClick={() => void request('explain')} />
          </DatabaseSQLEditor>
          {result && <section className="db-view-results" aria-label={t('预览结果')}>
            {result.explain ? <DatabaseExplainPlan result={result.data} /> : <>
              <Grid columns={result.data.columns.map(c => c.name)} rows={result.data.rows.map(row => row.map(v => v === null ? <i>NULL</i> : v))} />
              {(result.data.hasMore || result.data.truncated) && <small>{t('仅显示部分结果。')}</small>}
            </>}
          </section>}
        </div>}
        {tab === 'rules' && <pre>{detail?.rules?.join('\n\n') || t('没有自定义规则。')}</pre>}
        {tab === 'advanced' && <div className="db-view-settings">
          {mat ? <>
            {settingsOnly ? <p>{t('修改查询请使用“另存为”。原物化视图和索引会保留。')}</p> : populate}
            <label>{t('填充因子')}<input className="input" type="number" min={10} max={100} placeholder={t('默认')} value={fillfactor}
              onChange={e => { changed(); setFillfactor(e.target.value); }} /></label>
          </> : <>
            <div className="db-view-choice" role="group" aria-label={t('检查选项')}><span>{t('检查选项')}</span>
              {['', 'LOCAL', 'CASCADED'].map(value => <button type="button" key={value} aria-pressed={checkOption === value}
                onClick={() => { changed(); setCheckOption(value); }}>{value || t('无')}</button>)}
            </div>
            {pg && <label><input type="checkbox" checked={securityBarrier} onChange={e => { changed(); setBarrier(e.target.checked); }} />{t('安全屏障')}</label>}
          </>}
        </div>}
        {tab === 'comment' && <textarea className="input" aria-label={t('注释')} value={comment} onChange={e => { changed(); setComment(e.target.value); }} />}
        {tab === 'plan' && sql}
      </> : <>
        {refreshing && <>
          {populate}
          {withData ? <label className="db-view-concurrent">
            <input type="checkbox" disabled={!detail?.concurrent} checked={concurrent} onChange={e => { changed(); setConcurrent(e.target.checked); }} />
            {t('并发刷新')}{!detail?.concurrent && <small>{t('需要已填充数据和符合条件的唯一索引。')}</small>}
          </label> : <p className="db-result-warn">{t('将清空已有数据，重新填充前无法查询该物化视图。')}</p>}
        </>}
        {dropping && <p>{t('删除后无法撤销。')}</p>}
        {sql}
      </>}
    </div>
    {error && <p role="alert" className="alert alert-error">{error}</p>}
    <footer className="db-form-actions">
      {busy ? <>
        <span role="status">{t('正在执行…')}</span>
        <button type="button" className="btn" onClick={() => pending.current && void CancelDatabaseRequest(workspaceId, pending.current).catch(e => setError(diagnostic(e)))}>{t('取消执行')}</button>
      </> : discard ? <>
        <span>{t('放弃未保存的定义？')}</span>
        <button type="button" className="btn" onClick={() => setDiscard(false)}>{t('继续编辑')}</button>
        <button type="button" className="btn btn-danger" onClick={onClose}>{t('放弃修改')}</button>
      </> : <>
        <button type="button" className="btn btn-ghost" onClick={close}>{t('取消')}</button>
        {plan && tab === 'plan' ? <button type="button" className={dropping || refreshing && !withData ? 'btn btn-danger' : 'btn btn-primary'}
          onClick={() => void request('apply')}>{t(dropping ? '确认删除' : refreshing ? '确认刷新' : '保存视图')}</button>
          : <button type="button" className="btn btn-primary" disabled={!valid} onClick={() => void request('plan')}>{t('预览 SQL')}</button>}
      </>}
    </footer>
  </dialog>;
}
