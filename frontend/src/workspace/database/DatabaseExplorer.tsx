import { useAIReferences } from '../AIWorkspace';
import type { AIReference } from '../AIWorkspace';
import DatabaseViews, { supportsViewBrowser } from './DatabaseViews';
import type { ObjectBrowserState } from './DatabaseObjectList';
import DatabaseRoutines, { routineKey } from './DatabaseRoutines';
import { useDatabaseResource } from './useDatabaseResource';
import DatabaseCreateTable from './DatabaseCreateTable';
import { GridTool, GridToolIcon } from './DatabaseGridTools';
import { qualifiedTableName } from './databaseGridFormats';
import { useDatabasePolicy } from './DatabasePolicy';
import { Grid, StructureTables, ResultGrid, appendMapping, type AppendPaste } from './DatabaseResultGrid';
import { DatabaseTabScope, useDatabaseActivity } from './DatabaseActivity';
import { createContext, useContext, useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { createPortal } from 'react-dom';
import {
  CancelDatabaseRequest, GetDatabaseTableStructure, ListDatabaseCatalog, PreviewDatabaseTable, RunDatabaseQuery, UpdateDatabaseCellsInTab,
} from '../../../wailsjs/go/main/App';
import { service } from '../../../wailsjs/go/models';
import DatabaseFilters, { applyFilters, editFilters, hasOversizedList } from './DatabaseFilters';
import Dropdown from '../../components/Dropdown';
import { TreeCaretIcon } from '../../components/FileIcons';
import ActionMenu from '../../components/ActionMenu';
import { copyMenuText, pasteMenuText, useContextMenu } from '../../components/ContextMenu';
import { useConfirmation } from '../../components/ConfirmationDialog';
import { useToast } from '../../components/Toast';
import { diagnostic, t } from '../../i18n';
import { formatDatabaseClipboard, maxPasteBytes, parseDatabaseClipboard } from './databaseClipboard';
import { draftIdentity, previewUpdate, rowIdentity, stageChanges, type DraftRows } from './databaseEdits';
import { useGridLayout } from './databaseGridLayout';
import { databaseTabLabel } from './DatabaseTabs';
import type { DatabaseTab, QueryTab, QueryTransaction, TableTab, TableTarget } from './DatabaseTabs';
import DatabaseSQLEditor, { type SQLExecutionRange } from './DatabaseSQLEditor';
import { DatabaseExplainPlan } from './DatabaseExplainPlan';
import DatabaseSQLLibrary, { sqlLibraryEvent } from './DatabaseSQLLibrary';
import DatabaseDesign from './DatabaseDesign';
import { DatabaseExport, DatabaseImport } from './DatabaseTransfer';

const TransferSlot = createContext<HTMLSpanElement | null>(null);

function TransferButtons({ active, onImport, onExport, exportOnly }: { active?: string; exportOnly?: boolean; onImport?: () => void; onExport?: () => void }) {
  const slot = useContext(TransferSlot);
  const buttons = <>
    {!exportOnly && <GridTool icon="import" text label={t('导入')} aria-expanded={active === 'import'} disabled={!onImport} onClick={onImport} />}
    <GridTool icon="export" text label={t('导出')} aria-expanded={active === 'export'} disabled={!onExport} onClick={onExport} />
  </>;
  return slot ? createPortal(buttons, slot) : buttons;
}

const schemaEngines = ['postgres', 'sqlserver', 'oracle', 'duckdb'];
const sqlEngines = ['mysql', 'postgres', 'mariadb', 'sqlite', 'sqlserver'];

function CatalogTreeIcon({ kind }: { kind: string }) {
  return <span aria-hidden="true" className="db-catalog-kind-icon" data-kind={kind.toLowerCase()}>
    {kind === 'database' ? <svg viewBox="0 0 16 16" width="15" height="15" fill="currentColor">
      <ellipse cx="8" cy="3" rx="6.2" ry="2.5" /><path d="M1.8 5v3.3c0 3.2 12.4 3.2 12.4 0V5c-2.7 2.2-9.7 2.2-12.4 0M1.8 10v3c0 3.2 12.4 3.2 12.4 0v-3c-2.7 2.2-9.7 2.2-12.4 0" />
    </svg> : kind === 'schema' ? <svg viewBox="0 0 16 16" width="15" height="15" fill="currentColor">
      <rect x="5" y="1" width="6" height="4" rx="1" /><path d="M7.5 5h1v3h5v2h-1V9H3.5v1h-1V8h5Z" /><rect x="0.5" y="10" width="5" height="5" rx="1" /><rect x="5.5" y="10" width="5" height="5" rx="1" /><rect x="10.5" y="10" width="5" height="5" rx="1" />
    </svg> : kind === 'backup' ? <svg viewBox="0 0 16 16" width="15" height="15" stroke="currentColor" strokeWidth="1.5" fill="none"><path d="M2 7a6 6 0 1 1 2 6M2 2v5h5M8 4v4l3 2" /></svg> :
    kind === 'FUNCTION' || kind === 'PROCEDURE' ? <span className="db-catalog-function">ƒx</span> :
      <svg viewBox="0 0 16 16" width="15" height="15" fill="currentColor"><rect x="1" y="1" width="14" height="14" rx="2" /><path d="M1 5h14M1 9h14M6 5v10M11 5v10" stroke="var(--panel)" strokeWidth="1" opacity=".65" /></svg>}
  </span>;
}

const favoriteEvent = 'termferry:database-favorites';

function readFavorites(key: string): string[] {
  try {
    const saved: unknown = JSON.parse(localStorage.getItem(key) || '[]');
    return Array.isArray(saved) ? saved.filter((item): item is string => typeof item === 'string') : [];
  } catch { return []; }
}

export default function DatabaseExplorer({ toolbar, workspaceId, connection, profileId, profileName, account, serverId, engine, directory, shown, visible,
  tabs, activeTab, browserView, drafts, onOpenTable, onViewChanged, onOpenQuery, onOpenBackup, onShowObjects, onTableView, onSQLChange, onTransactionChange }: {
  workspaceId: string;
  connection: service.DatabaseConnectionInfo;
  profileId: string;
  profileName: string;
  account: string;
  serverId: string;
  engine: string;
  directory?: HTMLDivElement | null;
  toolbar?: HTMLDivElement | null;
  shown: boolean;
  visible: boolean;
  tabs: DatabaseTab[];
  activeTab?: string;
  browserView?: ObjectBrowserState;
  drafts: QueryTab[];
  onOpenTable(target: TableTarget, view?: TableTab['view']): void;
  onViewChanged(target: TableTarget, dropped: boolean): void;
  onOpenQuery(database: string, schema: string, draft?: QueryTab, sql?: string): void;
  onOpenBackup?(database: string): void;
  onShowObjects(group?: ObjectBrowserState): void;
  onTableView(id: string, view: TableTab['view']): void;
  onSQLChange(id: string, sql: string): void;
  onTransactionChange(id: string, transaction?: QueryTransaction): void;
}) {
  const { readOnly } = useDatabasePolicy();
  const openMenu = useContextMenu();
  const [creating, setCreating] = useState(false);
  const [database, setDatabase] = useState(connection.database ?? '');
  const [schema, setSchema] = useState('');
  const [closedDatabase, setClosedDatabase] = useState<string>();
  const [closedSchema, setClosedSchema] = useState<string>();
  const [objectFilter, setObjectFilter] = useState('');
  const [showObjectSearch, setShowObjectSearch] = useState(false);
  const objectSearchId = useId();
  const favoriteKey = 'termferry.database-favorites.' + profileId;
  const [favorites, setFavorites] = useState(() => readFavorites(favoriteKey));
  const [catalogView, setCatalogView] = useState<'all' | 'favorites' | 'recent'>('all');
  const recentKey = 'termferry.database-recent.' + profileId;
  const [recent, setRecent] = useState(() => readFavorites(recentKey));
  useEffect(() => setRecent(readFavorites(recentKey)), [recentKey]);
  const [favoriteError, setFavoriteError] = useState('');
  useEffect(() => {
    const refresh = () => setFavorites(readFavorites(favoriteKey));
    refresh();
    window.addEventListener(favoriteEvent, refresh);
    window.addEventListener('storage', refresh);
    return () => {
      window.removeEventListener(favoriteEvent, refresh);
      window.removeEventListener('storage', refresh);
    };
  }, [favoriteKey]);
  const [showSQLLibrary, setShowSQLLibrary] = useState(false);
  useEffect(() => { if (!shown || !visible) setShowSQLLibrary(false); }, [shown, visible]);
  const [transferSlot, setTransferSlot] = useState<HTMLSpanElement | null>(null);
  const selected = tabs.find(({ id }) => id === activeTab);
  const [lastTable, setLastTable] = useState('');
  const lastObject = useRef<HTMLButtonElement>(null);
  useAIReferences(database ? [{
    id: JSON.stringify([workspaceId, profileId, 'database', database, schema]), kind: 'database',
    name: database, source: profileName, workspaceId, detail: schema,
    grant: { kind: 'database', workspaceId, connectionId: profileId, database, schema,
      serverId, account, resourceId: [profileId, database, schema || database].join('/') },
  }, ...tabs.flatMap((tab): AIReference[] => tab.kind === 'table' ? [{
    id: JSON.stringify([workspaceId, profileId, 'catalog-table', tab.database, tab.schema, tab.table]), kind: 'table', name: [tab.schema, tab.table].filter(Boolean).join('.'),
    source: profileName + ' · ' + tab.database, workspaceId,
  }] : [])] : []);
  useLayoutEffect(() => {
    if (!selected) return;
    setDatabase(selected.database);
    setSchema(selected.schema ?? '');
    setClosedDatabase(undefined);
    setClosedSchema(undefined);
  }, [selected?.id]);
  useEffect(() => {
    if (selected?.kind !== 'table') return;
    const id = JSON.stringify([selected.database, selected.schema, selected.table]);
    setLastTable(id);
    const next = [id, ...readFavorites(recentKey).filter(item => item !== id)].slice(0, 30);
    setRecent(next);
    try { localStorage.setItem(recentKey, JSON.stringify(next)); } catch { /* Keep session history available. */ }
  }, [selected?.id, recentKey]);
  const view = selected?.kind === 'table' ? selected.view : selected ? 'sql' : 'objects';
  const [knownDatabases, setKnownDatabases] = useState<string[]>([]);
  const [knownSchemas, setKnownSchemas] = useState<{ database: string; names: string[] }>();
  const objectSearch = useRef<HTMLInputElement>(null);
  const objectResults = useRef<HTMLDivElement>(null);
  const focusSearch = useRef(false);
  useLayoutEffect(() => {
    if (visible && focusSearch.current && objectSearch.current) {
      focusSearch.current = false;
      objectSearch.current.focus({ preventScroll: true });
    }
  }, [showObjectSearch, view, visible]);
  const loadCatalog = useCallback((requestId: string) => {
    const input = { connectionId: profileId, database, schema, includeRoutines: true };
    return ListDatabaseCatalog(workspaceId, input, requestId);
  }, [workspaceId, profileId, database, schema]);
  const catalog = useDatabaseResource(workspaceId, loadCatalog);
  useEffect(() => {
    if (!catalog.data) return;
    setKnownDatabases(catalog.data.databases ?? []);
    setKnownSchemas({ database, names: catalog.data.schemas ?? [] });
  }, [catalog.data, database]);
  const currentDatabase = catalog.data?.database ?? database;
  const currentSchema = catalog.data?.schema ?? schema;
  const ready = !!catalog.data && !catalog.busy && !catalog.error;
  useLayoutEffect(() => {
    if (visible && ready && view === 'objects' && !browserView) {
      lastObject.current?.scrollIntoView({ block: 'nearest', inline: 'nearest' });
    }
  }, [visible, ready, view, browserView]);
  const tables = ready ? catalog.data?.tables ?? [] : [];
  const routines = catalog.data?.routines;
  const searchTerm = objectFilter.trim().toLowerCase();
  const matchesSearch = ({ name }: { name: string }) => name.toLowerCase().includes(searchTerm);
  const isView = (item: service.DatabaseCatalogTable) => item.kind.toLowerCase().includes('view');
  const isMaterialized = (item: service.DatabaseCatalogTable) => item.kind.toUpperCase() === 'MATERIALIZED VIEW';
  const currentTable = selected?.kind === 'table' && selected.database === currentDatabase
    ? tables.find((table) => table.name === selected.table && table.schema === selected.schema) : undefined;
  const identity = (table: service.DatabaseCatalogTable) => JSON.stringify([currentDatabase, table.schema, table.name]);
  const isFavorite = (table: service.DatabaseCatalogTable) => favorites.includes(identity(table));
  const catalogTables = tables.filter((table) => catalogView === 'all' ||
    (catalogView === 'favorites' ? isFavorite(table) : recent.includes(identity(table))))
    .sort((a, b) => catalogView === 'recent' ? recent.indexOf(identity(a)) - recent.indexOf(identity(b))
      : Number(isFavorite(b)) - Number(isFavorite(a)));
  const catalogRoutines = ready && catalogView === 'all' ? (routines ?? []) : [];
  const visibleTables = catalogTables.filter(matchesSearch);
  const visibleRoutines = catalogRoutines.filter(matchesSearch);

  useAIReferences(ready ? tables.map((table): AIReference => ({
    id: JSON.stringify([workspaceId, profileId, 'catalog-table', currentDatabase, table.schema, table.name]),
    kind: 'table', name: [table.schema, table.name].filter(Boolean).join('.'),
    source: profileName + ' · ' + currentDatabase, workspaceId,
  })) : []);
  const groups: { kind: string; title: string; objects: (service.DatabaseCatalogTable | service.DatabaseRoutine)[] }[] = [
    { kind: 'TABLE', title: t('表'), objects: catalogTables.filter((item) => !isView(item)) },
    { kind: 'VIEW', title: t('视图'), objects: catalogTables.filter(item => isView(item) && !isMaterialized(item)) },
    { kind: 'MATERIALIZED VIEW', title: t('物化视图'), objects: catalogTables.filter(isMaterialized) },
    ...(['mysql', 'mariadb', 'postgres', 'sqlserver', 'oracle'].includes(engine) ? [
      { kind: 'FUNCTION', title: t('函数'), objects: catalogRoutines.filter((item) => item.kind === 'FUNCTION') },
      { kind: 'PROCEDURE', title: t('存储过程'), objects: catalogRoutines.filter((item) => item.kind === 'PROCEDURE') },
    ] : []),
  ];

  function toggleFavorite(table: service.DatabaseCatalogTable) {
    const id = identity(table);
    const current = readFavorites(favoriteKey);
    try {
      localStorage.setItem(favoriteKey, JSON.stringify(current.includes(id) ? current.filter((item) => item !== id) : [...current, id]));
      window.dispatchEvent(new Event(favoriteEvent));
      setFavoriteError('');
    } catch (failure) { setFavoriteError(diagnostic(failure)); }
  }
  const favoritesFilter = <div className="db-catalog-views" role="group" aria-label={t('对象范围')}>
    {(['all', 'favorites', 'recent'] as const).map((mode, index) => <button key={mode} type="button"
      aria-pressed={catalogView === mode} onClick={() => { if (browserView) onShowObjects(); setCatalogView(mode); setClosedDatabase(undefined); setClosedSchema(undefined); }}>{[t('全部'), t('收藏'), t('最近')][index]}</button>)}
  </div>;
  const objectList = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    if (browserView?.selected && visible) {
      objectList.current?.querySelector('details[open] .db-object[aria-pressed=true]')?.scrollIntoView({ block: 'nearest' });
    }
  }, [browserView?.selected, visible, ready]);
  function highlight(name: string) {
    const term = objectFilter.trim();
    const i = name.toLowerCase().indexOf(term.toLowerCase());
    if (!term || i < 0) return name;
    return <>{name.slice(0, i)}<mark>{name.slice(i, i + term.length)}</mark>{name.slice(i + term.length)}</>;
  }
  function focusObject(direction: number) {
    const buttons = [...(objectList.current?.querySelectorAll<HTMLButtonElement>('details[open] .db-object') ?? [])];
    const i = buttons.findIndex(item => item === document.activeElement);
    const next = i < 0 ? (direction > 0 ? 0 : buttons.length - 1) : i + direction;
    buttons[next]?.focus();
  }
  const favoriteButton = (table: service.DatabaseCatalogTable) => {
    const label = t(isFavorite(table) ? '取消收藏 {0}' : '收藏 {0}', table.name);
    return <button type="button" className="db-favorite" aria-pressed={isFavorite(table)}
      aria-label={label} title={label} onClick={() => toggleFavorite(table)}
      onDoubleClick={event => event.stopPropagation()}>{isFavorite(table) ? '★' : '☆'}</button>;
  };
  const databases = [...new Set([...(catalog.data?.databases ?? knownDatabases), currentDatabase].filter(Boolean))];
  const schemas = [...new Set([currentSchema, ...(catalog.data?.schemas ?? (knownSchemas?.database === database ? knownSchemas.names : []))])];
  const emptyCatalogMessage = t(catalogView !== 'all' ? '没有匹配的对象。' : '当前库没有对象。');
  const emptyObjectMessage = t(objectFilter.trim() || catalogView !== 'all' ? '没有匹配的对象。' : '当前库没有对象。');

  const confirm = useConfirmation();
  async function chooseDatabase(name: string) {
    if (name !== currentDatabase && tabs.some((tab) => tab.kind === "query" && tab.transaction && tab.database === currentDatabase) && !await confirm({
      title: t("切换数据库"), message: t("当前库有未结束或状态未知的事务。事务仍保留在原查询标签，切换数据库不会提交。"), actionLabel: t("切换"),
    })) return;
    setClosedDatabase(undefined);
    setClosedSchema(undefined);
    if (name !== currentDatabase) {
      setDatabase(name);
      setSchema('');
    }
    onShowObjects();
  }

  function showRoutines(kind: string, item?: service.DatabaseRoutine) {
    const first = item ?? catalogRoutines.find(r => r.kind === kind);
    onShowObjects({ kind, selected: first && routineKey(first), search: '' });
  }

  function showViews(kind: string, name?: string) {
    onShowObjects({ kind, selected: name, search: '' });
  }

  function showObjects() {
    // The table group is the root object view. Clear a previously selected
    // routine/view browser before the native details disclosure toggles.
    onShowObjects();
  }

  function chooseObject(table: service.DatabaseCatalogTable, view?: TableTab['view']) {
    onOpenTable({ connectionId: profileId, database: currentDatabase, schema: table.schema, table: table.name, viewKind: isView(table) ? table.kind : undefined }, view);
  }

  function chooseSchema(name: string) {
    setClosedSchema(undefined);
    if (name !== currentSchema) setSchema(name);
    onShowObjects();
  }

  function closeObjectSearch() {
    setObjectFilter('');
    setShowObjectSearch(false);
    document.getElementById(objectSearchId + '-toggle')?.focus({ preventScroll: true });
  }

  const openObjectSearch = useCallback(() => {
    if (selected) onShowObjects();
    setShowObjectSearch(true);
    if (objectSearch.current) objectSearch.current.focus({ preventScroll: true });
    else focusSearch.current = true;
  }, [selected, onShowObjects]);

  const queryAvailable = sqlEngines.includes(engine);
  const backupAvailable = !!onOpenBackup && ['mysql', 'postgres', 'doris', 'sqlite'].includes(engine);
  function openScopeMenu(event: React.MouseEvent<HTMLButtonElement>, name: string, databaseName: string, schemaName?: string) {
    event.currentTarget.focus({ preventScroll: true });
    const refreshable = databaseName === currentDatabase && (schemaName === undefined || schemaName === currentSchema);
    openMenu(event, name, [[
      { label: t('查看对象'), icon: <GridToolIcon icon="open" />, run: () => schemaName === undefined
        ? chooseDatabase(databaseName) : chooseSchema(schemaName) },
      ...(queryAvailable ? [{ label: t('新建查询'), icon: <GridToolIcon icon="query" />,
        run: () => onOpenQuery(databaseName, schemaName ?? (databaseName === currentDatabase ? currentSchema : '')) }] : []),
      ...(backupAvailable && schemaName === undefined ? [{ label: t('备份与恢复'), icon: <GridToolIcon icon="export" />,
        run: () => onOpenBackup?.(databaseName) }] : []),
    ], [
      ...(refreshable ? [{ label: t('刷新库表'), icon: <GridToolIcon icon="refresh" />, disabled: catalog.busy, run: catalog.refresh }] : []),
      { label: t('复制名称'), icon: <GridToolIcon icon="copy" />, run: () => copyMenuText(name) },
    ]]);
  }

  function openRelationMenu(event: React.MouseEvent<HTMLButtonElement>, item: service.DatabaseCatalogTable) {
    event.currentTarget.focus({ preventScroll: true });
    openMenu(event, item.name, [[
      { label: t('打开数据'), icon: <GridToolIcon icon="open" />, run: () => chooseObject(item) },
      { label: t('查看结构'), icon: <GridToolIcon icon="inspector" />, run: () => chooseObject(item, 'structure') },
      ...(supportsViewBrowser(engine, item.kind.toUpperCase()) ? [{ label: t('查看详情'), icon: <GridToolIcon icon="query" />,
        run: () => {
          setObjectFilter('');
          showViews(item.kind.toUpperCase(), item.name);
        } }] : []),
    ], [
      { label: t(isFavorite(item) ? '取消收藏 {0}' : '收藏 {0}', item.name), icon: <GridToolIcon icon="pin" />, run: () => toggleFavorite(item) },
      { label: t('复制名称'), icon: <GridToolIcon icon="copy" />, run: () => copyMenuText(item.name) },
      ...(item.schema ? [{ label: t('复制限定名称'), icon: <GridToolIcon icon="copy" />,
        run: () => copyMenuText(qualifiedTableName({ engine, connectionId: profileId, database: currentDatabase, schema: item.schema, table: item.name })) }] : []),
    ]]);
  }

  function openRoutineMenu(event: React.MouseEvent<HTMLButtonElement>, item: service.DatabaseRoutine) {
    event.currentTarget.focus({ preventScroll: true });
    openMenu(event, item.name, [[
      { label: t('查看详情'), icon: <GridToolIcon icon="inspector" />, run: () => {
        setObjectFilter('');
        showRoutines(item.kind, item);
      } },
      { label: t('复制签名'), icon: <GridToolIcon icon="copy" />, run: () => copyMenuText(item.name) },
    ]]);
  }

  const schemaDropdown = <Dropdown aria-label="Schema" value={currentSchema} onValueChange={chooseSchema}>
    {schemas.map((name) => <option key={name} value={name}>{name || t('选择 Schema')}</option>)}
  </Dropdown>;

  const catalogFields = <div className="db-catalog-fields">
        {!directory && <>
        <span className="db-location">{[profileName, currentDatabase, currentSchema !== currentDatabase && currentSchema].filter(Boolean).join(' / ')}</span>
        <label className="field"><span className="field-label">{t('数据库')}</span>
          <Dropdown aria-label={t('数据库')} value={currentDatabase} onValueChange={chooseDatabase}>
            {!currentDatabase && <option value="">{t('选择数据库')}</option>}
            {databases.map((name) => <option key={name} value={name}>{name}</option>)}
          </Dropdown>
        </label>
        {schemaEngines.includes(engine) && <label className="field"><span className="field-label">Schema</span>{schemaDropdown}</label>}
        <GridTool icon="refresh" label={t('刷新库表')} onClick={catalog.refresh} disabled={catalog.busy} />
        </>}
        {directory && <div className="db-catalog-toolbar">
          {favoritesFilter}
          <div className="db-catalog-actions">
            <GridTool icon="refresh" label={t('刷新库表')} onClick={catalog.refresh} disabled={catalog.busy} />
          </div>
        </div>}
        {!directory && favoritesFilter}
      </div>;
  const catalogObjects = <>
      {catalog.error && <p className="alert alert-error" role="alert">{catalog.error}</p>}
      {catalog.busy ? <p className="db-message" role="status">{t('正在读取库表…')}</p>
        : !catalog.error && !catalogTables.length && !catalogRoutines.length && <p className="db-message" role="status">{emptyCatalogMessage}</p>}
      <div className="db-object-list" ref={objectList} onKeyDown={e => {
        if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
          e.preventDefault();
          focusObject(e.key === 'ArrowDown' ? 1 : -1);
        }
      }}>
        {groups.filter(group => group.objects.length > 0 || (
          (directory || supportsViewBrowser(engine, group.kind) || group.kind === 'FUNCTION' || group.kind === 'PROCEDURE') && ready && catalogView === 'all' &&
          (group.kind !== 'MATERIALIZED VIEW' || engine === 'postgres'))).map(({ kind, title, objects }) => <details key={JSON.stringify([currentDatabase, currentSchema, kind])}
          data-group={kind} open={browserView?.kind === kind || catalogView !== 'all' || !directory && kind === 'VIEW' && !tables.some((item) => !isView(item))}>
          <summary aria-current={browserView?.kind === kind || undefined} onClick={event => {
            if (kind === 'TABLE') {
              if (browserView) showObjects();
            } else if (supportsViewBrowser(engine, kind)) {
              if (browserView?.kind !== kind) {
                event.preventDefault();
                showViews(kind);
              }
            } else if (kind === 'FUNCTION' || kind === 'PROCEDURE') {
              if (browserView?.kind !== kind) {
                event.preventDefault();
                showRoutines(kind);
              }
            } else if (browserView) showObjects();
          }}>{directory && <CatalogTreeIcon kind={kind} />}<span>{title} ({objects.length})</span></summary>
          {objects.map((item) => 'rawName' in item
            ? <button key={routineKey(item)} type="button" className="db-object db-routine"
              aria-haspopup="menu" onContextMenu={event => openRoutineMenu(event, item)}
              aria-pressed={browserView?.kind === kind && browserView.selected === routineKey(item)}
              onClick={() => showRoutines(kind, item)}>
              <CatalogTreeIcon kind={kind} /><span title={item.name}>{item.name}</span>
            </button>
            : <div key={identity(item)} className="db-object-row">
              <button type="button" className="db-object" aria-pressed={currentTable === item || (browserView?.kind === kind && browserView.selected === item.name)}
                aria-haspopup="menu" onContextMenu={event => openRelationMenu(event, item)}
                onClick={event => {
                  if (supportsViewBrowser(engine, kind)) showViews(kind, item.name);
                  else if (!event.detail) chooseObject(item);
                }} onDoubleClick={() => chooseObject(item)}>
                <span className="db-object-icon" data-kind={kind.toLowerCase()} aria-label={title} />
                <span title={item.name}>{item.name}</span>
              </button>{favoriteButton(item)}
            </div>)}
        </details>)}
      </div>
      {directory && ready && <div className="db-catalog-utilities">
        {sqlEngines.includes(engine) && <button type="button" className="db-catalog-node" onClick={() => setShowSQLLibrary(true)}
          title={t('SQL 历史与收藏')}><span/><CatalogTreeIcon kind="query" /><span>{t('查询')}</span></button>}
        {onOpenBackup && ['mysql', 'postgres', 'doris', 'sqlite'].includes(engine) && <button type="button" className="db-catalog-node"
          onClick={() => onOpenBackup(currentDatabase)} title={t('备份与恢复')}><span/><CatalogTreeIcon kind="backup" /><span>{t('备份')}</span></button>}
      </div>}
    </>;

  const databaseOpen = closedDatabase !== currentDatabase;
  const schemaOpen = closedSchema !== currentSchema;
  const hasSchemas = schemaEngines.includes(engine);
  const catalogPanel = <aside className="db-catalog" aria-label={t('库表导航')}>
    {catalogFields}
    {directory ? <div className="db-catalog-tree">
      {databases.map(name => {
        const active = name === currentDatabase;
        const expanded = active && databaseOpen;
        return <div key={name} className="db-catalog-database">
          <button type="button" className="db-catalog-node" aria-expanded={expanded} aria-label={t('数据库') + ' ' + name}
            aria-haspopup="menu" onContextMenu={event => openScopeMenu(event, name, name)}
            aria-current={active || undefined} title={name}
            onClick={() => active ? setClosedDatabase(expanded ? name : undefined) : void chooseDatabase(name)}>
            <TreeCaretIcon open={expanded} /><CatalogTreeIcon kind="database" /><span>{name}</span>
          </button>
          {expanded && <div className="db-catalog-children">
            {hasSchemas && schemas.some(Boolean) ? schemas.filter(Boolean).map(name => {
              const active = name === currentSchema;
              const expanded = active && schemaOpen;
              return <div key={name}>
                <button type="button" className="db-catalog-node" aria-expanded={expanded} aria-label={'Schema ' + name}
                  aria-haspopup="menu" onContextMenu={event => openScopeMenu(event, name, currentDatabase, name)}
                  aria-current={active || undefined} title={name}
                  onClick={() => active ? setClosedSchema(expanded ? name : undefined) : chooseSchema(name)}>
                  <TreeCaretIcon open={expanded} /><CatalogTreeIcon kind="schema" /><span>{name}</span>
                </button>
                {expanded && <div className="db-catalog-children">{catalogObjects}</div>}
              </div>;
            }) : catalogObjects}
          </div>}
        </div>;
      })}
      {!databases.length && catalogObjects}
    </div> : catalogObjects}
  </aside>;


  useEffect(() => {
    if (!visible) return;
    function shortcut(event: KeyboardEvent) {
      if (event.defaultPrevented || event.isComposing || event.altKey || event.shiftKey ||
          !(event.ctrlKey || event.metaKey) || event.key.toLowerCase() !== 'p' || document.querySelector('dialog[open]')) return;
      event.preventDefault();
      openObjectSearch();
    }
    window.addEventListener('keydown', shortcut);
    return () => window.removeEventListener('keydown', shortcut);
  }, [visible, openObjectSearch]);

  const actions = (
      <div className="db-explorer-bar">
        <div className="db-view-tabs" role="group" aria-label={t('数据库视图')}>
          {selected?.kind === 'table' && (['data', 'structure'] as const).map((item) =>
            <GridTool key={item} icon={item === 'data' ? 'open' : 'inspector'} text label={t(item === 'data' ? '数据' : '结构')} aria-pressed={view === item}
              onClick={() => onTableView(selected.id, item)} />)}
          {queryAvailable && <GridTool icon="query" text label={t('新建查询')}
            onClick={() => onOpenQuery(currentDatabase, currentSchema)} />}
          {sqlEngines.includes(engine) && <GridTool icon="history" label={t('SQL 历史与收藏')} onClick={() => setShowSQLLibrary(true)} />}
          <GridTool icon="search" label={t('筛选对象')} title={t('筛选对象') + ' (⌘/Ctrl + P)'} id={objectSearchId + '-toggle'}
            aria-expanded={showObjectSearch && view === 'objects'} aria-controls={showObjectSearch && view === 'objects' ? objectSearchId : undefined}
            onClick={showObjectSearch && view === 'objects' ? closeObjectSearch : openObjectSearch} />
          {!readOnly && ['mysql', 'postgres'].includes(engine) && <GridTool icon="add" text label={t('新建表')}
            disabled={!ready || !currentDatabase} onClick={() => setCreating(true)} />}
          {showObjectSearch && view === 'objects' && <input ref={objectSearch} id={objectSearchId} className="input db-object-search" aria-label={t('筛选对象')}
              placeholder={t('筛选对象')} value={objectFilter}
              onChange={event => setObjectFilter(event.target.value)}
              onKeyDown={event => {
                if (event.nativeEvent.isComposing) return;
                if (event.key === 'Escape') {
                  event.preventDefault();
                  closeObjectSearch();
                } else if (event.key === 'ArrowDown' && !browserView) {
                  const first = objectResults.current?.querySelector<HTMLButtonElement>('.db-list-object');
                  if (first) {
                    event.preventDefault();
                    first.focus();
                  }
                } else if (event.key === 'Enter' && !browserView) {
                  if (visibleTables.length) chooseObject(visibleTables[0]);
                  else if (visibleRoutines.length) showRoutines(visibleRoutines[0].kind, visibleRoutines[0]);
                }
              }} />}
          <span ref={setTransferSlot} style={{ display: 'contents' }} />
          {!!drafts.length && <ActionMenu label={t('恢复 SQL 草稿')}>
            {drafts.map(draft => <button key={draft.id} type="button"
              onClick={() => onOpenQuery(draft.database, draft.schema ?? '', draft)}>
              {databaseTabLabel(draft, '')}
            </button>)}
          </ActionMenu>}
        </div>
      </div>
  );
  return <div hidden={!shown} className={`db-explorer${directory ? ' db-explorer-embedded' : ''}`}>
    {directory ? createPortal(<div className="db-directory-catalog">{catalogPanel}</div>, directory) : catalogPanel}
    <section className="db-explorer-main" aria-label={t('数据库对象')}>
      {toolbar ? visible && createPortal(actions, toolbar) : actions}
      {shown && visible && !readOnly && creating && <DatabaseCreateTable workspaceId={workspaceId}
        key={JSON.stringify([workspaceId, profileId, currentDatabase, currentSchema])}
        target={{ connectionId: profileId, database: currentDatabase, schema: currentSchema }}
        onClose={() => setCreating(false)} onCreated={target => {
          setCreating(false);
          setObjectFilter('');
          setCatalogView('all');
          catalog.refresh();
          onOpenTable(target);
        }} />}
      {shown && visible && showSQLLibrary && <DatabaseSQLLibrary profileId={profileId} profileName={profileName}
        current={selected?.kind === 'query' ? selected : undefined}
        onClose={() => setShowSQLLibrary(false)} onOpen={(record) => {
          setShowSQLLibrary(false);
          onOpenQuery(record.database, record.schema, undefined, record.sql);
        }} />}
      {favoriteError && <p className="alert alert-error" role="alert">{favoriteError}</p>}
      {view === 'objects' ? <div className="db-grid-output" ref={objectResults} onKeyDown={event => {
        if (browserView || !(event.target instanceof HTMLButtonElement) || !event.target.matches('.db-list-object')) return;
        if (event.key !== 'ArrowDown' && event.key !== 'ArrowUp') return;
        const buttons = [...event.currentTarget.querySelectorAll<HTMLButtonElement>('.db-list-object')];
        const index = buttons.indexOf(event.target) + (event.key === 'ArrowDown' ? 1 : -1);
        event.preventDefault();
        if (index < 0) objectSearch.current?.focus();
        else buttons[index]?.focus();
      }}>
        {catalog.error ? <p className="alert alert-error db-result-message" role="alert">{catalog.error}</p>
          : catalog.busy ? <p className="db-message" role="status">{t('正在读取库表…')}</p>
          : browserView && supportsViewBrowser(engine, browserView.kind) && catalog.data ? <DatabaseViews
            key={JSON.stringify([workspaceId, profileId, currentDatabase, currentSchema, browserView.kind])}
            workspaceId={workspaceId} connectionId={profileId} profileName={profileName} engine={engine} catalog={catalog.data}
            view={browserView} setView={onShowObjects} visible={shown && visible} open={chooseObject}
            scope={catalogView === 'all' && !searchTerm ? undefined : new Set(visibleTables.map(item => item.name))}
            refresh={(name, dropped) => {
              if (name) {
                onViewChanged({ connectionId: profileId, database: currentDatabase, schema: currentSchema, table: name, viewKind: browserView.kind }, !!dropped);
                onShowObjects({ kind: browserView.kind, selected: dropped ? undefined : name, search: '' });
                setObjectFilter('');
                setCatalogView('all');
              }
              catalog.refresh();
            }} />
          : browserView ? <DatabaseRoutines key={JSON.stringify([workspaceId, profileId, currentDatabase, currentSchema, browserView.kind])}
            workspaceId={workspaceId} connectionId={profileId} profileName={profileName} engine={engine}
            database={currentDatabase} schema={currentSchema} routines={visibleRoutines.filter(r => r.kind === browserView.kind)}
            view={browserView} setView={onShowObjects} visible={shown && visible}
            refresh={clearFilter => { if (clearFilter) setObjectFilter(''); catalog.refresh(); }} />
          : <Grid columns={[t('名称'), t('类型'), 'Schema', t('收藏')]} emptyMessage={emptyObjectMessage}
            onOpenRow={index => { if (visibleTables[index]) chooseObject(visibleTables[index]); }}
            rows={[...visibleTables.map(table => {
              const last = identity(table) === lastTable;
              return [<button type="button" className="db-list-object" ref={last ? lastObject : undefined}
                aria-current={last || undefined} onClick={event => { if (!event.detail) chooseObject(table); }}>
                <span className="db-object-icon" data-kind={table.kind} aria-hidden="true" /><span>{highlight(table.name)}</span>
              </button>, t(isMaterialized(table) ? '物化视图' : isView(table) ? '视图' : '表'), table.schema || '—', favoriteButton(table)];
            }),
              ...visibleRoutines.map((item) => [<button type="button" className="db-list-object" onClick={() => {
                const group = objectList.current?.querySelector<HTMLDetailsElement>('details[data-group="' + item.kind + '"]');
                if (group) group.open = true;
                showRoutines(item.kind, item);
              }}><CatalogTreeIcon kind={item.kind} /><span>{highlight(item.name)}</span></button>, t(item.kind === 'FUNCTION' ? '函数' : '存储过程'), item.schema, '—'])]} />}
      </div> : null}
      <TransferSlot.Provider value={transferSlot}>{tabs.map((tab) => {
        const shown = activeTab === tab.id;
        return <DatabaseTabScope.Provider key={tab.id} value={{ workspaceId, profileId, tabId: tab.id }}>
          <div className="db-tab-content" hidden={!shown}>
          {tab.kind === 'table' ? <DatabaseTable key={tab.revision ?? 0} engine={engine} workspaceId={workspaceId} table={tab}
            view={tab.view} visible={visible && shown} />
            : <SQLQuery key={JSON.stringify([workspaceId, profileId, tab.database, tab.schema, engine])} workspaceId={workspaceId} database={tab.database} schema={tab.schema ?? ''} engine={engine}
              profileId={profileId} sql={tab.sql} visible={visible && shown} includeAIReference={shown} transaction={tab.transaction}
              onTransactionChange={(transaction) => onTransactionChange(tab.id, transaction)}
              catalogRevision={catalog.revision} onSQLChange={(sql) => onSQLChange(tab.id, sql)} />}
          </div>
        </DatabaseTabScope.Provider>;
      })}</TransferSlot.Provider>
    </section>
  </div>;
}

function DatabaseTable({ engine, workspaceId, table, view, visible }: {
  engine: string;
  workspaceId: string; table: TableTarget; view: TableTab['view']; visible: boolean;
}) {
  const readOnly = useDatabasePolicy().readOnly || !!table.viewKind;
  const { connectionId, database, schema, table: name } = table;
  const loadStructure = useCallback((requestId: string) => GetDatabaseTableStructure(workspaceId, {
    connectionId, database, schema, table: name,
  }, requestId), [workspaceId, connectionId, database, schema, name]);
  const structure = useDatabaseResource(workspaceId, loadStructure);
  return <>
    <div className="db-structure" hidden={view !== 'structure'}>
      {structure.error && <p className="alert alert-error db-result-message" role="alert">{structure.error}</p>}
      {structure.data ? <>
        {!readOnly && ['mysql', 'postgres'].includes(engine) && <DatabaseDesign key={JSON.stringify([workspaceId, engine, connectionId, database, schema, name])} workspaceId={workspaceId} target={table} structure={structure.data} refresh={structure.refresh} visible={visible && view === 'structure'} />}
        <StructureTables structure={structure.data} target={{ ...table, engine }} />
      </> : structure.busy && <p className="db-result-message" role="status">{t('正在读取结构…')}</p>}
    </div>
    <TablePreview key={JSON.stringify([workspaceId, engine, connectionId, database, schema, name])} engine={engine} workspaceId={workspaceId} table={table} structure={structure.data}
      shown={view === 'data'} visible={visible && view === 'data'} />
  </>;
}

function TablePreview({ engine, workspaceId, table, structure, shown, visible }: {
  engine: string;
  workspaceId: string;
  table: TableTarget;
  structure?: service.DatabaseTableStructure;
  visible: boolean;
  shown: boolean;
}) {
  const confirm = useConfirmation();
  const readOnly = useDatabasePolicy().readOnly || !!table.viewKind;
  const [findOpen, setFindOpen] = useState(false);
  const [visited, setVisited] = useState(shown);
  useEffect(() => { if (shown) setVisited(true); }, [shown]);
  const [offsets, setOffsets] = useState([0]);
  const offset = offsets[offsets.length - 1];
  const [limit, setLimit] = useState(50);
  const [criteria, setCriteria] = useState<{ orGroups?: boolean; filters: service.DatabasePreviewFilter[]; sorts: service.DatabasePreviewSort[] }>({ filters: [], sorts: [] });
  const [draftFilters, setDraftFilters] = useState(() => editFilters([]));
  const [draftSorts, setDraftSorts] = useState<service.DatabasePreviewSort[]>([]);
  const [queryOptions, setQueryOptions] = useState(false);
  const { connectionId, database, schema, table: name } = table;
  const load = useCallback((requestId: string) => PreviewDatabaseTable(workspaceId, service.DatabasePreviewInput.createFrom({
    connectionId, database, schema, table: name, offset, limit, ...criteria,
  }), requestId), [workspaceId, connectionId, database, schema, name, offset, limit, criteria]);
  const [transfer, setTransfer] = useState<'export' | 'import'>();
  const [transferBusy, setTransferBusy] = useState(false);
  useDatabaseActivity('transfer', transferBusy);
  const canImport = !readOnly && ['postgres', 'mysql', 'mariadb'].includes(engine);
  const page = useDatabaseResource(workspaceId, load, shown || visited);
  const preferences = useGridLayout(engine, table, page.data?.columns);
  const { layout } = preferences;
  const primary = page.data?.editing?.key ?? structure?.indexes?.find(index => index.primary)?.columns ?? [];
  const structureColumns = structure?.columns ?? [];
  const availableColumns = structureColumns.length ? structureColumns : page.data?.columns ?? [];
  const appendEditing = readOnly ? undefined : page.data?.editing;
  const rowCount = page.data?.rows?.length ?? 0;

  const latestPage = useRef(page);
  latestPage.current = page;
  const writes = useRef(new Set<string>());
  useLayoutEffect(() => {
    const pending = writes.current;
    return () => {
      for (const requestId of pending) void CancelDatabaseRequest(workspaceId, requestId).catch(() => {});
      pending.clear();
    };
  }, [workspaceId]);

  const [drafts, setDrafts] = useState<DraftRows>(new Map());
  const [review, setReview] = useState(false);
  const [saving, setSaving] = useState(false);
  const [failure, setFailure] = useState('');
  const [failureField, setFailureField] = useState('');
  const [uncertainInserts, setUncertainInserts] = useState<string[]>([]);
  const needsReconciliation = uncertainInserts.some(id => drafts.has(id));
  const [adding, setAdding] = useState(false);
  const [insertValues, setInsertValues] = useState<Record<string, string | null | undefined>>({});
  const [appendPaste, setAppendPaste] = useState<AppendPaste>();
  useDatabaseActivity('draft', drafts.size > 0 || adding || !!appendPaste);
  useDatabaseActivity('saving', saving);
  const clipboardRead = useRef(0);
  const [selectedRows, setSelectedRows] = useState<{ result: service.DatabaseQueryResult; indexes: number[] }>();
  useLayoutEffect(() => {
    setAppendPaste(undefined);
    setSelectedRows(undefined);
  }, [page.data, layout.frozen]);
  useLayoutEffect(() => () => { clipboardRead.current++; }, [page.data, visible, layout.frozen]);

  async function stageRows(result: service.DatabaseQueryResult, rows: service.DatabaseRowChange[]) {
    if (latestPage.current.data !== result || latestPage.current.busy || writes.current.size) {
      throw new Error(t('数据页已变化，请重新选择。'));
    }
    setDrafts(current => stageChanges(current, rows));
  }

  function undo(id: string, column?: string) {
    if (writes.current.size) return;
    const next = new Map(drafts);
    const row = next.get(id);
    const changes = row?.changes?.filter(cell => cell.column !== column);
    if (row && column !== undefined && changes?.length) next.set(id, service.DatabaseRowChange.createFrom({ ...row, changes }));
    else next.delete(id);
    setDrafts(next);
    if (!next.size) {
      setReview(false);
      setFailure('');
    }
  }

  function startInsert() {
    const editing = page.data?.editing;
    if (!editing?.canInsert) return;
    setInsertValues(Object.fromEntries((editing.requiredColumns ?? []).map((column) => [column, ''])));
    clipboardRead.current++;
    setAppendPaste(undefined);
    setAdding(true);
    setFailure('');
    setFailureField('');
  }

  function startCopy() {
    const selection = selectedRows;
    if (selection?.result !== page.data || selection?.indexes.length !== 1 || !page.data?.editing?.canInsert) return;
    const row = page.data.rows[selection.indexes[0]];
    const fields = page.data.columns ?? [];
    if (!row) return;
    const values = Object.fromEntries((page.data.editing.insertColumns ?? []).map((column) => {
      const index = fields.findIndex((field) => field.name === column);
      return [column, index >= 0 ? row[index] : undefined];
    }));
    setInsertValues(values);
    clipboardRead.current++;
    setAppendPaste(undefined);
    setAdding(true);
    setFailure('');
    setFailureField('');
  }

  function copySelectedRows() {
    const selection = selectedRows;
    if (!selection || !page.data || selection.result !== page.data || !selection.indexes.length) return;
    const rows = [...selection.indexes].sort((a, b) => a - b).map(index => page.data!.rows[index]).filter(Boolean);
    void copyMenuText(formatDatabaseClipboard(rows)).catch(error => setFailure(diagnostic(error)));
  }

  function stageInsert(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const editing = page.data?.editing;
    if (!editing?.canInsert || saving) return;
    const required = editing.requiredColumns ?? [];
    const missing = required.find((column) => insertValues[column] == null);
    if (missing) {
      setFailure(t('字段 {0} 为必填项。', missing));
      setFailureField(missing);
      return;
    }
    const values = Object.fromEntries(Object.entries(insertValues).filter(([, value]) => value !== undefined).map(([column, value]) =>
      [column, service.DatabaseWriteValue.createFrom({ null: value === null, value: value ?? '' })]));
    const id = crypto.randomUUID();
    const row = service.DatabaseRowChange.createFrom({ operation: 'insert', key: {}, changes: [], values }) as service.DatabaseRowChange & { draftId?: string };
    row.draftId = id;
    setDrafts((current) => new Map(current).set(draftIdentity(row), row));
    setAdding(false);
    setInsertValues({});
    setFailure('');
    setFailureField('');
  }

  async function startPasteAppend() {
    const editing = page.data?.editing;
    if (!page.data || !editing?.canInsert || saving || page.busy || page.error) return;
    const read = ++clipboardRead.current;
    setAppendPaste(undefined);
    try {
      const text = await pasteMenuText();
      if (read !== clipboardRead.current || latestPage.current.busy || !text.length) return;
      if (text.length > maxPasteBytes || new TextEncoder().encode(text).byteLength > maxPasteBytes) {
        setFailure(t('剪贴板数据超过 2 MiB。'));
        return;
      }
      const values = parseDatabaseClipboard(text);
      if (!values) {
        setFailure(t('请粘贴列数一致的表格数据，最多 1000 行、2000 个单元格。'));
        return;
      }
      const fields = new Set(page.data.columns.map(field => field.name));
      const header = values.length > 1 && values[0].every(value => value !== null && fields.has(value));
      setAppendPaste({ values, header, mapping: appendMapping(values[0], header, page.data, layout.frozen) });
      setAdding(false);
      setFailure('');
      setFailureField('');
    } catch (error) {
      if (read === clipboardRead.current) setFailure(diagnostic(error));
    }
  }

  function setAppendHeader(header: boolean) {
    if (!page.data || !appendPaste) return;
    setAppendPaste({ ...appendPaste, header, mapping: appendMapping(appendPaste.values[0], header, page.data, layout.frozen) });
    setFailure('');
  }

  async function stageAppend() {
    const editing = page.data?.editing;
    if (!appendPaste || !editing?.canInsert || saving) return;
    const rows = appendPaste.values.slice(appendPaste.header ? 1 : 0);
    const columns = appendPaste.mapping.filter(Boolean);
    if (!rows.length) {
      setFailure(t('首行是字段名时，至少还需要一行数据。'));
      return;
    }
    if (!columns.length) {
      setFailure(t('请至少映射一个可写字段。'));
      return;
    }
    const duplicate = columns.find((column, index) => columns.indexOf(column) !== index);
    if (duplicate) {
      setFailure(t('字段 {0} 只能映射一次。', duplicate));
      setFailureField(duplicate);
      return;
    }
    const required = editing.requiredColumns ?? [];
    const unmapped = required.find((column) => !columns.includes(column));
    if (unmapped) {
      setFailure(t('必填字段 {0} 尚未映射。', unmapped));
      setFailureField(unmapped);
      return;
    }
    for (const [rowIndex, row] of rows.entries()) {
      for (const [columnIndex, column] of appendPaste.mapping.entries()) {
        if (column && required.includes(column) && row[columnIndex] === null) {
          setFailure(t('第 {0} 行的必填字段 {1} 不能为 NULL。', rowIndex + (appendPaste.header ? 2 : 1), column));
          setFailureField(column);
          return;
        }
      }
    }
    const read = clipboardRead.current;
    if (!await confirm({
      title: t('从 Excel 追加记录'),
      message: t('将暂存 {0} 行新增记录；统一提交时会在当前表追加这 {0} 行。', rows.length),
      actionLabel: t('暂存新增'),
    })) return;
    if (read !== clipboardRead.current || latestPage.current.data !== page.data || latestPage.current.busy || writes.current.size) return;
    const additions = rows.map((row, rowIndex) => {
      const values = Object.fromEntries(appendPaste.mapping.flatMap((column, columnIndex) => column ? [[column,
        service.DatabaseWriteValue.createFrom({ null: row[columnIndex] === null, value: row[columnIndex] ?? '' })]] : []));
      const addition = service.DatabaseRowChange.createFrom({ operation: 'insert', key: {}, changes: [], values }) as
        service.DatabaseRowChange & { draftId?: string; sourceRow?: number };
      addition.draftId = crypto.randomUUID();
      // Wails binding files are generated and intentionally ignored. Assign the
      // transport-only field after construction so both existing and freshly
      // generated bindings preserve it in the JSON request.
      addition.sourceRow = rowIndex + (appendPaste.header ? 2 : 1);
      return addition;
    });
    setDrafts((current) => {
      const next = new Map(current);
      for (const row of additions) next.set(draftIdentity(row), row);
      return next;
    });
    setAppendPaste(undefined);
    setFailure('');
    setFailureField('');
  }

  function stageDelete() {
    if (saving || !page.data?.editing?.canDelete || selectedRows?.result !== page.data || !selectedRows.indexes.length) return;
    const fields = page.data.columns ?? [];
    const keyIndexes = page.data.editing.key.map((column) => fields.findIndex((field) => field.name === column));
    if (keyIndexes.some((index) => index < 0)) return;
    setDrafts((current) => {
      const next = new Map(current);
      for (const index of selectedRows.indexes) {
        const values = page.data!.rows[index];
        if (!values) continue;
        const key = Object.fromEntries(page.data!.editing!.key.map((column, keyIndex) => [column, values[keyIndexes[keyIndex]] as string]));
        const before = Object.fromEntries(fields.map((field, fieldIndex) => [field.name,
          service.DatabaseWriteValue.createFrom({ null: values[fieldIndex] === null, value: values[fieldIndex] ?? '' })]));
        next.set(rowIdentity(key), service.DatabaseRowChange.createFrom({ operation: 'delete', key, changes: [], before }));
      }
      return next;
    });
    setSelectedRows(undefined);
    setFailure('');
    setFailureField('');
  }

  async function commit() {
    if (readOnly || needsReconciliation || !drafts.size || writes.current.size || page.busy || !page.data?.editing || page.error) return;
    const requestId = crypto.randomUUID();
    clipboardRead.current++;
    writes.current.add(requestId);
    setSaving(true);
    setFailure('');
    setFailureField('');
    try {
      const rows = [...drafts.values()];
      if (!writes.current.has(requestId)) return;
      const input = service.DatabaseBatchEditInput.createFrom({
        connectionId, database, schema, table: name, rows,
      });
      // Generated bindings only retain known fields while constructing nested
      // values. Restore the spreadsheet source rows for actionable backend
      // errors without checking generated files into source control.
      input.rows.forEach((row, index) => {
        const sourceRow = (rows[index] as typeof row & { sourceRow?: number }).sourceRow;
        if (sourceRow) (row as typeof row & { sourceRow?: number }).sourceRow = sourceRow;
      });
      await UpdateDatabaseCellsInTab(workspaceId, input, requestId);
      if (!writes.current.has(requestId)) return;
      setDrafts(new Map());
      setReview(false);
      latestPage.current.refresh();
    } catch (error) {
      if (writes.current.has(requestId)) {
        const raw = String(error);
        // A lost COMMIT acknowledgement can mean the INSERT already succeeded.
        // Never replay those drafts, even when the table has no unique business key.
        const unknownCommit = /^(?:Error: )?\[DB_EDIT_COMMIT_UNKNOWN\]\s*/;
        if (unknownCommit.test(raw)) {
          setUncertainInserts([...drafts].filter(([, row]) => row.operation === 'insert').map(([id]) => id));
        }
        setFailure(diagnostic(raw.replace(unknownCommit, '')));
        setFailureField(/字段 "([^"]+)"/.exec(raw)?.[1] ?? '');
      }
    } finally {
      if (writes.current.delete(requestId)) setSaving(false);
    }
  }

  function cancelCommit() {
    for (const requestId of writes.current) void CancelDatabaseRequest(workspaceId, requestId).catch(() => {});
  }

  function setSorts(sorts: service.DatabasePreviewSort[]) {
    setOffsets([0]);
    setCriteria((current) => ({ ...current, sorts }));
    setDraftSorts(sorts);
  }

  function applyCriteria(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (hasOversizedList(draftFilters)) return;
    setOffsets([0]);
    setCriteria({ ...applyFilters(draftFilters), sorts: draftSorts.filter(({ column }) => column) });
    setQueryOptions(false);
  }

  const columnOptions = [<option key="" value="">{t('选择字段')}</option>,
    ...availableColumns.map(({ name }) => <option key={name} value={name}>{name}</option>)];
  const toggleExport = visible && !transferBusy && !page.busy && page.data && !page.error
    ? () => setTransfer(transfer === 'export' ? undefined : 'export') : undefined;
  const selectedCount = selectedRows && selectedRows.result === page.data ? selectedRows.indexes.length : 0;
  const toggleImport = visible && canImport && !transferBusy && !saving && !drafts.size && !adding && !appendPaste
    ? () => setTransfer(transfer === 'import' ? undefined : 'import') : undefined;
  return <div className="db-result-pane" hidden={!shown}>
    {visible && <TransferButtons active={transfer} exportOnly={!!table.viewKind} onImport={toggleImport} onExport={toggleExport} />}
    <div className="db-data-toolbar db-data-tools">
      <GridTool icon="refresh" label={t('刷新')} onClick={page.refresh} disabled={page.busy} />
      <GridTool icon="search" label={t('查找当前页')} aria-expanded={findOpen} onClick={() => setFindOpen(!findOpen)} disabled={!page.data} />
      <GridTool icon="filter" text label={t('筛选与排序') + (criteria.filters.length + criteria.sorts.length > 0
        ? ' · ' + (criteria.filters.length + criteria.sorts.length) : '')} aria-expanded={queryOptions} onClick={() => {
        if (!queryOptions) {
          setDraftFilters(editFilters(criteria.filters, criteria.orGroups));
          setDraftSorts(criteria.sorts);
        }
        setQueryOptions(!queryOptions);
      }} />
      {!!criteria.filters.length && <GridTool icon="remove" label={t('清除筛选')} onClick={() => {
        setDraftFilters(editFilters([]));
        setOffsets([0]);
        setCriteria((current) => ({ ...current, filters: [], orGroups: false }));
      }} />}
      {!!criteria.sorts.length && <GridTool icon="reset" label={t('清除排序')} onClick={() => setSorts([])} />}
      {page.data && <>
        {!!primary.length && primary.every(key => page.data?.columns?.some(c => c.name === key)) &&
          <GridTool icon="pin" data-group-start label={t('冻结主键')} onClick={() => preferences.update({ ...layout, frozen: [...primary] })} />}
        {!!layout.frozen.length && <GridTool icon="unpin" label={t('取消冻结')}
          onClick={() => preferences.update({ ...layout, frozen: [] })} />}
        <GridTool icon="fit" label={t('自动适配列宽')} onClick={() => preferences.fitColumns.current?.()} />
        <GridTool icon="reset" label={t('重置列布局')} onClick={preferences.reset} />
        {preferences.failed && <span role="alert">{t('无法保存列布局，本次更改仅在当前标签有效。')}</span>}
      </>}
      {!readOnly && page.data?.editing?.canInsert && <GridTool icon="add" data-group-start label={t('新增记录')} text disabled={saving || page.busy} onClick={startInsert} />}
      {!readOnly && page.data?.editing?.canInsert && <GridTool icon="paste" label={t('从 Excel 追加')} text disabled={saving || page.busy}
        onClick={() => void startPasteAppend()} />}
      <GridTool icon="copy" label={t('复制')} disabled={!selectedCount || saving || page.busy} onClick={copySelectedRows} />
      {!readOnly && page.data?.editing?.canInsert && selectedCount === 1 &&
        <GridTool icon="copy" text label={t('复制已选行')} disabled={saving || page.busy} onClick={startCopy} />}
      {!readOnly && page.data?.editing?.canDelete && selectedCount > 0 &&
        <GridTool icon="remove" text data-danger label={t('删除已选 {0} 行', selectedCount)}
          disabled={saving || page.busy} onClick={stageDelete} />}
      {!!drafts.size && <>
        <GridTool icon="plan" text label={t('SQL 预览') + ' · ' + t('已暂存 {0} 行。', drafts.size)} aria-expanded={review}
          onClick={() => setReview(!review)} />
        <GridTool icon="undo" label={t('撤销')} disabled={saving} onClick={() => {
          const [id, row] = [...drafts].at(-1)!;
          undo(id, row.operation === 'update' || !row.operation ? row.changes?.at(-1)?.column : undefined);
        }} />
        <GridTool icon="run" text label={t(saving ? '正在提交…' : '统一提交')} disabled={readOnly || needsReconciliation || saving || page.busy || !!page.error || !page.data?.editing}
          onClick={() => void commit()} />
        {saving && <GridTool icon="remove" text label={t('取消提交')} onClick={cancelCommit} />}
      </>}
    </div>
    {transfer === 'export' && <DatabaseExport onBusyChange={setTransferBusy} workspaceId={workspaceId} engine={engine} visible={visible} tableName={name}
      sources={[
        { value: 'filtered', label: t('全部筛选结果'), data: !page.busy && page.data && !page.error ? {
          preview: service.DatabasePreviewInput.createFrom({ connectionId, database, schema, table: name, ...criteria }),
        } : undefined },
        { value: 'selected', label: t('选中行'), data: !page.busy && page.data && !page.data.truncated && selectedRows?.result === page.data && selectedRows.indexes.length
          ? { columns: page.data.columns, rows: selectedRows.indexes.map(index => page.data!.rows[index]) } : undefined },
      ]} />}
    {transfer === 'import' && (!readOnly || transferBusy) && <DatabaseImport onBusyChange={setTransferBusy} workspaceId={workspaceId} visible={visible} target={table} engine={engine} onImported={page.refresh} />}

    {failure && <p role="alert" className="alert alert-error db-result-message">{failure}</p>}
    {needsReconciliation && <div className="db-result-message">
      {t('提交结果未知，请刷新核对。为避免重复新增，原新增草稿已禁止重提。')}
      <button className="btn btn-sm" type="button" onClick={() => {
        setDrafts(current => {
          const next = new Map(current);
          for (const id of uncertainInserts) next.delete(id);
          return next;
        });
        setUncertainInserts([]);
        setFailure('');
        page.refresh();
      }}>{t('移除结果未知的新增草稿并刷新')}</button>
    </div>}
    {appendPaste && appendEditing && <section className="db-paste-append" aria-label={t('从 Excel 追加记录')}>
      <header><strong>{t('从 Excel 追加记录')}</strong><span>{t('共识别 {0} 行、{1} 列。', appendPaste.values.length, appendPaste.values[0].length)}</span></header>
      <span className="db-message">{t('空白单元格写入空串，\\N 写入 NULL。')}</span>
      <label className="db-form-check"><input type="checkbox" checked={appendPaste.header} disabled={saving}
        onChange={(event) => setAppendHeader(event.target.checked)} />{t('首行是字段名')}</label>
      <div className="db-paste-mapping">
        {appendPaste.mapping.map((column, index) => <label className="field" key={index}>
          <span className="field-label">{t('第 {0} 列', index + 1)}{appendPaste.header && ` · ${String(appendPaste.values[0][index] ?? 'NULL')}`}</span>
          <Dropdown disabled={saving || page.busy} aria-label={t('第 {0} 列映射', index + 1)} value={column} onValueChange={(value) => {
            setAppendPaste((current) => current && { ...current, mapping: current.mapping.map((item, i) => i === index ? value : item) });
            setFailure('');
            setFailureField('');
          }}>
            <option value="">{t('跳过（使用默认值）')}</option>
            {(appendEditing.insertColumns ?? []).map((name) => <option key={name} value={name}>{name}</option>)}
          </Dropdown>
        </label>)}
      </div>
      <p className="db-paste-preview">{t('预览')}：{appendPaste.values.slice(appendPaste.header ? 1 : 0, (appendPaste.header ? 1 : 0) + 3).map((row, index) =>
        <span key={index}>{row.map((value) => value === null ? 'NULL' : JSON.stringify(value)).join(' · ')}</span>)}</p>
      <div className="db-form-actions"><button className="btn btn-sm btn-ghost" type="button" disabled={saving}
        onClick={() => { setAppendPaste(undefined); setFailure(''); setFailureField(''); }}>{t('取消')}</button>
        <button className="btn btn-sm btn-primary" type="button" disabled={saving || page.busy || !!page.error} onClick={() => void stageAppend()}>{t('暂存新增 {0} 行', appendPaste.values.length - (appendPaste.header ? 1 : 0))}</button></div>
    </section>}
    {!readOnly && adding && page.data?.editing && <form className="db-insert-form" onSubmit={stageInsert}>
      <header><strong>{t('新增记录')}</strong><span>{t('留空使用默认值；NULL 与默认值不同。')}</span></header>
      {(page.data.editing.insertColumns ?? []).map((column) => {
        const field = structureColumns.find((item) => item.name === column);
        const value = insertValues[column];
        const required = (page.data!.editing!.requiredColumns ?? []).includes(column);
        return <label className="field" key={column}><span className="field-label">{column}{required ? ' *' : ''}{field?.default !== undefined ? ` · ${t('默认值')} ${field.default}` : ''}</span>
          <div className="db-insert-value">
            <Dropdown aria-label={t('字段 {0} 的写入方式', column)} value={value === undefined ? 'default' : value === null ? 'null' : 'value'}
              onValueChange={(mode) => setInsertValues((current) => ({ ...current, [column]: mode === 'default' ? undefined : mode === 'null' ? null : current[column] ?? '' }))}>
              <option value="value">{t('值')}</option>{!required && <option value="null">NULL</option>}<option value="default">{t('默认值')}</option>
            </Dropdown>
            <input className="input" aria-label={column} value={typeof value === 'string' ? value : ''} disabled={value === undefined || value === null}
              onChange={(event) => setInsertValues((current) => ({ ...current, [column]: event.target.value }))} />
          </div>
        </label>;
      })}
      <div className="db-form-actions"><button className="btn btn-sm btn-ghost" type="button" onClick={() => setAdding(false)}>{t('取消')}</button>
        <button className="btn btn-sm btn-primary" type="submit">{t('暂存新增')}</button></div>
    </form>}
    {review && !!drafts.size && <div className="db-edit-review">
      {[...drafts].map(([id, row]) => <section key={id}>
        <strong>{row.operation === 'insert' ? t('新增记录') : row.operation === 'delete' ? t('删除记录') : JSON.stringify(row.key)}</strong>
        <button className="btn btn-sm" type="button" disabled={saving} onClick={() => undo(id)}>{t('撤销')}</button>
        {(row.changes ?? []).map(cell => <div key={cell.column}>{cell.column} · {t('原值')} {cell.before == null ? 'NULL' : JSON.stringify(cell.before)} → {t('新值')} {cell.value == null ? 'NULL' : JSON.stringify(cell.value)}</div>)}
        {row.operation === 'insert' && Object.entries(row.values ?? {}).map(([column, value]) => <div key={column} className={failureField === column ? 'db-draft-cell-error' : undefined}>{column} · {value.null ? 'NULL' : JSON.stringify(value.value)}</div>)}
        <pre>{previewUpdate(engine, table, row)}</pre>
      </section>)}
    </div>}
    {queryOptions && <form className="db-query-options" onSubmit={applyCriteria}>
      <DatabaseFilters draft={draftFilters} change={setDraftFilters} columns={columnOptions} />
      <fieldset><legend>{t('排序顺序')}</legend>
        {draftSorts.map((sort, index) => <div className="db-query-option" key={index}>
          <span>{index + 1}</span>
          <Dropdown aria-label={t('排序字段')} value={sort.column} onValueChange={(column) =>
            setDraftSorts(draftSorts.map((item, i) => i === index ? { ...item, column } : item))}>
            <option value="">{t('选择字段')}</option>
            {availableColumns.map(({ name }) => <option key={name} value={name}
              disabled={draftSorts.some((other, i) => i !== index && other.column === name)}>{name}</option>)}
          </Dropdown>
          <Dropdown aria-label={t('排序方向')} value={sort.descending ? 'desc' : 'asc'} onValueChange={(value) =>
            setDraftSorts(draftSorts.map((item, i) => i === index ? { ...item, descending: value === 'desc' } : item))}>
            <option value="asc">{t('升序')}</option><option value="desc">{t('降序')}</option>
          </Dropdown>
          <button className="btn btn-sm btn-ghost" type="button" disabled={index === 0} aria-label={t('上移排序字段')}
            onClick={() => {
              const next = [...draftSorts];
              [next[index - 1], next[index]] = [next[index], next[index - 1]];
              setDraftSorts(next);
            }}>↑</button>
          <button className="btn btn-sm btn-ghost" type="button" onClick={() => setDraftSorts(draftSorts.filter((_, i) => i !== index))}>{t('移除')}</button>
        </div>)}
        <button className="btn btn-sm" type="button" disabled={draftSorts.length >= Math.min(16, availableColumns.length)}
          onClick={() => setDraftSorts([...draftSorts, { column: '', descending: false }])}>{t('添加排序字段')}</button>
      </fieldset>
      <button className="btn btn-sm btn-primary" type="submit" disabled={hasOversizedList(draftFilters)}>{t('应用筛选与排序')}</button>
    </form>}
    <div className="db-grid-output" aria-busy={page.busy}>
      {page.error ? <p className="alert alert-error db-result-message" role="alert">{page.error}</p>
        : page.data ? <ResultGrid result={page.data} offset={offset} orders={criteria.sorts} visible={visible} preferences={preferences} key={JSON.stringify(layout.frozen)}
          drafts={drafts} table={{...table, engine}} findOpen={findOpen} onFind={setFindOpen} onSave={readOnly || page.busy || saving ? undefined : stageRows} onSelectionChange={(result, indexes) => setSelectedRows(indexes.length ? { result, indexes } : undefined)} onSort={(column) => {
          setSorts([{ column, descending: criteria.sorts[0]?.column === column && !criteria.sorts[0].descending }]);
        }} /> : <p className="db-result-message" role="status">{t('正在读取数据…')}</p>}
    </div>
    {page.data?.unstableOrder && <p className="db-result-message db-result-warn">{t('缺少唯一排序键，数据变化可能影响分页。')}</p>}
    {page.data?.truncated && <p className="db-result-message db-result-warn">{t('已达到结果大小限制，部分值或行已截断。')}</p>}
    <footer className="db-grid-footer">
      <span className="db-page-info" role="status">
        <span>{page.busy ? t('正在读取数据…') : rowCount > 0 ? t('第 {0}–{1} 行', offset + 1, offset + rowCount) : page.data && t('0 行')}</span>
        {page.data && <>
          <span>{t('第 {0} 页', offsets.length)}</span>
          {page.data.durationMs != null && <span>{t('{0} 毫秒', page.data.durationMs)}</span>}
          {selectedCount > 0 && <strong>{t('已选 {0} 行', selectedCount)}</strong>}
          {!!drafts.size && <strong>{t('已暂存 {0} 行。', drafts.size)}</strong>}
          <span title={readOnly ? t('只读模式') : page.data.editing
            ? t('双击、Enter 或 F2 编辑 · Enter 暂存并下移 · Tab 切换字段 · Shift+Enter 换行 · Esc 取消')
            : page.data.truncated ? t('结果已截断，只读可复制') : t('缺少可用主键或表不支持编辑，只读可复制')}>
            {t(!readOnly && page.data.editing ? '可编辑' : '只读模式')}</span>
        </>}
      </span>
      <label className="db-row-limit">{t('每页')} <Dropdown aria-label={t('每页')} value={String(limit)} onValueChange={(value) => {
        setOffsets([0]);
        setLimit(Number(value));
      }}><option value="25">25</option><option value="50">50</option><option value="100">100</option></Dropdown></label>
      <button className="btn btn-sm btn-ghost" type="button" disabled={offsets.length < 2 || page.busy}
        onClick={() => setOffsets((current) => current.slice(0, -1))}>{t('上一页')}</button>
      <button className="btn btn-sm btn-ghost" type="button" disabled={!page.data?.hasMore || !rowCount || page.busy}
        onClick={() => setOffsets((current) => [...current, offset + rowCount])}>{t('下一页')}</button>
    </footer>
  </div>;
}

function SQLQuery({ workspaceId, database, schema, engine, profileId, sql, onSQLChange, visible, includeAIReference, catalogRevision, transaction, onTransactionChange }: {
  workspaceId: string;
  database: string;
  schema: string;
  engine: string;
  profileId: string;
  sql: string;
  onSQLChange(sql: string): void;
  visible: boolean;
  includeAIReference: boolean;
  catalogRevision: number;
  transaction?: QueryTransaction;
  onTransactionChange(transaction?: QueryTransaction): void;
}) {
  const [request, setRequest] = useState<string>();
  const [cancelRequested, setCancelRequested] = useState(false);
  const [results, setResults] = useState<service.DatabaseStatementResult[]>([]);
  const [active, setActive] = useState(0);
  const [exportBusy, setExportBusy] = useState(false);
  useDatabaseActivity('transfer', exportBusy);
  const [showExport, setShowExport] = useState(false);
  const [explained, setExplained] = useState(false);
  const range = useRef<SQLExecutionRange>({ sql, from: 0, to: 0 });
  const toast = useToast();
  const confirm = useConfirmation();
  const { readOnly } = useDatabasePolicy();
  const [findOpen, setFindOpen] = useState(false);
  const supportsWrite = ["mysql", "mariadb", "postgres"].includes(engine);
  const entry = results[active];
  const result = entry?.result;
  const canRerunForExport = !transaction && !!entry?.sql && !!result?.hasMore;
  const canExport = !!result?.columns?.length && !entry?.error && !explained && (!result.truncated || canRerunForExport);
  const [error, setError] = useState('');
  const [limit, setLimit] = useState(100);
  const running = useRef<{ id: string; cancelled: boolean }>();
  const loadSQLCatalog = useCallback((requestId: string) => {
    const input = { connectionId: profileId, database, schema, allSchemas: true };
    return ListDatabaseCatalog(workspaceId, input, requestId);
  }, [workspaceId, profileId, database, schema, catalogRevision]);
  const sqlCatalog = useDatabaseResource(workspaceId, loadSQLCatalog, visible);
  const metadata = useMemo(() => !sqlCatalog.busy && !sqlCatalog.error && sqlCatalog.data
    ? { ...sqlCatalog.data, tables: sqlCatalog.data.tables ?? [] } : { database, schema, tables: [] },
  [database, schema, sqlCatalog.busy, sqlCatalog.error, sqlCatalog.data]);

  useLayoutEffect(() => {
    return () => {
      const current = running.current;
      running.current = undefined;
      if (current) void CancelDatabaseRequest(workspaceId, current.id).catch(() => {});
    };
  }, [workspaceId, profileId, database, schema]);

  async function run(explain = false) {
    const selected = range.current;
    if ((transaction && readOnly) || exportBusy || running.current || !selected.sql.trim() || (transaction && (transaction.state !== "active" || explain))) return;
    const current = { id: crypto.randomUUID(), cancelled: false };
    running.current = current;
    setRequest(current.id);
    setCancelRequested(false);
    setShowExport(false);
    setResults([]);
    setActive(0);
    setExplained(explain);
    setError('');
    if (transaction) onTransactionChange({ ...transaction, state: "busy" });
    try {
      const response = await RunDatabaseQuery(workspaceId, { connectionId: profileId, database, schema, ...selected, editor: true, explain, limit,
        ...(transaction ? { transactionId: transaction.id, transactionAction: "execute" } : {}) }, current.id);
      if (running.current === current) {
        if (transaction) {
          onTransactionChange({ ...transaction, state: response.transactionState === "active" ? "active" : response.transactionState === "failed" ? "failed" : "unknown" });
          setError(response.transactionError ?? "");
          setResults(response.results ?? []);
        } else if (current.cancelled) setError(t('查询已取消。服务器上的执行状态可能仍在更新。'));
        else setResults(response.results ?? []);
      }
    } catch (failure) {
      if (running.current === current) {
        if (transaction) onTransactionChange({ ...transaction, state: "unknown" });
        setError(!transaction && current.cancelled ? t('查询已取消。服务器上的执行状态可能仍在更新。') : diagnostic(failure));
      }
    } finally {
      window.dispatchEvent(new CustomEvent(sqlLibraryEvent, { detail: profileId }));
      if (running.current === current) {
        running.current = undefined;
        setRequest(undefined);
        setCancelRequested(false);
      }
    }
  }

  async function control(action: "begin" | "commit" | "rollback" | "abandon") {
    if (exportBusy || running.current || (action !== "begin" && !transaction)) return;
    if ((action === 'begin' || action === 'commit') && readOnly) return;
    const id = transaction?.id ?? crypto.randomUUID();
    const current = { id: crypto.randomUUID(), cancelled: false };
    running.current = current;
    setRequest(current.id);
    setCancelRequested(false);
    setError("");
    onTransactionChange({ id, state: action === "begin" ? "starting" : "busy" });
    try {
      const response = await RunDatabaseQuery(workspaceId, {
        connectionId: profileId, database, schema, sql: "", limit, transactionId: id, transactionAction: action,
      }, current.id);
      if (running.current !== current) return;
      onTransactionChange(response.transactionState === "idle" ? undefined : {
        id, state: response.transactionState === "active" ? "active" : "unknown",
      });
      setError(response.transactionError ?? "");
    } catch (failure) {
      if (running.current !== current) return;
      onTransactionChange({ id, state: "unknown" });
      setError(diagnostic(failure));
    } finally {
      if (running.current === current) {
        running.current = undefined;
        setRequest(undefined);
        setCancelRequested(false);
      }
    }
  }

  async function acknowledgeUnknown() {
    if (!transaction || !await confirm({
      title: t("确认事务状态"), message: t("请先在数据库中核对写入及提交结果。重新开始事务可能造成重复写入。"),
      actionLabel: t("已核对，返回只读模式"), danger: true,
    })) return;
    await control("abandon");
  }

  function cancel() {
    const current = running.current;
    if (!current) return;
    current.cancelled = true;
    setCancelRequested(true);
    void CancelDatabaseRequest(workspaceId, current.id).catch((failure) => {
      if (running.current === current) {
        current.cancelled = false;
        setCancelRequested(false);
        setError(diagnostic(failure));
      }
    });
  }

  const toggleExport = canExport && !exportBusy ? () => setShowExport(!showExport) : undefined;
  return <div className="db-result-pane">
    {visible && (canExport || showExport) && <TransferButtons active={showExport ? 'export' : undefined} onExport={toggleExport} exportOnly />}
    <DatabaseSQLEditor work={workspaceId} profile={profileId} engine={engine} value={sql} catalog={metadata}
      visible={visible} includeAIReference={includeAIReference} aiSource={profileId + ' · ' + database} onChange={onSQLChange} onRange={(value) => { range.current = value; }} onRun={() => void run()}>
      <button className="btn btn-primary btn-sm" type="button" disabled={exportBusy || !sql.trim() || !!request || (!!transaction && transaction.state !== "active")} title={t('执行选区或光标所在语句') + ' (⌘/Ctrl + Enter)'} onClick={() => void run()}>{t(transaction ? '执行 SQL' : '执行查询')}</button>
      {['mysql', 'mariadb', 'postgres'].includes(engine) && <button className="btn btn-ghost btn-sm" type="button" disabled={exportBusy || !sql.trim() || !!request || !!transaction}
        onClick={() => void run(true)}>{t('执行计划预览')}</button>}
      {request && <button className="btn btn-sm" type="button" disabled={cancelRequested} onClick={cancel}>
        {cancelRequested ? t('正在取消…') : t('取消查询')}
      </button>}
      <label className="db-row-limit">{t('结果行数上限')} <Dropdown aria-label={t('结果行数上限')} value={String(limit)} onValueChange={(value) => setLimit(Number(value))}>
        <option value="25">25</option><option value="50">50</option><option value="100">100</option>
      </Dropdown></label>
      {request && <span className="db-query-status" role="status">{t('正在查询…')}</span>}
    </DatabaseSQLEditor>
    {supportsWrite && <div className="db-data-toolbar db-transaction-tools">
      <span className="db-query-status">{t("目标库")} · {database}</span>
      <span role="status">{t(transaction ? transaction.state === "failed" ? "事务需回滚" : transaction.state === "unknown" ? "事务状态未知" : "可写模式 · 手动事务" : "只读模式")}</span>
      {!transaction ? <button className="btn btn-sm btn-ghost" type="button" disabled={readOnly || exportBusy || !!request || !database} onClick={() => void control("begin")}>{t("开启可写事务")}</button>
        : transaction.state === "unknown" ? <button className="btn btn-sm" type="button" disabled={exportBusy || !!request} onClick={() => void acknowledgeUnknown()}>{t("核对后结束事务")}</button>
        : <>
          <button className="btn btn-primary btn-sm" type="button" disabled={readOnly || exportBusy || !!request || transaction.state !== "active"} onClick={() => void control("commit")}>{t("提交")}</button>
          <button className="btn btn-sm" type="button" disabled={exportBusy || !!request} onClick={() => void control("rollback")}>{t("回滚")}</button>
        </>}
      {transaction && <span className="db-query-status">{t("支持 INSERT、UPDATE、DELETE 及查询；MySQL 仅事务型表可回滚。")}</span>}
    </div>}
    {results.length > 0 && <div className="db-query-results" aria-label={t('查询结果')}>
      {results.map((item, index) => <button type="button" className="btn btn-sm" key={index} aria-pressed={active === index}
        disabled={exportBusy} onClick={() => setActive(index)} title={item.sql}>{t('结果 {0}', index + 1)} · {item.error ? t('错误') : item.result.affectedRows !== undefined ? t('影响 {0} 行', item.result.affectedRows) : t('{0} 行', item.result.rows?.length ?? 0)}</button>)}
      {entry && !entry.error && <button type="button" className="btn btn-sm" onClick={() => {
        const text = explained ? result?.rows?.[0]?.[0] ?? '' : formatDatabaseClipboard([
          (result?.columns ?? []).map((column) => column.name), ...(result?.rows ?? []),
        ]);
        void copyMenuText(text).catch((failure) => toast.error(diagnostic(failure)));
      }}>{t('复制结果')}</button>}
      {!explained && !entry?.error && result?.columns?.length > 0 && <GridTool icon="search" label={t('查找当前页')} aria-expanded={findOpen} onClick={() => setFindOpen(!findOpen)} />}
    </div>}
    {showExport && canExport && result &&
      <DatabaseExport onBusyChange={setExportBusy} key={active} workspaceId={workspaceId} engine={engine} visible={visible} tableName="results"
        sources={[
          ...(!result.truncated ? [{ value: 'query', label: t('已返回的查询结果'), data: { columns: result.columns, rows: result.rows ?? [] } }] : []),
          ...(canRerunForExport ? [{ value: 'full-query', label: t('重新运行查询并导出全部'), data: { query: { connectionId: profileId, database, sql: entry.sql } } }] : []),
        ]} />}
    <div className="db-grid-output" aria-busy={!!request}>
      {error && <p className="alert alert-error db-result-message" role="alert">{error}</p>}
      {entry?.error && <p className="alert alert-error db-result-message" role="alert">
        {t('第 {0} 行，第 {1} 列', entry.errorLine ?? entry.line, entry.errorColumn ?? entry.column)} · {diagnostic(entry.error)}
      </p>}
      {result && result.affectedRows === undefined && !entry?.error && (explained ? <DatabaseExplainPlan result={result} /> : <ResultGrid findOpen={findOpen} onFind={setFindOpen} key={active} result={result} visible={visible} />)}
    </div>
    {result && <footer className="db-grid-footer" role="status">
      {result.affectedRows === undefined ? t('{0} 行 · {1} 毫秒', result.rows?.length ?? 0, result.durationMs) : t('影响 {0} 行 · {1} 毫秒', result.affectedRows, result.durationMs)}
      {(result.truncated || result.hasMore) && <span className="db-result-warn">{t('结果已达到上限。')}</span>}
    </footer>}
  </div>;
}
