import { t } from '../i18n';
import React, { useEffect, useRef } from 'react';
import { Compartment, EditorState } from '@codemirror/state';
import { EditorView, keymap, lineNumbers, highlightActiveLine } from '@codemirror/view';
import { defaultKeymap, history, historyKeymap, selectAll } from '@codemirror/commands';
import { searchKeymap, highlightSelectionMatches } from '@codemirror/search';
import { autocompletion, completionKeymap } from '@codemirror/autocomplete';
import { json } from '@codemirror/lang-json';
import { javascript } from '@codemirror/lang-javascript';
import { css } from '@codemirror/lang-css';
import { html } from '@codemirror/lang-html';
import { markdown, markdownLanguage } from '@codemirror/lang-markdown';
import { yaml } from '@codemirror/lang-yaml';
import { oneDark } from '@codemirror/theme-one-dark';
import { defaultHighlightStyle, syntaxHighlighting } from '@codemirror/language';
import { copyMenuText, pasteMenuText, useContextMenu } from '../components/ContextMenu';
import type { Theme } from '../theme';

interface Props {
  theme: Theme;
  /** 文件路径（用于推断语法与作为文档 key） */
  path: string;
  /** 初始内容 */
  content: string;
  /** 内容变化回调（用于标记未保存） */
  onChange(content: string): void;
  /** Ctrl/Cmd+S 保存 */
  onSave(): void;
}

/** 文件扩展名和 Markdown 代码块语言共用同一套解析器。 */
function codeLanguage(name: string) {
  switch (name.toLowerCase()) {
    case 'js':
    case 'javascript':
    case 'mjs':
    case 'cjs':
      return javascript();
    case 'jsx':
      return javascript({ jsx: true });
    case 'ts':
    case 'typescript':
    case 'mts':
    case 'cts':
      return javascript({ typescript: true });
    case 'tsx':
      return javascript({ typescript: true, jsx: true });
    case 'html':
    case 'htm':
      return html();
    case 'css':
      return css();
    case 'json':
      return json();
    case 'yaml':
    case 'yml':
      return yaml();
  }
}

/** 按文件扩展名选择语法高亮。 */
function languageOf(path: string) {
  const extension = path.match(/\.([^./]+)$/)?.[1].toLowerCase() ?? '';
  if (extension === 'md' || extension === 'markdown') {
    return markdown({
      base: markdownLanguage,
      codeLanguages: (info) => codeLanguage(info.trim().split(/\s+/, 1)[0])?.language ?? null,
    });
  }
  return codeLanguage(extension) ?? [];
}

/**
 * 远程文件编辑器（CodeMirror 6）。
 *
 * 组件只负责展示与编辑，保存动作交给上层（走 SFTP 写回）。
 */
export default function RemoteEditor({ path, content, theme, onChange, onSave }: Props) {
  const openContextMenu = useContextMenu();
  const host = useRef<HTMLDivElement>(null);
  const viewRef = useRef<EditorView | null>(null);
  const [themeExtension] = React.useState(() => new Compartment());
  const saveRef = useRef(onSave);
  saveRef.current = onSave;

  // 打开新文件时重建编辑器
  useEffect(() => {
    if (!host.current) return;

    const state = EditorState.create({
      doc: content,
      extensions: [
        lineNumbers(),
        history(),
        highlightActiveLine(),
        highlightSelectionMatches(),
        autocompletion(),
        keymap.of([
          {
            key: 'Mod-s',
            preventDefault: true,
            run: () => {
              saveRef.current();
              return true;
            },
          },
          ...defaultKeymap,
          ...historyKeymap,
          ...searchKeymap,
          ...completionKeymap,
        ]),
        languageOf(path),
        themeExtension.of([]),
        EditorView.updateListener.of((u) => {
          if (u.docChanged) onChange(u.state.doc.toString());
        }),
      ],
    });

    const view = new EditorView({ state, parent: host.current });
    viewRef.current = view;
    return () => {
      view.destroy();
      viewRef.current = null;
    };
    // 内容变化时不重建（由下面的 effect 同步），只在切换文件时重建
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [path]);

  useEffect(() => {
    viewRef.current?.dispatch({
      effects: themeExtension.reconfigure(theme === 'dark' ? oneDark : syntaxHighlighting(defaultHighlightStyle)),
    });
  }, [path, theme, themeExtension]);

  // 外部内容变化时同步（例如重新从服务器读取）
  useEffect(() => {
    const view = viewRef.current;
    if (!view) return;
    const current = view.state.doc.toString();
    if (current === content) return;
    view.dispatch({
      changes: { from: 0, to: current.length, insert: content },
    });
  }, [content]);

  return <div className="cm-host" ref={host} onContextMenu={(event) => {
    const view = viewRef.current;
    if (!view) return;
    const { doc, selection } = view.state;
    const text = selection.ranges.filter((range) => !range.empty)
      .map((range) => doc.sliceString(range.from, range.to)).join('\n');
    const replaceSelection = (value: string) => {
      if (viewRef.current !== view || view.state.doc !== doc || !view.state.selection.eq(selection)) return;
      view.focus();
      view.dispatch(view.state.replaceSelection(value), { scrollIntoView: true, userEvent: 'input' });
    };
    openContextMenu(event, t("编辑器操作"), [[
      { label: t("剪切"), disabled: !text, run: async () => {
        await copyMenuText(text);
        replaceSelection('');
      } },
      { label: t("复制"), disabled: !text, run: () => copyMenuText(text) },
      { label: t("粘贴"), run: async () => {
        const value = await pasteMenuText();
        if (value) replaceSelection(value);
      } },
      { label: t("全选"), run: () => {
        view.focus();
        selectAll(view);
      } },
    ]]);
  }} />;
}
