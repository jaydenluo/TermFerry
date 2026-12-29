import { referenceText, useAIReferences, useAIWorkspace } from './AIWorkspace';
import type { AIReference } from './AIWorkspace';
import { diagnostic, t } from '../i18n';
import React, { useEffect, useRef, useState } from 'react';
import { Terminal } from '@xterm/xterm';
import type { ITheme } from '@xterm/xterm';
import { FitAddon } from '@xterm/addon-fit';
import { SearchAddon } from '@xterm/addon-search';
// 必须引入 xterm 的样式表：
// 缺少它时，xterm 内部的辅助 textarea（用于接收输入）会以可见的白框形式
// 出现在终端左上角，同时终端高度算错会把下方的命令面板挤出可视区。
import '@xterm/xterm/css/xterm.css';
import { Workspace } from '../api';
import { copyMenuText, pasteMenuText, useContextMenu } from '../components/ContextMenu';
import { useToast } from '../components/Toast';
import type { Theme } from '../theme';
import { commandRunsOnSend } from './commandLibrary';
import type { CommandLibrary } from './commandLibrary';
import { suggestCommands } from './commandSuggestions';
import { forwardMacShiftIMEInput, windowsTerminalClipboardAction } from './terminalInput';
import './terminalSearch.css';
import { stepTerminalFontSize, terminalFontSizes, useTerminalFontSize } from './terminalAppearance';

const terminalThemes: Record<Theme, ITheme> = {
  light: {
    background: '#f7fafb', foreground: '#182c37', cursor: '#087457',
    selectionBackground: '#c8e9df', black: '#263842', red: '#a92e43',
    green: '#087457', yellow: '#805300', blue: '#215ea2',
    magenta: '#823b8d', cyan: '#006b81', white: '#506471',
    brightBlack: '#62717a', brightRed: '#b5354c', brightGreen: '#157851',
    brightYellow: '#8a5800', brightBlue: '#2365a8', brightMagenta: '#8a4395',
    brightCyan: '#006f84', brightWhite: '#172a35',
  },
  dark: {
    background: '#101010', foreground: '#efefef', cursor: '#7addb5',
    selectionBackground: '#294d46', black: '#344553', red: '#f58b94',
    green: '#75d9a2', yellow: '#edc078', blue: '#83baff',
    magenta: '#d4a3ed', cyan: '#73d5de', white: '#c0d0db',
    brightBlack: '#8a9eae', brightRed: '#ffadb2', brightGreen: '#9aeaba',
    brightYellow: '#ffe2a5', brightBlue: '#b0d1ff', brightMagenta: '#e6bef9',
    brightCyan: '#a7edf0', brightWhite: '#f0f6f9',
  },
};

export type TerminalStatus = 'connecting' | 'ready' | 'closed' | 'error';
export type TerminalSplitDirection = 'side-by-side' | 'stacked';
export type TerminalInjection = { text: string; kind: 'directory' | 'command' };

interface Props {
  tabId: string;
  aiReference?: AIReference;
  onSplit?(direction: TerminalSplitDirection): void;
  onStatusChange(id: string, status: TerminalStatus, message: string): void;
  theme: Theme;
  workspaceId: string;
  injection?: TerminalInjection;
  onInjected?(injection: TerminalInjection, failure?: string): void;
  onCommandSubmitted(command: string): void;
  commandLibrary: CommandLibrary;
}

/** 从可见的 shell 提示符读取已回显的命令，避免记录交互程序的原始按键。 */
function echoedCommand(terminal: Terminal, atCursor = false) {
  const buffer = terminal.buffer.active;
  if (buffer.type !== 'normal') return;
  let start = buffer.baseY + buffer.cursorY;
  while (start > 0 && buffer.getLine(start)?.isWrapped) start--;
  const line = buffer.getLine(start);
  if (!line || line.isWrapped) return;
  const rendered = line.translateToString(false);
  const prompt = rendered.match(/^(?:\[[^\]]+\][#$%]|[^\s]*[@:][^\s]*[#$%]|[^\s]*%|[$#❯➜]) /u);
  if (!prompt) return;
  const cursorRow = buffer.baseY + buffer.cursorY;
  const cursorLine = buffer.getLine(cursorRow);
  if (!cursorLine) return;
  if (atCursor && (cursorLine.translateToString(true, buffer.cursorX).trim() ||
    buffer.getLine(cursorRow + 1)?.isWrapped)) return;
  let text = (atCursor && start === cursorRow ? line.translateToString(false, 0, buffer.cursorX) : rendered)
    .slice(prompt[0].length);
  for (let index = start + 1; buffer.getLine(index)?.isWrapped; index++) {
    text += buffer.getLine(index)?.translateToString(false, 0, atCursor && index === cursorRow ? buffer.cursorX : undefined);
  }
  return { text: atCursor ? text : text.trimEnd(), start };
}

interface Completion {
  input: string;
  commands: string[];
  selected: number;
  style: React.CSSProperties;
}

const terminalToolIcons = {
  copy: 'M8 4h12v15M4 7h12v14H4z',
  paste: 'M9 5H5v16h14V5h-4M9 3h6v5H9zM8 12h8m-8 4h8',
  bottom: 'M12 4v12m-5-5 5 5 5-5M5 20h14',
  clear: 'm4 13 8-8a2 2 0 0 1 3 0l5 5a2 2 0 0 1 0 3l-7 7H9l-5-5a1.5 1.5 0 0 1 0-2Zm4-4 9 9M13 20h8',
  search: 'M21 21l-5-5m2-5a7 7 0 1 1-14 0 7 7 0 0 1 14 0Z',
  close: 'm6 6 12 12M18 6 6 18',
};

/**
 * 交互式终端。
 *
 * 数据通路：浏览器 → WebSocket（本地 127.0.0.1 随机端口）→ 后端 → SSH PTY → 远端 shell。
 * 之所以不用 Wails 事件传字节流：事件是单向且不适合高频数据，
 * WebSocket 双向、低延迟，是终端这类场景的标准做法。
 */
export default function TerminalPanel({ workspaceId, theme, injection, onInjected, onCommandSubmitted, commandLibrary, tabId, onStatusChange, onSplit, aiReference }: Props) {
  const openContextMenu = useContextMenu();
  const ai = useAIWorkspace();
  const [lastSelection, setLastSelection] = useState<AIReference>();
  useAIReferences(lastSelection && aiReference?.id + ':selection' === lastSelection.id ? [lastSelection] : []);
  const toast = useToast();
  const hostRef = useRef<HTMLDivElement>(null);
  const wsRef = useRef<WebSocket | null>(null);
  const termIdRef = useRef<string>('');
  const terminalRef = useRef<Terminal | null>(null);
  const selectionContext = useRef(aiReference);
  selectionContext.current = aiReference;
  const searchAddon = useRef<SearchAddon>();
  const searchInput = useRef<HTMLInputElement>(null);
  const lastInjection = useRef<TerminalInjection>();
  const commandSubmitted = useRef(onCommandSubmitted);
  commandSubmitted.current = onCommandSubmitted;
  const library = useRef(commandLibrary);
  library.current = commandLibrary;
  const completionRef = useRef<Completion>();
  const [completion, setCompletion] = useState<Completion>();
  const popupRef = useRef<HTMLDivElement>(null);
  const suggestAfterEcho = useRef(false);
  const [status, setStatus] = useState<TerminalStatus>('connecting');
  const [message, setMessage] = useState('');
  const [toolbarVisible, setToolbarVisible] = useState(true);
  const [fontSize, setFontSize] = useTerminalFontSize();
  const [hasSelection, setHasSelection] = useState(false);
  const [searchOpen, setSearchOpen] = useState(false);
  const [query, setQuery] = useState('');
  const [matches, setMatches] = useState({ resultIndex: -1, resultCount: 0 });
  const isMac = /Mac/.test(navigator.platform);
  const findShortcut = isMac ? '⌘F' : 'Ctrl+Shift+F';
  const changeFontSize = (delta: -1 | 1) => {
    setFontSize(stepTerminalFontSize(fontSize, delta));
  };

  const findOutput = (text: string, previous = false, incremental = false) => {
    const addon = searchAddon.current;
    if (!addon) return;
    const options = {
      incremental,
      decorations: {
        matchBorder: theme === 'dark' ? '#CFB05E' : '#8E630D',
        matchOverviewRuler: '#CFB05E',
        activeMatchBorder: theme === 'dark' ? '#72DAB4' : '#087457',
        activeMatchColorOverviewRuler: '#087457',
      },
    };
    if (previous) addon.findPrevious(text, options);
    else addon.findNext(text, options);
  };

  const openSearch = () => {
    closeCompletion();
    if (searchOpen) {
      searchInput.current?.focus();
      searchInput.current?.select();
    } else {
      const selected = terminalRef.current?.getSelection();
      if (selected && !/[\r\n]/.test(selected)) setQuery(selected.slice(0, 500));
      setSearchOpen(true);
    }
  };

  const closeSearch = () => {
    setSearchOpen(false);
    searchAddon.current?.clearDecorations();
    terminalRef.current?.clearSelection();
    terminalRef.current?.focus();
  };

  useEffect(() => {
    if (!searchOpen) return;
    searchInput.current?.focus();
    searchInput.current?.select();
  }, [searchOpen]);

  useEffect(() => {
    if (searchOpen) findOutput(query, false, true);
  }, [query, searchOpen, theme, workspaceId]);

  async function pasteFromClipboard() {
    const terminal = terminalRef.current;
    const text = await pasteMenuText();
    if (!text || !terminal || terminalRef.current !== terminal || wsRef.current?.readyState !== WebSocket.OPEN) return;
    terminal.focus();
    terminal.paste(text);
  }

  function hideToolbar() {
    setToolbarVisible(false);
    terminalRef.current?.focus();
  }

  function updateCompletion(next?: Completion) {
    completionRef.current = next;
    setCompletion(next);
  }

  function closeCompletion() {
    suggestAfterEcho.current = false;
    updateCompletion();
  }

  function acceptCompletion(command: string) {
    const current = completionRef.current;
    const terminal = terminalRef.current;
    if (!current || !terminal || wsRef.current?.readyState !== WebSocket.OPEN) return;
    const input = echoedCommand(terminal, true)?.text.trimStart();
    closeCompletion();
    if (input !== current.input || !command.startsWith(input)) return;
    // 按普通键入发送补全内容，避免 shell 高亮括号粘贴的文本。
    terminal.focus();
    terminal.input(command.slice(input.length));
    suggestAfterEcho.current = false;
  }

  useEffect(() => {
    const popup = popupRef.current;
    const selected = popup?.querySelector<HTMLElement>('[aria-selected="true"]');
    if (!popup || !selected) return;
    if (selected.offsetTop < popup.scrollTop) popup.scrollTop = selected.offsetTop;
    if (selected.offsetTop + selected.offsetHeight > popup.scrollTop + popup.clientHeight) {
      popup.scrollTop = selected.offsetTop + selected.offsetHeight - popup.clientHeight;
    }
  }, [completion]);

  useEffect(() => {
    onStatusChange(tabId, status, message);
  }, [onStatusChange, tabId, status, message]);

  // 命令正文作为粘贴内容发送，末尾回车单独按终端的 Enter 键发送。
  useEffect(() => {
    if (!injection || lastInjection.current === injection || status === 'connecting') return;
    lastInjection.current = injection;
    const ws = wsRef.current;
    const term = terminalRef.current;
    if (!ws || ws.readyState !== WebSocket.OPEN || !term) {
      onInjected?.(injection, t("终端未连接"));
      return;
    }
    closeCompletion();
    if (injection.kind === 'directory') {
      term.focus();
      ws.send(injection.text + '\r');
    } else {
      const command = injection.text.replace(/[\r\n]+$/, '');
      if (/[\r\n]/.test(command) && !term.modes.bracketedPasteMode) {
        onInjected?.(injection, t("当前终端不支持安全填入多行命令"));
        return;
      }
      term.focus();
      term.paste(command);
      suggestAfterEcho.current = false;
      if (commandRunsOnSend(injection.text)) ws.send('\r');
    }
    onInjected?.(injection);
  }, [injection, onInjected, status]);

  useEffect(() => {
    let disposed = false;
    const term = new Terminal({
      fontFamily: 'ui-monospace, SFMono-Regular, Menlo, monospace',
      fontSize,
      minimumContrastRatio: 3,
      drawBoldTextInBrightColors: true,
      allowTransparency: false,
      cursorBlink: true,
      cursorStyle: 'bar',
      cursorInactiveStyle: 'bar',
      cursorWidth: 1,
      convertEol: true,
      allowProposedApi: true,
    });
    const fit = new FitAddon();
    term.loadAddon(fit);

    if (!hostRef.current) return;
    const search = new SearchAddon();
    term.loadAddon(search);
    searchAddon.current = search;
    const disposeSearch = search.onDidChangeResults(setMatches);
    terminalRef.current = term;
    term.open(hostRef.current);
    // Windows and some clipboard providers expose an image and text for the same
    // clipboard entry. xterm's default paste path may choose the image item.
    // Read text/plain at the input boundary and feed that exact text to xterm.
    // This also covers commands pasted while Codex is running in the terminal.
    const helperTextarea = hostRef.current.querySelector<HTMLTextAreaElement>('.xterm-helper-textarea');
    const handlePlainTextPaste = (event: ClipboardEvent) => {
      // Listen on the host in capture phase. xterm installs its own paste
      // listener on the helper textarea, so listening on that same element
      // would run too late on some WebViews.
      if (event.target !== helperTextarea) return;
      const text = event.clipboardData?.getData('text/plain');
      if (text === undefined || text.length === 0) return;
      event.preventDefault();
      event.stopImmediatePropagation();
      term.paste(text);
    };
    hostRef.current.addEventListener('paste', handlePlainTextPaste, true);
    const disposeIME = isMac ? forwardMacShiftIMEInput(term) : undefined;
    setHasSelection(false);
    let selectionVersion = 0;
    const disposeSelection = term.onSelectionChange(() => {
      selectionVersion++;
      setHasSelection(term.hasSelection());
      const item = selectionContext.current;
      const selected = term.getSelection();
      if (item && selected.trim()) {
        setLastSelection({ ...item, id: item.id + ':selection', detail: t('终端选区'), text: referenceText(selected) });
      }
    });

    const doFit = () => {
      if (!hostRef.current?.clientWidth || !hostRef.current.clientHeight) return;
      try {
        fit.fit();
      } catch {
        /* 容器还没布局好时忽略 */
      }
    };
    doFit();
    const resizeTimer = window.setTimeout(doFit, 60);

    void (async () => {
      try {
        const [wsURL, terminalID] = await Promise.all([
          Workspace.WSURL(),
          Workspace.StartTerminal(workspaceId, term.cols || 80, term.rows || 24),
        ]);
        if (disposed) {
          void Workspace.StopTerminal(terminalID);
          return;
        }
        termIdRef.current = terminalID;
        if (!wsURL) {
          setStatus('error');
          setMessage(t("终端通道未启动"));
          return;
        }
        const ws = new WebSocket(`${wsURL}/terminal/${terminalID}`);
        ws.binaryType = 'arraybuffer';
        wsRef.current = ws;

        ws.onopen = () => {
          if (disposed) return;
          setStatus('ready');
          doFit();
          // 首次把尺寸同步给后端
          void Workspace.ResizeTerminal(terminalID, term.cols, term.rows);
        };
        ws.onmessage = (ev) => {
          if (typeof ev.data === 'string') {
            term.write(ev.data);
          } else if (ev.data instanceof ArrayBuffer) {
            term.write(new Uint8Array(ev.data));
          }
        };
        ws.onerror = () => {
          if (disposed) return;
          setMessage(t("本地终端通道连接失败"));
          setStatus('error');
        };
        ws.onclose = (event) => {
          if (disposed) return;
          if (event.reason) setMessage(event.reason);
          else if (event.code === 1006) {
            setMessage((current) => current || t("本地终端通道意外断开"));
          }
          setStatus((current) => current === 'error' ? current : 'closed');
        };
      } catch (err) {
        if (!disposed) {
          setStatus('error');
          setMessage(diagnostic(err));
        }
      }
    })();

    // 用户输入 → WebSocket
    const disposeData = term.onData((data) => {
      const ws = wsRef.current;
      if (ws && ws.readyState === WebSocket.OPEN) {
        const command = data === '\r' ? echoedCommand(term)?.text : undefined;
        updateCompletion();
        suggestAfterEcho.current = data === '\x7f' || /^[^\x00-\x1f\x7f]+$/u.test(data);
        ws.send(data);
        if (command) commandSubmitted.current(command);
      }
    });

    const disposeWrite = term.onWriteParsed(() => {
      if (!suggestAfterEcho.current || document.activeElement !== term.textarea) return;
      const input = echoedCommand(term, true);
      const buffer = term.buffer.active;
      const screen = hostRef.current?.querySelector('.xterm-screen');
      const panel = hostRef.current?.parentElement;
      const commands = input ? suggestCommands(library.current, input.text) : [];
      if (!input || !commands.length || !screen || !panel || buffer.viewportY !== buffer.baseY) {
        updateCompletion();
        return;
      }
      const bounds = panel.getBoundingClientRect();
      const grid = screen.getBoundingClientRect();
      const rowHeight = grid.height / term.rows;
      const firstRow = grid.top - bounds.top + (input.start - buffer.viewportY) * rowHeight;
      const lastRow = grid.top - bounds.top + (buffer.cursorY + 1) * rowHeight;
      const below = bounds.height - lastRow - 6;
      const above = firstRow - 6;
      const width = Math.min(380, bounds.width - 12);
      const helpHeight = width < 270 ? 41 : 24;
      const popupPadding = helpHeight + 8;
      const listHeight = commands.length * 26 + popupPadding;
      const openBelow = below >= listHeight || below >= above;
      const maxHeight = Math.min(listHeight, openBelow ? below : above);
      if (maxHeight < 26 + popupPadding || width < 190 || rowHeight <= 0) return updateCompletion();
      const prefix = input.text.trimStart();
      updateCompletion({
        input: prefix,
        commands,
        selected: completionRef.current?.input === prefix ? Math.min(completionRef.current.selected, commands.length - 1) : 0,
        style: {
          width, maxHeight,
          left: Math.min(bounds.width - width - 6, grid.left - bounds.left + buffer.cursorX * grid.width / term.cols),
          ...(openBelow ? { top: lastRow + 3 } : { bottom: bounds.height - firstRow + 3 }),
        },
      });
    });
    const disposeScroll = term.onScroll(() => {
      const buffer = term.buffer.active;
      if (buffer.viewportY !== buffer.baseY) closeCompletion();
    });
    const copySelection = async () => {
      const version = selectionVersion;
      await copyMenuText(term.getSelection());
      if (!disposed && selectionVersion === version) term.clearSelection();
    };
    term.attachCustomKeyEventHandler((event) => {
      const action = windowsTerminalClipboardAction(event, term.hasSelection(), navigator.platform);
      if (action) {
        event.preventDefault();
        event.stopPropagation();
        if (action !== 'ignore') {
          const operation = action === 'copy' ? copySelection() : pasteFromClipboard();
          void operation.catch(error => toast.error(diagnostic(error)));
        }
        return false;
      }
      const current = completionRef.current;
      if (event.type !== 'keydown' || !current || event.isComposing || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return true;
      if (event.key === 'ArrowRight') {
        acceptCompletion(current.commands[current.selected]);
      } else if (event.key === 'Tab') {
        closeCompletion();
        return true;
      } else if (event.key === 'Escape') {
        closeCompletion();
      } else if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
        const offset = event.key === 'ArrowDown' ? 1 : -1;
        updateCompletion({ ...current, selected: (current.selected + offset + current.commands.length) % current.commands.length });
      } else {
        return true;
      }
      event.preventDefault();
      return false;
    });

    // 尺寸变化 → 后端（相当于给远端发 SIGWINCH）
    const resizeObserver = new ResizeObserver(() => {
      closeCompletion();
      doFit();
      const id = termIdRef.current;
      if (id) void Workspace.ResizeTerminal(id, term.cols, term.rows);
    });
    if (hostRef.current) resizeObserver.observe(hostRef.current);

    return () => {
      disposed = true;
      terminalRef.current = null;
      searchAddon.current = undefined;
      window.clearTimeout(resizeTimer);
      resizeObserver.disconnect();
      disposeIME?.();
      hostRef.current?.removeEventListener('paste', handlePlainTextPaste, true);
      disposeData.dispose();
      disposeWrite.dispose();
      disposeScroll.dispose();
      disposeSelection.dispose();
      disposeSearch.dispose();
      try {
        wsRef.current?.close();
      } catch {
        /* ignore */
      }
      const id = termIdRef.current;
      if (id) void Workspace.StopTerminal(id);
      // xterm 5.5 schedules viewport setup with a zero-delay timer.
      // Let that callback finish if the terminal is closed immediately.
      window.setTimeout(() => term.dispose(), 0);
    };
  }, [workspaceId]);

  useEffect(() => {
    if (!terminalRef.current) return;
    terminalRef.current.options.fontSize = fontSize;
    // Fit after changing the cell width/height so the PTY receives the new size.
    requestAnimationFrame(() => terminalRef.current && terminalRef.current.refresh(0, terminalRef.current.rows - 1));
  }, [fontSize]);

  useEffect(() => {
    if (terminalRef.current) terminalRef.current.options.theme = terminalThemes[theme];
  }, [theme, workspaceId]);

  const toolbarActions: { icon: keyof typeof terminalToolIcons; label: string; run(): void | Promise<void>; disabled?: boolean }[] = [
    { icon: 'search', label: t("搜索终端输出（{0}）", findShortcut), run: openSearch },
    { icon: 'copy', label: t("复制所选文本"), disabled: !hasSelection, run: () => copyMenuText(terminalRef.current?.getSelection() ?? '') },
    { icon: 'paste', label: t("粘贴"), disabled: status !== 'ready', run: pasteFromClipboard },
    { icon: 'bottom', label: t("滚动到底部"), run: () => terminalRef.current?.scrollToBottom() },
    { icon: 'clear', label: t("清空滚屏记录"), run: () => terminalRef.current?.clear() },
    { icon: 'close', label: t("隐藏终端工具条"), run: hideToolbar },
  ];

  return (
    <div className="terminal-panel" onBlur={closeCompletion} onKeyDownCapture={(event) => {
      if ((event.key === 'ContextMenu' || event.shiftKey && event.key === 'F10') && terminalRef.current?.hasSelection()) {
        event.preventDefault();
        // Keep xterm's native keydown handler from sending the shortcut to the shell.
        event.stopPropagation();
        const target = event.target as HTMLElement;
        const position = target.getBoundingClientRect();
        target.dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true, clientX: position.left, clientY: position.bottom }));
        return;
      }
      if (event.nativeEvent.isComposing || event.altKey || event.key.toLowerCase() !== 'f') return;
      // Ctrl+F belongs to the shell or TUI, where it often moves the cursor forward.
      const find = isMac
        ? event.metaKey && !event.ctrlKey && !event.shiftKey
        : event.ctrlKey && !event.metaKey && event.shiftKey;
      if (!find) return;
      event.preventDefault();
      event.stopPropagation();
      openSearch();
    }} onContextMenu={(event) => {
      if ((event.target as HTMLElement).closest('.terminal-search')) return;
      closeCompletion();
      const terminal = terminalRef.current;
      if (!terminal) return;
      const selection = terminal.getSelection();
      const selected = aiReference && selection.trim() ? {
        ...aiReference, id: aiReference.id + ':selection', detail: t('终端选区'), text: referenceText(selection),
      } : undefined;
      if (selected) setLastSelection(selected);
      openContextMenu(event, t("终端操作"), [[
        { label: t("复制"), disabled: !selection, run: () => copyMenuText(selection) },
        { label: t("粘贴"), disabled: status !== 'ready', run: pasteFromClipboard },
        { label: t("全选"), run: () => {
          terminal.focus();
          terminal.selectAll();
        } },
      ], ...(ai && selected ? [[
        { label: t("用 AI 解释选区"), run: () => ai.attach(selected, true) },
        { label: t("添加到 AI 引用"), run: () => ai.attach(selected) },
      ]] : []), [{
        label: t("搜索终端输出（{0}）", findShortcut),
        run: openSearch,
      }, {
        label: t(toolbarVisible ? "隐藏终端工具条" : "显示终端工具条"),
        run: toolbarVisible ? hideToolbar : () => setToolbarVisible(true),
      }, {
        label: t("减小终端字体（当前 {0}px）", fontSize),
        disabled: terminalFontSizes.indexOf(fontSize) === 0,
        run: () => changeFontSize(-1),
      }, {
        label: t("增大终端字体（当前 {0}px）", fontSize),
        disabled: terminalFontSizes.indexOf(fontSize) === terminalFontSizes.length - 1,
        run: () => changeFontSize(1),
      }, {
        label: t("恢复终端默认字体（12px）"),
        disabled: fontSize === 12,
        run: () => setFontSize(12),
      }], [
        { label: t("左右分屏"), disabled: !onSplit, run: () => onSplit?.('side-by-side') },
        { label: t("上下分屏"), disabled: !onSplit, run: () => onSplit?.('stacked') },
      ]]);
    }}>
      {toolbarVisible && (
        <div className="terminal-tools" role="group" aria-label={t("终端工具条")}>
          {toolbarActions.map(({ icon, label, run, disabled }) => (
            <button key={icon} type="button" title={label} aria-label={label} data-tool={icon}
              disabled={disabled}
              onMouseDown={(event) => event.preventDefault()}
              onClick={async () => {
                try {
                  await run();
                } catch (error) {
                  toast.error(diagnostic(error));
                }
              }}>
              <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor"
                strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <path d={terminalToolIcons[icon]} />
              </svg>
            </button>
          ))}
        </div>
      )}
      {searchOpen && (
        <div className="terminal-search" role="search" aria-label={t("搜索终端输出")}
          onKeyDown={(event) => {
            if (event.nativeEvent.isComposing) return;
            if (event.key === 'Escape') {
              event.preventDefault();
              closeSearch();
            } else if (event.key === 'Enter' && event.target === searchInput.current) {
              event.preventDefault();
              findOutput(query, event.shiftKey);
            }
          }}>
          <input ref={searchInput} className="input input-sm" type="search" maxLength={500} value={query}
            placeholder={t("搜索终端输出")} aria-label={t("搜索终端输出")}
            onChange={(event) => setQuery(event.target.value)} />
          <span className="terminal-search-count" role="status">
            {query && (matches.resultCount > 0
              ? (matches.resultIndex < 0 ? t("{0} 个匹配", matches.resultCount)
                : t("第 {0} 个，共 {1} 个匹配", matches.resultIndex + 1, matches.resultCount))
              : t("未找到匹配项"))}
          </span>
          <button className="btn btn-ghost btn-sm" type="button" disabled={!matches.resultCount}
            aria-label={t("上一个匹配")} title={t("上一个匹配")} onClick={() => findOutput(query, true)}>↑</button>
          <button className="btn btn-ghost btn-sm" type="button" disabled={!matches.resultCount}
            aria-label={t("下一个匹配")} title={t("下一个匹配")} onClick={() => findOutput(query)}>↓</button>
          <button className="btn btn-ghost btn-sm" type="button"
            aria-label={t("关闭")} title={t("关闭")} onClick={closeSearch}>×</button>
        </div>
      )}
      <div className="terminal-host" ref={hostRef} />
      {status === 'ready' && completion && (
        <div className="terminal-completions" style={completion.style}>
          <div className="terminal-completion-list" ref={popupRef} role="listbox" aria-label={t("命令建议")}>
            {completion.commands.map((command, index) => (
              <div key={command} role="option" aria-selected={index === completion.selected}
                title={command} onMouseDown={(event) => event.preventDefault()} onClick={() => acceptCompletion(command)}>
                {command}
              </div>
            ))}
          </div>
          <div className="terminal-completion-help">{t("↑↓ 切换 · → 或点击填入 · Esc 关闭")}</div>
        </div>
      )}
    </div>
  );
}
