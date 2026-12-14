import { diagnostic, applyLanguage, currentLanguage, readLanguagePreference, saveLanguagePreference, t } from './i18n';
import type { LanguagePreference } from './i18n';
import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import AppAPI, { onLog } from './api';
import { WindowToggleMaximise } from '../wailsjs/runtime/runtime';
import type {
  AppInfo,
  AuditLog,
  Key,
  LogEntry,
  ScheduleConfig,
  ServerWithKeys,
  Task,
} from './types';
import ServerList from './components/ServerList';
import type { ServerView } from './components/ServerList';
import FileSyncPanel from './components/FileSyncPanel';
import LogStream from './components/LogStream';
import Sidebar from './components/Sidebar';
import type { ViewMode } from './components/Sidebar';
import ActionMenu from './components/ActionMenu';
import WindowsTitleBarControls from './components/WindowsTitleBarControls';
import appMark from './assets/images/app-mark.png';
import { useDraggableDialogs } from './components/useDraggableDialogs';
import { ContextMenuProvider } from './components/ContextMenu';
import { ConfirmationProvider } from './components/ConfirmationDialog';
import BatchDialog from './components/BatchDialog';
import type { BatchAction } from './components/BatchDialog';
import KeyManager from './components/KeyManager';
import ServerDialog from './components/ServerDialog';
import ServerUsers from './components/ServerUsers';
import ServerGroupDialog from './components/ServerGroupDialog';
import ImportDialog from './components/ImportDialog';
import AuditPanel from './components/AuditPanel';
import SettingsPanel from './components/SettingsPanel';
import SponsorCard from './components/SponsorCard';
import { useAppUpdate } from './components/useAppUpdate';
import { ToastProvider, useToast } from './components/Toast';
import DockerDashboard, { useCollectorOperations } from './workspace/DockerDashboard';
import RemoteWorkspace, { readWorkspaceLayout, saveWorkspaceLayout } from './workspace/RemoteWorkspace';
import type { WorkspaceLayout } from './workspace/RemoteWorkspace';
import { applyTheme, readTheme, saveTheme } from './theme';
import type { Theme } from './theme';
import { readCommandLibrary, saveCommandLibrary } from './workspace/commandLibrary';
import type { CommandLibrary } from './workspace/commandLibrary';
import { readWorkspaceSession, saveWorkspaceSession } from './workspace/workspaceSession';
import type { WorkspaceTab } from './workspace/workspaceSession';
import './workspace/workspaceSession.css';

const recentServersKey = 'termferry.recent-servers';
const recentServersLimit = 24;
const selectedServerKey = 'termferry.selected-server';
const workspaceSidebarVisibilityKey = 'termferry.workspace-sidebar-open';

function readSelectedServer() {
  try {
    return localStorage.getItem(selectedServerKey) ?? '';
  } catch {
    return '';
  }
}

function readRecentServers(): string[] {
  try {
    const ids: unknown = JSON.parse(localStorage.getItem(recentServersKey) ?? '[]');
    return Array.isArray(ids) ? [...new Set(ids.filter((id): id is string => typeof id === 'string'))] : [];
  } catch {
    return [];
  }
}

function Inner() {
  const toast = useToast();
  const collector = useCollectorOperations();
  const [languagePreference, setLanguagePreference] = useState(readLanguagePreference);
  const [, setLanguage] = useState(currentLanguage);

  const changeLanguage = (preference: LanguagePreference) => {
    applyLanguage(preference);
    setLanguage(currentLanguage());
    setLanguagePreference(preference);
    try {
      saveLanguagePreference(preference);
    } catch {
      toast.error(t('无法保存界面语言'));
    }
  };

  useEffect(() => {
    const followSystem = () => {
      if (languagePreference !== 'system') return;
      applyLanguage('system');
      setLanguage(currentLanguage());
    };
    window.addEventListener('languagechange', followSystem);
    return () => window.removeEventListener('languagechange', followSystem);
  }, [languagePreference]);
  const [workspaceSidebarOpen, setWorkspaceSidebarOpen] = useState(() => {
    try {
      return localStorage.getItem(workspaceSidebarVisibilityKey) !== 'false';
    } catch {
      return true;
    }
  });
  const changeWorkspaceSidebarVisibility = (open: boolean) => {
    setWorkspaceSidebarOpen(open);
    try {
      localStorage.setItem(workspaceSidebarVisibilityKey, String(open));
    } catch {
      toast.error(t("无法记住工作台侧边栏的显示状态"));
    }
  };
  const [commandLibrary, setCommandLibrary] = useState(readCommandLibrary);
  const commandLibraryRef = useRef(commandLibrary);
  const updateCommandLibrary = (update: (current: CommandLibrary) => CommandLibrary) => {
    const next = update(commandLibraryRef.current);
    commandLibraryRef.current = next;
    setCommandLibrary(next);
    try {
      saveCommandLibrary(next);
    } catch {
      toast.error(t("无法保存命令库"));
    }
  };
  const [theme, setTheme] = useState(readTheme);
  const [workspaceLayout, setWorkspaceLayout] = useState(readWorkspaceLayout);

  const changeWorkspaceLayout = (layout: WorkspaceLayout) => {
    setWorkspaceLayout(layout);
    try {
      saveWorkspaceLayout(layout);
    } catch {
      toast.error(t("无法保存工作台布局"));
    }
  };

  useEffect(() => {
    void AppAPI.SetWindowAppearance(theme).catch((err) => console.error(t("无法设置窗口外观"), err));
  }, [theme]);

  const changeTheme = (next: Theme) => {
    applyTheme(next);
    setTheme(next);
    try {
      saveTheme(next);
    } catch {
      toast.error(t("无法保存主题设置"));
    }
  };

  const [view, setView] = useState<ViewMode>('workspace');
  const [logTab, setLogTab] = useState<'audit' | 'execution'>('audit');
  const [servers, setServers] = useState<ServerWithKeys[]>([]);
  const [savedGroups, setSavedGroups] = useState<string[]>([]);
  const serverGroups = [...new Set([...savedGroups, ...servers.map((server) => server.group).filter(Boolean)])]
    .sort((left, right) => left.localeCompare(right, currentLanguage(), { numeric: true }));
  const [serverView, setServerView] = useState<ServerView>(() => {
    try {
      const saved = localStorage.getItem('termferry.server-view');
      if (saved === 'groups' || saved === 'cards') return saved;
    } catch { /* 使用默认视图 */ }
    return 'list';
  });
  useEffect(() => {
    try {
      localStorage.setItem('termferry.server-view', serverView);
    } catch { /* 当前会话仍可切换 */ }
  }, [serverView]);
  const [groupToEdit, setGroupToEdit] = useState<string>();
  const [newServerGroup, setNewServerGroup] = useState('');
  const [recentServerIds, setRecentServerIds] = useState(readRecentServers);
  const recentServersRef = useRef(recentServerIds);
  const [keys, setKeys] = useState<Key[]>([]);
  const [selectedId, setSelectedId] = useState(readSelectedServer);
  const [logs, setLogs] = useState<LogEntry[]>([]);
  const [audit, setAudit] = useState<AuditLog[]>([]);
  const [tasks, setTasks] = useState<Task[]>([]);
  const [info, setInfo] = useState<AppInfo | null>(null);
  const update = useAppUpdate(info?.platform, toast.error);
  const [schedule, setSchedule] = useState<ScheduleConfig>({ enabled: false, cron: '0 3 * * *' });

  const [serverDialog, setServerDialog] = useState<'add' | 'edit' | 'details'>();
  const [workspaceSession, setWorkspaceSession] = useState(readWorkspaceSession);
  const nextWorkspaceId = useRef(workspaceSession.tabs.reduce((highest, tab) => Math.max(highest, tab.id), 0));
  useEffect(() => {
    try {
      saveWorkspaceSession(workspaceSession);
    } catch {
      // 关闭应用前不强制要求本地存储可用。
    }
  }, [workspaceSession]);
  const [showImport, setShowImport] = useState(false);
  const [showBatch, setShowBatch] = useState(false);
  const selectServer = (id: string) => {
    setSelectedId(id);
    try {
      localStorage.setItem(selectedServerKey, id);
    } catch {
      toast.error(t("无法记住上次选择的服务器"));
    }
  };
  const [checkedServers, setCheckedServers] = useState<string[]>([]);
  const checkedCount = servers.filter((server) => checkedServers.includes(server.id)).length;

  const addServer = (group = '') => {
    setNewServerGroup(group);
    setServerDialog('add');
  };

  const editServer = (id: string) => {
    selectServer(id);
    setServerDialog('edit');
  };

  const refreshServers = useCallback(async () => {
    try {
      const list = (await AppAPI.ListServers()) ?? [];
      setServers(list);
      setSelectedId((cur) => (cur && list.some((s) => s.id === cur) ? cur : list[0]?.id ?? ''));
      return list;
    } catch (e) {
      toast.error(diagnostic(e));
    }
  }, [toast]);

  const refreshKeys = useCallback(async () => {
    try {
      // 后端空列表会返回 []，但仍做兜底：null 会让 keys.length 抛错导致整页白屏
      setKeys((await AppAPI.ListKeys()) ?? []);
    } catch (e) {
      toast.error(diagnostic(e));
    }
  }, [toast]);

  const refreshAudit = useCallback(async () => {
    try {
      setAudit((await AppAPI.RecentAudit(200)) ?? []);
    } catch (e) {
      toast.error(diagnostic(e));
    }
  }, [toast]);

  const refreshTasks = useCallback(async () => {
    try {
      setTasks((await AppAPI.ListTasks()) ?? []);
    } catch (e) {
      /* 忽略 */
    }
  }, []);

  const refreshGroups = useCallback(async () => {
    try {
      const groups = await AppAPI.ListServerGroups();
      setSavedGroups(groups ?? []);
    } catch (e) {
      toast.error(diagnostic(e));
    }
  }, [toast]);

  const refreshAll = useCallback(async () => {
    const [list] = await Promise.all([refreshServers(), refreshKeys(), refreshAudit(), refreshTasks(), refreshGroups()]);
    return list;
  }, [refreshServers, refreshKeys, refreshAudit, refreshTasks, refreshGroups]);
  const refreshData = async () => { await refreshAll(); };

  useEffect(() => {
    (async () => {
      try {
        const [i, s, l] = await Promise.all([
          AppAPI.GetAppInfo(),
          AppAPI.GetSchedule(),
          AppAPI.RecentLogs(300),
        ]);
        setInfo(i);
        setSchedule(s);
        setLogs([...(l ?? [])].reverse());
      } catch (e) {
        toast.error(diagnostic(e));
      }
      await refreshAll();
    })();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  useEffect(() => {
    const off = onLog((entry) => {
      setLogs((prev) => [...prev, entry].slice(-1000));
    });
    return off;
  }, []);

  const hasRunningTasks = tasks.some((task) => task.state === 'running');
  useEffect(() => {
    if (!hasRunningTasks) return;
    let disposed = false;
    let timer: number | undefined;
    const poll = async () => {
      let keepPolling = true;
      try {
        const list = (await AppAPI.ListTasks()) ?? [];
        if (disposed) return;
        keepPolling = list.some((task) => task.state === 'running');
        setTasks(list);
        await refreshServers();
      } catch {
        // 正在运行的任务下次查询时继续恢复进度。
      } finally {
        if (!disposed && keepPolling) timer = window.setTimeout(poll, 1200);
      }
    };
    timer = window.setTimeout(poll, 1200);
    return () => { disposed = true; window.clearTimeout(timer); };
  }, [hasRunningTasks, refreshServers]);

  const selected = useMemo(
    () => servers.find((s) => s.id === selectedId) ?? null,
    [servers, selectedId],
  );

  // 远程工作台对应的服务器
  const serversById = new Map(servers.map((server) => [server.id, server]));
  const recentServers = recentServerIds.flatMap((id) => {
    const server = serversById.get(id);
    return server ? [server] : [];
  });
  const quickConnectServers = recentServers.length ? recentServers : servers.slice(0, recentServersLimit);
  const workspaceTabs = workspaceSession.tabs.flatMap((tab) => {
    const server = serversById.get(tab.serverId);
    return server ? [{ ...tab, server }] : [];
  });
  const currentWorkspace = workspaceTabs.find(({ id }) => id === workspaceSession.activeId)
    ?? workspaceTabs[workspaceTabs.length - 1];
  const [containerConnectRequest, setContainerConnectRequest] = useState<{ tabId: number; sequence: number }>();

  // 同一台服务器可以打开多个工作台标签。
  const openWorkspace = useCallback((serverId: string, login?: WorkspaceTab['login'], password = '') => {
    const id = ++nextWorkspaceId.current;
    const takePassword = password ? () => {
      const value = password;
      password = '';
      return value;
    } : undefined;
    setWorkspaceSession((current) => ({
      tabs: [...current.tabs, { id, serverId, login, takePassword, started: true }],
      activeId: id,
    }));
    setView('workspace');
  }, []);

  const activateWorkspace = (tab: WorkspaceTab) => {
    setWorkspaceSession((current) => ({
      tabs: tab.started ? current.tabs : current.tabs.map((item) => item.id === tab.id ? { ...item, started: true } : item),
      activeId: tab.id,
    }));
    setView((current) => current === 'containers' ? current : 'workspace');
  };

  function connectContainerWorkspace(tab: WorkspaceTab) {
    activateWorkspace(tab);
    setContainerConnectRequest((previous) => ({ tabId: tab.id, sequence: (previous?.sequence ?? 0) + 1 }));
  }

  useEffect(() => {
    if (view === 'containers' && !currentWorkspace) setView('workspace');
  }, [view, currentWorkspace]);

  const closeWorkspace = useCallback((id: number) => {
    setWorkspaceSession((current) => {
      const tabs = current.tabs.filter((tab) => tab.id !== id);
      const activeId = current.activeId === id ? tabs[tabs.length - 1]?.id : current.activeId;
      return { tabs, activeId };
    });
  }, []);

  const rememberServer = useCallback((id: string) => {
    const next = [id, ...recentServersRef.current.filter((serverId) => serverId !== id)].slice(0, recentServersLimit);
    recentServersRef.current = next;
    setRecentServerIds(next);
    try {
      localStorage.setItem(recentServersKey, JSON.stringify(next));
    } catch {
      // 本地存储不可用时仍保留本次使用记录。
    }
  }, []);

  const handleBatch = async (kind: BatchAction, serverIds: string[], keyId: string, disablePassword: boolean) => {
    if (kind === 'export') {
      const config = await AppAPI.ExportSSHCfg({ serverIds });
      await navigator.clipboard.writeText(config);
      toast.success(t("SSH 配置已复制到剪贴板"));
      return;
    }

    await AppAPI.StartBatch({
      kind,
      serverIds,
      keyId,
      passwords: {},
      disablePasswordLogin: disablePassword,
    });
    toast.info(t("批量任务已开始"));
    void refreshTasks();
  };

  const showActiveTab = view === 'workspace' || view === 'containers';
  const macTitleBar = /Mac/.test(navigator.platform);
  const windowsTitleBar = /^Win/.test(navigator.platform);
  return (
    <div className="app-shell">
      <header
        className={`workspace-titlebar ${macTitleBar ? 'workspace-titlebar-mac' : windowsTitleBar ? 'workspace-titlebar-windows' : ''}`}
      >
        {macTitleBar && <div className="workspace-titlebar-grip" title={t("拖动窗口，双击最大化或恢复")} onDoubleClick={WindowToggleMaximise} />}
        {windowsTitleBar && (
          <div className="workspace-windows-brand" onDoubleClick={WindowToggleMaximise}>
            <img src={appMark} alt="" draggable={false} />
            <span>TermFerry</span>
          </div>
        )}
        {workspaceTabs.length > 0 && (
          <div className="ws-server-tabs" role="group" aria-label={t("已打开的工作台")}>
            {workspaceTabs.map((tab) => (
              <div
                key={tab.id}
                className={`ws-server-tab ${showActiveTab && tab.id === currentWorkspace?.id ? 'active' : ''}`}
              >
                <button
                  className="ws-server-tab-name"
                  aria-pressed={showActiveTab && tab.id === currentWorkspace?.id}
                  onClick={() => activateWorkspace(tab)}
                  title={`${tab.login?.username ?? tab.server.user}@${tab.server.host}:${tab.server.port}${tab.started ? '' : ` · ${t("待连接")}`}`}
                >
                  {!tab.started && <span className="ws-restored-dot" role="img" aria-label={t("待连接")} />}
                  {tab.login ? `${tab.server.alias} · ${tab.login.username}` : tab.server.alias}
                </button>
                <button
                  className="ws-server-tab-close"
                  aria-label={t("关闭 {0}", tab.server.alias)}
                  onClick={() => closeWorkspace(tab.id)}
                >
                  ×
                </button>
              </div>
            ))}
          </div>
        )}
        <ActionMenu label={t("连接服务器")} icon="＋">
          {quickConnectServers.length > 0 && (
            <div className="quick-connect-label">{recentServers.length ? t("最近连接") : t("已保存的服务器")}</div>
          )}
          {quickConnectServers.map((server) => (
            <button key={server.id} type="button" onClick={() => openWorkspace(server.id)}>
              <span className="quick-connect-name">{server.alias}</span>
              <span className="quick-connect-address">{server.user}@{server.host}:{server.port}</span>
            </button>
          ))}
          {servers.length > 0 ? (
            <button className="quick-connect-manage" type="button" onClick={() => setView('servers')}>{t("查看所有服务器")}</button>
          ) : (
            <button type="button" onClick={() => addServer()}>{t("添加服务器")}</button>
          )}
        </ActionMenu>
        {macTitleBar && workspaceTabs.length === 0 && <span className="workspace-window-label">TermFerry</span>}
        <div className="workspace-titlebar-drag" onDoubleClick={WindowToggleMaximise} />
        {windowsTitleBar && <WindowsTitleBarControls />}
      </header>
      <div className="app-layout">
        <Sidebar
          view={view === 'containers' ? 'workspace' : view}
          version={info?.version}
          workspaceCount={workspaceTabs.length}
          runningTaskCount={tasks.filter((task) => task.state === 'running').length}
          onViewChange={setView}
        />
        <main className="app-content" data-no-drag>
          {(view === 'workspace' || workspaceTabs.length > 0) && (
            <div className="workspace-area" hidden={view !== 'workspace'}>
              {workspaceTabs.length === 0 && (
                <section className="workspace-start" aria-labelledby="recent-connections-title">
                  <h1 id="recent-connections-title">{t("最近连接")}</h1>
                  {recentServers.length > 0 ? (
                    <ul className="recent-connections">
                      {recentServers.map((server) => {
                        const address = server.host;
                        return (
                          <li key={server.id}>
                            <button className="recent-connection" type="button" onClick={() => openWorkspace(server.id)}>
                              <span className="recent-connection-mark" aria-hidden="true">&gt;_</span>
                              <span className="recent-connection-details">
                                <strong title={server.alias}>{server.alias}</strong>
                                <span className="recent-connection-address" title={address}>{address}</span>
                                {server.group && <span className="recent-connection-group" title={server.group}>{server.group}</span>}
                              </span>
                            </button>
                          </li>
                        );
                      })}
                    </ul>
                  ) : (
                    <p className="recent-connections-empty">{t("成功连接的服务器会显示在这里。")}</p>
                  )}
                  <div className="workspace-start-actions">
                    <span className="workspace-start-mark" aria-hidden="true">&gt;_</span>
                    {servers.length > 0 ? (
                      <button className="btn btn-primary" onClick={() => setView('servers')}>
                        {t("打开服务器列表")}
                      </button>
                    ) : (
                      <button className="btn btn-primary" onClick={() => addServer()}>
                        {t("添加服务器")}
                      </button>
                    )}
                  </div>
                </section>
              )}

              {/* 所有标签都保持挂载：切换标签不会丢失已打开的文件与终端，
                  每个标签的 SSH 连接也得以保持 */}
              {workspaceTabs.filter(({ started }) => started).map(({ id, server, login, takePassword }) => (
                <div key={id} className={`ws-pane ${id === currentWorkspace?.id ? '' : 'hidden'}`}>
                  <RemoteWorkspace
                    commandLibrary={commandLibrary}
                    workspaceSidebarOpen={workspaceSidebarOpen}
                    onWorkspaceSidebarVisibilityChange={changeWorkspaceSidebarVisibility}
                    onCommandLibraryChange={updateCommandLibrary}
                    layout={workspaceLayout}
                    onLayoutChange={changeWorkspaceLayout}
                    active={view === 'workspace' && id === currentWorkspace?.id}
                    theme={theme}
                    server={server}
                    login={login}
                    takePassword={takePassword}
                    connectRequest={containerConnectRequest?.tabId === id ? containerConnectRequest.sequence : undefined}
                    onConnectionNeedsAttention={() => {
                      if (currentWorkspace?.id === id && containerConnectRequest?.tabId === id) {
                        setView((current) => current === 'containers' ? 'workspace' : current);
                        setContainerConnectRequest(undefined);
                      }
                    }}
                    onConnected={rememberServer}
                    onDefaultPathChange={async () => { await refreshServers(); }}
                    onOpenContainers={() => setView('containers')}
                    onNotify={(kind, msg) => (kind === 'success' ? toast.success(msg) : toast.error(msg))}
                  />
                </div>
              ))}
              {currentWorkspace && !currentWorkspace.started && (
                <section className="workspace-restored">
                  <div className="workspace-restored-card">
                    <span className="workspace-restored-mark" aria-hidden="true">&gt;_</span>
                    <h1>{currentWorkspace.server.alias}</h1>
                    <p className="mono">{currentWorkspace.login?.username ?? currentWorkspace.server.user}@{currentWorkspace.server.host}:{currentWorkspace.server.port}</p>
                    <button className="btn btn-primary" type="button" onClick={() => activateWorkspace(currentWorkspace)}>
                      {t("连接")}
                    </button>
                  </div>
                </section>
              )}
            </div>
          )}

          <section className="server-page" hidden={view !== 'servers'} aria-label={t("服务器")}>
            <ServerList
              active={view === 'servers'}
              servers={servers}
              groups={serverGroups}
              view={serverView}
              toolbarActions={
                <div className="page-actions server-page-actions">
                  <div className="server-view-switch" role="group" aria-label={t("服务器视图")}>
                    <button type="button" aria-pressed={serverView === 'list'} onClick={() => setServerView('list')}>{t("列表")}</button>
                    <button type="button" aria-pressed={serverView === 'groups'} onClick={() => setServerView('groups')}>{t("分组")}</button>
                    <button type="button" aria-pressed={serverView === 'cards'} onClick={() => setServerView('cards')}>{t("卡片")}</button>
                  </div>
                  {serverView === 'groups' && (
                    <button type="button" className="btn btn-ghost" onClick={() => setGroupToEdit('')}>{t("新建分组")}</button>
                  )}
                  <button className="btn btn-ghost" onClick={() => setShowBatch(true)} disabled={!servers.length}>
                    {t("批量操作")}{checkedCount > 0 && `（${checkedCount}）`}
                  </button>
                  <ActionMenu label={t("更多")}>
                    <button onClick={refreshAll}>{t("刷新列表")}</button>
                    <button onClick={() => setShowImport(true)}>{t("批量导入")}</button>
                  </ActionMenu>
                  <button className="btn btn-primary" onClick={() => addServer()}>{t("添加服务器")}</button>
                </div>
              }
              onAddToGroup={addServer}
              onEditGroup={setGroupToEdit}
              onMoveToGroup={async (id, group) => {
                await AppAPI.MoveServerToGroup(id, group);
                await Promise.all([refreshServers(), refreshGroups()]);
                toast.success(t("已移至「{0}」", group || t("未分组")));
              }}
              checked={checkedServers}
              onCheck={(ids, checked) => setCheckedServers((current) => checked
                ? [...new Set([...current, ...ids])]
                : current.filter((id) => !ids.includes(id)))}
              selectedId={selected?.id}
              onSelect={selectServer}
              onDetails={(id) => { selectServer(id); setServerDialog('details'); }}
              onEdit={editServer}
              onRename={async (id, alias) => {
                await AppAPI.RenameServer(id, alias);
                await refreshServers();
              }}
              onDelete={async (id) => {
                await AppAPI.DeleteServer(id);
                setServers((current) => current.filter((server) => server.id !== id));
                setCheckedServers((current) => current.filter((checkedId) => checkedId !== id));
                toast.success(t("服务器已删除"));
                await refreshAudit();
              }}
              onOpenWorkspace={openWorkspace}
            />
          </section>

          {view === 'containers' && currentWorkspace && (
            <DockerDashboard serverId={currentWorkspace.server.id} onBack={() => setView('workspace')}
              onConnect={() => connectContainerWorkspace(currentWorkspace)}
              operation={collector.operations[currentWorkspace.server.id]}
              onConfigure={(workspaceId, interval, days, diskIO) =>
                collector.configure(currentWorkspace.server.id, workspaceId, interval, days, diskIO)} />
          )}

          {view === 'keys' && (
            <KeyManager keys={keys} onRefresh={refreshData} onShowServers={() => setView('servers')} />
          )}

          <FileSyncPanel servers={servers} active={view === 'sync'} />


          {view === 'settings' && (
            <SettingsPanel
              commandLibrary={commandLibrary}
              onCommandLibraryChange={updateCommandLibrary}
              onConfigurationImported={() => Promise.all([refreshServers(), refreshGroups()])}
              language={languagePreference}
              onLanguageChange={changeLanguage}
              theme={theme}
              update={update}
              onThemeChange={changeTheme}
              info={info}
              schedule={schedule}
              onScheduleChange={async (cfg) => {
                await AppAPI.SetSchedule(cfg);
                setSchedule(cfg);
              }}
              onOpenDataDir={() => AppAPI.OpenDataDir()}
              onOpenKeyDir={() => AppAPI.OpenKeyDir()}
            />
          )}

          {view === 'logs' && (
            <section className="server-page logs-page" aria-labelledby="logs-title">
              <header className="server-page-head"><h1 id="logs-title">{t("日志")}</h1></header>
              <div className="logs-tabs" role="tablist" aria-label={t("日志类型")}
                onKeyDown={(event) => {
                  const tabs = Array.from(event.currentTarget.querySelectorAll<HTMLButtonElement>('[role="tab"]'));
                  const index = tabs.indexOf(document.activeElement as HTMLButtonElement);
                  let next = index;
                  if (event.key === 'ArrowRight' || event.key === 'ArrowLeft') next = 1 - index;
                  else if (event.key === 'Home') next = 0;
                  else if (event.key === 'End') next = 1;
                  else return;
                  event.preventDefault();
                  tabs[next]?.focus();
                  setLogTab(next === 0 ? 'audit' : 'execution');
                }}>
                <button type="button" id="logs-audit-tab" role="tab" aria-selected={logTab === 'audit'}
                  aria-controls="logs-audit-panel" tabIndex={logTab === 'audit' ? 0 : -1}
                  onClick={() => setLogTab('audit')}>{t("操作记录")}</button>
                <button type="button" id="logs-execution-tab" role="tab" aria-selected={logTab === 'execution'}
                  aria-controls="logs-execution-panel" tabIndex={logTab === 'execution' ? 0 : -1}
                  onClick={() => setLogTab('execution')}>{t("执行日志")}</button>
              </div>
              <div className="logs-content" id="logs-audit-panel" role="tabpanel"
                aria-labelledby="logs-audit-tab" hidden={logTab !== 'audit'}>
                {logTab === 'audit' && <AuditPanel logs={audit} onRefresh={refreshAudit} />}
              </div>
              <div className="logs-content" id="logs-execution-panel" role="tabpanel"
                aria-labelledby="logs-execution-tab" hidden={logTab !== 'execution'}>
                {logTab === 'execution' && (
                  <LogStream logs={logs} tasks={tasks} onClear={() => setLogs([])}
                    onCancelTask={async (id) => {
                      try {
                        await AppAPI.CancelTask(id);
                        await refreshTasks();
                      } catch (error) {
                        toast.error(diagnostic(error));
                      }
                    }} />
                )}
              </div>
            </section>
          )}
          <SponsorCard page={view === 'servers' || view === 'sync' || (view === 'workspace' &&
            !currentWorkspace?.started) ? view : undefined} />
        </main>
      </div>

      {showBatch && (
        <BatchDialog servers={servers} keys={keys} initialSelection={checkedServers} onClose={() => setShowBatch(false)} onRun={handleBatch} />
      )}

      {groupToEdit !== undefined && (
        <ServerGroupDialog initialName={groupToEdit} onClose={() => setGroupToEdit(undefined)} onSave={async (name) => {
          if (groupToEdit) {
            await AppAPI.RenameServerGroup(groupToEdit, name);
            await Promise.all([refreshServers(), refreshGroups()]);
            toast.success(t("分组已重命名为「{0}」", name));
            return;
          }
          await AppAPI.CreateServerGroup(name);
          setSavedGroups((current) => [...new Set([...current, name])]);
          toast.success(t("已创建分组「{0}」", name));
        }} />
      )}

      {serverDialog && (serverDialog === 'add' || selected) && (
        <ServerDialog
          key={serverDialog === 'add' ? 'add' : selected?.id}
          mode={serverDialog === 'add' ? 'add' : 'edit'}
          servers={servers}
          groups={serverGroups}
          initialGroup={newServerGroup}
          keys={keys}
          server={serverDialog === 'add' ? null : selected}
          details={serverDialog !== 'add' && selected ? (
            <ServerUsers server={selected} keys={keys} onRefresh={refreshData} />
          ) : undefined}
          openDetails={serverDialog === 'details'}
          vaultOk={info?.vaultOk ?? false}
          onClose={() => setServerDialog(undefined)}
          onSaved={async (id, action, password) => {
            const updated = await refreshAll();
            const profile = updated?.find((item) => item.id === id);
            if (profile) selectServer(id);
            if (action === 'save-connect' && !profile) {
              throw new Error(t("已保存，但无法加载服务器以建立连接。"));
            }
            if (action !== 'save') setServerDialog(undefined);
            if (action === 'save-connect') openWorkspace(id, undefined, password);
            return profile;
          }}
        />
      )}


      {showImport && (
        <ImportDialog
          vaultOk={info?.vaultOk ?? false}
          onClose={() => setShowImport(false)}
          onImported={async () => {
            setShowImport(false);
            await refreshAll();
          }}
        />
      )}
    </div>
  );
}

export default function App() {
  useDraggableDialogs();
  return (
    <ToastProvider>
      <ConfirmationProvider>
        <ContextMenuProvider>
          <Inner />
        </ContextMenuProvider>
      </ConfirmationProvider>
    </ToastProvider>
  );
}
