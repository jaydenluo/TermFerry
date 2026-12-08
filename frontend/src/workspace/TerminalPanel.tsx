import { diagnostic, t } from '../i18n';
import React, { useEffect, useRef, useState } from 'react';
import { Terminal } from '@xterm/xterm';
import type { ITheme } from '@xterm/xterm';
import { FitAddon } from '@xterm/addon-fit';
// 必须引入 xterm 的样式表：
// 缺少它时，xterm 内部的辅助 textarea（用于接收输入）会以可见的白框形式
// 出现在终端左上角，同时终端高度算错会把下方的命令面板挤出可视区。
import '@xterm/xterm/css/xterm.css';
import { Workspace } from '../api';
import { copyMenuText, pasteMenuText, useContextMenu } from '../components/ContextMenu';
import type { Theme } from '../theme';
import { commandRunsOnSend } from './commandLibrary';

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
export type TerminalInjection = { text: string; kind: 'directory' | 'command' };

interface Props {
  tabId: string;
  onStatusChange(id: string, status: TerminalStatus, message: string): void;
  theme: Theme;
  workspaceId: string;
  injection?: TerminalInjection;
  onInjected?(injection: TerminalInjection, failure?: string): void;
  onCommandSubmitted(command: string): void;
}

/** 从可见的 shell 提示符读取已回显的命令，避免记录交互程序的原始按键。 */
function echoedCommand(terminal: Terminal): string | undefined {
  const buffer = terminal.buffer.active;
  if (buffer.type !== 'normal') return;
  let start = buffer.baseY + buffer.cursorY;
  while (start > 0 && buffer.getLine(start)?.isWrapped) start--;
  const line = buffer.getLine(start);
  if (!line || line.isWrapped) return;
  const rendered = line.translateToString(false);
  const prompt = rendered.match(/^(?:\[[^\]]+\][#$%]|[^\s]*[@:][^\s]*[#$%]|[^\s]*%|[$#❯➜]) /u);
  if (!prompt) return;
  let text = rendered.slice(prompt[0].length);
  for (let index = start + 1; buffer.getLine(index)?.isWrapped; index++) {
    text += buffer.getLine(index)?.translateToString(false);
  }
  return text.trimEnd() || undefined;
}

/**
 * 交互式终端。
 *
 * 数据通路：浏览器 → WebSocket（本地 127.0.0.1 随机端口）→ 后端 → SSH PTY → 远端 shell。
 * 之所以不用 Wails 事件传字节流：事件是单向且不适合高频数据，
 * WebSocket 双向、低延迟，是终端这类场景的标准做法。
 */
export default function TerminalPanel({ workspaceId, theme, injection, onInjected, onCommandSubmitted, tabId, onStatusChange }: Props) {
  const openContextMenu = useContextMenu();
  const hostRef = useRef<HTMLDivElement>(null);
  const wsRef = useRef<WebSocket | null>(null);
  const termIdRef = useRef<string>('');
  const terminalRef = useRef<Terminal | null>(null);
  const lastInjection = useRef<TerminalInjection>();
  const commandSubmitted = useRef(onCommandSubmitted);
  commandSubmitted.current = onCommandSubmitted;
  const [status, setStatus] = useState<TerminalStatus>('connecting');
  const [message, setMessage] = useState('');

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
    if (injection.kind === 'directory') {
      ws.send(injection.text + '\r');
    } else {
      const command = injection.text.replace(/[\r\n]+$/, '');
      if (/[\r\n]/.test(command) && !term.modes.bracketedPasteMode) {
        onInjected?.(injection, t("当前终端不支持安全填入多行命令"));
        return;
      }
      term.focus();
      term.paste(command);
      if (commandRunsOnSend(injection.text)) ws.send('\r');
    }
    onInjected?.(injection);
  }, [injection, onInjected, status]);

  useEffect(() => {
    let disposed = false;
    const term = new Terminal({
      fontFamily: 'ui-monospace, SFMono-Regular, Menlo, monospace',
      fontSize: 12,
      minimumContrastRatio: 4.5,
      cursorBlink: true,
      convertEol: true,
    });
    const fit = new FitAddon();
    term.loadAddon(fit);

    if (!hostRef.current) return;
    terminalRef.current = term;
    term.open(hostRef.current);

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
          if (!disposed) setStatus('error');
        };
        ws.onclose = () => {
          if (!disposed) setStatus((current) => current === 'error' ? current : 'closed');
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
        const command = data === '\r' ? echoedCommand(term) : undefined;
        ws.send(data);
        if (command) commandSubmitted.current(command);
      }
    });

    // 尺寸变化 → 后端（相当于给远端发 SIGWINCH）
    const resizeObserver = new ResizeObserver(() => {
      doFit();
      const id = termIdRef.current;
      if (id) void Workspace.ResizeTerminal(id, term.cols, term.rows);
    });
    if (hostRef.current) resizeObserver.observe(hostRef.current);

    return () => {
      disposed = true;
      terminalRef.current = null;
      window.clearTimeout(resizeTimer);
      resizeObserver.disconnect();
      disposeData.dispose();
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
    if (terminalRef.current) terminalRef.current.options.theme = terminalThemes[theme];
  }, [theme, workspaceId]);

  return (
    <div className="terminal-panel" onContextMenu={(event) => {
      const terminal = terminalRef.current;
      if (!terminal) return;
      const selection = terminal.getSelection();
      openContextMenu(event, t("终端操作"), [[
        { label: t("复制"), disabled: !selection, run: () => copyMenuText(selection) },
        { label: t("粘贴"), disabled: status !== 'ready', run: async () => {
          const text = await pasteMenuText();
          if (!text || terminalRef.current !== terminal || wsRef.current?.readyState !== WebSocket.OPEN) return;
          terminal.focus();
          terminal.paste(text);
        } },
        { label: t("全选"), run: () => {
          terminal.focus();
          terminal.selectAll();
        } },
      ]]);
    }}>
      <div className="terminal-host" ref={hostRef} />
    </div>
  );
}
