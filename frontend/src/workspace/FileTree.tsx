import PageDialog from '../components/PageDialog';
import { useAIReferences, useAIWorkspace } from './AIWorkspace';
import type { AIReference } from './AIWorkspace';
import { diagnostic, t } from '../i18n';
import React, { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { pickSavePath, Workspace } from '../api';
import { EnqueueWorkspaceTransfer, InspectLocalUploadItems, PickLocalUploadItems } from '../../wailsjs/go/main/App';
import UploadDialog from './UploadDialog';
import type { workspace, native } from '../../wailsjs/go/models';
import { ClipboardSetText, EventsOn } from '../../wailsjs/runtime/runtime';
import { fileTreeMenuItems } from './FileTreeMenu';
import { matchesMenuShortcut, useContextMenu } from '../components/ContextMenu';
import ActionMenu from '../components/ActionMenu';
import { FileIcon, FolderIcon, TreeCaretIcon } from '../components/FileIcons';
import type { MenuAction } from './FileTreeMenu';
import type { RemoteEntry } from '../types';
import type { DiagnosticAction } from './diagnosticEvidence';

// Skip known binary formats before requesting content over SFTP.
// Unknown extensions and dotfiles still go through the server-side text check.
const binaryExtension = /\.(?:zip|zipx|rar|7z|tar|tgz|tbz2?|txz|gz|bz2?|xz|lz4?|lzma|zst|br|cab|iso|dmg|deb|rpm|apk|jar|war|ear|pdf|docx?|xlsx?|pptx?|odt|ods|exe|dll|so|dylib|bin|class|pyc|wasm|sqlite3?|db|woff2?|ttf|otf|mp[34]|wav|avi|mov|mkv|webm|flac|ogg|m4a|tiff?|heic|psd)$/i;

interface Props {
  workspaceId: string;
  serverId: string;
  homeDir: string;
  activeFilePath?: string;
  aiSource?: string;
  aiAccount?: string;
  diagnosticRequest?: Extract<DiagnosticAction, { kind: 'file' }>;
  onNavigate(path: string): Promise<void>;
  onOpenFile(path: string, name: string): void;
  onNotify(kind: 'success' | 'error', msg: string): void;
  hasTerminal: boolean;
  onTerminalDirectory(dir: string, create: boolean): void;
  onPathChange(path: string, newPath?: string): void;
  onTransferQueued(): void;
  onCreateSyncTask?(directory: string): void;
}

interface TreeNode {
  path: string;
  name: string;
  isDir: boolean;
  size: number;
  modTime: string;
  isLink: boolean;
}

type FilePrompt = {
  action: 'createFile' | 'createFolder' | 'rename' | 'chmod';
  target: string;
  directory: string;
  title: string;
  value: string;
};

function parentDirectory(path: string): string {
  return path.slice(0, path.lastIndexOf('/')) || '/';
}

function savedDirectory(key: string): string | null {
  try {
    return localStorage.getItem(key);
  } catch {
    return null;
  }
}

function saveDirectory(key: string, path: string) {
  try {
    localStorage.setItem(key, path);
  } catch {
    // 本地存储不可用时仍可浏览目录。
  }
}

const favoritesChanged = 'termferry:directory-favorites';

function readFavorites(key: string): string[] {
  try {
    const paths: unknown = JSON.parse(savedDirectory(key) ?? '[]');
    return Array.isArray(paths) ? paths.filter((path): path is string => typeof path === 'string') : [];
  } catch {
    return [];
  }
}

/** 文件大小友好显示。 */
function fmtSize(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  if (n < 1024 * 1024 * 1024) return `${(n / 1024 / 1024).toFixed(1)} MB`;
  return `${(n / 1024 / 1024 / 1024).toFixed(1)} GB`;
}

/**
 * 远程文件树。
 *
 * 逐级加载：启动时只读树根这一层；点开某个目录时才去读它的下一层，
 * 读到的子节点缓存下来，再次展开不需要重新请求服务器。
 * 这样根目录有几百个条目也只发一次请求，不会出现整棵树反复加载。
 */
export default function FileTree({
  workspaceId,
  serverId,
  homeDir,
  activeFilePath,
  aiSource,
  aiAccount,
  diagnosticRequest,
  onNavigate,
  onOpenFile,
  onNotify,
  hasTerminal,
  onTerminalDirectory,
  onPathChange,
  onTransferQueued,
  onCreateSyncTask,
}: Props) {
  const favoritesKey = 'termferry.file-tree-favorites.' + serverId;
  const home = homeDir || '/';
  const [initialPath] = useState(home);
  // 树根路径（可手动输入跳转到别处）
  const [rootPath, setRootPath] = useState(initialPath);
  const [pathInput, setPathInput] = useState(rootPath);
  // 目录路径 → 子节点（已加载层级的缓存）
  const [children, setChildren] = useState<Record<string, TreeNode[]>>({});
  // 已展开的目录
  const [expanded, setExpanded] = useState<Set<string>>(new Set());
  // 正在加载的目录
  const [loading, setLoading] = useState<Set<string>>(new Set());
  const [filter, setFilter] = useState('');
  const [favorites, setFavorites] = useState(() => readFavorites(favoritesKey));
  const [selectedDirectory, setSelectedDirectory] = useState<string>();
  const currentFavorite = selectedDirectory !== undefined && favorites.includes(selectedDirectory);
  const openContextMenu = useContextMenu();

  const [copied, setCopied] = useState<TreeNode>();
  const [prompt, setPrompt] = useState<FilePrompt>();
  const [uploadTarget, setUploadTarget] = useState<string>();
  const [dropUpload, setDropUpload] = useState<{ directory: string; items: native.LocalUploadItem[] }>();
  const [dropDirectory, setDropDirectory] = useState<string>();
  const dropDialog = useRef<HTMLDialogElement>(null);
  const [selectedPaths, setSelectedPaths] = useState<string[]>([]);
  const selectionAnchor = useRef<string>();
  const [focusedPath, setFocusedPath] = useState<string>();
  const treeRef = useRef<HTMLDivElement>(null);
  const [deletion, setDeletion] = useState<{ paths: string[]; checked: string[]; force: boolean }>();
  const [promptError, setPromptError] = useState('');
  const [busy, setBusy] = useState(false);
  const busyRef = useRef(false);
  const promptRef = useRef<HTMLDialogElement>(null);
  const notifyRef = useRef(onNotify);
  notifyRef.current = onNotify;
  const rootNodes = children[rootPath] ?? [];
  const navigationRequest = useRef(0);
  const navigationInFlight = useRef(false);
  const hasNavigated = useRef(false);
  const [loadingInitialPath, setLoadingInitialPath] = useState(true);

  useEffect(() => {
    const syncFavorites = (event: Event) => {
      const update = (event as CustomEvent<{ key: string; paths: string[] }>).detail;
      if (update.key === favoritesKey) setFavorites(update.paths);
    };
    window.addEventListener(favoritesChanged, syncFavorites);
    return () => window.removeEventListener(favoritesChanged, syncFavorites);
  }, [favoritesKey]);

  const updateFavorites = (paths: string[]) => {
    saveDirectory(favoritesKey, JSON.stringify(paths));
    window.dispatchEvent(new CustomEvent(favoritesChanged, { detail: { key: favoritesKey, paths } }));
  };

  useEffect(() => {
    if (promptRef.current && !promptRef.current.open) promptRef.current.showModal();
  }, [Boolean(deletion)]);

  const loadDir = useCallback(
    async (path: string, reportError: (message: string) => void = (message) => notifyRef.current('error', message)): Promise<TreeNode[] | null> => {
      try {
        const list = await Workspace.ListDir(workspaceId, path);
        return list.map((e: RemoteEntry) => ({
          path: e.path,
          name: e.name,
          isDir: e.isDir,
          size: e.size,
          modTime: e.modTime,
          isLink: e.isLink,
        }));
      } catch (err) {
        reportError(diagnostic(err));
        return null;
      }
    },
    [workspaceId],
  );

  // 文件列表与终端使用服务器配置中的同一个默认目录。
  useEffect(() => {
    let alive = true;
    const reportError = (message: string) => {
      if (alive && !hasNavigated.current) notifyRef.current('error', message);
    };
    void (async () => {
      await Promise.resolve();
      if (!alive) return;
      const entries = await loadDir(initialPath, reportError);
      if (!alive || hasNavigated.current) return;
      if (entries) setChildren((cur) => ({ ...cur, [initialPath]: entries }));
      setLoadingInitialPath(false);
    })();
    return () => {
      alive = false;
      navigationRequest.current++;
    };
  }, [initialPath, loadDir]);

  const navigateDirectory = async (path: string) => {
    if (navigationInFlight.current) return;
    navigationInFlight.current = true;
    try {
      const request = ++navigationRequest.current;
      const entries = await loadDir(path, (message) => {
        if (request === navigationRequest.current) notifyRef.current('error', message);
      });
      if (!entries || request !== navigationRequest.current) return;
      await onNavigate(path);
      if (request !== navigationRequest.current) return;
      hasNavigated.current = true;
      setLoadingInitialPath(false);
      setChildren((cur) => ({ ...cur, [path]: entries }));
      setRootPath(path);
      setPathInput(path);
      setExpanded(new Set());
      setSelectedPaths([]);
      selectionAnchor.current = undefined;
      setFocusedPath(undefined);
      setSelectedDirectory(undefined);
    } catch (error) {
      notifyRef.current('error', diagnostic(error));
    } finally {
      navigationInFlight.current = false;
    }
  };

  const lastDiagnostic = useRef<DiagnosticAction>();
  useEffect(() => {
    if (!diagnosticRequest || lastDiagnostic.current === diagnosticRequest ||
        diagnosticRequest.workspaceId !== workspaceId) return;
    const request = ++navigationRequest.current;
    let active = true;
    void (async () => {
      await Promise.resolve();
      if (!active || request !== navigationRequest.current) return;
      const entries = await loadDir(diagnosticRequest.directory, message => {
        if (active && request === navigationRequest.current) notifyRef.current('error', message);
      });
      if (!active || request !== navigationRequest.current) return;
      lastDiagnostic.current = diagnosticRequest;
      if (!entries) return;
      hasNavigated.current = true;
      setLoadingInitialPath(false);
      setChildren(current => ({ ...current, [diagnosticRequest.directory]: entries }));
      setRootPath(diagnosticRequest.directory);
      setPathInput(diagnosticRequest.directory);
      setFilter('');
      setExpanded(new Set());
      const match = entries.find(entry => entry.path === diagnosticRequest.path && !entry.isLink);
      setSelectedPaths(match ? [match.path] : []);
      setFocusedPath(match?.path);
      setSelectedDirectory(match?.isDir ? match.path : undefined);
      selectionAnchor.current = match?.path;
      if (diagnosticRequest.path && !match) notifyRef.current('error', t('证据文件已移动或不可用。'));
      if (match) requestAnimationFrame(() => {
        treeRef.current?.querySelector('[aria-selected="true"]')?.scrollIntoView({ block: 'nearest' });
      });
    })();
    return () => { active = false; };
  }, [diagnosticRequest, workspaceId, loadDir]);

  // Follow tab changes once. Subsequent manual selection and filtering stay independent.
  const revealRequest = useRef(0);
  useEffect(() => {
    if (!activeFilePath || loadingInitialPath || !activeFilePath.startsWith('/')) return;
    const request = ++revealRequest.current;
    const navigation = navigationRequest.current;
    const current = () => request === revealRequest.current && navigation === navigationRequest.current;
    const parent = parentDirectory(activeFilePath);
    const inside = activeFilePath.startsWith(rootPath === '/' ? '/' : rootPath + '/');
    const root = inside ? rootPath : parent;
    const ancestors: string[] = [];
    for (let dir = parent; dir !== root && dir !== '/'; dir = parentDirectory(dir)) {
      ancestors.unshift(dir);
    }
    let frame = 0;
    void (async () => {
      const loaded: Record<string, TreeNode[]> = {};
      const route = [root, ...ancestors, activeFilePath];
      for (let i = 0; i < route.length - 1; i++) {
        const dir = route[i];
        const containsNext = (node: TreeNode) => node.path === route[i + 1];
        if (children[dir]?.some(containsNext)) continue;
        const entries = await loadDir(dir, () => {});
        if (!current() || !entries?.some(containsNext)) return;
        loaded[dir] = entries;
      }
      if (!current()) return;
      if (Object.keys(loaded).length) setChildren(previous => ({ ...previous, ...loaded }));
      if (!inside) {
        // Revealing a tab must not change the server's default directory.
        setRootPath(root);
        setPathInput(root);
      }
      setExpanded(previous => new Set([...(inside ? previous : []), ...ancestors]));
      const query = filter.trim().toLowerCase();
      if (query && route.slice(1).some(path => !path.slice(path.lastIndexOf('/') + 1).toLowerCase().includes(query))) {
        setFilter('');
      }
      setSelectedDirectory(undefined);
      setSelectedPaths([activeFilePath]);
      setFocusedPath(activeFilePath);
      selectionAnchor.current = activeFilePath;
      frame = requestAnimationFrame(() => {
        if (current()) treeRef.current?.querySelector('[aria-selected="true"]')?.scrollIntoView({ block: 'nearest' });
      });
    })();
    return () => {
      revealRequest.current++;
      cancelAnimationFrame(frame);
    };
  }, [activeFilePath, loadingInitialPath, loadDir]);

  // 展开 / 收起目录
  const toggle = async (node: TreeNode) => {
    if (!node.isDir) return;
    if (expanded.has(node.path)) {
      setExpanded((cur) => {
        const next = new Set(cur);
        next.delete(node.path);
        return next;
      });
      return;
    }

    setLoading((cur) => new Set(cur).add(node.path));
    if (!children[node.path]) {
      // 只有第一次展开才请求服务器，之后用缓存
      const loaded = await loadDir(node.path);
      if (loaded) setChildren((cur) => ({ ...cur, [node.path]: loaded }));
    }
    setExpanded((cur) => new Set(cur).add(node.path));
    setLoading((cur) => {
      const next = new Set(cur);
      next.delete(node.path);
      return next;
    });
  };

  // Enter 切换目录或打开文件，文件双击沿用相同的类型检查。
  const activate = (node: TreeNode) => {
    if (node.isDir) {
      void toggle(node);
    } else if (!binaryExtension.test(node.name)) {
      onOpenFile(node.path, node.name);
    }
  };

  const refresh = async (directory: string) => {
    const entries = await loadDir(directory);
    if (entries) setChildren((cur) => ({ ...cur, [directory]: entries }));
  };

  useEffect(() => EventsOn('workspace:transfer', (job: workspace.WorkspaceTransfer) => {
    if (job.workspaceId !== workspaceId || job.status !== 'completed' || job.direction !== 'upload') return;
    void loadDir(job.remotePath).then((entries) => {
      if (entries) setChildren((current) => ({ ...current, [job.remotePath]: entries }));
    });
  }), [workspaceId, loadDir]);

  const run = async (operation: () => Promise<void>, showError = (message: string) => onNotify('error', message)) => {
    if (busyRef.current) return;
    busyRef.current = true;
    setBusy(true);
    try {
      await operation();
    } catch (err) {
      showError(diagnostic(err));
    } finally {
      busyRef.current = false;
      setBusy(false);
    }
  };

  const enqueueUploads = async (directory: string, items: { path: string; folder: boolean }[]) => {
    const errors: string[] = [];
    let queued = 0;
    for (const { path, folder } of items) {
      try {
        await EnqueueWorkspaceTransfer(workspaceId, 'upload', path, directory, folder);
        queued++;
      } catch (error) {
        errors.push(path + ' · ' + diagnostic(error));
      }
    }
    if (queued) {
      onTransferQueued();
      onNotify('success', t("已加入传输队列"));
    }
    if (errors.length) onNotify('error', errors.join('\n'));
  };

  useEffect(() => {
    const tree = treeRef.current;
    if (!tree) return;
    const receive = (event: Event) => {
      const target = (event.target as HTMLElement).closest<HTMLElement>('[data-upload-directory]');
      const directory = target?.dataset.uploadDirectory;
      setDropDirectory(undefined);
      if (!directory || busyRef.current || dropUpload || uploadTarget !== undefined || prompt || deletion) return;
      const paths = (event as CustomEvent<string[]>).detail;
      void run(async () => {
        const items = await InspectLocalUploadItems(paths);
        if (items.length) setDropUpload({ directory, items });
      });
    };
    tree.addEventListener('termferry:local-upload-drop', receive);
    return () => tree.removeEventListener('termferry:local-upload-drop', receive);
  });

  useEffect(() => {
    if (dropUpload && !dropDialog.current?.open) dropDialog.current?.showModal();
  }, [dropUpload]);

  const updatePaths = (target: string, directory: string, newPath?: string) => {
    onPathChange(target, newPath);
    const matches = (p: string) => p === target || p.startsWith(target + '/');
    setSelectedDirectory((current) => current && matches(current)
      ? newPath ? newPath + current.slice(target.length) : undefined : current);
    const savedFavorites = readFavorites(favoritesKey);
    if (savedFavorites.some(matches)) {
      updateFavorites([...new Set(savedFavorites.flatMap((path) =>
        matches(path) ? (newPath ? [newPath + path.slice(target.length)] : []) : [path],
      ))]);
    }
    setChildren((cur) => Object.fromEntries(Object.entries(cur).filter(([p]) => !matches(p))));
    setExpanded((cur) => new Set([...cur].filter((p) => !matches(p))));
    setCopied((cur) => cur && matches(cur.path)
      ? newPath ? { ...cur, path: newPath + cur.path.slice(target.length) } : undefined
      : cur);
    setSelectedPaths((current) => current.filter((p) => !matches(p)));
  };

  const submitDeletion = () => run(async () => {
    if (!deletion?.checked.length) return;
    setPromptError('');
    const targets = deletion.checked.filter((target) =>
      !deletion.checked.some((parent) => parent !== target && target.startsWith(parent + '/')));
    const remaining = new Set(deletion.paths);
    const failed: string[] = [];
    const directories = new Set<string>();
    for (const target of targets) {
      const directory = parentDirectory(target);
      directories.add(directory);
      try {
        await Workspace.FileAction(workspaceId, deletion.force ? 'forceDelete' : 'delete', target, '');
        updatePaths(target, directory);
        for (const item of remaining) {
          if (item === target || item.startsWith(target + '/')) remaining.delete(item);
        }
      } catch (error) {
        failed.push(target + ' · ' + diagnostic(error));
      }
    }
    await Promise.all([...directories].map(refresh));
    if (failed.length) {
      setDeletion({ ...deletion, paths: [...remaining], checked: deletion.checked.filter((target) => remaining.has(target)) });
      setPromptError(failed.join('\n'));
    } else {
      setDeletion(undefined);
      onNotify('success', t("{0}完成", t("删除")));
    }
  }, setPromptError);

  const submit = (operation: FilePrompt) => run(async () => {
    setPromptError('');
    await Workspace.FileAction(workspaceId, operation.action, operation.target, operation.value);
    setPrompt(undefined);
    if (operation.action === 'rename') {
      updatePaths(operation.target, operation.directory, operation.directory.replace(/\/$/, '') + '/' + operation.value);
    }
    await refresh(operation.directory);
    if (operation.action === 'createFile' || operation.action === 'createFolder') {
      setExpanded((cur) => new Set(cur).add(operation.directory));
    }
    onNotify('success', t("{0}完成", operation.title));
  }, setPromptError);

  const handleMenu = (action: MenuAction, entry?: TreeNode) => {
    setPromptError('');
    const directory = entry ? (entry.isDir ? entry.path : parentDirectory(entry.path)) : rootPath;
    switch (action) {
      case 'refresh':
        void run(async () => {
          await refresh(directory);
          if (entry?.isDir) setExpanded((cur) => new Set(cur).add(directory));
        });
        break;
      case 'createFile':
      case 'createFolder':
        setPrompt({ action, target: directory, directory, title: action === 'createFile' ? t("新建文件") : t("新建文件夹"), value: '' });
        break;
      case 'rename':
      case 'chmod':
        if (entry) {
          setPrompt({
            action,
            target: entry.path,
            directory: parentDirectory(entry.path),
            title: action === 'rename' ? t("重命名") : t("修改权限"),
            value: action === 'rename' ? entry.name : '',
          });
        }
        break;
      case 'delete':
        if (entry) {
          const paths = selectedPaths.includes(entry.path) ? selectedPaths : [entry.path];
          setDeletion({ paths, checked: paths, force: true });
        }
        break;
      case 'copy':
        if (entry) {
          setCopied(entry);
          onNotify('success', t("已复制 ") + entry.name);
        }
        break;
      case 'paste':
        if (copied) void run(async () => {
          await Workspace.FileAction(workspaceId, 'copy', copied.path, directory);
          await refresh(directory);
          if (entry?.isDir) setExpanded((cur) => new Set(cur).add(directory));
          onNotify('success', t("已粘贴到 ") + directory);
        });
        break;
      case 'copyName':
      case 'copyPath':
        void run(async () => {
          const value = action === 'copyName' ? entry?.name : entry?.path ?? rootPath;
          if (!value) return;
          if (await ClipboardSetText(value) === false) throw new Error(t("无法写入系统剪贴板"));
          onNotify('success', t("已复制到系统剪贴板"));
        });
        break;
      case 'upload':
        void run(async () => {
          const items = await PickLocalUploadItems(t('上传文件和文件夹到 {0}', directory));
          // Platforms without a native mixed picker return null. Cancel returns [].
          if (items === null) setUploadTarget(directory);
          else if (items.length) await enqueueUploads(directory, items);
        });
        break;
      case 'download':
        if (entry) void run(async () => {
          const localPath = await pickSavePath(entry.name);
          if (!localPath) return;
          if (entry.isDir && entry.isLink) throw new Error(t("请打开链接指向的目录后下载"));
          await EnqueueWorkspaceTransfer(workspaceId, 'download', localPath, entry.path, entry.isDir);
          onTransferQueued();
          onNotify('success', t("已加入传输队列"));
        });
        break;
      case 'cd':
      case 'newTerminal':
        onTerminalDirectory(directory, action === 'newTerminal');
        break;
      case 'enterDirectory':
        void navigateDirectory(directory);
        break;
      case 'createSyncTask':
        onCreateSyncTask?.(directory);
        break;
    }
  };

  const keyword = filter.trim().toLowerCase();
  const visibleRows = useMemo(() => {
    const rows: { node: TreeNode; depth: number; showLoading: boolean }[] = [];
    const append = (directory: string, depth: number) => {
      const entries = (children[directory] ?? []).filter((node) => node.name.toLowerCase().includes(keyword));
      for (const node of entries) {
        const row = { node, depth, showLoading: false };
        rows.push(row);
        if (node.isDir && expanded.has(node.path)) {
          const previousCount = rows.length;
          append(node.path, depth + 1);
          row.showLoading = rows.length === previousCount && loading.has(node.path);
        }
      }
    };
    append(rootPath, 0);
    return rows;
  }, [children, expanded, keyword, loading, rootPath]);
  const ai = useAIWorkspace();
  function fileReference(path: string, directory: boolean): AIReference {
    const kind = directory ? 'directory' : 'file';
    return {
      id: JSON.stringify([workspaceId, kind, path]), kind, name: path,
      source: aiSource ?? '', workspaceId,
      grant: directory && aiAccount ? { kind: 'remote_directory', workspaceId, serverId, account: aiAccount,
        resourceId: path, connectionId: '', database: '', schema: '' } : undefined,
    };
  }
  useAIReferences(aiSource ? [
    fileReference(rootPath, true),
    ...visibleRows.map(({ node }) => fileReference(node.path, node.isDir)),
  ] : []);
  const visiblePaths = useMemo(() => new Set(visibleRows.map(({ node }) => node.path)), [visibleRows]);
  const selectedPathSet = useMemo(() => new Set(selectedPaths), [selectedPaths]);
  const tabStop = focusedPath && visiblePaths.has(focusedPath) ? focusedPath : visibleRows[0]?.node.path;

  useLayoutEffect(() => {
    setSelectedPaths((current) => current.every((path) => visiblePaths.has(path))
      ? current : current.filter((path) => visiblePaths.has(path)));
    setSelectedDirectory((current) => current && visiblePaths.has(current) ? current : undefined);
    if (selectionAnchor.current && !visiblePaths.has(selectionAnchor.current)) selectionAnchor.current = undefined;
  }, [visiblePaths]);

  const selectNode = (node: TreeNode, mode: 'single' | 'toggle' | 'range', fallbackAnchor = node.path) => {
    revealRequest.current++;
    if (mode === 'range') {
      const anchor = selectionAnchor.current && visiblePaths.has(selectionAnchor.current)
        ? selectionAnchor.current : fallbackAnchor;
      selectionAnchor.current = anchor;
      const start = visibleRows.findIndex(({ node }) => node.path === anchor);
      const end = visibleRows.findIndex(({ node: row }) => row.path === node.path);
      setSelectedPaths(visibleRows.slice(Math.min(start, end), Math.max(start, end) + 1).map(({ node: row }) => row.path));
      setSelectedDirectory(node.isDir ? node.path : undefined);
      return;
    }
    selectionAnchor.current = node.path;
    const removing = mode === 'toggle' && selectedPaths.includes(node.path);
    setSelectedDirectory(node.isDir && !removing ? node.path : undefined);
    setSelectedPaths(mode === 'single' ? [node.path]
      : removing ? selectedPaths.filter((path) => path !== node.path) : [...selectedPaths, node.path]);
  };

  const menuItems = (node?: TreeNode) => [...fileTreeMenuItems({
    entry: Boolean(node),
    directory: node?.isDir ?? true,
    canPaste: Boolean(copied),
    hasTerminal,
    canCreateSyncTask: !!onCreateSyncTask,
  }, (action) => handleMenu(action, node)), ...(ai && aiSource ? [[{
    label: t('添加到 AI 引用'), run: () => ai.attach(fileReference(node?.path ?? rootPath, node?.isDir ?? true)),
  }]] : [])];

  const showFileMenu = (event: React.MouseEvent<HTMLElement>, node?: TreeNode) => {
    event.preventDefault();
    event.stopPropagation();
    if (busy) return;
    event.currentTarget.focus({ preventScroll: true });
    openContextMenu(event, t("远程文件操作"), menuItems(node));
  };

  const handleShortcut = (event: React.KeyboardEvent<HTMLElement>, node?: TreeNode) => {
    if (event.target !== event.currentTarget || busyRef.current || prompt || deletion || event.nativeEvent.isComposing) return;
    const modifier = event.metaKey || event.ctrlKey;
    const consume = () => {
      event.preventDefault();
      event.stopPropagation();
    };
    if (!event.altKey && modifier && !event.shiftKey && event.key.toLowerCase() === 'a' && visibleRows.length) {
      consume();
      selectionAnchor.current = node?.path ?? visibleRows[0].node.path;
      setSelectedPaths(visibleRows.map(({ node }) => node.path));
      return;
    }
    if (!event.altKey && node) {
      if (event.key === 'ArrowUp' || event.key === 'ArrowDown') {
        consume();
        const index = visibleRows.findIndex(({ node: row }) => row.path === node.path);
        const nextIndex = index + (event.key === 'ArrowDown' ? 1 : -1);
        const next = visibleRows[nextIndex]?.node;
        if (next) {
          if (!modifier) selectNode(next, event.shiftKey ? 'range' : 'single', node.path);
          treeRef.current?.querySelectorAll<HTMLElement>('[role="treeitem"]')[nextIndex]?.focus();
        }
        return;
      }
      if (!event.shiftKey && event.key === ' ') {
        consume();
        selectNode(node, 'toggle');
        return;
      }
      if (!modifier && !event.shiftKey && event.key === 'Enter' && !event.repeat) {
        consume();
        selectNode(node, 'single');
        activate(node);
        return;
      }
    }
    const item = menuItems(node).flat().find(({ disabled, shortcut }) =>
      !disabled && shortcut && matchesMenuShortcut(event, shortcut));
    if (!item) return;
    consume();
    void item.run();
  };

  const renderNode = ({ node, depth, showLoading }: typeof visibleRows[number]): React.ReactNode => {
    const isOpen = expanded.has(node.path);
    const isLoading = loading.has(node.path);
    const selected = selectedPathSet.has(node.path);

    return (
      <React.Fragment key={node.path}>
        <div
          className="tree-row" data-selected={selected || undefined}
          data-upload-directory={node.isDir ? node.path : parentDirectory(node.path)}
          data-upload-hover={node.isDir && dropDirectory === node.path || undefined}
          role="treeitem" aria-selected={selected} aria-level={depth + 1}
          aria-expanded={node.isDir ? isOpen : undefined}
          tabIndex={tabStop === node.path ? 0 : -1}
          onFocus={() => setFocusedPath(node.path)}
          onKeyDown={(event) => handleShortcut(event, node)}
          style={{ paddingLeft: 8 + depth * 14 }}
          onClick={(event) => {
            event.currentTarget.focus({ preventScroll: true });
            const modified = event.metaKey || event.ctrlKey;
            selectNode(node, event.shiftKey ? 'range' : modified ? 'toggle' : 'single');
            if (node.isDir && !isLoading && event.detail <= 1 && !modified && !event.shiftKey && !event.altKey) {
              void toggle(node);
            }
          }}
          onDoubleClick={(event) => {
            if (event.shiftKey || event.metaKey || event.ctrlKey || event.altKey) return;
            if (!node.isDir) return activate(node);
            // The first click may have collapsed a previously open directory.
            if (!isOpen && !isLoading) void toggle(node);
            onTerminalDirectory(node.path, !hasTerminal);
          }}
          onContextMenu={(event) => {
            if (!selected) selectNode(node, 'single');
            else setSelectedDirectory(node.isDir ? node.path : undefined);
            showFileMenu(event, node);
          }}
          title={`${node.path}${node.isDir ? '' : `　${fmtSize(node.size)}　${node.modTime}`}`}
        >
          <span className={`tree-caret ${node.isDir ? '' : 'hidden'}`}
            onDoubleClick={(event) => event.stopPropagation()}>
            {isLoading ? <span className="tree-spinner" /> : <TreeCaretIcon open={isOpen} />}
          </span>
          <span className={`tree-icon ${node.isDir ? 'dir' : 'file'}`}>
            {node.isDir ? <FolderIcon /> : <FileIcon />}
          </span>
          <span className="tree-name">{node.name}</span>
          {!node.isDir && <span className="tree-size">{fmtSize(node.size)}</span>}
        </div>

        {showLoading && (
          <div className="tree-row tree-row-hint" role="presentation" style={{ paddingLeft: 34 + depth * 14 }}>
            {t("加载中…")}
          </div>
        )}
      </React.Fragment>
    );
  };

  return (
    <div className="file-tree">
      <div className="tree-toolbar">
        <input
          className="input input-sm"
          placeholder={t("过滤当前层")}
          value={filter}
          onChange={(e) => { revealRequest.current++; setFilter(e.target.value); }}
        />
        <button
          className="btn btn-ghost btn-sm"
          title={t("回到根目录")}
          onClick={() => void navigateDirectory('/')}
          disabled={rootPath === '/'}
        >
          /
        </button>
        <button
          className="btn btn-ghost btn-sm"
          title={t("回到主目录")}
          onClick={() => void navigateDirectory(home)}
          disabled={rootPath === home}
        >
          ⌂
        </button>
        <button type="button" className="btn btn-ghost btn-sm tree-icon-button" title={t("刷新当前目录")}
          aria-label={t("刷新当前目录")} disabled={busy || loadingInitialPath} onClick={() => handleMenu('refresh')}>
          <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
            <path d="M20 4v5h-5M19.6 9A8 8 0 1 0 20 14" />
          </svg>
        </button>
        <div className="tree-favorites">
          <button type="button" className="btn btn-ghost btn-sm tree-icon-button"
            aria-label={t("收藏选中目录")} aria-pressed={currentFavorite}
            title={selectedDirectory ? t(currentFavorite ? "取消收藏「{0}」" : "收藏「{0}」", selectedDirectory) : t("请先选择一个目录")}
            disabled={loadingInitialPath || !selectedDirectory} onClick={() => {
              if (!selectedDirectory) return;
              updateFavorites(currentFavorite
                ? favorites.filter((path) => path !== selectedDirectory)
                : [...favorites, selectedDirectory]);
            }}>
            <svg width="14" height="14" viewBox="0 0 24 24" fill={currentFavorite ? 'currentColor' : 'none'}
              stroke="currentColor" strokeWidth="2" strokeLinejoin="round" aria-hidden="true">
              <path d="M12 21S3 15.5 3 9.4C3 4.9 8.6 3 12 7c3.4-4 9-2.1 9 2.4C21 15.5 12 21 12 21Z" />
            </svg>
          </button>
          <ActionMenu label={t("收藏目录")} icon={
            <svg width="14" height="14" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
              <circle cx="5" cy="12" r="1.8" /><circle cx="12" cy="12" r="1.8" /><circle cx="19" cy="12" r="1.8" />
            </svg>
          }>
            {favorites.length === 0 && <div className="tree-favorites-empty">{t("暂无收藏目录")}</div>}
            {favorites.map((path) => (
              <button type="button" key={path} title={path} onClick={() => void navigateDirectory(path)}>{path}</button>
            ))}
          </ActionMenu>
        </div>
      </div>

      <div className="tree-path">
        <input
          className="tree-path-input"
          value={pathInput}
          spellCheck={false}
          onChange={(e) => setPathInput(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === 'Enter') {
              const p = e.currentTarget.value.trim();
              if (p) {
                void navigateDirectory(p);
              }
            }
          }}
          title={t("输入路径后回车可跳转到该目录")}
        />
      </div>

      <div className="tree-scroll" ref={treeRef} tabIndex={visibleRows.length ? -1 : 0}
        data-upload-directory={rootPath}
        data-upload-hover={dropDirectory === rootPath || undefined}
        onDragOver={event => {
          if (!event.dataTransfer.types.includes('Files') || busyRef.current) return;
          event.preventDefault();
          event.dataTransfer.dropEffect = 'copy';
          const directory = (event.target as HTMLElement).closest<HTMLElement>('[data-upload-directory]')?.dataset.uploadDirectory;
          setDropDirectory(directory);
        }}
        onDragLeave={event => {
          if (!(event.relatedTarget instanceof Node) || !event.currentTarget.contains(event.relatedTarget)) setDropDirectory(undefined);
        }}
        onDrop={event => {
          if (event.dataTransfer.types.includes('Files')) event.preventDefault();
          setDropDirectory(undefined);
        }}
        role="tree" aria-label={t("远程文件")} aria-multiselectable="true" onKeyDown={(event) => handleShortcut(event)}
        onContextMenu={(event) => showFileMenu(event)}>
        {loadingInitialPath && rootNodes.length === 0 && <div className="tree-hint">{t("加载中…")}</div>}
        {!loadingInitialPath && visibleRows.length === 0 && (
          <div className="tree-hint">{keyword ? t("没有匹配的文件") : t("（空目录）")}</div>
        )}
        {visibleRows.map(renderNode)}
      </div>

      {uploadTarget !== undefined && <UploadDialog directory={uploadTarget}
        onClose={() => setUploadTarget(undefined)}
        onUpload={items => {
          const target = uploadTarget;
          setUploadTarget(undefined);
          void run(() => enqueueUploads(target, items));
        }} />}
      {dropUpload && <dialog ref={dropDialog} className="file-action-dialog upload-folder-dialog"
        aria-label={t("确认上传")} onCancel={event => { event.preventDefault(); setDropUpload(undefined); }}>
        <div className="modal-head modal-title">{t("确认上传")}</div>
        <div className="modal-body">
          <div className="field-label">{t("目标目录")}</div>
          <div className="file-action-path">{dropUpload.directory}</div>
          <div className="upload-folder-list">
            {dropUpload.items.map(item => <div className="drop-upload-item" key={item.path}>
              <span className="tree-icon">{item.folder ? <FolderIcon /> : <FileIcon />}</span>
              <div>
                <div>{item.name} · {t(item.folder ? "文件夹" : "文件")}</div>
                <div className="drop-upload-source" title={item.path}>{item.path}</div>
              </div>
            </div>)}
          </div>
          <div className="modal-footer">
            <button type="button" className="btn btn-ghost" onClick={() => setDropUpload(undefined)}>{t("取消")}</button>
            <button type="button" className="btn btn-primary" disabled={busy} onClick={() => {
              const { directory, items } = dropUpload;
              setDropUpload(undefined);
              void run(() => enqueueUploads(directory, items));
            }}>{t("上传")} ({dropUpload.items.length})</button>
          </div>
        </div>
      </dialog>}
      {deletion && (
        <dialog ref={promptRef} className="file-action-dialog file-delete-dialog" aria-labelledby="file-delete-title"
          onCancel={(event) => { event.preventDefault(); if (!busy) setDeletion(undefined); }}>
          <form onSubmit={(event) => { event.preventDefault(); void submitDeletion(); }}>
            <span className="file-delete-warning" aria-hidden="true">!</span>
            <div className="file-delete-content">
              <h2 id="file-delete-title">{t("请勾选确认需要删除的项目")}</h2>
              <ul className="file-delete-list">
                {deletion.paths.map((target) => (
                  <li key={target}>
                    <label><input type="checkbox" disabled={busy} checked={deletion.checked.includes(target)}
                      onChange={(event) => setDeletion({ ...deletion, checked: event.target.checked
                        ? [...deletion.checked, target] : deletion.checked.filter((item) => item !== target) })} />
                      <span>{target}</span>
                    </label>
                  </li>
                ))}
              </ul>
              {promptError && <p className="alert alert-error file-delete-error" role="alert">{promptError}</p>}
              <footer className="file-delete-footer">
                <label><input type="checkbox" disabled={busy}
                  checked={deletion.checked.length === deletion.paths.length}
                  ref={(input) => {
                    if (input) input.indeterminate = deletion.checked.length > 0 && deletion.checked.length < deletion.paths.length;
                  }}
                  onChange={(event) => setDeletion({ ...deletion, checked: event.target.checked ? deletion.paths : [] })} />
                  {t("全选")}
                </label>
                <label><input type="checkbox" disabled={busy} checked={deletion.force}
                  onChange={(event) => setDeletion({ ...deletion, force: event.target.checked })} />
                  {t("强制删除（rm -rf）")}
                </label>
                <div className="file-delete-buttons">
                  <button type="button" className="btn btn-ghost" autoFocus disabled={busy}
                    onClick={() => setDeletion(undefined)}>{t("取消")}</button>
                  <button type="submit" className="btn btn-danger-ghost" disabled={busy || !deletion.checked.length}>
                    {busy ? t("处理中…") : t("删除")}
                  </button>
                </div>
              </footer>
            </div>
          </form>
        </dialog>
      )}
      {prompt && (
        <PageDialog className="file-action-dialog" aria-label={prompt.title} onCancel={(event) => {
          event.preventDefault();
          if (!busy) setPrompt(undefined);
        }}>
          <form onSubmit={(event) => {
            event.preventDefault();
            void submit(prompt);
          }}>
            <div className="modal-head modal-title">{prompt.title}</div>
            <div className="modal-body">
              <div className="file-action-path" title={prompt.target}>{prompt.target}</div>
              <label className="field">
                <span className="field-label">{prompt.action === 'chmod' ? t("八进制权限") : t("名称")}</span>
                <input
                  className="input"
                  autoFocus
                  required
                  disabled={busy}
                  value={prompt.value}
                  placeholder={prompt.action === 'chmod' ? t("例如 755 或 0644") : undefined}
                  onChange={(event) => setPrompt({ ...prompt, value: event.target.value })}
                />
              </label>
              {promptError && <p className="alert alert-error" role="alert">{promptError}</p>}
              <div className="modal-footer">
                <button type="button" className="btn btn-ghost" disabled={busy} onClick={() => setPrompt(undefined)}>{t("取消")}</button>
                <button type="submit" className="btn btn-primary" disabled={busy}>
                  {busy ? t("处理中…") : t("确定")}
                </button>
              </div>
            </div>
          </form>
        </PageDialog>
      )}
    </div>
  );
}
