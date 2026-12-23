import { useCallback, useLayoutEffect, useState } from 'react';
import { GetDatabaseRoutine } from '../../../wailsjs/go/main/App';
import type { service } from '../../../wailsjs/go/models';
import { copyMenuText } from '../../components/ContextMenu';
import { useToast } from '../../components/Toast';
import { diagnostic, t } from '../../i18n';
import { GridTool } from './DatabaseGridTools';
import { useDatabasePolicy } from './DatabasePolicy';
import { useDatabaseResource } from './useDatabaseResource';
import DatabaseRoutineDialog, { type RoutineAction } from './DatabaseRoutineDialog';
import { useObjectList, type ObjectBrowserState } from './DatabaseObjectList';
import './DatabaseRoutines.css';

type Routine = service.DatabaseRoutine;

export function routineKey(item: Routine) {
  return item.oid || JSON.stringify([item.schema, item.kind, item.name]);
}

function RoutineIcon() {
  return <span aria-hidden="true" className="db-catalog-function">ƒx</span>;
}

export default function DatabaseRoutines({ workspaceId, connectionId, profileName, engine, database, schema, routines, view, setView, refresh, visible }: {
  workspaceId: string; connectionId: string; profileName: string; engine: string; database: string; schema: string;
  routines: Routine[]; view: ObjectBrowserState; setView(view: ObjectBrowserState): void; refresh(clearFilter?: boolean): void; visible: boolean;
}) {
  const pg = engine === 'postgres';
  const metadata = pg || engine === 'mysql' || engine === 'mariadb';
  const proc = view.kind === 'PROCEDURE';
  const title = t(proc ? '存储过程' : '函数');
  const { readOnly } = useDatabasePolicy();
  const toast = useToast();
  const [inspector, setInspector] = useState(true);
  const [ddl, setDDL] = useState(false);
  const [action, setAction] = useState<RoutineAction>();
  const columns: [keyof Routine, string][] = [['name', t('名称')]];
  if (metadata) {
    columns.push(['owner', t(pg ? '所有者' : '定义者')], ['arguments', t('参数')]);
    if (!proc) columns.push(['resultType', t('返回类型')]);
    columns.push(['language', t('语言')]);
    if (pg && !proc) columns.push(['volatility', t('挥发性')]);
    columns.push(['security', t('安全性')]);
    if (pg) columns.push(['oid', 'OID']);
  } else columns.push(['schema', 'Schema']);
  const { selected, count, renderList } = useObjectList(routines, columns, routineKey, view, setView, visible);
  const load = useCallback((id: string) => GetDatabaseRoutine(workspaceId, {
    connectionId, database, schema, kind: view.kind, rawName: selected.rawName, oid: selected.oid,
  }, id), [workspaceId, connectionId, database, schema, view.kind, selected]);
  const detail = useDatabaseResource(workspaceId, load, !!selected && metadata && visible);
  const info = detail.data;
  const managed = info?.extension ? t('由扩展 {0} 管理，不能单独修改或删除。', info.extension) : undefined;
  const canChange = !!(info?.ddl && !info.extension && !detail.error && !detail.busy);
  const trigger = pg && ['trigger', 'event_trigger'].includes(selected?.resultType);
  const type = info?.window ? t('窗口函数') : trigger ? t('触发器函数') : title;
  const canRun = !!info && !detail.error && !detail.busy && !info.window && !trigger &&
    (pg || !proc && info.parameters.every(p => p.mode === 'IN'));
  useLayoutEffect(() => { if (!visible) setAction(undefined); }, [visible]);
  async function copy(text: string) {
    try { await copyMenuText(text); toast.success(t('已复制')); }
    catch (error) { toast.error(diagnostic(error)); }
  }
  return <div className="db-routines" data-kind={view.kind}>
    <div className="db-routine-tools">
      <strong>{title} <small>{count}</small></strong>
      {pg && !readOnly && <>
        <GridTool icon="add" text label={t(proc ? '新建存储过程' : '新建函数')} onClick={() => setAction('create')} />
        <GridTool icon="edit" label={t('编辑定义')} title={managed || t('编辑定义')} disabled={!canChange} onClick={() => setAction('edit')} />
        <GridTool icon="remove" data-danger label={t(proc ? '删除存储过程' : '删除函数')} title={managed || t(proc ? '删除存储过程' : '删除函数')} disabled={!canChange} onClick={() => setAction('drop')} />
      </>}
      {!readOnly && metadata && (pg || !proc) && <GridTool icon="run" text label={t('运行')} disabled={!canRun} onClick={() => setAction('run')} />}
      <GridTool icon="refresh" label={t('刷新')} onClick={() => refresh()} />
      <input className="input" type="search" aria-label={t('筛选列表')} placeholder={t(metadata ? '搜索名称、参数、所有者…' : '搜索名称…')}
        value={view.search} onChange={e => setView({ ...view, search: e.target.value })} />
      <GridTool icon="inspector" label={t('显示详情')} aria-pressed={inspector} onClick={() => setInspector(!inspector)} />
    </div>
    <div className="db-routine-panes">
      {renderList(title, <RoutineIcon />, () => { setInspector(true); setDDL(metadata); })}
      {inspector && selected && <aside className="db-routine-info" data-ddl={ddl} aria-label={t('对象详情')}>
        <div className="db-structure-tabs">
          <button type="button" aria-pressed={!ddl} onClick={() => setDDL(false)}>{t('属性')}</button>
          {metadata && <button type="button" aria-pressed={ddl} onClick={() => setDDL(true)}>DDL</button>}
          <GridTool icon="copy" label={t(ddl ? '复制 DDL' : '复制签名')} disabled={ddl && !info?.ddl}
            onClick={() => void copy(ddl ? info!.ddl : selected.name)} />
        </div>
        <div key={routineKey(selected)} className="db-routine-scroll">
          <h3><RoutineIcon />{selected.name}</h3>
          <p>{[profileName, database, schema !== database && schema].filter(Boolean).join(' / ')}</p>
          {detail.busy && <p role="status">{t('正在读取定义…')}</p>}
          {detail.error && <div className="alert alert-error" role="alert">{detail.error}
            <button type="button" className="btn btn-sm" onClick={detail.refresh}>{t('重试')}</button></div>}
          {ddl ? info && <pre>{info.ddl || t('没有可见的定义。')}</pre> : <dl>
            <div><dt>{t('类型')}</dt><dd>{type}</dd></div>
            {columns.slice(1).map(([key, label]) => selected[key] && <div key={key}><dt>{label}</dt><dd>{selected[key]}</dd></div>)}
            {info && <>
              {info.extension && <div><dt>{t('所属扩展')}</dt><dd>{info.extension}</dd></div>}
              {info.comment && <div><dt>{t('注释')}</dt><dd>{info.comment}</dd></div>}
              {info.objectFile && <div><dt>{t('对象文件')}</dt><dd>{info.objectFile}</dd></div>}
              {pg && !proc && <>
                <div><dt>{t('返回集')}</dt><dd>{t(info.returnsSet ? '是' : '否')}</dd></div>
                <div><dt>{t('严格')}</dt><dd>{t(info.strict ? '是' : '否')}</dd></div>
                <div><dt>{t('估计耗费')}</dt><dd>{info.cost}</dd></div>
                <div><dt>{t('估计行数')}</dt><dd>{info.rows}</dd></div>
              </>}
              {info.body && <div><dt>{t('主体')}</dt><dd><pre>{info.body}</pre></dd></div>}
            </>}
          </dl>}
        </div>
      </aside>}
    </div>
    {visible && action && !readOnly && <DatabaseRoutineDialog action={action} workspaceId={workspaceId}
      target={{ connectionId, database, schema, kind: view.kind, rawName: selected?.rawName ?? '', oid: selected?.oid ?? '' }}
      signature={selected?.name} info={info} onClose={() => setAction(undefined)} onChanged={createdName => {
        setAction(undefined);
        if (createdName) setView({ kind: view.kind, search: createdName + '(' });
        refresh(!!createdName);
      }} />}
  </div>;
}
