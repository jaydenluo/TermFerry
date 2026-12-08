import { diagnostic, t, t as translate } from '../i18n';
import React, { Suspense, lazy, useCallback, useEffect, useRef, useState } from 'react';
import { Workspace } from '../api';
import { ConnectionChallenge, useConnectionChallenge } from '../components/ConnectionChallenge';
import type { ServerWithKeys, WorkspaceInfo } from '../types';
import FileTree from './FileTree';
import WorkspaceMonitor from './WorkspaceMonitor';
import CommandLibraryPanel from './CommandLibraryPanel';
import CodexInstallDialog from './CodexInstallDialog';
import { addShortcut, commandRunsOnSend, defaultGroup, recordCommand } from './commandLibrary';
import type { CommandLibrary } from './commandLibrary';
import type { Theme } from '../theme';
import type { TerminalInjection, TerminalStatus } from './TerminalPanel';

// 编辑器与终端体积较大（CodeMirror 6 + xterm.js），
// 用动态 import 拆成独立分片，只有真正打开工作台时才加载。
const RemoteEditor = lazy(() => import('./RemoteEditor'));
const TerminalPanel = lazy(() => import('./TerminalPanel'));

const minFilePaneWidth = 156;
const maxFilePaneWidth = 480;

/** 懒加载占位。 */
function Loading() {
  return <div className="workspace-loading">{t("加载中…")}</div>;
}

interface Props {
  commandLibrary: CommandLibrary;
  commandLibraryOpen: boolean;
  onCommandLibraryVisibilityChange(open: boolean): void;
  onCommandLibraryChange(update: (current: CommandLibrary) => CommandLibrary): void;
  active: boolean;
  layout: WorkspaceLayout;
  onLayoutChange(layout: WorkspaceLayout): void;
  theme: Theme;
  server: ServerWithKeys;
  login?: { username: string; keyId: string };
  onConnected(serverId: string): void;
  onNotify(kind: 'success' | 'error', msg: string): void;
}

type Tab =
  | { kind: 'file'; id: string; path: string; name: string; content: string; dirty: boolean }
  | { kind: 'terminal'; id: string; number: number };

const terminalStatusLabels: Record<TerminalStatus, string> = {
  connecting: '连接中',
  ready: '已连接',
  closed: '已断开',
  error: '连接失败',
};

const layouts = [
  { id: 'tabs', label: '标签布局' },
  { id: 'stacked', label: '编辑器在上，终端在下' },
  { id: 'side-by-side', label: '编辑器在左，终端在右' },
] as const;

export type WorkspaceLayout = (typeof layouts)[number]['id'];

const workspaceLayoutKey = 'termferry.workspace-layout';

export function readWorkspaceLayout(): WorkspaceLayout {
  try {
    const saved = localStorage.getItem(workspaceLayoutKey);
    return layouts.find(({ id }) => id === saved)?.id ?? 'tabs';
  } catch {
    return 'tabs';
  }
}

export function saveWorkspaceLayout(layout: WorkspaceLayout) {
  localStorage.setItem(workspaceLayoutKey, layout);
}

// 当前标签关闭后，回到同一面板中最后打开的标签。
function selectedTabOfKind(tabs: Tab[], kind: Tab['kind'], id: string) {
  const candidates = tabs.filter((tab) => tab.kind === kind);
  return candidates.find((tab) => tab.id === id) ?? candidates[candidates.length - 1];
}

/**
 * 远程工作台：左侧文件树，右侧标签区（文件编辑器 / 终端）。
 *
 * 双击服务器列表即可打开。连接失败时给出明确提示，
 * 并允许改用密码连接（服务器可能还没开通密钥登录）。
 */
export default function RemoteWorkspace({
  active: workspaceActive, server, login, theme, layout, onLayoutChange, onConnected, onNotify,
  commandLibrary, onCommandLibraryChange, commandLibraryOpen, onCommandLibraryVisibilityChange,
}: Props) {
  const [filePaneWidth, setFilePaneWidth] = useState(268);
  const [filePaneCollapsed, setFilePaneCollapsed] = useState(false);
  const workspace = useRef<HTMLDivElement>(null);
  const [codexInstallOpen, setCodexInstallOpen] = useState(false);
  const filePane = useRef<HTMLElement>(null);
  const filePaneId = React.useId();
  const dividerDrag = useRef<{ pointerId: number; x: number; width: number }>();
  const resizeFilePane = (width: number) => {
    const available = workspace.current?.clientWidth ?? maxFilePaneWidth;
    const max = Math.max(minFilePaneWidth, Math.min(maxFilePaneWidth, Math.floor(available * 0.43)));
    setFilePaneWidth(Math.max(minFilePaneWidth, Math.min(Math.round(width), max)));
  };

  const [quickCommand, setQuickCommand] = useState<string>();
  const quickInput = useRef<HTMLTextAreaElement>(null);
  const [terminalStatuses, setTerminalStatuses] = useState<Record<string, { status: TerminalStatus; message: string }>>({});
  const reportTerminalStatus = useCallback((id: string, status: TerminalStatus, message: string) => {
    setTerminalStatuses((current) => current[id]?.status === status && current[id].message === message
      ? current
      : { ...current, [id]: { status, message } });
  }, []);
  const monitorPreferenceKey = `termferry.workspace-monitor-open.${server.id}`;
  const [monitorOpen, setMonitorOpen] = useState(() => {
    try {
      return localStorage.getItem(monitorPreferenceKey) !== 'false';
    } catch {
      return true;
    }
  });
  const changeMonitorVisibility = (open: boolean) => {
    setMonitorOpen(open);
    try {
      localStorage.setItem(monitorPreferenceKey, String(open));
    } catch {
      onNotify('error', t("无法记住服务器监控的显示状态"));
    }
  };
  const [info, setInfo] = useState<WorkspaceInfo | null>(null);
  const [connecting, setConnecting] = useState(true);
  const [error, setError] = useState('');
  const auth = useConnectionChallenge();
  const authMode = server.connection?.authMode;
  const [password, setPassword] = useState('');
  const [connectionAttempt, setConnectionAttempt] = useState({ password: '' });
  const [tabs, setTabs] = useState<Tab[]>([]);
  const [activeId, setActiveId] = useState('');
  const [activeFileId, setActiveFileId] = useState('');
  const [activeTerminalId, setActiveTerminalId] = useState('');
  const openingFiles = useRef(new Set<string>());
  // 命令绑定到目标终端，切换标签时不会发给其他终端。
  const [terminalCommand, setTerminalCommand] = useState<(TerminalInjection & { id: string })>();

  // 关闭标签时回收它自己的连接，包括关闭后才完成的连接。
  useEffect(() => {
    let alive = true;
    let workspaceId: string | undefined;
    let flow: string | undefined;
    void (async () => {
      // 等 React Strict Mode 完成首次 effect 清理后再拨号。
      await Promise.resolve();
      if (!alive) return;
      try {
        flow = auth.begin();
        const wi = login
          ? await Workspace.OpenForUser(server.id, '', login.username, login.keyId, flow)
          : await Workspace.OpenAuthenticated(server.id, connectionAttempt.password, flow);
        workspaceId = wi.workspaceId;
        if (!alive) {
          await Workspace.Close(workspaceId);
          return;
        }
        setInfo(wi);
        setConnecting(false);
        onConnected(server.id);
      } catch (err) {
        if (!alive) return;
        setError(diagnostic(err));
        setConnecting(false);
      } finally {
        if (flow) auth.stop(flow);
      }
    })();
    return () => {
      alive = false;
      if (flow) auth.stop(flow);
      if (workspaceId) void Workspace.Close(workspaceId);
    };
  }, [server.id, login, connectionAttempt, onConnected]);

  const connectWithPassword = () => {
    setConnecting(true);
    setError('');
    setConnectionAttempt({ password });
  };

  const selectTab = useCallback((tab: Tab) => {
    setActiveId(tab.id);
    if (tab.kind === 'file') setActiveFileId(tab.id);
    else setActiveTerminalId(tab.id);
  }, []);

  const openFile = useCallback(
    async (path: string, name: string) => {
      if (!info) return;
      const exist = tabs.find((t) => t.kind === 'file' && t.path === path);
      if (exist) {
        selectTab(exist);
        return;
      }
      if (openingFiles.current.has(path)) return;
      openingFiles.current.add(path);
      try {
        const content = await Workspace.ReadFile(info.workspaceId, path);
        const tab: Tab = { kind: 'file', id: `f-${path}`, path, name, content, dirty: false };
        setTabs((cur) => cur.some((existing) => existing.id === tab.id) ? cur : [...cur, tab]);
        selectTab(tab);
      } catch (err) {
        onNotify('error', diagnostic(err));
      } finally {
        openingFiles.current.delete(path);
      }
    },
    [tabs, info, onNotify, selectTab],
  );

  const saveFile = async (tab: Tab) => {
    if (!info || tab.kind !== 'file') return;
    try {
      await Workspace.WriteFile(info.workspaceId, tab.path, tab.content);
      setTabs((cur) => cur.map((t) => (t.id === tab.id ? { ...t, dirty: false } : t)));
      onNotify('success', t("已保存 {0}（原文件已备份为 .bak）", tab.name));
    } catch (err) {
      onNotify('error', diagnostic(err));
    }
  };

  const closeTab = (id: string) => {
    setTerminalCommand((current) => current?.id === id ? undefined : current);
    setTerminalStatuses((current) => {
      if (!(id in current)) return current;
      const next = { ...current };
      delete next[id];
      return next;
    });
    setTabs((cur) => cur.filter((tab) => tab.id !== id));
    if (id === activeFileId) setActiveFileId('');
    if (id === activeTerminalId) setActiveTerminalId('');
    if (id === active?.id) {
      const fallback = active.kind === 'file' ? activeTerminal : activeFile;
      const remaining = tabs.filter((tab) => tab.id !== id);
      const next = split
        ? selectedTabOfKind(remaining, active.kind, '') ?? fallback
        : remaining[remaining.length - 1];
      setActiveId(next?.id ?? '');
    }
  };

  const updateFileContent = (id: string, content: string) => {
    setTabs((cur) =>
      cur.map((t) => (t.id === id && t.kind === 'file' ? { ...t, content, dirty: true } : t)),
    );
  };

  const addTerminal = () => {
    const id = `t-${Date.now()}-${Math.random().toString(36).slice(2, 7)}`;
    setTabs((cur) => [
      ...cur,
      { kind: 'terminal', id, number: cur.filter((tab) => tab.kind === 'terminal').length + 1 },
    ]);
    setActiveId(id);
    setActiveTerminalId(id);
    return id;
  };

  // 连接成功后自动开一个终端标签（每次连接只开一次）
  const autoTerminalOpened = useRef(false);
  useEffect(() => {
    if (!info || autoTerminalOpened.current) return;
    autoTerminalOpened.current = true;
    addTerminal();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [info]);

  const openTerminalDirectory = (directory: string, create: boolean) => {
    if (/[\u0000-\u001f\u007f-\u009f]/.test(directory)) {
      onNotify('error', t("此目录名含有终端控制字符"));
      return;
    }
    if (terminalCommand) return;
    const id = create ? addTerminal() : activeTerminal?.id;
    if (!id) return;
    setActiveTerminalId(id);
    setActiveId(id);
    const quoted = "'" + directory.replace(/'/g, "'\\''") + "'";
    setTerminalCommand({ id, kind: 'directory', text: '\x15cd -- ' + quoted });
  };

  const updateOpenPaths = (previous: string, renamed?: string) => {
    const affected = (path: string) => path === previous || path.startsWith(previous + '/');
    if (!renamed) {
      setTabs((cur) => cur.filter((tab) => tab.kind !== 'file' || !affected(tab.path)));
      return;
    }
    const renamePath = (path: string) => renamed + path.slice(previous.length);
    const renameId = (id: string) => id.startsWith('f-') && affected(id.slice(2)) ? 'f-' + renamePath(id.slice(2)) : id;
    setTabs((cur) => cur.map((tab) => {
      if (tab.kind !== 'file' || !affected(tab.path)) return tab;
      const path = renamePath(tab.path);
      return { ...tab, id: 'f-' + path, path, name: path.slice(path.lastIndexOf('/') + 1) };
    }));
    setActiveId(renameId);
    setActiveFileId(renameId);
  };

  const active = tabs.find((tab) => tab.id === activeId) ?? tabs[tabs.length - 1];
  const split = layout !== 'tabs';
  const activeFile = active?.kind === 'file' ? active
    : selectedTabOfKind(tabs, 'file', activeFileId);
  const activeTerminal = active?.kind === 'terminal' ? active
    : selectedTabOfKind(tabs, 'terminal', activeTerminalId);
  const fileVisible = activeFile != null && (split || active?.kind === 'file');
  const visibleTerminalId = split || active?.kind === 'terminal' ? activeTerminal?.id : undefined;
  const commandTargetReady = !!activeTerminal && terminalStatuses[activeTerminal.id]?.status === 'ready';
  const canSendCommand = commandTargetReady && !terminalCommand;
  const sendCommand = (command: string) => {
    if (!activeTerminal || !canSendCommand) return;
    if (!visibleTerminalId) selectTab(activeTerminal);
    setTerminalCommand({ id: activeTerminal.id, kind: 'command', text: command });
  };
  const dirtyCount = tabs.filter((tab) => tab.kind === 'file' && tab.dirty).length;
  const bodyLayout = fileVisible && visibleTerminalId ? layout : 'tabs';

  // --- 连接中 / 连接失败 ---
  if (connecting) {
    return (
      <div className="workspace-empty">
        {auth.challenge
          ? <ConnectionChallenge key={auth.challenge.id} challenge={auth.challenge} answer={auth.answer} />
          : (
            <div className="workspace-connecting" role="status">
              <span className="workspace-connecting-icon" aria-hidden="true" />
              <span className="workspace-connecting-text" title={server.alias}>{t("正在连接")}{' '}{server.alias}…</span>
            </div>
          )}
      </div>
    );
  }

  if (!info) {
    return (
      <div className="workspace-empty">
        <div className="alert alert-error">{error || t("连接失败")}</div>
        <div className="workspace-retry">
          {!login && (!authMode || authMode === 'password') && <input
            className="input"
            type="password"
            placeholder={authMode ? t("登录密码") : t("该机器的登录密码（留空则尝试用已绑定的密钥）")}
            value={password}
            onChange={(e) => setPassword(e.target.value)}
          />}
          <button className="btn btn-primary" onClick={connectWithPassword}>
            {t("重试连接")}
          </button>
        </div>
      </div>
    );
  }

  const terminalTabsBelow = bodyLayout === 'stacked';
  const renderTabs = (items: Tab[], showAddTerminal: boolean, label = t("工作台标签")) => (
    <div className="ws-tabs" role="group" aria-label={label}>
      {items.map((t) => {
        const connection = terminalStatuses[t.id];
        const status = connection?.status ?? 'connecting';
        const statusLabel = translate(terminalStatusLabels[status]);
        return (
          <div
            key={t.id}
            className={`ws-tab ${t.id === visibleTerminalId || (fileVisible && t.id === activeFile?.id) ? 'active' : ''}`}
            onClick={() => selectTab(t)}
          >
            <span className="ws-tab-title">
              {t.kind === 'terminal' && (
                <span
                  className={`terminal-dot dot-${status}`}
                  role="img"
                  aria-label={statusLabel}
                  title={connection?.message || statusLabel}
                />
              )}
              {t.kind === 'file' ? t.name : translate('终端 {0}', t.number)}
              {t.kind === 'file' && t.dirty && <span className="ws-dirty">•</span>}
            </span>
            <span
              className="ws-tab-close"
              onClick={(e) => {
                e.stopPropagation();
                closeTab(t.id);
              }}
            >
              ×
            </span>
          </div>
        );
      })}
      {showAddTerminal && (
        <button type="button" className="ws-tab-add" onClick={() => addTerminal()} title={t("新建终端标签")}>
          ＋
        </button>
      )}
    </div>
  );

  return (
    <div className="workspace" ref={workspace}>
      {/* 左侧：远程文件树 */}
      <aside
        ref={filePane}
        id={filePaneId}
        className="workspace-side"
        aria-label={t("远程文件列表")}
        hidden={filePaneCollapsed}
        style={{ width: filePaneWidth }}
      >
        <div className="workspace-side-head">
          <span className="workspace-alias">{info.alias}</span>
          <span className="workspace-sub">
            {info.user}@{info.host}:{info.port} · {info.authMethod}{t("登录")}
          </span>
        </div>
        <FileTree
          serverId={server.id}
          workspaceId={info.workspaceId}
          homeDir={info.homeDir}
          onOpenFile={(p, n) => void openFile(p, n)}
          onNotify={onNotify}
          hasTerminal={Boolean(activeTerminal)}
          onTerminalDirectory={openTerminalDirectory}
          onPathChange={updateOpenPaths}
        />
      </aside>
      {!filePaneCollapsed && (
        <div
          className="workspace-file-divider"
          role="separator"
          tabIndex={0}
          aria-label={t("调整远程文件列表宽度")}
          aria-orientation="vertical"
          aria-controls={filePaneId}
          aria-valuemin={minFilePaneWidth}
          aria-valuemax={maxFilePaneWidth}
          aria-valuenow={filePaneWidth}
          onPointerDown={(event) => {
            if (!event.isPrimary || event.button !== 0 || !filePane.current) return;
            dividerDrag.current = {
              pointerId: event.pointerId,
              x: event.clientX,
              width: filePane.current.getBoundingClientRect().width,
            };
            event.currentTarget.setPointerCapture(event.pointerId);
          }}
          onPointerMove={(event) => {
            const drag = dividerDrag.current;
            if (drag?.pointerId === event.pointerId) resizeFilePane(drag.width + event.clientX - drag.x);
          }}
          onLostPointerCapture={() => { dividerDrag.current = undefined; }}
          onKeyDown={(event) => {
            if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight') return;
            event.preventDefault();
            const width = filePane.current?.getBoundingClientRect().width ?? filePaneWidth;
            resizeFilePane(width + (event.key === 'ArrowLeft' ? -16 : 16));
          }}
        />
      )}

      {/* 右侧：标签区 */}
      <section className="workspace-main">
        <div className="ws-toolbar">
          <button
            className="workspace-file-toggle"
            type="button"
            aria-controls={filePaneId}
            aria-expanded={!filePaneCollapsed}
            aria-label={filePaneCollapsed ? t("展开文件列表") : t("折叠文件列表")}
            title={filePaneCollapsed ? t("展开文件列表") : t("折叠文件列表")}
            onClick={() => setFilePaneCollapsed((collapsed) => !collapsed)}
          >
            <span aria-hidden="true" />
          </button>
          {terminalTabsBelow
            ? renderTabs(tabs.filter((tab) => tab.kind === 'file'), false, t("文件标签"))
            : renderTabs(tabs, true)}
          <div className="ws-command-tools">
            <button type="button" className="btn btn-ghost btn-sm" onClick={() => setCodexInstallOpen(true)}>{t("安装 Codex")}</button>
            <button type="button" className="btn btn-ghost btn-sm" aria-expanded={commandLibraryOpen}
              onClick={() => onCommandLibraryVisibilityChange(!commandLibraryOpen)}>{t("命令库")}</button>
          </div>
          <div className="ws-layout-picker" role="group" aria-label={t("工作台布局")}>
            {layouts.map(({ id, label }) => (
              <button
                key={id}
                type="button"
                aria-label={t(label)}
                aria-pressed={layout === id}
                title={t(label)}
                onClick={() => onLayoutChange(id)}
              >
                <span className={`ws-layout-icon ws-layout-icon-${id}`} aria-hidden="true" />
              </button>
            ))}
          </div>
          <button
            className="monitor-toggle"
            type="button"
            aria-label={t("服务器监控")}
            aria-expanded={monitorOpen}
            title={monitorOpen ? t("收起服务器监控") : t("展开服务器监控")}
            onClick={() => changeMonitorVisibility(!monitorOpen)}
          >
            <span aria-hidden="true">▥</span>
          </button>
        </div>

        <div className={`ws-body ws-body-${bodyLayout}`}>
          <div className="ws-file-pane" hidden={!fileVisible}>
            {activeFile?.kind === 'file' ? (
              <div className="ws-editor">
                <div className="ws-editor-bar">
                  <span className="ws-file-path" title={activeFile.path}>
                    {activeFile.path}
                  </span>
                  <button
                    type="button"
                    className="btn btn-primary btn-sm"
                    onClick={() => void saveFile(activeFile)}
                    disabled={!activeFile.dirty}
                  >
                    {t("保存")}
                  </button>
                </div>
                <Suspense fallback={<Loading />}>
                  <RemoteEditor
                    theme={theme}
                    path={activeFile.path}
                    content={activeFile.content}
                    onChange={(c) => updateFileContent(activeFile.id, c)}
                    onSave={() => void saveFile(activeFile)}
                  />
                </Suspense>
              </div>
            ) : null}
          </div>

          <div className="ws-terminal-pane" hidden={!visibleTerminalId}>
            {terminalTabsBelow && (
              <div className="ws-toolbar">
                {renderTabs(tabs.filter((tab) => tab.kind === 'terminal'), true, t("终端标签"))}
              </div>
            )}
            {tabs.map((tab) => tab.kind === 'terminal' && (
              <div key={tab.id} className="ws-terminal-slot" hidden={tab.id !== visibleTerminalId}>
                <Suspense fallback={<Loading />}>
                  <TerminalPanel
                    theme={theme}
                    workspaceId={info.workspaceId}
                    injection={terminalCommand?.id === tab.id ? terminalCommand : undefined}
                    onInjected={(injection, failure) => {
                      setTerminalCommand((current) => current === injection ? undefined : current);
                      if (failure) {
                        onNotify('error', failure);
                      } else if (injection.kind === 'directory') {
                        onCommandLibraryChange((current) => recordCommand(current, injection.text.slice(1)));
                      } else if (commandRunsOnSend(injection.text)) {
                        onCommandLibraryChange((current) => recordCommand(current, injection.text));
                      }
                    }}
                    onCommandSubmitted={(command) => onCommandLibraryChange((current) => recordCommand(current, command))}
                    tabId={tab.id}
                    onStatusChange={reportTerminalStatus}
                  />
                </Suspense>
              </div>
            ))}
          </div>

          {!fileVisible && !visibleTerminalId && (
            <div className="workspace-empty">
              <div className="empty-text">{t("从左侧选择一个文件打开，或新建一个终端标签")}</div>
            </div>
          )}
        </div>

        {quickCommand !== undefined && (
          <form className="workspace-quick-command" onSubmit={(event) => {
            event.preventDefault();
            if (quickCommand.trim()) sendCommand(quickCommand.trimEnd() + '\r');
          }}>
            <textarea ref={quickInput} className="input mono" rows={2} value={quickCommand} autoFocus
              aria-label={t("快捷输入框")} placeholder={t("输入命令")} spellCheck={false}
              onChange={(event) => setQuickCommand(event.target.value)} />
            <button type="submit" className="btn btn-primary btn-sm" disabled={!canSendCommand || !quickCommand.trim()}>{t("执行")}</button>
            <button type="button" className="btn btn-ghost btn-sm" aria-label={t("收起快捷输入框")}
              onClick={() => setQuickCommand(undefined)}>×</button>
          </form>
        )}
        <footer className="workspace-status" role="status">
          {dirtyCount > 0 && <span>{dirtyCount}{' '}{t("个文件未保存")}</span>}
        </footer>
      </section>
      {(commandLibraryOpen || monitorOpen) && (
        <div className="workspace-right">
          {commandLibraryOpen && (
            <CommandLibraryPanel
              shortcuts={commandLibrary.shortcuts}
              groups={commandLibrary.groups}
              collapsedGroups={commandLibrary.collapsedGroups}
              history={commandLibrary.history}
              onChange={onCommandLibraryChange}
              canSend={canSendCommand}
              onClose={() => onCommandLibraryVisibilityChange(false)}
              onSelect={sendCommand}
              onPasteToInput={(command) => {
                setQuickCommand(command);
                quickInput.current?.focus();
              }}
              onSave={(item) => onCommandLibraryChange((current) => {
                const exists = current.shortcuts.some(({ id }) => id === item.id);
                const shortcuts = exists
                  ? current.shortcuts.map((shortcut) => shortcut.id === item.id ? item : shortcut)
                  : [...current.shortcuts, item];
                const groups = item.group === defaultGroup || current.groups.includes(item.group)
                  ? current.groups
                  : [...current.groups, item.group];
                return { ...current, shortcuts, groups };
              })}
              onDelete={(id) => onCommandLibraryChange((current) => ({
                ...current, shortcuts: current.shortcuts.filter((item) => item.id !== id),
              }))}
              onAddHistory={(command) => onCommandLibraryChange((current) => addShortcut(current, command))}
              onDeleteHistory={(command) => onCommandLibraryChange((current) => ({
                ...current, history: current.history.filter((entry) => entry !== command),
              }))}
              onClearHistory={() => onCommandLibraryChange((current) => ({
                ...current, history: [],
              }))}
            />
          )}
          {monitorOpen && (
            <WorkspaceMonitor workspaceId={info.workspaceId} host={info.host} active={workspaceActive}
              onClose={() => changeMonitorVisibility(false)} />
          )}
        </div>
      )}
      {codexInstallOpen && <CodexInstallDialog info={info} onClose={() => setCodexInstallOpen(false)} />}
    </div>
  );
}
