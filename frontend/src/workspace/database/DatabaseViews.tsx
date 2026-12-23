import { useCallback, useLayoutEffect, useState } from 'react';
import { GetDatabaseView, ListDatabaseViews } from '../../../wailsjs/go/main/App';
import type { service } from '../../../wailsjs/go/models';
import { copyMenuText } from '../../components/ContextMenu';
import { useToast } from '../../components/Toast';
import { diagnostic, t } from '../../i18n';
import { GridTool } from './DatabaseGridTools';
import { useObjectList, type ObjectBrowserState, type ObjectColumn } from './DatabaseObjectList';
import { useDatabasePolicy } from './DatabasePolicy';
import { useDatabaseResource } from './useDatabaseResource';
import DatabaseViewDesigner, { type ViewAction } from './DatabaseViewDesigner';
import './DatabaseViews.css';

export function supportsViewBrowser(engine: string, kind: string) {
  return kind === 'VIEW' && ['postgres', 'mysql', 'mariadb'].includes(engine) ||
    kind === 'MATERIALIZED VIEW' && engine === 'postgres';
}

function ViewIcon({ materialized }: { materialized: boolean }) {
  return <svg className="db-view-icon" aria-hidden="true" data-materialized={materialized} width="16" height="16" viewBox="0 0 16 16" fill="none">
    <rect x="1" y="1" width="13" height="11" rx="2" fill="currentColor" opacity=".22" />
    <path d="M1 4V3a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1Z" fill="currentColor" />
    <path d="M5 4v7M1 7.5h5" stroke="currentColor" strokeWidth=".75"/>
    <path d="M5 11c3-4.5 7-4.5 10 0-3 4.5-7 4.5-10 0Z" fill="var(--panel)" stroke="currentColor" strokeWidth="1.4"/>
    <circle cx="10" cy="11" r="1.7" fill="currentColor" />
  </svg>;
}

export default function DatabaseViews({ workspaceId, connectionId, profileName, catalog, engine, view, setView, visible, scope, open, refresh }: {
  workspaceId: string; connectionId: string; profileName: string; catalog: service.DatabaseCatalog; engine: string;
  view: ObjectBrowserState; setView(view: ObjectBrowserState): void; visible: boolean; scope?: Set<string>;
  open(item: service.DatabaseCatalogTable): void; refresh(name?: string, dropped?: boolean): void;
}) {
  const { database, schema } = catalog;
  const kind = view.kind;
  const materialized = kind === 'MATERIALIZED VIEW';
  const pg = engine === 'postgres';
  const title = t(materialized ? '物化视图' : '视图');
  const toast = useToast();
  const { readOnly } = useDatabasePolicy();
  const [action, setAction] = useState<ViewAction>();
  const [inspector, setInspector] = useState(true);
  const [tab, setTab] = useState('properties');
  const load = useCallback((request: string) => ListDatabaseViews(workspaceId, {
    connectionId, database, schema, kind, name: '',
  }, request), [workspaceId, connectionId, database, schema, kind]);
  const views = useDatabaseResource(workspaceId, load, visible);
  const items = (views.data ?? []).filter(v => !scope || scope.has(v.name));
  const columns: ObjectColumn<service.DatabaseView>[] = [['name', t('名称')]];
  if (pg) columns.push(['oid', 'OID']);
  columns.push(['owner', t(pg ? '所有者' : '定义者')]);
  if (materialized) columns.push(['tablespace', t('表空间')], ['fillfactor', t('填充因子')]);
  else columns.push(['security', t('安全性')]);
  if (pg) columns.push(['acl', 'ACL'], ['comment', t('注释')]);
  const { selected, count, renderList } = useObjectList(items, columns, v => v.name, view, setView, visible);
  const loadDetail = useCallback((request: string) => GetDatabaseView(workspaceId, {
    connectionId, database, schema, kind, name: selected.name,
  }, request), [workspaceId, connectionId, database, schema, kind, selected]);
  const detail = useDatabaseResource(workspaceId, loadDetail, visible && !!selected);
  const info = detail.data;
  const item = info?.view ?? selected;
  const ready = !!info?.version && !detail.busy && !detail.error && !views.error;
  const managed = info?.extension ? t('由扩展 {0} 管理，不能单独修改或删除。', info.extension) : '';
  const editable = ready && !managed;
  const icon = <ViewIcon materialized={materialized} />;
  useLayoutEffect(() => { if (!visible) setAction(undefined); }, [visible]);
  function openData(row: service.DatabaseView) {
    if (materialized && !row.populated) {
      setInspector(true);
      setTab('properties');
      return;
    }
    open({ name: row.name, schema, kind });
  }
  async function copy() {
    try {
      await copyMenuText(tab === 'ddl' ? info!.ddl : tab === 'rules' ? info!.rules.join('\n') : item.name);
      toast.success(t('已复制'));
    } catch (error) { toast.error(diagnostic(error)); }
  }
  return <div className="db-routines db-views" data-kind={kind}>
    <div className="db-routine-tools">
      <strong>{title} <small>{count}</small></strong>
      <GridTool icon="open" label={t('打开数据')} disabled={!item || (materialized && !item.populated)} onClick={() => openData(item)} />
      {!readOnly && <>
        <GridTool icon="edit" label={t('设计视图')} title={managed || t('设计视图')} disabled={!editable} onClick={() => setAction('edit')} />
        <GridTool icon="add" text label={t(materialized ? '新建物化视图' : '新建视图')} disabled={!schema} onClick={() => setAction('create')} />
        <GridTool icon="copy" label={t('另存为')} disabled={!ready || !info?.definition} onClick={() => setAction('copy')} />
        <GridTool icon="remove" data-danger label={t('删除视图')} title={managed || t('删除视图')} disabled={!editable} onClick={() => setAction('drop')} />
        {materialized && <GridTool icon="reload" text label={t('刷新数据')} disabled={!editable} onClick={() => setAction('refresh')} />}
      </>}
      <GridTool icon="refresh" label={t('刷新列表')} onClick={() => refresh()} />
      <input type="search" className="input" aria-label={t('筛选列表')} placeholder={t('搜索视图…')}
        value={view.search} onChange={e => setView({ ...view, search: e.target.value })} />
      <GridTool icon="inspector" label={t('显示详情')} aria-pressed={inspector} onClick={() => setInspector(!inspector)} />
    </div>
    <div className="db-routine-panes">
      {views.error ? <p role="alert" className="alert alert-error">{views.error}</p>
        : renderList(title, icon, openData, views.busy ? <p role="status" className="db-message">{t('正在读取视图…')}</p> : undefined)}
      {inspector && item && !views.error && <aside className="db-routine-info" data-ddl={tab !== 'properties'} aria-label={t('对象详情')}>
        <div className="db-structure-tabs">
          <button type="button" aria-pressed={tab === 'properties'} onClick={() => setTab('properties')}>{t('属性')}</button>
          <button type="button" aria-pressed={tab === 'ddl'} onClick={() => setTab('ddl')}>DDL</button>
          {pg && !materialized && <button type="button" aria-pressed={tab === 'rules'} onClick={() => setTab('rules')}>{t('规则')}</button>}
          <GridTool icon="copy" label={t(tab === 'ddl' ? '复制 DDL' : tab === 'rules' ? '复制规则' : '复制名称')}
            disabled={tab === 'ddl' && !info?.ddl || tab === 'rules' && !info?.rules?.length} onClick={() => void copy()} />
        </div>
        <div key={item.name + tab} className="db-routine-scroll">
          <h3>{icon}{item.name}</h3>
          <p>{[profileName, database, schema !== database && schema].filter(Boolean).join(' / ')}</p>
          {detail.busy && <p role="status">{t('正在读取定义…')}</p>}
          {detail.error && <div role="alert" className="alert alert-error">{detail.error}
            <button type="button" className="btn btn-sm" onClick={detail.refresh}>{t('重试')}</button></div>}
          {tab === 'properties' ? <dl>
            {materialized && <div><dt>{t('数据状态')}</dt><dd>{t(item.populated ? '已填充' : '尚未填充，请先刷新数据。')}</dd></div>}
            {columns.slice(1).map(([key, label]) => <div key={key}><dt>{label}</dt>
              <dd>{item[key] || (key === 'fillfactor' || key === 'tablespace' ? t('默认') : '—')}</dd></div>)}
            {info && !materialized && <>
              {pg && <div><dt>{t('安全屏障')}</dt><dd>{t(info.securityBarrier ? '是' : '否')}</dd></div>}
              <div><dt>{t('检查选项')}</dt><dd>{info.checkOption || t('无')}</dd></div>
            </>}
            {info?.extension && <div><dt>{t('所属扩展')}</dt><dd>{info.extension}</dd></div>}
          </dl> : info && <pre>{tab === 'ddl' ? info.ddl || t('没有可见的定义。') :
            info.rules?.join('\n\n') || t('没有自定义规则。')}</pre>}
        </div>
      </aside>}
    </div>
    {visible && !readOnly && action && <DatabaseViewDesigner workspaceId={workspaceId} connectionId={connectionId} engine={engine}
      kind={kind} action={action} catalog={catalog} item={action === 'create' ? undefined : item}
      detail={action === 'create' ? undefined : info} onClose={() => setAction(undefined)}
      onChanged={name => { setAction(undefined); refresh(name, action === 'drop'); }} />}
  </div>;
}
