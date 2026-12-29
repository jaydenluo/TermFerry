import { diagnostic, t, t as translate } from '../i18n';
import React, { Suspense, lazy, useCallback, useEffect, useRef, useState } from 'react';
import { App, Workspace } from '../api';
import ConnectionProgressDialog from './ConnectionProgressDialog';
import type { workspace, service } from '../../wailsjs/go/models';
import { EventsOn } from '../../wailsjs/runtime/runtime';
import { ConnectionChallenge, useConnectionChallenge } from '../components/ConnectionChallenge';
import { useConfirmation } from '../components/ConfirmationDialog';
import { useContextMenu } from '../components/ContextMenu';
import CopyButton from '../components/CopyButton';
import SponsorCard from '../components/SponsorCard';
import type { ServerWithKeys, WorkspaceInfo } from '../types';
import FileTree from './FileTree';
import WorkspaceMonitor from './WorkspaceMonitor';
import CommandLibraryPanel from './CommandLibraryPanel';
import CodexInstallDialog from './CodexInstallDialog';
import DockerInstallDialog from './DockerInstallDialog';
import TransferQueuePanel from './TransferQueuePanel';
import { addShortcut, commandRunsOnSend, commandText, defaultGroup, recordCommand } from './commandLibrary';
import type { CommandLibrary } from './commandLibrary';
import type { Theme } from '../theme';
import type { TerminalInjection, TerminalSplitDirection, TerminalStatus } from './TerminalPanel';
import { ownSSH, releaseSSH } from "./database/DatabaseTunnel";
import { readImagePreview, RemoteImagePreview } from './RemoteImagePreview';
import MarkdownPreview from './MarkdownPreview';
import './workspaceReconnect.css';
import { referenceText, useAIReferences } from './AIWorkspace';
import type { DiagnosticAction } from './diagnosticEvidence';
import type { AIReference } from './AIWorkspace';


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
  workspaceSidebarOpen: boolean;
  onWorkspaceSidebarVisibilityChange(open: boolean): void;
  onCommandLibraryChange(update: (current: CommandLibrary) => CommandLibrary): void;
  active: boolean;
  layout: WorkspaceLayout;
  onLayoutChange(layout: WorkspaceLayout): void;
  theme: Theme;
  server: ServerWithKeys;
  login?: { username: string; keyId: string };
  takePassword?(): string;
  connectRequest?: number;
  diagnosticRequest?: DiagnosticAction;
  commandDraft?: { workspaceId: string; text: string };
  onWorkspaceConnectionChange(workspaceId?: string): void;
  onConnectionNeedsAttention(): void;
  pendingConnection?: { cancel(): void; edit(): void; ready(): void };
  onConnected(serverId: string): void;
  onDefaultPathChange(): Promise<void>;
  onOpenContainers(): void;
  onCreateSyncTask?(directory: string): void;
  onNotify(kind: 'success' | 'error', msg: string): void;
}

type FileTab = {
  kind: 'file'; id: string; path: string; name: string; instance: symbol;
  content: string; baseline: string; dirty: boolean; remoteChange?: string; imageSrc?: string; markdownPreview?: boolean;
};

type Tab =
  | FileTab
  | { kind: 'terminal'; id: string; number: number };

type SavedTab = Extract<Tab, { kind: 'terminal' }> | Pick<Extract<Tab, { kind: 'file' }>, 'kind' | 'id' | 'path' | 'name'>;

async function readFileTab(workspaceId: string, tab: Extract<SavedTab, { kind: 'file' }>): Promise<Tab> {
  const imageSrc = await readImagePreview(workspaceId, tab.path);
  const baseline = imageSrc ? '' : await Workspace.ReadFile(workspaceId, tab.path);
  let markdownPreview = false;
  if (!imageSrc && /\.(?:md|markdown)$/i.test(tab.path)) {
    try { markdownPreview = localStorage.getItem('termferry.markdown-view.' + tab.path) === 'preview'; } catch { /* unavailable storage */ }
  }
  return { ...tab, instance: Symbol(), content: editorText(baseline), baseline, imageSrc, dirty: false, markdownPreview };
}

function editorText(content: string) {
  return content.replace(/\r\n?/g, '\n');
}

function applyRemoteContent(tab: FileTab, baseline: string): FileTab {
  if (baseline === tab.baseline) {
    return tab.remoteChange === undefined ? tab : { ...tab, remoteChange: undefined };
  }
  const content = editorText(baseline);
  if (tab.dirty && tab.content !== content) {
    return tab.remoteChange === baseline ? tab : { ...tab, remoteChange: baseline };
  }
  return { ...tab, baseline, content, dirty: false, remoteChange: undefined };
}

interface SavedWorkspace {
  tabs: SavedTab[];
  activeId: string;
  activeFileId: string;
  activeTerminalId: string;
  terminalSplit?: TerminalSplit;
}

type TerminalPane = 0 | 1;
type TerminalSplit = {
  direction: TerminalSplitDirection;
  secondIds: string[];
  selected: [string, string];
};

function workspaceTabsKey(serverId: string, info: WorkspaceInfo) {
  return 'termferry.workspace-tabs.' + JSON.stringify([serverId, info.host, info.port, info.user]);
}

function readWorkspaceTabs(key: string): SavedWorkspace | undefined {
  try {
    const saved = JSON.parse(localStorage.getItem(key) ?? 'null');
    if (!Array.isArray(saved?.tabs)) return;
    const ids = new Set<string>();
    const tabs: SavedTab[] = saved.tabs.filter((tab: SavedTab): tab is SavedTab => {
      if (!tab || typeof tab.id !== 'string' || ids.has(tab.id)) return false;
      const valid = tab.kind === 'file'
        ? typeof tab.path === 'string' && tab.path.startsWith('/') && tab.id === 'f-' + tab.path && typeof tab.name === 'string'
        : tab.kind === 'terminal' && tab.id.startsWith('t-') && Number.isSafeInteger(tab.number) && tab.number > 0;
      if (valid) ids.add(tab.id);
      return valid;
    });
    const terminalIds = new Set(tabs.filter(({ kind }) => kind === 'terminal').map(({ id }) => id));
    const legacyPairs = Array.isArray(saved.terminalSplits)
      ? saved.terminalSplits.filter((pair: { first: string; second: string }) =>
        pair && pair.first !== pair.second && terminalIds.has(pair.first) && terminalIds.has(pair.second))
      : [];
    const legacy = legacyPairs.find((pair: { first: string; second: string }) =>
      pair.first === saved.activeTerminalId || pair.second === saved.activeTerminalId) ?? legacyPairs[0];
    const stored = saved.terminalSplit ?? (legacy && {
      direction: legacy.direction, secondIds: [legacy.second], selected: [legacy.first, legacy.second],
    });
    let terminalSplit: TerminalSplit | undefined;
    if ((stored?.direction === 'side-by-side' || stored?.direction === 'stacked') && Array.isArray(stored.secondIds)) {
      const secondIds = [...new Set<string>(stored.secondIds.filter((id: string) => terminalIds.has(id)))];
      if (secondIds.length > 0 && secondIds.length < terminalIds.size) {
        terminalSplit = { direction: stored.direction, secondIds,
          selected: [stored.selected?.[0] ?? '', stored.selected?.[1] ?? ''] };
      }
    }
    return { tabs, activeId: saved.activeId, activeFileId: saved.activeFileId, activeTerminalId: saved.activeTerminalId, terminalSplit };
  } catch {
    return undefined;
  }
}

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
  active: workspaceVisible, server, login, takePassword, connectRequest, onConnectionNeedsAttention,
  onWorkspaceConnectionChange, diagnosticRequest, commandDraft,
  theme, layout, onLayoutChange, pendingConnection, onConnected, onDefaultPathChange, onOpenContainers, onNotify,
  commandLibrary, onCommandLibraryChange, workspaceSidebarOpen, onWorkspaceSidebarVisibilityChange, onCreateSyncTask,
}: Props) {
  const workspaceActive = workspaceVisible;
  const reportWorkspace = useRef(onWorkspaceConnectionChange);
  reportWorkspace.current = onWorkspaceConnectionChange;
  const [filePaneWidth, setFilePaneWidth] = useState(268);
  const [editorTools, setEditorTools] = useState<HTMLDivElement | null>(null);
  const [filePaneCollapsed, setFilePaneCollapsed] = useState(false);
  const workspace = useRef<HTMLDivElement>(null);
  const [codexInstallOpen, setCodexInstallOpen] = useState(false);
  const [codexDialogWorkspace, setCodexDialogWorkspace] = useState<string>();
  const [codexInstallingWorkspace, setCodexInstallingWorkspace] = useState<string>();
  const [dockerInstallOpen, setDockerInstallOpen] = useState(false);
  const filePane = useRef<HTMLElement>(null);
  const filePaneId = React.useId();
  const dividerDrag = useRef<{ pointerId: number; x: number; width: number }>();
  const splitSizesKey = `termferry.workspace-split.${server.id}`;
  const [splitSizes, setSplitSizes] = useState(() => {
    try {
      const saved = JSON.parse(localStorage.getItem(splitSizesKey) ?? 'null');
      const valid = (value: unknown): value is number => typeof value === 'number' && Number.isFinite(value);
      return {
        stacked: valid(saved?.stacked) ? Math.max(15, Math.min(85, saved.stacked)) : 50,
        'side-by-side': valid(saved?.['side-by-side']) ? Math.max(15, Math.min(85, saved['side-by-side'])) : 50,
      };
    } catch {
      return { stacked: 50, 'side-by-side': 50 };
    }
  });
  const splitDrag = useRef<{ pointerId: number; position: number; size: number; extent: number }>();
  const resizeSplit = (layout: 'stacked' | 'side-by-side', size: number) => {
    setSplitSizes((current) => {
      const next = { ...current, [layout]: Math.max(15, Math.min(85, Math.round(size))) };
      try {
        localStorage.setItem(splitSizesKey, JSON.stringify(next));
      } catch {
        // Continue resizing for this session when storage is unavailable.
      }
      return next;
    });
  };
  const resizeFilePane = (width: number) => {
    const available = workspace.current?.clientWidth ?? maxFilePaneWidth;
    const max = Math.max(minFilePaneWidth, Math.min(maxFilePaneWidth, Math.floor(available * 0.43)));
    setFilePaneWidth(Math.max(minFilePaneWidth, Math.min(Math.round(width), max)));
  };

  const [quickCommand, setQuickCommand] = useState<string>();
  const quickInput = useRef<HTMLTextAreaElement>(null);
  const [terminalStatuses, setTerminalStatuses] = useState<Record<string, { status: TerminalStatus; message: string }>>({});
  const [terminalRestarts, setTerminalRestarts] = useState<Record<string, number>>({});
  const reportTerminalStatus = useCallback((id: string, status: TerminalStatus, message: string) => {
    setTerminalStatuses((current) => current[id]?.status === status && current[id].message === message
      ? current
      : { ...current, [id]: { status, message } });
  }, []);
  const sidebarId = React.useId();
  const sidebarTabs = [
    { id: 'shortcuts', label: '快捷命令' },
    { id: 'history', label: '命令历史' },
    { id: 'monitor', label: '服务器监控' },
    { id: 'transfers', label: '文件传输队列' },
  ] as const;
  type SidebarTab = typeof sidebarTabs[number]['id'];
  const sidebarTabKey = `termferry.workspace-sidebar-tab.${server.id}`;
  const [sidebarTab, setSidebarTab] = useState<SidebarTab>(() => {
    try {
      const saved = localStorage.getItem(sidebarTabKey);
      const configuredTab = sidebarTabs.find(({ id }) => id === saved);
      if (configuredTab) return configuredTab.id;
      if (localStorage.getItem('termferry.command-library-open') === 'true'
        || localStorage.getItem(`termferry.workspace-monitor-open.${server.id}`) === 'false') return 'shortcuts';
    } catch {
      // 存储不可用时使用默认标签。
    }
    return 'monitor';
  });
  const selectSidebarTab = (tab: SidebarTab) => {
    setSidebarTab(tab);
    try {
      localStorage.setItem(sidebarTabKey, tab);
    } catch {
      // 本次会话仍保留所选标签。
    }
  };
  const sidebarToggleLabel = workspaceSidebarOpen ? t("隐藏工作台侧边栏") : t("显示工作台侧边栏");
  const [info, setInfo] = useState<WorkspaceInfo | null>(null);
  const [connecting, setConnecting] = useState(true);
  const [error, setError] = useState('');
  const [disconnectReason, setDisconnectReason] = useState<string>();
  const hasOpened = useRef(false);
  const auth = useConnectionChallenge();
  const authMode = server.connection?.authMode;
  const [password, setPassword] = useState('');
  const [connectionAttempt, setConnectionAttempt] = useState({ password: '' });
  const connectionPending = useRef(true);
  const reconnectFailures = useRef(0);
  const [tabs, setTabs] = useState<Tab[]>([]);
  const tabsRef = useRef(tabs);
  tabsRef.current = tabs;
  const fileChecks = useRef(new Map<symbol, symbol>());
  const confirm = useConfirmation();
  const openContextMenu = useContextMenu();
  const [closingFiles, setClosingFiles] = useState<symbol[]>([]);
  const [savingFileId, setSavingFileId] = useState<string>();
  const [closeSaveError, setCloseSaveError] = useState('');
  const saveInProgress = useRef<symbol>();
  const closeDialog = useRef<HTMLDialogElement>(null);
  const closingFile = tabs.find((tab): tab is Extract<Tab, { kind: 'file' }> =>
    tab.kind === 'file' && tab.instance === closingFiles[0]);
  const confirmingClose = !!closingFile;
  useEffect(() => {
    const dialog = closeDialog.current;
    if (dialog && !dialog.open) dialog.showModal();
  }, [confirmingClose]);
  const [activeId, setActiveId] = useState('');
  const [activeFileId, setActiveFileId] = useState('');
  const [activeTerminalId, setActiveTerminalId] = useState('');
  const [terminalSplit, setTerminalSplit] = useState<TerminalSplit>();
  const [maximizedPane, setMaximizedPane] = useState<TerminalPane>();
  const openingFiles = useRef(new Set<string>());
  const notifyRef = useRef(onNotify);
  notifyRef.current = onNotify;
  const pending = useRef(pendingConnection);
  pending.current = pendingConnection;
  const [steps, setSteps] = useState(() => [{ step: 'config', at: Date.now() }]);
  const needsAttention = useRef(onConnectionNeedsAttention);
  needsAttention.current = onConnectionNeedsAttention;
  const requestedConnection = useRef(connectRequest !== undefined);
  // 命令绑定到目标终端，切换标签时不会发给其他终端。
  const [terminalCommand, setTerminalCommand] = useState<(TerminalInjection & { id: string })>();

  // 关闭标签时回收它自己的连接，包括关闭后才完成的连接。
  useEffect(() => {
    let alive = true;
    let workspaceId: string | undefined;
    let flow: string | undefined;
    let stopDisconnect: (() => void) | undefined;
    let stopProgress: (() => void) | undefined;
    let disconnected = false;
    const fromList = Boolean(pending.current);
    const report = (step: string) => {
      if (!alive) return;
      const entry = { step, at: Date.now() };
      setSteps(previous => [...previous, entry]);
    };
    void (async () => {
      // 等 React Strict Mode 完成首次 effect 清理后再拨号。
      await Promise.resolve();
      if (!alive) return;
      try {
        flow = auth.begin(fromList ? 'list-' : '');
        if (fromList) stopProgress = EventsOn('ssh:progress:' + flow, report);
        stopDisconnect = EventsOn('ssh:disconnected:' + flow, (message: string) => {
          if (!alive) return;
          disconnected = true;
          setDisconnectReason(message ? diagnostic(message) : '');
          setTerminalCommand(undefined);
          setCodexInstallOpen(false);
          setDockerInstallOpen(false);
        });
        const wi = login
          ? await Workspace.OpenForUser(server.id, '', login.username, login.keyId, flow)
          : await Workspace.OpenAuthenticated(server.id, takePassword?.() || connectionAttempt.password, flow);
        workspaceId = wi.workspaceId;
        if (!alive) {
          await Workspace.Close(workspaceId);
          return;
        }
        ownSSH(workspaceId, flow);
        if (fromList) {
          stopProgress?.();
          report('restore');
        }
        if (!hasOpened.current) {
          const saved = readWorkspaceTabs(workspaceTabsKey(server.id, wi));
          const restored = await Promise.all((saved?.tabs ?? [{ kind: 'terminal', id: 't-initial', number: 1 }] as SavedTab[])
            .map(async (tab): Promise<Tab | undefined> => {
              if (tab.kind === 'terminal') return tab;
              try {
                return await readFileTab(wi.workspaceId, tab);
              } catch (err) {
                if (alive) notifyRef.current('error', `${tab.path} · ${diagnostic(err)}`);
                return undefined;
              }
            }));
          if (!alive) return;
          if (fromList && disconnected) throw new Error(t("SSH 连接已断开"));
          setTabs(restored.filter((tab): tab is Tab => tab !== undefined));
          setActiveId(saved?.activeId ?? '');
          setActiveFileId(saved?.activeFileId ?? '');
          setActiveTerminalId(saved?.activeTerminalId ?? '');
          setTerminalSplit(saved?.terminalSplit);
          hasOpened.current = true;
        }
        setInfo(wi);
        if (!disconnected) setDisconnectReason(undefined);
        if (!disconnected) reconnectFailures.current = 0;
        setConnecting(false);
        connectionPending.current = false;
        requestedConnection.current = false;
        pending.current?.ready();
        onConnected(server.id);
      } catch (err) {
        if (!alive) return;
        const failure = fromList && String(err).match(/^(?:Error: )?\[step=(\w+)\] (.*)$/s);
        if (fromList) {
          const at = Date.now();
          setSteps(previous => {
            const step = failure ? failure[1] : previous[previous.length - 1].step;
            const trace = previous[previous.length - 1].step === step ? previous : [...previous, { step, at }];
            return [...trace, { step: 'failed', at }];
          });
        }
        setError((failure ? failure[2] : diagnostic(err)) || t("连接失败"));
        reconnectFailures.current++;
        setConnecting(false);
        connectionPending.current = false;
        if (requestedConnection.current) {
          requestedConnection.current = false;
          needsAttention.current();
        }
      } finally {
        stopProgress?.();
        stopProgress = undefined;
        if (flow) auth.stop(flow);
      }
    })();
    return () => {
      alive = false;
      stopDisconnect?.();
      if (stopProgress && flow && !workspaceId) void App.CancelServerConnectionTest(flow).catch(() => {});
      stopProgress?.();
      if (flow) auth.stop(flow);
      if (workspaceId) releaseSSH(workspaceId);
    };
  }, [server.id, login, takePassword, connectionAttempt, onConnected]);

  const connectWithPassword = () => {
    if (connectionPending.current) return;
    connectionPending.current = true;
    setConnecting(true);
    setSteps([{ step: 'config', at: Date.now() }]);
    setError('');
    setTerminalStatuses({});
    setTerminalCommand(undefined);
    setConnectionAttempt({ password });
    setPassword('');
  };

  const connected = !connecting && disconnectReason === undefined && !error;
  useEffect(() => {
    reportWorkspace.current(connected ? info?.workspaceId : undefined);
    return () => reportWorkspace.current(undefined);
  }, [connected, info?.workspaceId]);
  const lastConnectRequest = useRef(connectRequest);
  useEffect(() => {
    if (connectRequest === lastConnectRequest.current) return;
    lastConnectRequest.current = connectRequest;
    if (connectRequest !== undefined) {
      requestedConnection.current = true;
      connectWithPassword();
    }
  }, [connectRequest]);

  useEffect(() => {
    if (requestedConnection.current && auth.challenge) {
      requestedConnection.current = false;
      needsAttention.current();
    }
  }, [connectRequest, auth.challenge]);
  const connectedWorkspaceId = connected ? info?.workspaceId : undefined;
  const lastDraft = useRef<typeof commandDraft>();
  useEffect(() => {
    if (!workspaceActive || !commandDraft || lastDraft.current === commandDraft || commandDraft.workspaceId !== connectedWorkspaceId) return;
    lastDraft.current = commandDraft;
    setQuickCommand(previous => previous?.trim() ? previous + '\n' + commandDraft.text : commandDraft.text);
    requestAnimationFrame(() => quickInput.current?.focus());
  }, [workspaceActive, commandDraft, connectedWorkspaceId]);
  const lastDiagnosticRequest = useRef<DiagnosticAction>();
  useEffect(() => {
    if (!workspaceActive || !diagnosticRequest || diagnosticRequest === lastDiagnosticRequest.current ||
        !('workspaceId' in diagnosticRequest) || diagnosticRequest.workspaceId !== connectedWorkspaceId) return;
    lastDiagnosticRequest.current = diagnosticRequest;
    if (diagnosticRequest.kind === 'file') setFilePaneCollapsed(false);
    if (diagnosticRequest.kind === 'monitor') {
      setSidebarTab('monitor');
      onWorkspaceSidebarVisibilityChange(true);
    }
  }, [workspaceActive, connectedWorkspaceId, diagnosticRequest, onWorkspaceSidebarVisibilityChange]);
  const workspaceIdRef = useRef(connectedWorkspaceId);
  workspaceIdRef.current = connectedWorkspaceId;

  const updateFileTab = useCallback((file: FileTab, update: (current: FileTab) => FileTab) => {
    setTabs((current) => {
      const index = current.findIndex((tab) => tab.kind === 'file' && tab.id === file.id && tab.instance === file.instance);
      if (index < 0) return current;
      const existing = current[index] as FileTab;
      const next = update(existing);
      if (next === existing) return current;
      return current.map((tab, i) => i === index ? next : tab);
    });
  }, []);

  const checkFile = useCallback(async (workspaceId: string, tab: FileTab, afterUpload = false) => {
    if (saveInProgress.current === tab.instance || workspaceIdRef.current !== workspaceId) return;
    const checks = fileChecks.current;
    if (checks.has(tab.instance) && !afterUpload) return;
    const request = Symbol();
    checks.set(tab.instance, request);
    try {
      const latest = await Workspace.ReadFile(workspaceId, tab.path);
      if (workspaceIdRef.current !== workspaceId || checks.get(tab.instance) !== request) return;
      updateFileTab(tab, (current) => current.baseline === tab.baseline ? applyRemoteContent(current, latest) : current);
    } catch {
      // Keep the editor intact during transient read failures. Saving still validates the remote file.
    } finally {
      if (checks.get(tab.instance) === request) checks.delete(tab.instance);
    }
  }, [updateFileTab]);

  const selectTab = useCallback((tab: Tab) => {
    setActiveId(tab.id);
    if (tab.kind === 'file') {
      setActiveFileId(tab.id);
      setMaximizedPane(undefined);
    } else {
      setActiveTerminalId(tab.id);
      setTerminalSplit((current) => {
        if (!current) return current;
        const pane = current.secondIds.includes(tab.id) ? 1 : 0;
        const selected: TerminalSplit['selected'] = [...current.selected];
        selected[pane] = tab.id;
        return { ...current, selected };
      });
    }
  }, []);

  const openFile = useCallback(
    async (path: string, name: string, replaceImageId?: string) => {
      if (!info || !connected) return;
      const exist = tabs.find((t) => t.kind === 'file' && t.path === path);
      if (exist) {
        selectTab(exist);
        return;
      }
      if (openingFiles.current.has(path)) return;
      openingFiles.current.add(path);
      try {
        const tab = await readFileTab(info.workspaceId, { kind: 'file', id: `f-${path}`, path, name });
        setTabs((cur) => {
          if (cur.some((existing) => existing.id === tab.id)) return cur;
          return replaceImageId ? cur.map((item) => item.id === replaceImageId ? tab : item) : [...cur, tab];
        });
        if (replaceImageId) {
          setActiveId((id) => id === replaceImageId ? tab.id : id);
          setActiveFileId((id) => id === replaceImageId ? tab.id : id);
        } else {
          selectTab(tab);
        }
      } catch (err) {
        onNotify('error', diagnostic(err));
      } finally {
        openingFiles.current.delete(path);
      }
    },
    [tabs, info, connected, onNotify, selectTab],
  );

  const saveFile = async (
    tab: FileTab,
    reportError = (message: string) => onNotify('error', message),
    confirmedVersion?: string,
    notifySuccess = true,
  ) => {
    if (!connectedWorkspaceId || workspaceIdRef.current !== connectedWorkspaceId || saveInProgress.current) return false;
    const current = tabsRef.current.find((item): item is FileTab =>
      item.kind === 'file' && item.id === tab.id && item.instance === tab.instance);
    if (!current?.dirty) return false;
    if (current.remoteChange !== confirmedVersion) {
      reportError(t("服务器上的文件已更新，请先处理版本冲突。"));
      return false;
    }
    const content = current.baseline.includes('\r\n') ? current.content.replace(/\n/g, '\r\n') : current.content;
    saveInProgress.current = current.instance;
    fileChecks.current.delete(current.instance);
    setSavingFileId(current.id);
    try {
      const result = await Workspace.WriteFileIfUnchanged(connectedWorkspaceId, current.path, content, confirmedVersion ?? current.baseline);
      if (workspaceIdRef.current !== connectedWorkspaceId) return false;
      if (result.changed) {
        updateFileTab(current, (file) => applyRemoteContent(file, result.content));
        if (result.content === content) return true;
        reportError(t("服务器上的文件已更新，请先处理版本冲突。"));
        return false;
      }
      updateFileTab(current, (file) => ({ ...file, baseline: content, dirty: file.content !== current.content, remoteChange: undefined }));
      if (notifySuccess) onNotify('success', t("已保存 {0}（原文件已备份为 .bak）", current.name));
      return true;
    } catch (err) {
      reportError(diagnostic(err));
      return false;
    } finally {
      saveInProgress.current = undefined;
      setSavingFileId(undefined);
    }
  };

  const saveAllFiles = async () => {
    if (!connectedWorkspaceId || workspaceIdRef.current !== connectedWorkspaceId || saveInProgress.current) return;
    const drafts = tabsRef.current.filter((tab): tab is FileTab => tab.kind === 'file' && tab.dirty);
    const failures: string[] = [];
    let saved = 0;
    for (const draft of drafts) {
      const current = tabsRef.current.find((tab): tab is FileTab => tab.kind === 'file' && tab.instance === draft.instance);
      if (!current?.dirty) continue;
      // Don't submit edits typed while an earlier file was being written.
      if (current.content !== draft.content) {
        failures.push(current.path + ' · ' + t('草稿已修改，请重新保存'));
        continue;
      }
      let reason = '';
      if (await saveFile(current, message => { reason = message; }, undefined, false)) {
        saved++;
      } else {
        failures.push(current.path + (reason ? ' · ' + reason : ''));
      }
    }
    if (failures.length) {
      onNotify('error', t('已保存 {0} 个文件，{1} 个未保存', saved, failures.length) + '\n' + failures.join('\n'));
    } else if (saved) {
      onNotify('success', t('已保存 {0} 个文件', saved));
    }
  };

  const reloadChangedFile = async (tab: FileTab) => {
    if (!connectedWorkspaceId || !await confirm({
      title: t("重新载入远端文件"),
      message: t("重新载入「{0}」会丢弃当前未保存的草稿。", tab.name),
      actionLabel: t("重新载入"),
      danger: true,
    })) return;
    if (workspaceIdRef.current !== connectedWorkspaceId || saveInProgress.current) return;
    saveInProgress.current = tab.instance;
    fileChecks.current.delete(tab.instance);
    setSavingFileId(tab.id);
    try {
      const baseline = await Workspace.ReadFile(connectedWorkspaceId, tab.path);
      if (workspaceIdRef.current !== connectedWorkspaceId) return;
      updateFileTab(tab, (file) => file.content === tab.content
        ? { ...file, baseline, content: editorText(baseline), dirty: false, remoteChange: undefined }
        : applyRemoteContent(file, baseline));
    } catch (err) {
      onNotify('error', diagnostic(err));
    } finally {
      saveInProgress.current = undefined;
      setSavingFileId(undefined);
    }
  };

  const overwriteChangedFile = async (tab: FileTab) => {
    if (tab.remoteChange === undefined || !await confirm({
      title: t("用草稿覆盖远端文件"),
      message: t("将用当前草稿覆盖服务器上的「{0}」，覆盖前会备份原文件。", tab.name),
      actionLabel: t("确认覆盖"),
      danger: true,
    })) return;
    await saveFile(tab, undefined, tab.remoteChange);
  };

  const closeTabs = (ids: string[]) => {
    const closing = new Set(ids);
    const remaining = tabs.filter(({ id }) => !closing.has(id));
    const samePane = terminalSplit ? terminalPanes[focusedPane].filter(({ id }) => !closing.has(id)) : undefined;
    const otherPane = focusedPane === 0 ? 1 : 0;
    const nextTerminal = samePane?.at(-1) ?? selectedTabOfKind(remaining, 'terminal',
      (terminalSplit ? paneSelections[otherPane] : activeTerminal?.id) ?? '');
    if (terminalSplit) {
      const secondIds = terminalSplit.secondIds.filter((id) => !closing.has(id));
      if (!secondIds.length || !remaining.some((tab) => tab.kind === 'terminal' && !secondIds.includes(tab.id))) {
        setTerminalSplit(undefined);
        setMaximizedPane(undefined);
      } else {
        setTerminalSplit({ ...terminalSplit, secondIds });
      }
    }
    setTerminalCommand((current) => current && closing.has(current.id) ? undefined : current);
    setTerminalStatuses((current) => Object.fromEntries(Object.entries(current).filter(([id]) => !closing.has(id))));
    setTerminalRestarts((current) => Object.fromEntries(Object.entries(current).filter(([id]) => !closing.has(id))));
    setTabs((current) => current.filter(({ id }) => !closing.has(id)));
    if (closing.has(activeFileId)) setActiveFileId('');
    if (activeTerminal && closing.has(activeTerminal.id)) setActiveTerminalId(nextTerminal?.id ?? '');
    if (active && closing.has(active.id)) {
      const next = active.kind === 'terminal' ? nextTerminal ?? activeFile
        : split ? selectedTabOfKind(remaining, 'file', '') ?? nextTerminal : remaining.at(-1);
      if (next) selectTab(next);
      else setActiveId('');
    }
  };

  const closeTab = (id: string) => closeTabs([id]);

  // Resolve against the current file instances so reopening a path cannot close a new draft.
  const requestCloseFiles = (instances: symbol[], confirmed?: symbol) => {
    const requested = new Set(instances);
    const files = tabsRef.current.filter((tab): tab is FileTab => tab.kind === 'file' && requested.has(tab.instance));
    if (files.some(file => file.instance === saveInProgress.current)) return;
    const pending = files.findIndex(file => file.dirty && file.instance !== confirmed);
    const ready = pending < 0 ? files : files.slice(0, pending);
    if (ready.length) closeTabs(ready.map(file => file.id));
    setCloseSaveError('');
    setClosingFiles(pending < 0 ? [] : files.slice(pending).map(file => file.instance));
  };

  const showFileTabMenu = (event: React.MouseEvent, file: FileTab, items: Tab[]) => {
    const files = items.filter((tab): tab is FileTab => tab.kind === 'file');
    const index = files.indexOf(file);
    const action = (label: string, targets: FileTab[]) => ({
      label,
      disabled: !targets.length || targets.some(target => target.instance === saveInProgress.current),
      run: () => requestCloseFiles(targets.map(target => target.instance)),
    });
    const saveDisabled = !connectedWorkspaceId || !!saveInProgress.current;
    openContextMenu(event, file.name, [[
      {
        label: t('保存'),
        disabled: saveDisabled || !file.dirty || file.remoteChange !== undefined,
        run: async () => { await saveFile(file); },
      },
      { label: t('全部保存'), disabled: saveDisabled || !dirtyCount, run: saveAllFiles },
    ], [
      action(t('关闭'), [file]),
      action(t('关闭左边'), files.slice(0, index)),
      action(t('关闭右边'), files.slice(index + 1)),
      action(t('关闭其他'), files.filter(target => target !== file)),
    ]]);
  };

  const updateFileContent = (id: string, content: string) => {
    setTabs((current) => current.map((tab) => {
      if (tab.id !== id || tab.kind !== 'file') return tab;
      const edited = { ...tab, content, dirty: content !== editorText(tab.baseline) };
      return tab.remoteChange === undefined ? edited : applyRemoteContent(edited, tab.remoteChange);
    }));
  };

  const setMarkdownPreview = (id: string, preview: boolean) => {
    setTabs(current => current.map(tab => tab.id === id && tab.kind === 'file' ? { ...tab, markdownPreview: preview } : tab));
    const file = tabsRef.current.find(tab => tab.id === id);
    if (file?.kind === 'file') {
      try { localStorage.setItem('termferry.markdown-view.' + file.path, preview ? 'preview' : 'edit'); } catch { /* unavailable storage */ }
    }
  };

  const addTerminal = (activate = true, pane = focusedPane) => {
    const id = `t-${Date.now()}-${Math.random().toString(36).slice(2, 7)}`;
    setTabs((cur) => [
      ...cur,
      { kind: 'terminal', id, number: cur.reduce((max, tab) => tab.kind === 'terminal' ? Math.max(max, tab.number) : max, 0) + 1 },
    ]);
    if (activate) {
      setActiveId(id);
      setActiveTerminalId(id);
      setTerminalSplit((current) => {
        if (!current) return current;
        const selected: TerminalSplit['selected'] = [...current.selected];
        selected[pane] = id;
        return { ...current, selected, secondIds: pane === 1 ? [...current.secondIds, id] : current.secondIds };
      });
    }
    return id;
  };

  const splitTerminal = (id: string, direction: TerminalSplitDirection) => {
    if (!connected || !tabs.some((tab) => tab.kind === 'terminal' && tab.id === id)) return;
    setMaximizedPane(undefined);
    if (terminalSplit) {
      setTerminalSplit({ ...terminalSplit, direction });
      return;
    }
    const second = addTerminal(false);
    setTerminalSplit({ direction, secondIds: [second], selected: [id, second] });
  };

  const openTerminalDirectory = (directory: string, create: boolean) => {
    if (!connected) return;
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
  const terminalTabs = tabs.filter((tab): tab is Extract<Tab, { kind: 'terminal' }> => tab.kind === 'terminal');
  const terminalPanes = terminalSplit ? [
    terminalTabs.filter(({ id }) => !terminalSplit.secondIds.includes(id)),
    terminalTabs.filter(({ id }) => terminalSplit.secondIds.includes(id)),
  ] : [terminalTabs, []];
  const focusedPane: TerminalPane = activeTerminal && terminalSplit?.secondIds.includes(activeTerminal.id) ? 1 : 0;
  const paneSelections = terminalPanes.map((items, pane) => selectedTabOfKind(items, 'terminal',
    pane === focusedPane ? activeTerminal?.id ?? '' : terminalSplit?.selected[pane] ?? '')?.id);
  const visibleTerminalId = split || active?.kind === 'terminal' ? activeTerminal?.id : undefined;
  const terminalMaximized = Boolean(visibleTerminalId && terminalSplit && maximizedPane === focusedPane);
  const aiSource = info ? `${info.user}@${info.host}` : server.alias;
  const terminalReference = (id: string, number: number): AIReference => ({
    id: JSON.stringify([info?.workspaceId, 'terminal', id]), kind: 'terminal',
    name: t('终端 {0}', number), source: aiSource, workspaceId: info?.workspaceId,
  });
  useAIReferences(info && connected ? [
    {
      id: 'host:' + server.id + ':' + info.user, kind: 'host', name: info.alias,
      source: aiSource, workspaceId: info.workspaceId,
      grant: { kind: 'workspace', workspaceId: info.workspaceId, serverId: server.id, account: info.user,
        resourceId: info.workspaceId, connectionId: '', database: '', schema: '' },
    },
    ...(activeTerminal?.kind === 'terminal' ? [terminalReference(activeTerminal.id, activeTerminal.number)] : []),
    ...tabs.flatMap((tab): AIReference[] => tab.kind === 'file' ? [{
      id: JSON.stringify([info.workspaceId, 'file', tab.path]), kind: 'file',
      name: tab.path, source: aiSource, workspaceId: info.workspaceId,
      text: tab.imageSrc ? undefined : referenceText(tab.content), detail: tab.dirty ? t('未保存的修改') : undefined,
    }] : []),
  ] : []);
  const tabsKey = info && workspaceTabsKey(server.id, info);
  const tabsSnapshot = JSON.stringify({
    tabs: tabs.map((tab): SavedTab => tab.kind === 'terminal' ? tab : { kind: tab.kind, id: tab.id, path: tab.path, name: tab.name }),
    activeId: active?.id ?? '',
    activeFileId: activeFile?.id ?? '',
    activeTerminalId: activeTerminal?.id ?? '',
    terminalSplit,
  });
  useEffect(() => {
    if (!tabsKey || !workspaceActive) return;
    try {
      localStorage.setItem(tabsKey, tabsSnapshot);
    } catch {
      // 存储不可用时，工作台仍可正常使用。
    }
  }, [tabsKey, tabsSnapshot, workspaceActive]);
  const fileVisible = !terminalMaximized && activeFile != null && (split || active?.kind === 'file');
  const watchedFileId = workspaceActive && fileVisible && activeFile?.kind === 'file' && !activeFile.imageSrc
    ? activeFile.id : undefined;
  useEffect(() => {
    if (!connectedWorkspaceId || !watchedFileId || watchedFileId === savingFileId) return;
    const check = () => {
      if (document.visibilityState === 'hidden') return;
      const file = tabsRef.current.find((tab) => tab.id === watchedFileId);
      if (file?.kind === 'file') void checkFile(connectedWorkspaceId, file);
    };
    check();
    const timer = window.setInterval(check, 5000);
    document.addEventListener('visibilitychange', check);
    return () => {
      window.clearInterval(timer);
      document.removeEventListener('visibilitychange', check);
    };
  }, [connectedWorkspaceId, watchedFileId, savingFileId, checkFile]);

  useEffect(() => {
    if (!connectedWorkspaceId) return;
    return EventsOn('workspace:transfer', (job: workspace.WorkspaceTransfer) => {
      if (job.workspaceId !== connectedWorkspaceId || job.status !== 'completed' || job.direction !== 'upload') return;
      const directory = job.remotePath.replace(/\/+$/, '') + '/';
      for (const tab of tabsRef.current) {
        if (tab.kind === 'file' && !tab.imageSrc && tab.path.startsWith(directory)) {
          void checkFile(connectedWorkspaceId, tab, true);
        }
      }
    });
  }, [connectedWorkspaceId, checkFile]);
  const commandTargetReady = !!activeTerminal && terminalStatuses[activeTerminal.id]?.status === 'ready';
  const canSendCommand = connected && commandTargetReady && !terminalCommand;
  const sendCommand = (command: string) => {
    if (!activeTerminal || !canSendCommand) return;
    if (!visibleTerminalId) selectTab(activeTerminal);
    setTerminalCommand({ id: activeTerminal.id, kind: 'command', text: command });
  };
  const dirtyCount = tabs.filter((tab) => tab.kind === 'file' && tab.dirty).length;
  const bodyLayout = fileVisible && visibleTerminalId ? layout : 'tabs';
  const splitLayout = layout === 'stacked' || layout === 'side-by-side' ? layout : undefined;
  const visiblePaneCount = Number(fileVisible) + Number(Boolean(visibleTerminalId));
  const showSplitDivider = splitLayout !== undefined && visiblePaneCount === 2;

  // 保持挂载的工作台再次可见时恢复连接。
  const recoverConnection = useRef<() => void>(() => {});
  recoverConnection.current = () => {
    if (!info || connectionPending.current || document.visibilityState === 'hidden' || navigator.onLine === false) return;
    if (!connected) {
      connectWithPassword();
      return;
    }
    const stopped = tabs.filter((tab) => tab.kind === 'terminal'
      && ['closed', 'error'].includes(terminalStatuses[tab.id]?.status));
    if (stopped.length === 0) return;
    setTerminalStatuses((current) => {
      const next = { ...current };
      for (const tab of stopped) next[tab.id] = { status: 'connecting', message: '' };
      return next;
    });
    setTerminalRestarts((current) => {
      const next = { ...current };
      for (const tab of stopped) next[tab.id] = (next[tab.id] ?? 0) + 1;
      return next;
    });
  };

  useEffect(() => {
    if (!workspaceVisible) return;
    const recover = () => recoverConnection.current();
    recover();
    window.addEventListener('focus', recover);
    window.addEventListener('online', recover);
    document.addEventListener('visibilitychange', recover);
    return () => {
      window.removeEventListener('focus', recover);
      window.removeEventListener('online', recover);
      document.removeEventListener('visibilitychange', recover);
    };
  }, [workspaceVisible]);

  useEffect(() => {
    if (!workspaceVisible || !info || connected || connecting) return;
    const delay = Math.min(30000, 1000 * 2 ** Math.min(reconnectFailures.current, 5));
    const timer = window.setTimeout(() => recoverConnection.current(), delay);
    return () => window.clearTimeout(timer);
  }, [workspaceVisible, info, connected, connecting, error]);

  // --- 连接中 / 连接失败 ---
  if (pendingConnection && !info) {
    return <ConnectionProgressDialog alias={server.alias} address={server.user + '@' + server.host + ':' + server.port}
      steps={steps} error={error} edit={pendingConnection.edit} cancel={pendingConnection.cancel} retry={connectWithPassword}>
      {auth.challenge && <ConnectionChallenge key={auth.challenge.id} challenge={auth.challenge} answer={auth.answer} />}
      {error && (!authMode || authMode === 'password') && <input className="input" type="password"
        autoComplete="off" aria-label={t("登录密码")} placeholder={t("登录密码")}
        value={password} onChange={event => setPassword(event.target.value)} />}
    </ConnectionProgressDialog>;
  }

  if (connecting && !info) {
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
        <section className="workspace-connection-failure" aria-label={t("连接失败")}>
          <div className="workspace-failure-icon" aria-hidden="true">!</div>
          <h2>{t("连接失败")}</h2>
          <p className="workspace-failure-server" title={server.alias}>{server.alias}</p>
          <code className="workspace-failure-address">{login?.username || server.user}@{server.host}:{server.port}</code>
          <div className="workspace-failure-detail" role="alert">
            <span>{t("错误详情")}</span>
            <p>{error || t("连接失败")}</p>
          </div>
          <p className="hint workspace-failure-hint">{t("请检查服务器地址、端口和登录配置，确认网络可达。如需使用 VPN，请确认 VPN 已连接。")}</p>
          <form className="workspace-failure-actions" onSubmit={(event) => {
            event.preventDefault();
            connectWithPassword();
          }}>
            {!login && (!authMode || authMode === 'password') && <label className="field">
              <span className="field-label">{t("登录密码")}</span>
              <input className="input" type="password" autoComplete="off"
                placeholder={authMode ? t("登录密码") : t("该机器的登录密码（留空则尝试用已绑定的密钥）")}
                value={password} onChange={(event) => setPassword(event.target.value)} />
            </label>}
            <button type="submit" className="btn btn-primary">{t("重试连接")}</button>
          </form>
        </section>
      </div>
    );
  }

  const terminalTabsBelow = bodyLayout === 'stacked';
  const fileTabs = tabs.filter(({ kind }) => kind === 'file');
  const terminalConnection = activeTerminal && terminalStatuses[activeTerminal.id];
  const terminalStopped = terminalConnection?.status === 'closed' || terminalConnection?.status === 'error';
  const reconnect = () => {
    if (!connected) {
      connectWithPassword();
    } else if (activeTerminal) {
      const { id } = activeTerminal;
      reportTerminalStatus(id, 'connecting', '');
      setTerminalCommand((current) => current?.id === id ? undefined : current);
      setTerminalRestarts((current) => ({ ...current, [id]: (current[id] ?? 0) + 1 }));
    }
  };
  const renderTabs = (items: Tab[], showAddTerminal: boolean, label = t("工作台标签"), pane?: TerminalPane) => (
    <div className="ws-tabs" role="group" aria-label={label}>
      {items.map((t) => {
        const connection = terminalStatuses[t.id];
        const status = connection?.status ?? 'connecting';
        const statusLabel = translate(terminalStatusLabels[status]);
        return (
          <div
            key={t.id}
            className={`ws-tab ${t.id === (pane === undefined ? visibleTerminalId : paneSelections[pane]) || (fileVisible && t.id === activeFile?.id) ? 'active' : ''}`}
            onClick={() => selectTab(t)}
            onContextMenu={event => { if (t.kind === 'file') showFileTabMenu(event, t, items); }}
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
              {t.kind === 'file' && t.dirty && <span className="ws-dirty" role="img"
                aria-label={translate("未保存")} title={translate("未保存")} />}
              {t.kind === 'file' ? t.name : translate('终端 {0}', t.number)}
            </span>
            <span
              className="ws-tab-close"
              onClick={(e) => {
                e.stopPropagation();
                if (t.kind === 'file') requestCloseFiles([t.instance]);
                else closeTab(t.id);
              }}
            >
              ×
            </span>
          </div>
        );
      })}
      {showAddTerminal && (
        <button type="button" className="ws-tab-add" onClick={() => addTerminal(true, pane)} title={t("新建终端标签")}>
          ＋
        </button>
      )}
    </div>
  );

  return (<>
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
          <div className="workspace-sub">
            <CopyButton text={info.host} hint={t("复制 IP")} iconOnly />
            <span className="workspace-host" title={info.host}>{info.host}</span>
            <span className="workspace-auth" title={t(info.authMethod + "登录")}>
              {t(info.authMethod + "登录")}
            </span>
          </div>
        </div>
        {connected && <FileTree
          key={info.workspaceId}
          serverId={server.id}
          workspaceId={info.workspaceId}
          homeDir={info.homeDir}
          activeFilePath={fileVisible && activeFile?.kind === 'file' ? activeFile.path : undefined}
          aiSource={aiSource}
          aiAccount={info.user}
          diagnosticRequest={diagnosticRequest?.kind === 'file' && diagnosticRequest.workspaceId === info.workspaceId ? diagnosticRequest : undefined}
          onNavigate={async (path) => {
            await Workspace.SetDefaultPath(server.id, path);
            await onDefaultPathChange();
          }}
          onOpenFile={(p, n) => void openFile(p, n)}
          onNotify={onNotify}
          hasTerminal={Boolean(activeTerminal)}
          onTerminalDirectory={openTerminalDirectory}
          onPathChange={updateOpenPaths}
          onCreateSyncTask={onCreateSyncTask}
          onTransferQueued={() => {
            selectSidebarTab('transfers');
            onWorkspaceSidebarVisibilityChange(true);
          }}
        />}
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
          {terminalSplit && !visibleTerminalId && activeTerminal
            ? renderTabs([...fileTabs, activeTerminal], false)
            : terminalTabsBelow || terminalSplit
            ? renderTabs(fileTabs, false, t("文件标签"))
            : renderTabs(tabs, true)}
          <div className="ws-command-tools">
            <button type="button" className="btn btn-ghost btn-sm" disabled={!connected} onClick={() => {
              setCodexDialogWorkspace(info.workspaceId);
              setCodexInstallOpen(true);
            }}>{codexInstallingWorkspace === info.workspaceId ? t("Codex 安装中…") : t("安装 Codex")}</button>
            <button type="button" className="btn btn-ghost btn-sm" disabled={!connected} onClick={() => setDockerInstallOpen(true)}>{t("安装 Docker")}</button>
            <button type="button" className="btn btn-ghost btn-sm" onClick={onOpenContainers}>{t("查看容器")}</button>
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
            className="workspace-sidebar-toggle"
            type="button"
            aria-label={sidebarToggleLabel}
            aria-controls={workspaceSidebarOpen ? sidebarId : undefined}
            aria-expanded={workspaceSidebarOpen}
            title={sidebarToggleLabel}
            onClick={() => onWorkspaceSidebarVisibilityChange(!workspaceSidebarOpen)}
          >
            <span className="ws-layout-icon workspace-sidebar-icon" aria-hidden="true" />
          </button>
        </div>

        {(!connected || (visibleTerminalId && terminalStopped)) && (
          <div className="workspace-reconnection">
            {connecting && auth.challenge ? (
              <ConnectionChallenge key={auth.challenge.id} challenge={auth.challenge} answer={auth.answer} />
            ) : (
              <form onSubmit={(event) => { event.preventDefault(); reconnect(); }}>
                <span role="status" className="workspace-reconnection-message">
                  {connecting ? <span className="workspace-reconnecting-status"><span className="workspace-connecting-icon" aria-hidden="true" />{t("正在重新连接…")}</span> : (
                    <>{error ? t("重新连接失败") : disconnectReason !== undefined ? t("SSH 连接已断开") : t("终端连接已中断")}
                      {(error || disconnectReason || terminalConnection?.message) && (
                        <small>{error || disconnectReason || terminalConnection?.message}</small>
                      )}
                      {error && <small>{t("请检查服务器地址、端口和登录配置，确认网络可达。如需使用 VPN，请确认 VPN 已连接。")}</small>}
                    </>
                  )}
                </span>
                {!connecting && (
                  <>
                    {error && !login && (!authMode || authMode === 'password') && <input className="input" type="password"
                      aria-label={t("登录密码")} placeholder={t("登录密码")} autoComplete="off"
                      value={password} onChange={(event) => setPassword(event.target.value)} />}
                    <button type="submit" className="btn btn-ghost btn-sm">{connected ? t("重开终端") : t("重新连接")}</button>
                    {connected && <button type="button" className="btn btn-ghost btn-sm"
                      onClick={connectWithPassword}>{t("重新连接 SSH")}</button>}
                  </>
                )}
              </form>
            )}
          </div>
        )}
        <div className={`ws-body ws-body-${bodyLayout}${visiblePaneCount === 1 && splitLayout ? ' ws-body-single-pane' : ''}`}
          style={splitLayout ? {
            '--ws-file-share': `${splitSizes[splitLayout]}fr`,
            '--ws-terminal-share': `${100 - splitSizes[splitLayout]}fr`,
          } as React.CSSProperties : undefined}>
          <div className="ws-file-pane" hidden={!fileVisible}>
            {activeFile?.kind === 'file' ? (
              <div className="ws-editor">
                <div className="ws-editor-bar">
                  <span className="ws-file-path" title={activeFile.path}>
                    {activeFile.path}
                  </span>
                  {!activeFile.imageSrc && <div className="ws-editor-tools" ref={setEditorTools} />}
                  {!activeFile.imageSrc && <button
                    type="button"
                    className="btn btn-primary btn-sm"
                    onClick={() => void saveFile(activeFile)}
                    disabled={!activeFile.dirty || activeFile.remoteChange !== undefined || !connected || !!savingFileId}
                  >
                    {t("保存")}
                  </button>}
                </div>
                {activeFile.remoteChange !== undefined && (
                  <div className="ws-editor-conflict">
                    <span role="alert">{t("服务器上的文件已更新，未保存的草稿已保留。")}</span>
                    <button type="button" className="btn btn-ghost btn-sm" disabled={!connected || !!savingFileId}
                      onClick={() => void reloadChangedFile(activeFile)}>{t("重新载入")}</button>
                    <button type="button" className="btn btn-ghost btn-sm" disabled={!connected || !!savingFileId}
                      onClick={() => void overwriteChangedFile(activeFile)}>{t("用草稿覆盖")}</button>
                  </div>
                )}
                {activeFile.imageSrc ? (
                  <RemoteImagePreview key={activeFile.id} src={activeFile.imageSrc} name={activeFile.name}
                    path={activeFile.path} workspaceId={info.workspaceId} connected={connected}
                    onNavigate={(path, name) => openFile(path, name, activeFile.id)}
                    onClose={() => closeTab(activeFile.id)} />
                ) : activeFile.markdownPreview ? <MarkdownPreview content={activeFile.content} /> : <Suspense fallback={<Loading />}>
                  <RemoteEditor
                    toolbar={editorTools}
                    theme={theme}
                    path={activeFile.path}
                    foldStorageKey={workspaceTabsKey(server.id, info) + '.folds.' + JSON.stringify(activeFile.path)}
                    content={activeFile.content}
                    markdownPreview={activeFile.markdownPreview}
                    onMarkdownPreviewChange={preview => setMarkdownPreview(activeFile.id, preview)}
                    onChange={(c) => updateFileContent(activeFile.id, c)}
                    onSave={() => void saveFile(activeFile)}
                    canSave={activeFile.dirty && activeFile.remoteChange === undefined && connected && !savingFileId}
                  />
                </Suspense>}
              </div>
            ) : null}
          </div>

          {showSplitDivider && (
            <div
              key={bodyLayout}
              className="ws-split-divider"
              role="separator"
              tabIndex={0}
              aria-label={t("调整编辑器与终端的大小")}
              aria-orientation={splitLayout === 'stacked' ? 'horizontal' : 'vertical'}
              aria-valuemin={15}
              aria-valuemax={85}
              aria-valuenow={splitSizes[splitLayout!]}
              onPointerDown={(event) => {
                const divider = event.currentTarget;
                if (!event.isPrimary || event.button !== 0 || !divider.parentElement) return;
                const stacked = splitLayout === 'stacked';
                const extent = stacked
                  ? divider.parentElement.clientHeight - divider.offsetHeight
                  : divider.parentElement.clientWidth - divider.offsetWidth;
                if (extent <= 0) return;
                splitDrag.current = {
                  pointerId: event.pointerId,
                  position: stacked ? event.clientY : event.clientX,
                  size: splitSizes[splitLayout],
                  extent,
                };
                divider.setPointerCapture(event.pointerId);
              }}
              onPointerMove={(event) => {
                const drag = splitDrag.current;
                if (!drag || drag.pointerId !== event.pointerId || !event.currentTarget.hasPointerCapture(event.pointerId)) return;
                const position = splitLayout === 'stacked' ? event.clientY : event.clientX;
                resizeSplit(splitLayout, drag.size + (position - drag.position) * 100 / drag.extent);
              }}
              onLostPointerCapture={() => { splitDrag.current = undefined; }}
              onKeyDown={(event) => {
                const stacked = splitLayout === 'stacked';
                const decrease = event.key === (stacked ? 'ArrowUp' : 'ArrowLeft');
                if (!decrease && event.key !== (stacked ? 'ArrowDown' : 'ArrowRight')) return;
                event.preventDefault();
                resizeSplit(splitLayout, splitSizes[splitLayout] + (decrease ? -2 : 2));
              }}
            />
          )}
          <div className="ws-terminal-pane" hidden={!visibleTerminalId}>
            {terminalTabsBelow && !terminalSplit && (
              <div className="ws-toolbar">
                {renderTabs(terminalTabs, true, t("终端标签"))}
              </div>
            )}
            <div className={`ws-terminal-sessions ${terminalMaximized ? '' : terminalSplit?.direction ?? ''}`}>
              {terminalTabs.map((tab) => {
                const pane: TerminalPane = terminalSplit?.secondIds.includes(tab.id) ? 1 : 0;
                const visible = terminalSplit && !terminalMaximized ? paneSelections[pane] === tab.id : tab.id === visibleTerminalId;
                return (
                  <div key={tab.id} className="ws-terminal-slot" data-second={pane === 1 || undefined} hidden={!visible}
                    onFocusCapture={(event) => {
                      if (tab.id !== visibleTerminalId && !event.target.closest('.ws-toolbar')) selectTab(tab);
                    }}>
                    {terminalSplit && visible && (
                      <div className="ws-toolbar">
                        {renderTabs(terminalPanes[pane], true, t("终端标签"), pane)}
                        <div className="ws-terminal-pane-controls">
                          <button type="button" aria-pressed={terminalMaximized}
                            aria-label={t(terminalMaximized ? "恢复终端分屏" : "最大化终端")}
                            title={t(terminalMaximized ? "恢复终端分屏" : "最大化终端")}
                            onClick={() => {
                              selectTab(tab);
                              setMaximizedPane(terminalMaximized ? undefined : pane);
                            }}>
                            <svg viewBox="0 0 16 16" aria-hidden="true" fill="none" stroke="currentColor" strokeWidth="1.4">
                              <path d={terminalMaximized ? 'M2 5h3V2m9 3h-3V2m3 9h-3v3m-9-3h3v3' : 'M2 6V2h4m4 0h4v4m0 4v4h-4m-4 0H2v-4'} />
                            </svg>
                          </button>
                          <button type="button" aria-label={t("关闭终端分屏")}
                            title={t("关闭终端分屏")} onClick={() => closeTabs(terminalPanes[pane].map(({ id }) => id))}>
                            <svg viewBox="0 0 16 16" aria-hidden="true" fill="none" stroke="currentColor" strokeWidth="1.4">
                              <path d="m4 4 8 8m0-8-8 8" />
                            </svg>
                          </button>
                        </div>
                      </div>
                    )}
                    <Suspense fallback={<Loading />}>
                      <TerminalPanel
                        key={`${info.workspaceId}:${terminalRestarts[tab.id] ?? 0}`}
                        theme={theme}
                        workspaceId={info.workspaceId}
                        commandLibrary={commandLibrary}
                        aiReference={terminalReference(tab.id, tab.number)}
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
                        onSplit={connected ? (direction) => splitTerminal(tab.id, direction) : undefined}
                      />
                    </Suspense>
                  </div>
                );
              })}
            </div>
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
      </section>
      {workspaceSidebarOpen && (
        <aside className="workspace-right" id={sidebarId} aria-label={t("工作台侧边栏")}>
          <div className="workspace-sidebar-tabs" role="group" aria-label={t("工作台侧边栏")}>
            {sidebarTabs.map(({ id, label }) => (
              <button key={id} type="button" className={`btn btn-sm ${sidebarTab === id ? 'btn-primary' : 'btn-ghost'}`}
                aria-pressed={sidebarTab === id} onClick={() => selectSidebarTab(id)}>{t(label)}</button>
            ))}
          </div>
          {(sidebarTab === 'shortcuts' || sidebarTab === 'history') && (
            <CommandLibraryPanel
              shortcuts={commandLibrary.shortcuts}
              groups={commandLibrary.groups}
              collapsedGroups={commandLibrary.collapsedGroups}
              history={commandLibrary.history}
              historyCounts={commandLibrary.historyCounts}
              onChange={onCommandLibraryChange}
              canSend={canSendCommand}
              view={sidebarTab}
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
              onDeleteHistory={(command) => onCommandLibraryChange((current) => {
                const historyCounts = { ...current.historyCounts };
                delete historyCounts[commandText(command)];
                return { ...current, history: current.history.filter((entry) => entry !== command), historyCounts };
              })}
              onClearHistory={() => onCommandLibraryChange((current) => ({
                ...current, history: [], historyCounts: {},
              }))}
            />
          )}
          <WorkspaceMonitor workspaceId={info.workspaceId} host={info.host}
            diagnosticRequest={diagnosticRequest?.kind === 'monitor' && diagnosticRequest.workspaceId === info.workspaceId ? diagnosticRequest : undefined}
            active={connected && workspaceActive && sidebarTab === 'monitor'} hidden={sidebarTab !== 'monitor'} />
          {sidebarTab === 'transfers' && <TransferQueuePanel active={workspaceActive} />}
          <SponsorCard page={workspaceActive ? 'workspace' : undefined} />
        </aside>
      )}
      {codexDialogWorkspace === info.workspaceId && <CodexInstallDialog key={info.workspaceId} info={info}
        open={workspaceActive && codexInstallOpen} onClose={() => setCodexInstallOpen(false)}
        onInstallingChange={(installing) => setCodexInstallingWorkspace((current) =>
          installing ? info.workspaceId : current === info.workspaceId ? undefined : current)} />}
      {dockerInstallOpen && <DockerInstallDialog info={info} onClose={() => setDockerInstallOpen(false)} />}
      {closingFile && (
        <dialog ref={closeDialog} className="file-action-dialog" aria-label={t("未保存的修改")}
          onCancel={(event) => {
            event.preventDefault();
            if (!saveInProgress.current) setClosingFiles([]);
          }}>
          <header className="modal-head"><h2 className="modal-title">{t("未保存的修改")}</h2></header>
          <div className="modal-body">
            <p>{t("要保存「{0}」的修改吗？", closingFile.name)}</p>
            <div className="file-action-path">{closingFile.path}</div>
            {!connected && <p className="hint">{t("终端未连接")}</p>}
            {closeSaveError && <p className="alert alert-error" role="alert">{closeSaveError}</p>}
            <footer key={closingFile.id} className="modal-footer file-close-actions">
              <button type="button" className="btn btn-ghost" autoFocus disabled={!!savingFileId}
                onClick={() => setClosingFiles([])}>{t("取消")}</button>
              <button type="button" className="btn btn-danger" disabled={!!savingFileId} onClick={() => {
                requestCloseFiles(closingFiles, closingFile.instance);
              }}>{t("不保存并关闭")}</button>
              <button type="button" className="btn btn-primary" disabled={!!savingFileId || (!connected && closingFile.dirty)}
                onClick={async () => {
                  setCloseSaveError('');
                  if (!closingFile.dirty || await saveFile(closingFile, setCloseSaveError)) {
                    requestCloseFiles(closingFiles, closingFile.instance);
                  }
                }}>{savingFileId === closingFile.id ? t("正在保存…") : t("保存并关闭")}</button>
            </footer>
          </div>
        </dialog>
      )}
    </div>
  </>);
}
