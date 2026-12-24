import { DatabasePolicy } from './DatabasePolicy';
import { ToolActivity } from './DatabaseToolActivity';
import { allowDatabaseClose, useTabActivity } from './DatabaseActivity';
import { useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { CloseDatabaseConnection, DeleteDatabaseProfile, ListDatabaseProfiles, OpenDatabaseConnection, OpenDatabaseConnectionAndRemember, RunDatabaseQuery } from '../../../wailsjs/go/main/App';
import type { service } from '../../../wailsjs/go/models';
import { useConfirmation } from '../../components/ConfirmationDialog';
import { diagnostic, t } from '../../i18n';
import Dropdown from '../../components/Dropdown';
import ActionMenu from '../../components/ActionMenu';
import DatabaseDiscovery from './DatabaseDiscovery';
import DatabaseEngineIcon from './DatabaseEngineIcon';
import DatabaseExplorer from './DatabaseExplorer';
import type { ObjectBrowserState } from './DatabaseObjectList';
import DatabaseBackupPanel from './DatabaseBackupPanel';
import DatabaseComparePanel from './DatabaseComparePanel';
import type { DatabaseCompareHandoff } from './DatabaseComparePanel';
import type { DiagnosticAction } from '../diagnosticEvidence';
import DatabaseSpacePanel from './DatabaseSpacePanel';
import DatabaseCleanupPanel from './DatabaseCleanupPanel';
import DatabaseSyncPanel from './DatabaseSyncPanel';
import DatabaseDorisPanel from './DatabaseDorisPanel';
import DatabaseCrossPanel from './DatabaseCrossPanel';
import DatabaseCDCPanel from './DatabaseCDCPanel';
import DatabaseProfileForm, { newDatabaseProfile } from './DatabaseProfileForm';
import PasswordToggle from '../../components/PasswordToggle';
import { databaseEnvironment } from './DatabaseEnvironment';
import { CloseQueryDialog, databaseTabLabel, WorkspaceTabs, type WorkspaceTabItem } from './DatabaseTabs';
import { GridTool, GridToolIcon } from './DatabaseGridTools';
import type { DatabaseTab, QueryTab, QueryTransaction, TableTarget } from './DatabaseTabs';
import type { ConnectedDatabaseWorkspace, DatabaseConnectionServer, DatabasePageRequest, DockerDatabaseRequest, OpenDatabaseEndpoint } from './types';
import { databaseEngines, directDatabaseWorkspaceId, isLocalDatabase } from './types';
import './DatabaseWorkspace.css';

const toolLabels = {
  compare: '比较数据库', sync: '数据库同步', cross: '跨引擎迁移', cdc: '增量同步试点',
  doris: 'Doris 导入', backup: '备份与恢复', space: '空间统计', cleanup: '历史数据清理',
};
type Tool = keyof typeof toolLabels;
const toolIcons: Record<Tool, 'plan' | 'refresh' | 'import' | 'history' | 'export' | 'copy' | 'inspector' | 'remove'> = {
  compare: 'plan', sync: 'refresh', cross: 'import', cdc: 'history', doris: 'export',
  backup: 'copy', space: 'inspector', cleanup: 'remove',
};
type OpenSession = { started: number; workspaceId: string; profileId: string; info: service.DatabaseConnectionInfo; version?: number };

function tableTabId({ connectionId, database, schema, table }: TableTarget) {
  return JSON.stringify([connectionId, database, schema, table]);
}

function connectionTarget(profile: service.DatabaseProfile) {
  switch (profile.transport) {
    case 'local': return profile.localPath;
    case 'unix': return profile.socketPath;
    case 'docker': return profile.containerName || profile.composeService || profile.containerId.slice(0, 12);
    default: return `${profile.host}:${profile.port}`;
  }
}

export default function DatabaseWorkspace({ workspaceId, serverName, connected, active, visible, dockerRequest,
  databasePage, pageRequest, profileRevision, connectionVersions, connectionServers, catalogSlot, onSelectionChange,
  onProfilesChanged, onProfileMoved, databaseWorkspaces, onDatabaseEndpointsChange, onConnectionState, onDisconnected }: {
  workspaceId: string;
  serverName: string;
  connected: boolean;
  active: boolean;
  visible: boolean;
  dockerRequest?: DockerDatabaseRequest;
  databasePage: boolean;
  pageRequest?: DatabasePageRequest;
  profileRevision: number;
  connectionVersions: Readonly<Record<string, number>>;
  connectionServers: DatabaseConnectionServer[];
  catalogSlot: HTMLDivElement | null;
  onSelectionChange(profileId: string): void;
  onProfilesChanged(profileId?: string): void;
  onProfileMoved(profile: service.DatabaseProfile, password: string, open: boolean, previousServerId: string): void;
  databaseWorkspaces: ConnectedDatabaseWorkspace[];
  onDatabaseEndpointsChange(workspaceId: string, name: string, endpoints: OpenDatabaseEndpoint[]): void;
  onConnectionState?(id: string, state?: 'connecting' | 'failed'): void;
  onDisconnected?(profileId: string): void;
}) {
  const confirm = useConfirmation();
  const directWorkspace = workspaceId === directDatabaseWorkspaceId;
  const [profiles, setProfiles] = useState<service.DatabaseProfile[]>([]);
  const [loadedProfileRevision, setLoadedProfileRevision] = useState<number>();
  const [mode, setMode] = useState<'browse' | Tool>('browse');
  const [catalogBackup, setCatalogBackup] = useState<{ mode: 'backup'; database: string }>();
  const [comparisonHandoff, setComparisonHandoff] = useState<DatabaseCompareHandoff>();
  const [diagnosticComparison, setDiagnosticComparison] = useState<Extract<DiagnosticAction, { kind: 'compare' }>>();
  const [diagnosticComparisonRevision, setDiagnosticComparisonRevision] = useState(0);
  const [toolOwners, setToolOwners] = useState<Partial<Record<Tool, string>>>({});
  const [openTools, setOpenTools] = useState<Tool[]>([]);
  const [toolbar, setToolbar] = useState<HTMLDivElement | null>(null);
  const [running, setRunning] = useState<Record<string, boolean>>({});
  const reportTool = useCallback((tool: string, busy: boolean) => {
    setRunning(previous => ({ ...previous, [tool]: busy }));
  }, []);
  function openTool(next: Tool, database?: string) {
    if (next === 'backup' && !running.backup) setCatalogBackup(database ? { mode: 'backup', database } : undefined);
    setOpenTools(current => current.includes(next) ? current : [...current, next]);
    if (running[next] && toolOwners[next]) select(toolOwners[next]!);
    else setToolOwners(previous => ({ ...previous, [next]: selectedId }));
    setMode(next);
  }
  const [selectedId, setSelectedId] = useState('');
  const [discovering, setDiscovering] = useState(false);
  const [draft, setDraft] = useState<{ key: number; profile: service.DatabaseProfile }>();
  const [sessions, setSessions] = useState<Record<string, OpenSession>>({});
  const [password, setPassword] = useState('');
  const [showPassword, setShowPassword] = useState(false);
  const passwordInputId = useId();
  const [busy, setBusy] = useState(false);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');
  const [tabs, setTabs] = useState<DatabaseTab[]>([]);
  // Each connection can show a tab, an object group, or the root object list.
  const [activeTabs, setActiveTabs] = useState<Record<string, string | ObjectBrowserState | undefined>>({});
  const [sqlDrafts, setSQLDrafts] = useState<QueryTab[]>([]);
  const [closingTab, setClosingTab] = useState<QueryTab>();
  const nextQuery = useRef(0);
  const [reload, setReload] = useState(0);
  const nextDraft = useRef(0);
  const lastDockerRequest = useRef<DockerDatabaseRequest>();
  const lastPageRequest = useRef<{ request: DatabasePageRequest; workspaceId: string }>();
  const currentWorkspace = useRef<string>();
  const currentConnectionVersions = useRef(connectionVersions);
  const reportEndpoints = useRef(onDatabaseEndpointsChange);
  reportEndpoints.current = onDatabaseEndpointsChange;
  currentConnectionVersions.current = connectionVersions;
  const liveSessions = useMemo(() => connected ? Object.fromEntries(Object.entries(sessions).filter(([id, session]) =>
    session.workspaceId === workspaceId && session.version === connectionVersions[id])) : {},
  [connected, sessions, workspaceId, connectionVersions]);
  const visited = Object.fromEntries(openTools.map(tool => [tool, true]));
  const currentSession = liveSessions[selectedId];
  // Release discovery and abandoned login transports when leaving an idle host.
  useEffect(() => {
    if (active || busy || draft || !connected || directWorkspace || Object.keys(liveSessions).length ||
        Object.values(running).some(Boolean) || openTools.length) return;
    onDisconnected?.(selectedId);
  }, [active, busy, draft, connected, directWorkspace, liveSessions, running, openTools, selectedId, onDisconnected]);
  const selected = profiles.find(({ id }) => id === selectedId);
  // Switching to a different connection must not retarget or unmount an existing job.
  function toolProfile(tool: Tool) {
    const profile = profiles.find(item => item.id === toolOwners[tool]);
    return { profile, session: profile && liveSessions[profile.id] };
  }
  const backup = toolProfile('backup');
  const space = toolProfile('space');
  const cleanup = toolProfile('cleanup');
  const nativeBackupConnection = backup.profile && ['mysql', 'postgres', 'doris', 'sqlite'].includes(backup.profile.engine)
    ? backup.session?.info : undefined;
  const endpoints = useMemo(() => connected ? profiles.flatMap((profile) => {
    const session = liveSessions[profile.id];
    return session
      ? [{ profileId: profile.id, name: profile.name, engine: profile.engine, database: session.info.database }]
      : [];
  }) : [], [connected, profiles, liveSessions]);

  useEffect(() => {
    const detached = tabs.filter((tab) => !liveSessions[tab.connectionId]);
    if (!detached.length) return;
    const drafts = detached.filter((tab): tab is QueryTab => tab.kind === 'query' && (!!tab.sql || !!tab.transaction)).map((tab) => tab.transaction ? { ...tab, transaction: { ...tab.transaction, state: "unknown" as const } } : tab);
    if (drafts.length) setSQLDrafts((current) => [...current, ...drafts]);
    setTabs((current) => current.filter((tab) => liveSessions[tab.connectionId]));
  }, [liveSessions, tabs]);

  useEffect(() => {
    setActiveTabs((current) => {
      const entries = Object.entries(current);
      return entries.every(([id]) => liveSessions[id]) ? current : Object.fromEntries(entries.filter(([id]) => liveSessions[id]));
    });
    setClosingTab((current) => current && liveSessions[current.connectionId] ? current : undefined);
  }, [liveSessions]);

  useLayoutEffect(() => {
    currentWorkspace.current = connected ? workspaceId : undefined;
    return () => { currentWorkspace.current = undefined; };
  }, [connected, workspaceId]);

  // A batched close may have removed the previous neighbour as well.
  useEffect(() => {
    setActiveTabs(current => {
      const missing = Object.entries(current).filter(([, id]) => typeof id === 'string' && !tabs.some(tab => tab.id === id));
      if (!missing.length) return current;
      const next = { ...current };
      for (const [profile] of missing) next[profile] = tabs.find(tab => tab.connectionId === profile)?.id;
      return next;
    });
  }, [tabs]);
  const activeTabId = activeTabs[selectedId];
  useEffect(() => {
    reportEndpoints.current(workspaceId, serverName, endpoints);
  }, [workspaceId, serverName, endpoints]);

  useEffect(() => () => reportEndpoints.current(workspaceId, serverName, []), [workspaceId, serverName]);

  useEffect(() => {
    setSessions((current) => {
      const entries = Object.entries(current);
      const valid = entries.filter(([id, entry]) => entry.version === connectionVersions[id]);
      return valid.length === entries.length ? current : Object.fromEntries(valid);
    });
  }, [connectionVersions]);

  useEffect(() => {
    if (!active || !connected) return;
    let alive = true;
    setLoading(true);
    void ListDatabaseProfiles(workspaceId).then((list) => {
      if (alive) {
        setProfiles(list ?? []);
        setLoadedProfileRevision(profileRevision);
      }
    }, (failure) => {
      if (alive) setError(diagnostic(failure));
    }).finally(() => { if (alive) setLoading(false); });
    return () => { alive = false; };
  }, [workspaceId, active, connected, reload, profileRevision]);

  useEffect(() => {
    setSessions({});
    setPassword('');
    setShowPassword(false);
    setBusy(false);
  }, [workspaceId, connected]);

  useEffect(() => {
    if (!connected || !dockerRequest || dockerRequest === lastDockerRequest.current || dockerRequest.workspaceId !== workspaceId) return;
    lastDockerRequest.current = dockerRequest;
    setDiscovering(false);
    setMode('browse');
    setDraft({ key: ++nextDraft.current, profile: newDatabaseProfile(dockerRequest.container) });
    setError('');
  }, [connected, dockerRequest, workspaceId]);

  function select(id: string) {
    setDiscovering(false);
    setSelectedId(id);
    onSelectionChange(id);
    setDraft(undefined);
    setPassword('');
    setShowPassword(false);
    setError('');
  }

  function chooseProfile(profile: service.DatabaseProfile, takePassword?: () => string) {
    select(profile.id);
    setMode('browse');
    if (!liveSessions[profile.id] && (takePassword || profile.hasPassword || isLocalDatabase(profile.engine))) {
      void open(profile, takePassword?.() ?? '');
    }
  }

  function edit(profile: service.DatabaseProfile) {
    setDiscovering(false);
    setError('');
    setMode('browse');
    setDraft({ key: ++nextDraft.current, profile });
  }

  function startDiscovery() {
    setMode('browse');
    setDraft(undefined);
    setError('');
    setDiscovering(true);
  }

  async function open(profile: service.DatabaseProfile, credential: string) {
    if (busy || !connected) return;
    const version = currentConnectionVersions.current[profile.id];
    onConnectionState?.(profile.id, 'connecting');
    let failed = false;
    setBusy(true);
    setError('');
    try {
      const info = credential
        ? await OpenDatabaseConnectionAndRemember(workspaceId, profile.id, credential)
        : await OpenDatabaseConnection(workspaceId, profile.id, credential);
      if (currentWorkspace.current !== workspaceId) {
        await CloseDatabaseConnection(workspaceId, profile.id).catch(() => {});
        return;
      }
      if (version !== currentConnectionVersions.current[profile.id]) return;
      setSessions((current) => ({ ...current, [profile.id]: { started: Date.now(), workspaceId, profileId: profile.id, info, version } }));
      setSelectedId(profile.id);
      setPassword('');
      setShowPassword(false);
      if (info.hasPassword && !profile.hasPassword) {
        setProfiles((current) => current.map((item) => item.id === profile.id ? { ...item, hasPassword: true } : item));
        onProfilesChanged(profile.id);
        setReload((value) => value + 1);
      }
    } catch (failure) {
      if (currentWorkspace.current === workspaceId && version === currentConnectionVersions.current[profile.id]) {
        failed = true;
        setError(diagnostic(failure));
      }
    } finally {
      onConnectionState?.(profile.id, failed ? 'failed' : undefined);
      if (currentWorkspace.current === workspaceId) setBusy(false);
    }
  }

  function forgetSession(profileId: string) {
    setSessions((current) => {
      if (!current[profileId]) return current;
      const next = { ...current };
      delete next[profileId];
      return next;
    });
  }

  function activateTab(profileId: string, target?: string | ObjectBrowserState) {
    setActiveTabs((current) => ({ ...current, [profileId]: target }));
  }

  async function activateExistingTab(tab: DatabaseTab) {
    const previous = tabs.find((item) => item.id === activeTabs[selectedId]);
    if (previous?.kind === "query" && previous.transaction &&
        (previous.connectionId !== tab.connectionId || previous.database !== tab.database) && !await confirm({
      title: t("切换数据库"), message: t("当前库有未结束或状态未知的事务。事务仍保留在原查询标签，切换数据库不会提交。"), actionLabel: t("切换"),
    })) return false;
    setMode('browse');
    select(tab.connectionId);
    activateTab(tab.connectionId, tab.id);
    return true;
  }

  function setTableView(id: string, view: 'data' | 'structure') {
    setTabs(current => current.map(tab => tab.id === id && tab.kind === 'table' ? { ...tab, view } : tab));
  }

  function viewChanged(target: TableTarget, dropped: boolean) {
    const id = tableTabId(target);
    setTabs(current => dropped ? current.filter(tab => tab.id !== id)
      : current.map(tab => tab.id === id && tab.kind === 'table'
        ? { ...tab, viewKind: target.viewKind, revision: (tab.revision ?? 0) + 1 } : tab));
  }

  function openTable(target: TableTarget, view: 'data' | 'structure' = 'data') {
    const id = tableTabId(target);
    setTabs(current => {
      const existing = current.find(tab => tab.id === id);
      if (!existing) return [...current, { ...target, id, kind: 'table', view }];
      if (existing.kind !== 'table' || existing.view === view) return current;
      return current.map(tab => tab === existing ? { ...existing, view } : tab);
    });
    activateTab(target.connectionId, id);
  }

  function openQuery(profileId: string, database: string, schema: string, draft?: QueryTab, sql = "") {
    const tab: QueryTab = draft
      ? { ...draft, id: crypto.randomUUID() }
      : { id: crypto.randomUUID(), kind: 'query', connectionId: profileId, database, schema, number: ++nextQuery.current, sql };
    if (draft) setSQLDrafts((current) => current.filter(({ id }) => id !== draft.id));
    setTabs((current) => [...current, tab]);
    activateTab(profileId, tab.id);
  }

  function closeTab(tab: DatabaseTab, keep = false) {
    if (keep && tab.kind === 'query') setSQLDrafts((current) => [...current, tab]);
    setTabs((current) => current.filter(({ id }) => id !== tab.id));
    setActiveTabs((current) => {
      if (current[tab.connectionId] !== tab.id) return current;
      const siblings = tabs.filter(({ connectionId }) => connectionId === tab.connectionId);
      const index = siblings.findIndex(({ id }) => id === tab.id);
      return { ...current, [tab.connectionId]: (siblings[index + 1] ?? siblings[index - 1])?.id };
    });
  }

  function updateTransaction(id: string, transaction?: QueryTransaction) {
    setTabs((current) => current.map((tab) => tab.id === id && tab.kind === "query" ? { ...tab, transaction } : tab));
  }

  async function endTabTransaction(tab: QueryTab) {
    if (!tab.transaction) return true;
    if (tab.transaction.state === "busy" || tab.transaction.state === "starting") return false;
    const unknown = tab.transaction.state === "unknown";
    if (!await confirm({
      title: t("关闭查询标签"),
      message: t(unknown ? "事务状态未知，请先核对数据库中的结果。确认关闭此标签？" : "此查询标签有未提交事务，关闭将回滚。"),
      actionLabel: t(unknown ? "已核对，关闭" : "回滚并关闭"), danger: true,
    })) return false;
    updateTransaction(tab.id, { ...tab.transaction, state: "busy" });
    try {
      const response = await RunDatabaseQuery(workspaceId, {
        connectionId: tab.connectionId, database: tab.database, sql: "", limit: 100,
        transactionId: tab.transaction.id, transactionAction: unknown ? "abandon" : "rollback",
      }, crypto.randomUUID());
      if (response.transactionState !== "idle") throw new Error(response.transactionError || t("事务状态未知"));
      updateTransaction(tab.id, undefined);
      return true;
    } catch (failure) {
      updateTransaction(tab.id, { ...tab.transaction, state: "unknown" });
      setError(diagnostic(failure));
      return false;
    }
  }

  async function requestCloseTab(tab: DatabaseTab, batch: boolean) {
    if (!await allowDatabaseClose(confirm, { workspaceId, tabId: tab.id })) return false;
    if (tab.kind === "query") {
      if (!await endTabTransaction(tab)) return false;
      const closed = { ...tab, transaction: undefined };
      if (tab.sql && batch) closeTab(closed, true);
      else if (tab.sql) setClosingTab(closed);
      else closeTab(closed);
    } else closeTab(tab);
    return true;
  }

  async function confirmPendingTransactions(profileId?: string) {
    const pending = tabs.filter((tab): tab is QueryTab => tab.kind === "query" && !!tab.transaction && (!profileId || tab.connectionId === profileId));
    if (!pending.length) return true;
    if (pending.some((tab) => tab.transaction?.state === "busy" || tab.transaction?.state === "starting")) {
      setError(t("请等待事务操作结束。"));
      return false;
    }
    return confirm({
      title: t("未结束的事务"), message: t("存在未提交或状态未知的事务。断开连接会结束会话，请先核对未知结果。"),
      actionLabel: t("继续"), danger: true,
    });
  }

  async function disconnect() {
    if (!currentSession || busy || !await confirmPendingTransactions(currentSession.profileId) ||
        !await allowDatabaseClose(confirm, { workspaceId, profileId: currentSession.profileId })) return;
    setBusy(true);
    setError('');
    try {
      await CloseDatabaseConnection(workspaceId, currentSession.profileId);
      forgetSession(currentSession.profileId);
      if (currentWorkspace.current === workspaceId && Object.keys(liveSessions).length === 1) {
        onDisconnected?.(currentSession.profileId);
      }
    } catch (failure) {
      setError(diagnostic(failure));
    } finally {
      setBusy(false);
    }
  }

  async function remove(profile: service.DatabaseProfile) {
    if (busy || !connected || !await confirmPendingTransactions(profile.id) || !await confirm({
      title: t('删除数据库连接'), message: t('删除已保存的连接「{0}」？', profile.name),
      danger: true, actionLabel: t('删除'),
    }) || !await allowDatabaseClose(confirm, { profileId: profile.id })) return;
    setBusy(true);
    setError('');
    try {
      await DeleteDatabaseProfile(workspaceId, profile.id);
      setTabs((current) => current.filter((tab) => tab.connectionId !== profile.id));
      setSQLDrafts((current) => current.filter((tab) => tab.connectionId !== profile.id));
      setProfiles((current) => current.filter(({ id }) => id !== profile.id));
      setSelectedId('');
      forgetSession(profile.id);
      onProfilesChanged();
    } catch (failure) {
      setError(diagnostic(failure));
    } finally {
      setBusy(false);
    }
  }

  function connect(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (selected) void open(selected, password);
  }

  useEffect(() => {
    if (!active || !connected || busy || !pageRequest || (lastPageRequest.current?.request === pageRequest &&
      lastPageRequest.current.workspaceId === workspaceId)) return;
    if ('action' in pageRequest && pageRequest.action === 'diagnostic') {
      const action = pageRequest.target;
      const endpoint = action.kind === 'compare' ? action.source : action.endpoint;
      if (endpoint.workspaceId !== workspaceId || !liveSessions[endpoint.connectionId]) return;
      lastPageRequest.current = { request: pageRequest, workspaceId };
      select(endpoint.connectionId);
      if (action.kind === 'compare') {
        if (running.compare) {
          setError(t('请先完成或取消当前数据库比较。'));
          return;
        }
        setDiagnosticComparison(action);
        setDiagnosticComparisonRevision(value => value + 1);
        setToolOwners(previous => ({ ...previous, compare: endpoint.connectionId }));
        setOpenTools(current => current.includes('compare') ? current : [...current, 'compare']);
        setMode('compare');
      } else {
        setMode('browse');
        if (action.query) {
          const engine = profiles.find(profile => profile.id === endpoint.connectionId)?.engine;
          if (engine !== 'mysql' && engine !== 'postgres') return;
          const quote = (name: string) => engine === 'mysql' ? '\x60' + name + '\x60' : '"' + name + '"';
          const relation = (engine === 'postgres' ? 'ONLY ' : '') + quote(endpoint.schema) + '.' + quote(endpoint.table);
          const prefix = action.query.explain ? (engine === 'postgres' ? 'EXPLAIN (FORMAT JSON) ' : 'EXPLAIN FORMAT=JSON ') : '';
          const sql = prefix + 'SELECT ' + action.query.columns.map(quote).join(', ') + ' FROM ' + relation + ' LIMIT ' + (action.query.limit + 1);
          openQuery(endpoint.connectionId, endpoint.database, endpoint.schema, undefined, sql);
        } else if (endpoint.table) {
          openTable(endpoint, action.structure ? 'structure' : undefined);
        }
      }
      return;
    }
    if ('profileId' in pageRequest) {
      if (loadedProfileRevision !== profileRevision) return;
      const profile = profiles.find(({ id }) => id === pageRequest.profileId);
      if (!profile) return;
      lastPageRequest.current = { request: pageRequest, workspaceId };
      chooseProfile(profile, pageRequest.takePassword);
      return;
    }
    lastPageRequest.current = { request: pageRequest, workspaceId };
    startDiscovery();
  });

  const activities = useTabActivity(workspaceId);
  const [details, setDetails] = useState(false);
  const tabItems: WorkspaceTabItem[] = tabs.filter(tab => liveSessions[tab.connectionId]).map(tab => {
    const profile = profiles.find(item => item.id === tab.connectionId);
    const query = tab.kind === 'query' ? tab : undefined;
    const label = databaseTabLabel(tab, profile?.name ?? '');
    const suffix = activities.get(tab.id) === 'draft' ? ' •' : activities.has(tab.id) ? ' …' : query?.transaction ? ' · ' + t(query.transaction.state === 'unknown' ? '未知' : '事务') : query?.sql ? ' •' : '';
    return {
      id: tab.id, profileId: tab.connectionId, label,
      caption: tab.kind === 'table' ? tab.table : [profile?.name, t('查询 {0}', tab.number)].filter(Boolean).join(' / '),
      relation: tab.kind === 'table' ? {
        kind: tab.viewKind?.toLowerCase() ?? 'table', profile: profile?.name || serverName,
        location: [tab.database, tab.schema !== tab.database && tab.schema].filter(Boolean).join('.') || profile?.name || serverName,
      } : undefined,
      indicator: suffix,
      active: visible && active && mode === 'browse' && !discovering && activeTabId === tab.id,
      disabled: busy, locked: query?.transaction?.state === 'busy' || query?.transaction?.state === 'starting',
      activate: () => activateExistingTab(tab),
      close: batch => requestCloseTab(tab, batch),
    };
  });
  if (connected) for (const tool of openTools) {
    const owner = toolProfile(tool).profile;
    tabItems.push({
      id: 'tool:' + tool, profileId: owner?.id ?? selectedId, label: [serverName, t(toolLabels[tool])].join(' / '),
      caption: t(toolLabels[tool]) + (running[tool] ? ' …' : ''), locked: running[tool], active: visible && active && mode === tool,
      activate: async () => { if (owner) select(owner.id); setMode(tool); return true; },
      close: async () => {
        setOpenTools(current => current.filter(item => item !== tool));
        if (tool === 'sync') setComparisonHandoff(undefined);
        setMode(current => current === tool ? 'browse' : current);
        return true;
      },
    });
  }
  const environment = databaseEnvironment(selected?.environment);
  const connectionDescription = [serverName, selected?.name, selected && databaseEngines[selected.engine],
    currentSession?.info.version, selected && connectionTarget(selected)].filter(Boolean).join(' · ');
  return <section className="db-workspace" hidden={!visible} aria-label={t('数据库')}>
    <WorkspaceTabs workspaceId={workspaceId} items={tabItems} enabled={visible && active}
      objects={visible && active && currentSession && !discovering ? {
        active: mode === 'browse' && typeof activeTabId !== 'string',
        show: () => { setMode('browse'); activateTab(selectedId); },
      } : undefined} />
    <header className="db-workspace-head db-compact-head">
      <div className="db-toolbar-slot" ref={setToolbar} />
      <div className="db-mode-switch" role="group" aria-label={t('数据库视图')}>
        {mode !== 'browse' && <GridTool icon="open" text label={t('浏览数据库')}
          onClick={() => setMode('browse')} />}
        <div className="db-tool-buttons" role="group" aria-label={t('数据库工具')}>
          {(Object.keys(toolLabels) as Tool[])
            .filter(tool => tool !== 'cdc' || visited.cdc || databaseWorkspaces.some(entry => entry.endpoints.some(endpoint => endpoint.engine === 'mysql')))
            .filter(tool => tool !== 'doris' || visited.doris || databaseWorkspaces.some(entry => entry.endpoints.some(endpoint => endpoint.engine === 'doris')))
            .map(tool => <GridTool key={tool} icon={toolIcons[tool]} text label={t(toolLabels[tool])}
              aria-pressed={mode === tool} disabled={!currentSession && !running[tool]} onClick={() => openTool(tool)} />)}
        </div>
        <Dropdown aria-label={t('工具')} value="browse" onValueChange={(value) => openTool(value as Tool)}>
          <option value="browse" disabled>{t('工具')}</option>
          <option value="group-transfer" disabled>{t('比较与迁移')}</option>
          <option value="compare">{t('比较数据库')}</option>
          <option value="sync">{t('数据库同步')}</option>
          <option value="cross">{t('跨引擎迁移')}</option>
          {(visited.cdc || databaseWorkspaces.some((entry) => entry.endpoints.some((endpoint) => endpoint.engine === 'mysql'))) &&
            <option value="cdc">{t('增量同步试点')}</option>}
          {(visited.doris || databaseWorkspaces.some((entry) => entry.endpoints.some((endpoint) => endpoint.engine === 'doris'))) &&
            <option value="doris">{t('Doris 导入')}</option>}
          <option value="group-maintenance" disabled>{t('备份与维护')}</option>
          <option value="backup">{t('备份与恢复')}</option>
          <option value="space">{t('空间统计')}</option>
          <option value="cleanup">{t('历史数据清理')}</option>
        </Dropdown>
        {!!openTools.length && <ActionMenu icon={<GridToolIcon icon="history" />} label={t('工具作业') + (openTools.some(tool => running[tool]) ? ' · ' + openTools.filter(tool => running[tool]).length : '')}>
          {openTools.map(tool => <button key={tool} type="button" onClick={() => {
            const owner = toolProfile(tool).profile;
            if (owner) select(owner.id);
            setMode(tool);
          }}><GridToolIcon icon={toolIcons[tool]} /><span>{t(toolLabels[tool])} · {t(running[tool] ? '运行中' : '空闲')}</span></button>)}
        </ActionMenu>}
      </div>
    </header>
    <div className={`db-workspace-body${databasePage ? ' db-workspace-body-embedded' : ''}`}>
      <aside className="db-profiles" hidden={databasePage} aria-label={t('数据库连接')}>
        <div className="db-profiles-head">
          <h2>{t('连接')}</h2>
          <button className="btn btn-sm btn-ghost" type="button" disabled={!connected || busy}
            onClick={() => edit(newDatabaseProfile())}>＋ {t('新建连接')}</button>
        </div>
        <button className="btn btn-sm btn-ghost db-discover-action" type="button" disabled={!connected || busy}
          aria-pressed={discovering && mode === 'browse'} onClick={startDiscovery}>{t('发现数据库')}</button>
        {loading && !profiles.length && <p className="db-message" role="status">{t('加载中…')}</p>}
        {!loading && !profiles.length && connected && <p className="db-message">{t('还没有保存的数据库连接。')}</p>}
        <div className="db-profile-list">
          {profiles.map((profile) => {
            const isConnected = !!liveSessions[profile.id];
            const title = [profile.name, databaseEngines[profile.engine] ?? profile.engine, connectionTarget(profile)].filter(Boolean).join(' · ');
            return <button key={profile.id} type="button" className="db-profile db-saved-profile db-saved-connection"
              data-connected={isConnected} disabled={busy}
              aria-pressed={!discovering && !draft && profile.id === selectedId} onClick={() => chooseProfile(profile)}
              title={title} aria-label={isConnected ? `${title} · ${t('数据库已连接')}` : title}>
              <DatabaseEngineIcon engine={profile.engine} />
              <span className="db-profile-name">{profile.name}</span>
              {isConnected && <span className="db-profile-connected" title={t('数据库已连接')} aria-hidden="true" />}
            </button>;
          })}
        </div>
        <button className="btn btn-sm btn-ghost db-refresh-profiles" type="button" disabled={loading || !connected}
          onClick={() => { setError(''); setReload((value) => value + 1); }}>{t('刷新连接')}</button>
      </aside>
      <div className="db-workspace-content">
        {error && !(connected && selected && !currentSession && mode === 'browse' && !discovering) &&
          <p className="alert alert-error db-workspace-error" role="alert">{error}</p>}
        <ToolActivity.Provider value={reportTool}>
        {visited.backup && <DatabaseBackupPanel workspaceId={workspaceId} active={active && mode === 'backup'}
          visible={mode === 'backup'} profile={backup.profile} connection={nativeBackupConnection}
          transfer={catalogBackup}
          onBrowse={() => setMode('browse')} />}
        {visited.compare && <div className="db-tool-panel" hidden={mode !== 'compare'}>
          <DatabaseComparePanel key={diagnosticComparisonRevision} initial={diagnosticComparison} workspaces={databaseWorkspaces} workspaceId={workspaceId} profileId={toolOwners.compare ?? ''}
            onSync={(handoff) => { setComparisonHandoff(handoff); openTool('sync'); }} />
        </div>}
        {visited.sync && <DatabaseSyncPanel workspaces={databaseWorkspaces} workspaceId={workspaceId} profileId={toolOwners.sync ?? ''} visible={mode === 'sync'} handoff={comparisonHandoff} />}
        {visited.cross && <div className="db-tool-panel" hidden={mode !== 'cross'}>
          <DatabaseCrossPanel workspaces={databaseWorkspaces} workspaceId={workspaceId} profileId={toolOwners.cross ?? ''} visible={mode === 'cross'} />
        </div>}
        {visited.cdc && <div className="db-tool-panel" hidden={mode !== 'cdc'}>
          <DatabaseCDCPanel workspaces={databaseWorkspaces} workspaceId={workspaceId} profileId={toolOwners.cdc ?? ''} />
        </div>}
        {visited.doris && <DatabaseDorisPanel workspaces={databaseWorkspaces} workspaceId={workspaceId} profileId={toolOwners.doris ?? ''} visible={mode === 'doris'} />}
        {visited.space && <div className="db-tool-panel" hidden={mode !== 'space'}>
          {(space.session && space.profile && ['mysql', 'postgres', 'doris', 'mariadb', 'sqlite'].includes(space.profile.engine) ? <DatabaseSpacePanel key={JSON.stringify([workspaceId, space.profile.id, space.session.version, space.session.info.database, space.profile.engine])}
          workspaceId={workspaceId} profileId={space.profile.id} database={space.session.info.database} engine={space.profile.engine} /> :
          <div className="db-empty"><h2>{t(space.session ? '此数据库引擎暂不支持空间统计' : '连接数据库后查看空间')}</h2>
            <button className="btn" type="button" onClick={() => setMode('browse')}>{t('浏览数据库')}</button></div>)}
        </div>}
        {visited.cleanup && <div className="db-tool-panel" hidden={mode !== 'cleanup'}>
          {(cleanup.session && cleanup.profile && ['mysql', 'postgres', 'doris'].includes(cleanup.profile.engine) ? <DatabaseCleanupPanel key={JSON.stringify([workspaceId, cleanup.profile.id, cleanup.session.version, cleanup.session.info.database, cleanup.profile.engine])} visible={mode === 'cleanup'}
          workspaceId={workspaceId} profileId={cleanup.profile.id} profileName={cleanup.profile.name} database={cleanup.session.info.database} engine={cleanup.profile.engine} /> :
          <div className="db-empty"><h2>{t(cleanup.session ? '此数据库引擎暂不支持清理' : '连接数据库后清理')}</h2>
            <button className="btn" type="button" onClick={() => setMode('browse')}>{t('浏览数据库')}</button></div>)}
        </div>}
        </ToolActivity.Provider>
        <div className="db-browse-content" hidden={mode !== 'browse'}>
        {!connected ? <div className="db-empty" role="status">
          <h2>{t('SSH 连接已断开')}</h2>
          <p>{t('SSH 恢复后，可重新连接数据库。')}</p>
        </div> : discovering && mode === 'browse' ? <DatabaseDiscovery key={workspaceId} workspaceId={workspaceId} profiles={profiles}
          onSelect={(profile) => profile.id ? chooseProfile(profile) : edit(profile)} />
          : selected ? <>
          {!currentSession && <div className="db-connection-state">
            {busy ? <div className="workspace-connecting db-connecting" role="status">
              <span className="workspace-connecting-icon" aria-hidden="true" />
              <span className="workspace-connecting-text">{t(selected.engine === 'duckdb' || selected.engine === 'clickhouse'
                ? '正在连接，首次使用时会下载组件…' : '正在连接…')}</span>
            </div> : <form className="db-open-form" onSubmit={connect}>
              {!isLocalDatabase(selected.engine) && !selected.hasPassword && <div className="field">
                <label className="field-label" htmlFor={passwordInputId}>{t('数据库密码')}</label>
                <div className="pw-field">
                  <input id={passwordInputId} className="input" type={showPassword ? 'text' : 'password'} autoComplete="off"
                    value={password} disabled={busy} onChange={(event) => setPassword(event.target.value)} />
                  <PasswordToggle inputId={passwordInputId} visible={showPassword} disabled={busy}
                    onToggle={() => setShowPassword((visible) => !visible)} />
                </div>
              </div>}
              {error && <p className="alert alert-error" role="alert">{error}</p>}
              <button className="btn btn-primary" type="submit">{t('连接数据库')}</button>
            </form>}
          </div>}
        </> : <div className="db-empty">
          <h2>{t('选择数据库连接')}</h2>
          <p>{t('选择已保存的连接，或为这台服务器添加一个数据库。')}</p>
          {!profiles.length && <button className="btn btn-primary" type="button" onClick={startDiscovery}>{t('发现数据库')}</button>}
        </div>}
        {profiles.filter(({ id }) => liveSessions[id]).map((profile) => {
          const shown = !discovering && selectedId === profile.id;
          const target = activeTabs[profile.id];
          return <DatabasePolicy.Provider key={JSON.stringify([workspaceId, profile.id, liveSessions[profile.id].version])}
            value={{ readOnly: !!profile.readOnly }}>
            <DatabaseExplorer toolbar={toolbar}
            workspaceId={workspaceId} connection={liveSessions[profile.id].info} profileId={profile.id} engine={profile.engine}
            profileName={profile.name} account={profile.username} serverId={profile.serverId || ''}
            shown={shown} visible={shown && visible && active && mode === 'browse'}
            directory={databasePage && catalogSlot?.dataset.profileId === profile.id && shown && mode === 'browse' ? catalogSlot : undefined}
            tabs={tabs.filter(({ connectionId }) => connectionId === profile.id)} activeTab={typeof target === 'string' ? target : undefined}
            browserView={typeof target === 'object' ? target : undefined}
            drafts={sqlDrafts.filter(({ connectionId }) => connectionId === profile.id)}
            onOpenTable={openTable} onViewChanged={viewChanged} onOpenQuery={(database, schema, draft, sql) => openQuery(profile.id, database, schema, draft, sql)}
            onOpenBackup={database => openTool('backup', database)}
            onShowObjects={group => activateTab(profile.id, group)}
            onTableView={setTableView}
            onTransactionChange={updateTransaction}
            onSQLChange={(id, sql) => setTabs((current) => current.map((tab) =>
              tab.id === id && tab.kind === 'query' ? { ...tab, sql } : tab))} />
          </DatabasePolicy.Provider>;
        })}
        </div>
      </div>
    </div>
    {details && selected && currentSession && <div className="db-connection-details">
      <strong>{selected.name}</strong> · {selected.username} · {connectionTarget(selected)} · {selected.transport}
      {' · '}{t('已连接 {0} 分钟', Math.floor((Date.now() - currentSession.started) / 60000))}
      {' · '}{t('未结束的事务')} {tabs.filter(tab => tab.connectionId === selected.id && tab.kind === 'query' && tab.transaction).length}
    </div>}
    <footer className="db-status-bar" data-environment={environment?.id} style={{ borderInlineStartColor: environment?.color }}>
      {!directWorkspace && <span className="db-ssh-status" data-connected={connected}><span />{connected ? t('SSH 已连接') : t('SSH 已断开')}</span>}
      {environment && <strong style={{ color: environment.color }}>{environment.label}</strong>}
      {selected?.readOnly && <strong>{t('只读连接')}</strong>}
      <button type="button" className="btn btn-ghost db-status-target" title={connectionDescription}
        disabled={!currentSession} aria-expanded={details && !!currentSession} onClick={() => setDetails(!details)}>{connectionDescription}</button>
      {selected && connected && <>
        <button className="btn btn-ghost btn-sm" type="button" disabled={busy} onClick={() => { void confirmPendingTransactions(selected.id).then((allowed) => { if (allowed) edit(selected); }); }}>{t('编辑')}</button>
        {!databasePage && <button className="btn btn-ghost btn-sm" type="button" disabled={busy} onClick={() => void remove(selected)}>{t('删除')}</button>}
        {currentSession && <button className="btn btn-ghost btn-sm" type="button" disabled={busy} onClick={() => void disconnect()}>{t('断开数据库')}</button>}
      </>}
    </footer>
    {closingTab && liveSessions[closingTab.connectionId] && <CloseQueryDialog
      label={databaseTabLabel(closingTab, profiles.find(({ id }) => id === closingTab.connectionId)?.name ?? '')}
      onClose={(choice) => {
        if (choice !== 'cancel') closeTab(closingTab, choice === 'keep');
        setClosingTab(undefined);
      }} />}
    {visible && active && connected && draft && <DatabaseProfileForm key={draft.key} workspaceId={workspaceId} initial={draft.profile}
      servers={draft.profile.id ? connectionServers : undefined}
      onCancel={() => setDraft(undefined)} onSaved={(profile, credential, shouldOpen) => {
        const previous = draft.profile;
        if (previous.id && previous.serverId !== profile.serverId) {
          setProfiles((current) => current.filter(({ id }) => id !== profile.id));
          forgetSession(profile.id);
          select(selectedId === profile.id ? '' : selectedId);
          onProfileMoved(profile, credential, shouldOpen, previous.serverId);
          return;
        }
        setProfiles((current) => current.some(({ id }) => id === profile.id)
          ? current.map((entry) => entry.id === profile.id ? profile : entry)
          : [...current, profile]);
        forgetSession(profile.id);
        select(profile.id);
        onProfilesChanged(profile.id);
        if (shouldOpen) void open(profile, profile.hasPassword ? '' : credential);
      }} />}
  </section>;
}
