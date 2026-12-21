import { useAnchoredPopup } from '../../components/useAnchoredPopup';
import { allowDatabaseClose } from './DatabaseActivity';
import { createPortal } from 'react-dom';
import { useImperativeHandle, useEffect, useRef, useState } from 'react';
import { DeleteSavedDatabaseProfile, DisconnectSavedDatabaseProfile, ListSavedDatabaseProfiles } from '../../../wailsjs/go/main/App';
import type { service } from '../../../wailsjs/go/models';
import Dropdown from '../../components/Dropdown';
import { useConfirmation } from '../../components/ConfirmationDialog';
import { useContextMenu } from '../../components/ContextMenu';
import { TreeCaretIcon } from '../../components/FileIcons';
import ServerGroupDialog from '../../components/ServerGroupDialog';
import { diagnostic, t } from '../../i18n';
import type { ServerWithKeys } from '../../types';
import DatabaseEngineIcon from './DatabaseEngineIcon';
import DatabaseProfileForm, { newDatabaseProfile } from './DatabaseProfileForm';
import { databaseEngines } from './types';
import type { DatabaseConnectionServer } from './types';
import { groupKey, navigateDirectory, readGrouping, readGroups, sortNames, useRecentProfiles } from './DatabaseDirectoryState';
import type { GroupSettings } from './DatabaseDirectoryState';
import { databaseEnvironment } from './DatabaseEnvironment';
import './DatabaseDirectory.css';

export default function DatabaseDirectory({ startSlot, revealSelection, servers, active, revision, selectedId, connectedIds, connectionStates,
  onSelect, onDiscover, onSave, onConnectionChanged, connectionServers, onShowServers, onCatalogSlot }: {
  startSlot?: HTMLDivElement | null;
  revealSelection?: React.Ref<() => void>;
  servers: ServerWithKeys[];
  active: boolean;
  revision: number;
  selectedId?: string;
  connectedIds: Set<string>;
  connectionStates?: Record<string, 'connecting' | 'failed'>;
  onSelect(profile: service.DatabaseProfile): void;
  onDiscover(serverId: string): void;
  onSave(profile: service.DatabaseProfile, password: string, open: boolean, previousServerId?: string): void;
  onConnectionChanged(profileId: string, deleted: boolean): void;
  connectionServers: DatabaseConnectionServer[];
  onShowServers(): void;
  onCatalogSlot(node: HTMLDivElement | null): void;
}) {
  const openMenu = useContextMenu();
  const confirm = useConfirmation();
  const [profiles, setProfiles] = useState<service.DatabaseProfile[]>([]);
  const [grouping, setGrouping] = useState(readGrouping);
  const [closedConnection, setClosedConnection] = useState<string>();
  const { recent, forget } = useRecentProfiles(connectedIds, selectedId);
  const [recentOnly, setRecentOnly] = useState(false);
  const [dropTarget, setDropTarget] = useState<string>();
  const dragging = useRef('');
  const [discoverySource, setDiscoverySource] = useState<'directory' | 'start'>();
  const discover = !!discoverySource && (discoverySource === 'directory' || !!startSlot);
  const discoveryButton = useRef<HTMLButtonElement>(null);
  const discoveryStart = useRef<HTMLButtonElement>(null);
  const discoveryAnchor = discoverySource === 'start' ? discoveryStart : discoveryButton;
  const discoveryList = useRef<HTMLDivElement>(null);
  useAnchoredPopup(active && discover, discoveryAnchor, discoveryList, { minWidth: 205 });
  useEffect(() => {
    if (!active) setDiscoverySource(undefined);
    if (!active || !discover) return;
    function outside(event: Event) {
      if (event.target instanceof Node && !discoveryList.current?.contains(event.target) &&
          !discoveryAnchor.current?.contains(event.target)) setDiscoverySource(undefined);
    }
    function escape(event: KeyboardEvent) {
      if (event.key === 'Escape') {
        setDiscoverySource(undefined);
        discoveryAnchor.current?.focus({ preventScroll: true });
      }
    }
    document.addEventListener('pointerdown', outside);
    document.addEventListener('focusin', outside);
    document.addEventListener('keydown', escape);
    return () => {
      document.removeEventListener('pointerdown', outside);
      document.removeEventListener('focusin', outside);
      document.removeEventListener('keydown', escape);
    };
  }, [active, discover, discoveryAnchor]);
  const tree = useRef<HTMLDivElement>(null);
  const [groups, setGroups] = useState(readGroups);
  const [query, setQuery] = useState('');
  const [collapsed, setCollapsed] = useState<Set<string>>(() => new Set());
  const [collapsedMatches, setCollapsedMatches] = useState<Set<string>>(() => new Set());
  const [editGroup, setEditGroup] = useState<string>();
  const [draft, setDraft] = useState<service.DatabaseProfile>();
  const [pendingProfileId, setPendingProfileId] = useState('');
  const [reload, setReload] = useState(0);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');
  const [settingsError, setSettingsError] = useState('');

  useEffect(() => {
    if (!active) return;
    let alive = true;
    setLoading(true);
    setError('');
    void ListSavedDatabaseProfiles().then((list) => {
      if (alive) setProfiles(list ?? []);
    }, (failure) => { if (alive) setError(diagnostic(failure)); })
      .finally(() => { if (alive) setLoading(false); });
    return () => { alive = false; };
  }, [active, revision, reload, servers]);

  function changeGrouping(next: typeof grouping) {
    setGrouping(next);
    setSettingsError('');
    try { localStorage.setItem('termferry.database-grouping', next); }
    catch { setSettingsError(t('数据库目录设置无法保存到本机。')); }
  }

  function saveGroups(next: GroupSettings) {
    localStorage.setItem(groupKey, JSON.stringify(next));
    setGroups(next);
    setSettingsError('');
  }

  function moveProfile(profileId: string, group: string) {
    try {
      const assignments = { ...groups.assignments };
      if (group) assignments[profileId] = group;
      else delete assignments[profileId];
      saveGroups({ ...groups, assignments });
      const expand = (current: Set<string>) => {
        const next = new Set(current);
        next.delete('custom/' + group);
        return next;
      };
      setCollapsed(expand);
      setCollapsedMatches(expand);
    }
    catch { setSettingsError(t('数据库目录设置无法保存到本机。')); }
  }

  async function changeConnection(profile: service.DatabaseProfile, remove: boolean) {
    if (remove && !await confirm({
      title: t('删除数据库连接'), message: t('删除已保存的连接「{0}」？', profile.name),
      danger: true, actionLabel: t('删除'),
    })) return;
    if (!await allowDatabaseClose(confirm, { profileId: profile.id })) return;
    setPendingProfileId(profile.id);
    try {
      if (remove) {
        await DeleteSavedDatabaseProfile(profile.serverId, profile.id);
        forget(profile.id);
        if (groups.assignments[profile.id]) moveProfile(profile.id, '');
        setProfiles((current) => current.filter(({ id }) => id !== profile.id));
      } else {
        await DisconnectSavedDatabaseProfile(profile.serverId, profile.id);
      }
      onConnectionChanged(profile.id, remove);
    } finally {
      setPendingProfileId('');
    }
  }

  async function saveGroup(name: string) {
    if (groups.names.includes(name)) throw new Error(t('数据库分组已存在。'));
    const assignments = Object.fromEntries(Object.entries(groups.assignments)
      .map(([id, group]) => [id, group === editGroup ? name : group]));
    saveGroups({ names: [...groups.names.filter((group) => group !== editGroup), name], assignments });
  }

  async function deleteGroup(name: string) {
    if (!await confirm({ title: t('删除分组'), message: t('删除分组「{0}」？组内连接将移至未分组。', name),
      danger: true, actionLabel: t('删除') })) return;
    saveGroups({ names: groups.names.filter(item => item !== name),
      assignments: Object.fromEntries(Object.entries(groups.assignments).filter(([, group]) => group !== name)) });
  }

  const serversById = new Map(servers.map((server) => [server.id, server]));
  const terms = query.toLowerCase().trim().split(/\s+/).filter(Boolean);
  const searching = terms.length > 0 || recentOnly;
  const activeCollapsed = searching ? collapsedMatches : collapsed;
  const groupBy = (profile: service.DatabaseProfile) => {
    if (grouping === 'server') return profile.serverId;
    if (grouping === 'engine') return profile.engine;
    const group = groups.assignments[profile.id];
    return groups.names.includes(group) ? group : '';
  };
  const entries = new Map<string, service.DatabaseProfile[]>(
    (grouping === 'server' ? servers.map(({ id }) => id) : grouping === 'custom' ? [...groups.names, ''] : []).map((key) => [key, []]),
  );
  for (const profile of profiles) {
    if (profile.serverId && !serversById.has(profile.serverId)) continue;
    const key = groupBy(profile);
    const items = entries.get(key) ?? [];
    items.push(profile);
    entries.set(key, items);
  }
  const label = (key: string) => grouping === 'engine' ? databaseEngines[key] ?? key : grouping === 'server' ? key ? serversById.get(key)?.alias ?? key : t('直连与本机数据库') : key || t('未分组');
  const ordered = Array.from(entries).sort(([a], [b]) => !a || !b ? Number(!a) - Number(!b) : sortNames(label(a), label(b)));
  const matches = new Set<string>();
  if (recentOnly) {
    const rank = (id: string) => recent.includes(id) ? recent.indexOf(id) : Infinity;
    for (const [, items] of ordered) items.sort((a, b) => rank(a.id) - rank(b.id));
    ordered.sort((a, b) => rank(a[1][0]?.id) - rank(b[1][0]?.id));
  }
  if (searching) {
    for (const [key, items] of ordered) {
      for (const profile of items) {
        if (recentOnly && !recent.includes(profile.id)) continue;
        const server = serversById.get(profile.serverId);
        const searchable = [profile.name, databaseEngines[profile.engine], profile.engine, profile.host, profile.database,
          profile.containerName, server?.alias, server?.host, label(key), groups.assignments[profile.id], profile.port,
          profile.username, profile.localPath, profile.socketPath, profile.transport, profile.environment,
          databaseEnvironment(profile.environment)?.label, profile.readOnly && t('只读连接') || ''].join(' ').toLowerCase();
        if (terms.every((term) => searchable.includes(term))) matches.add(profile.id);
      }
    }
  }
  const selected = profiles.find(({ id }) => id === selectedId);
  useImperativeHandle(revealSelection, () => () => {
    if (!selected) return;
    setClosedConnection(undefined);
    setDiscoverySource(undefined);
    const filteredOut = searching && !matches.has(selected.id);
    if (filteredOut) {
      setQuery('');
      setRecentOnly(false);
    }
    const expand = searching && !filteredOut ? setCollapsedMatches : setCollapsed;
    const key = grouping + '/' + groupBy(selected);
    expand(previous => {
      if (!previous.has(key)) return previous;
      const next = new Set(previous);
      next.delete(key);
      return next;
    });
  });
  function newConnection() {
    setDraft(newDatabaseProfile(undefined, true));
  }

  const targetServers = [...servers].sort((a, b) => sortNames(a.alias, b.alias));

  return <aside id="database-connection-directory" className="db-directory" hidden={!active} aria-label={t('数据库连接目录')}>
    {active && startSlot && createPortal(<>
      <h2>{t('连接数据库')}</h2>
      {!!profiles.length && <p>{t('双击目录中的连接即可打开。')}</p>}
      <div className="db-start-actions">
        <button className="btn btn-primary" type="button" onClick={newConnection}>{t('新建连接')}</button>
        <button className="btn btn-ghost" type="button" ref={discoveryStart} aria-expanded={discoverySource === 'start'}
          onClick={() => setDiscoverySource(source => source === 'start' ? undefined : 'start')}>{t('从服务器发现')}</button>
      </div>
    </>, startSlot)}
    <header className="db-directory-head">
      <h1>{t('数据库连接')}</h1>
      <div className="db-directory-actions">
        <button className="btn btn-ghost db-directory-icon" type="button" aria-label={t('新建连接')} title={t('新建连接')}
          onClick={newConnection}>
          <DirectoryIcon path="M8 3v10M3 8h10" />
        </button>
        <button type="button" className="btn btn-ghost db-directory-icon" ref={discoveryButton}
          aria-label={t('发现数据库')} title={t('发现数据库')} aria-expanded={discoverySource === 'directory'}
          onClick={() => setDiscoverySource(source => source === 'directory' ? undefined : 'directory')}>
          <DirectoryIcon path="M4 1.5H1.5V4m10.5-2.5h2.5V4M1.5 12v2.5H4m10.5-2.5v2.5H12M4.5 5.25a3.5 1.5 0 1 0 7 0 3.5 1.5 0 1 0-7 0Zm0 0v5.5a3.5 1.5 0 0 0 7 0v-5.5M4.5 8a3.5 1.5 0 0 0 7 0" />
        </button>
        <button className="btn btn-ghost db-directory-icon" type="button" onClick={() => setReload((value) => value + 1)}
          disabled={loading} title={t('刷新连接')} aria-label={t('刷新连接')}>
          <DirectoryIcon path="M13 6A5.3 5.3 0 1 0 13 10m0-7v3h-3" />
        </button>
      </div>
    </header>
    {discover && <div className="db-discovery-list anchored-popup" role="group" aria-label={t('选择服务器')} ref={discoveryList}>
      {targetServers.map(({ id, alias }) => <button key={id} type="button" title={alias}
        onClick={() => { setDiscoverySource(undefined); onDiscover(id); }}>{alias}</button>)}
      {!targetServers.length && <button type="button" onClick={onShowServers}>{t('打开服务器列表')}</button>}
    </div>}
    <div className="db-directory-controls">
      <div className="db-directory-mode" role="group" aria-label={t('数据库分组方式')}>
        <button type="button" aria-pressed={grouping === 'server'} onClick={() => changeGrouping('server')}>{t('按服务器')}</button>
        <button type="button" aria-pressed={grouping === 'engine'} onClick={() => changeGrouping('engine')}>{t('按类型')}</button>
        <button type="button" aria-pressed={grouping === 'custom'} onClick={() => changeGrouping('custom')} aria-label={t('自定义分组')}>{t('自定义')}</button>
      </div>
      {grouping === 'custom' && <button className="btn btn-ghost db-directory-icon" type="button"
        aria-label={t('新建分组')} title={t('新建分组')} onClick={() => setEditGroup('')}>
        <DirectoryIcon path="M2 13V4h5l1.5 2H14v7H2Zm6-5v3M6.5 9.5h3" />
      </button>}
    </div>
    <div className="db-directory-search">
      <input type="search" className="input" value={query} aria-label={t('搜索数据库连接')} placeholder={t('搜索数据库连接')}
        onKeyDown={event => {
          if (event.nativeEvent.isComposing) return;
          if (event.key === 'Escape') {
            event.preventDefault();
            setQuery('');
            setRecentOnly(false);
            setCollapsedMatches(new Set());
          }
          if (event.key === 'Enter' && query.trim() && matches.size === 1) {
            const match = profiles.find(profile => matches.has(profile.id));
            if (match && match.id !== pendingProfileId) onSelect(match);
          }
          if (event.key === 'ArrowDown') {
            event.preventDefault();
            tree.current?.querySelector<HTMLElement>('details:not([hidden]) > summary')?.focus();
          }
        }}
        onChange={(event) => {
          setQuery(event.target.value);
          setCollapsedMatches(new Set());
        }} />
      <button className="btn btn-ghost db-directory-icon" type="button" aria-pressed={recentOnly}
        onClick={() => { setRecentOnly(!recentOnly); setCollapsedMatches(new Set()); }}
        title={t('最近使用')} aria-label={t('最近使用')}>
        <DirectoryIcon path="M2 8a6 6 0 1 0 2-4.47L2 5.5M2 2v3.5h3.5M8 4.5V8l2.5 1.5" />
      </button>
    </div>
    {loading && !profiles.length && <p className="db-directory-message" role="status">{t('加载中…')}</p>}
    {error && <p className="alert alert-error db-directory-message" role="alert">{error}</p>}
    {settingsError && <p className="alert alert-error db-directory-message" role="alert">{settingsError}</p>}
    <div className="db-directory-body">
      <div className="db-directory-tree" ref={tree} onKeyDown={navigateDirectory}>
        {ordered.map(([key, items]) => {
          const groupKey = grouping + '/' + key;
          const count = searching ? items.filter(({ id }) => matches.has(id)).length : items.length;
          const isOpen = !activeCollapsed.has(groupKey);
          return <details key={groupKey} open={isOpen} hidden={searching && !count}
            data-drop-target={dropTarget === groupKey}
            onDragOver={event => {
              if (!dragging.current || grouping !== 'custom') return;
              event.preventDefault();
              event.dataTransfer.dropEffect = 'move';
              setDropTarget(groupKey);
            }}
            onDragLeave={event => {
              if (!(event.relatedTarget instanceof Node && event.currentTarget.contains(event.relatedTarget))) setDropTarget(undefined);
            }}
            onDrop={event => {
              if (!dragging.current || grouping !== 'custom') return;
              event.preventDefault();
              moveProfile(dragging.current, key);
              dragging.current = '';
              setDropTarget(undefined);
            }}>
            <summary data-directory-node title={label(key)}
              onContextMenu={event => {
                if (grouping !== 'custom') return;
                event.currentTarget.focus();
                openMenu(event, t('自定义分组'), [[{ label: t('新建分组'), run: () => setEditGroup('') },
                  ...(key ? [{ label: t('编辑分组'), run: () => setEditGroup(key) },
                    { label: t('删除分组'), danger: true, run: () => deleteGroup(key) }] : [])]]);
              }} onClick={(event) => {
              event.preventDefault();
              const next = new Set(activeCollapsed);
              if (isOpen) next.add(groupKey);
              else next.delete(groupKey);
              if (searching) setCollapsedMatches(next);
              else setCollapsed(next);
            }}>
              <span className="tree-caret" aria-hidden="true">
                <TreeCaretIcon open={false} className="db-directory-caret-closed" />
                <TreeCaretIcon open className="db-directory-caret-open" />
              </span>
              <span className="db-directory-folder" aria-hidden="true" />
              <span className="db-directory-name">{label(key)}</span>
              <span className="db-directory-count">{count}</span>
            </summary>
            {items.map((profile) => {
              const isConnected = connectedIds.has(profile.id);
              const environment = databaseEnvironment(profile.environment);
              const state = isConnected ? 'connected' : connectionStates?.[profile.id] ?? 'disconnected';
              const status = { connected: t('数据库已连接'), disconnected: t('未连接'), connecting: t('正在连接…'), failed: t('连接失败') }[state];
              const description = [profile.name, databaseEngines[profile.engine] ?? profile.engine];
              if (grouping !== 'server') description.push(serversById.get(profile.serverId)?.alias ?? t('直连与本机数据库'));
              if (environment) description.push(environment.label);
              if (profile.readOnly) description.push(t('只读连接'));
              description.push(status);
              const title = description.join(' · ');
              const expanded = isConnected && profile.id === selectedId && closedConnection !== profile.id;
              return <div className="db-directory-branch" key={profile.id} hidden={searching && !matches.has(profile.id)}>
                {isConnected && <button type="button" className="db-connection-caret" aria-expanded={expanded}
                  aria-label={t(expanded ? '收起连接 {0}' : '展开连接 {0}', profile.name)} onClick={() => {
                    if (expanded) setClosedConnection(profile.id);
                    else { setClosedConnection(undefined); onSelect(profile); }
                  }}><TreeCaretIcon open={expanded} /></button>}
                <button type="button" className="db-directory-entry db-saved-connection" data-connected={isConnected}
                  data-directory-node data-state={state} draggable={grouping === 'custom'}
                  onDragStart={event => {
                    dragging.current = profile.id;
                    event.dataTransfer.effectAllowed = 'move';
                    event.dataTransfer.setData('application/x-termferry-profile', profile.id);
                  }}
                  onDragEnd={() => { dragging.current = ''; setDropTarget(undefined); }}
                  onKeyDown={event => {
                    if (event.key === 'F2') { event.preventDefault(); setDraft(profile); }
                  }}
                  aria-pressed={profile.id === selectedId} aria-haspopup="menu" disabled={pendingProfileId === profile.id}
                  onContextMenu={(event) => {
                    if (pendingProfileId === profile.id) return;
                    event.currentTarget.focus({ preventScroll: true });
                    openMenu(event, t('数据库连接操作'), [[
                      isConnected ? { label: t('断开数据库'), run: () => changeConnection(profile, false) }
                        : { label: t('连接'), run: () => onSelect(profile) },
                      { label: t('编辑'), shortcut: { key: 'F2' }, run: () => setDraft(profile) },
                      { label: t('复制连接'), run: () => setDraft({ ...profile, id: '', name: t('{0} 副本', profile.name), hasPassword: false }) },
                      ...(recentOnly ? [{ label: t('从最近使用中移除'), run: () => forget(profile.id) }] : []),
                    ], [{ label: t('删除'), danger: true, run: () => changeConnection(profile, true) }]]);
                  }}
                  onClick={event => {
                    if (event.detail === 0 || isConnected) {
                      setClosedConnection(undefined);
                      onSelect(profile);
                    }
                  }}
                  onDoubleClick={() => { if (!isConnected) onSelect(profile); }} title={title} aria-label={title}>
                  <DatabaseEngineIcon engine={profile.engine} />
                  <span className="db-directory-entry-title">{profile.name}</span>
                  <span className="db-directory-badges" aria-hidden="true">
                    {profile.readOnly && <DirectoryIcon path="M4 7h8v6H4zM5.5 7V5a2.5 2.5 0 0 1 5 0v2" />}
                    {environment && <span className="db-environment" style={{ color: environment.color }}>{environment.label}</span>}
                    <span className="db-directory-connected" title={status} />
                  </span>
                </button>
                {profile.id === selectedId && <div ref={onCatalogSlot} data-profile-id={profile.id} hidden={closedConnection === profile.id} />}
              </div>;
            })}
            {grouping === 'custom' && key && <button type="button" className="btn btn-sm btn-ghost db-directory-rename"
              onClick={() => setEditGroup(key)}>{t('编辑分组')}</button>}
          </details>;
        })}
        {!loading && !error && (searching ? !matches.size : !profiles.length) &&
          <div className="db-directory-message" role="status">
            {t(recentOnly && !terms.length ? '暂无最近使用的连接。' : searching ? '没有匹配的数据库连接。' : '还没有保存的数据库连接。')}
            {searching && <button type="button" className="db-clear-search" onClick={() => {
              setQuery('');
              setRecentOnly(false);
              setCollapsedMatches(new Set());
            }}>{t('清除筛选')}</button>}
          </div>}
      </div>
      {grouping === 'custom' && selected && (!searching || matches.has(selected.id)) && <label className="db-directory-move">
        <span>{t('连接分组')}</span>
        <Dropdown aria-label={t('连接分组')} value={groupBy(selected)} onValueChange={(group) => moveProfile(selected.id, group)}>
          <option value="">{t('未分组')}</option>
          {[...groups.names].sort(sortNames).map((name) => <option key={name} value={name}>{name}</option>)}
        </Dropdown>
      </label>}
    </div>
    {active && editGroup !== undefined && <ServerGroupDialog initialName={editGroup} onClose={() => setEditGroup(undefined)} onSave={saveGroup} />}
    {active && draft && <DatabaseProfileForm initial={draft}
      servers={connectionServers}
      onShowServers={() => { setDraft(undefined); onShowServers(); }}
      onCancel={() => setDraft(undefined)} onSaved={(profile, password, open) => {
        setDraft(undefined);
        onSave(profile, password, open, draft.id ? draft.serverId : undefined);
      }} />}
  </aside>;
}

function DirectoryIcon({ path }: { path: string }) {
  return <svg viewBox="0 0 16 16" width="16" height="16" fill="none" stroke="currentColor"
    strokeWidth="1.4" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><path d={path} /></svg>;
}
