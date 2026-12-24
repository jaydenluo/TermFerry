import { diagnostic, t } from '../i18n';
import { createPortal } from 'react-dom';
import { useToast } from '../components/Toast';
import React, { useLayoutEffect, useRef } from 'react';
import { Annotation, Compartment, EditorState, Text, Transaction } from '@codemirror/state';
import { EditorView, keymap, lineNumbers, highlightActiveLine } from '@codemirror/view';
import { defaultKeymap, history, historyKeymap, isolateHistory, selectAll } from '@codemirror/commands';
import { search, searchKeymap, highlightSelectionMatches, openSearchPanel } from '@codemirror/search';
import { autocompletion, completionKeymap } from '@codemirror/autocomplete';
import { json } from '@codemirror/lang-json';
import { javascript } from '@codemirror/lang-javascript';
import { css } from '@codemirror/lang-css';
import { html } from '@codemirror/lang-html';
import { markdown, markdownLanguage } from '@codemirror/lang-markdown';
import { yaml } from '@codemirror/lang-yaml';
import { python } from '@codemirror/lang-python';
import { sql } from '@codemirror/lang-sql';
import { oneDark } from '@codemirror/theme-one-dark';
import {
  defaultHighlightStyle, foldedRanges, foldEffect, foldGutter, foldKeymap,
  LanguageSupport, StreamLanguage, syntaxHighlighting,
} from '@codemirror/language';
import { shell } from '@codemirror/legacy-modes/mode/shell';
import { toml } from '@codemirror/legacy-modes/mode/toml';
import { dockerFile } from '@codemirror/legacy-modes/mode/dockerfile';
import { nginx } from '@codemirror/legacy-modes/mode/nginx';
import { properties } from '@codemirror/legacy-modes/mode/properties';
import { diff } from '@codemirror/legacy-modes/mode/diff';
import { go } from '@codemirror/legacy-modes/mode/go';
import { rust } from '@codemirror/legacy-modes/mode/rust';
import { copyMenuText, pasteMenuText, useContextMenu } from '../components/ContextMenu';
import type { Theme } from '../theme';
import { editorFontSizes, useEditorFontSize } from './editorAppearance';

const shellLanguage = new LanguageSupport(StreamLanguage.define(shell));
const tomlLanguage = new LanguageSupport(StreamLanguage.define(toml));
const dockerfileLanguage = new LanguageSupport(StreamLanguage.define(dockerFile));
const nginxLanguage = new LanguageSupport(StreamLanguage.define(nginx));
const propertiesLanguage = new LanguageSupport(StreamLanguage.define(properties));
const diffLanguage = new LanguageSupport(StreamLanguage.define(diff));
const goLanguage = new LanguageSupport(StreamLanguage.define(go));
const rustLanguage = new LanguageSupport(StreamLanguage.define(rust));

interface Props {
  toolbar: HTMLElement | null;
  theme: Theme;
  /** 文件路径（用于推断语法与作为文档 key） */
  path: string;
  foldStorageKey: string;
  /** 初始内容 */
  content: string;
  /** 内容变化回调（用于标记未保存） */
  onChange(content: string): void;
  /** Ctrl/Cmd+S 保存 */
  onSave(): void;
  canSave: boolean;
  markdownPreview?: boolean;
  onMarkdownPreviewChange?(preview: boolean): void;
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
    case 'sh':
    case 'bash':
    case 'zsh':
    case 'ksh':
    case 'env':
    case 'dotenv':
      return shellLanguage;
    case 'py':
    case 'python':
      return python();
    case 'sql':
      return sql();
    case 'toml':
      return tomlLanguage;
    case 'dockerfile':
    case 'containerfile':
      return dockerfileLanguage;
    case 'nginx':
      return nginxLanguage;
    case 'properties':
    case 'ini':
      return propertiesLanguage;
    case 'diff':
    case 'patch':
      return diffLanguage;
    case 'go':
      return goLanguage;
    case 'rs':
    case 'rust':
      return rustLanguage;
  }
}

/** 按文件名和扩展名选择语法高亮。 */
function languageOf(path: string) {
  const fileName = path.split('/').pop()?.toLowerCase() ?? '';
  const extension = fileName.match(/\.([^./]+)$/)?.[1].toLowerCase() ?? '';
  if (extension === 'md' || extension === 'markdown') {
    return markdown({
      base: markdownLanguage,
      codeLanguages: (info) => codeLanguage(info.trim().split(/\s+/, 1)[0])?.language ?? null,
    });
  }
  if (fileName === 'dockerfile' || fileName.startsWith('dockerfile.')) return dockerfileLanguage;
  if (fileName === 'containerfile' || fileName.startsWith('containerfile.')) return dockerfileLanguage;
  if (fileName === 'nginx.conf') return nginxLanguage;
  if (fileName === '.env' || fileName.startsWith('.env.')) return shellLanguage;
  return codeLanguage(extension) ?? [];
}

/**
 * 远程文件编辑器（CodeMirror 6）。
 *
 * 组件只负责展示与编辑，保存动作交给上层（走 SFTP 写回）。
 */
const externalChange = Annotation.define<boolean>();

type FoldRange = { from: number; to: number };

// Store offsets against a fingerprint so remote reloading cannot hide unrelated text.
function documentFingerprint(doc: Text) {
  let hash = 2166136261;
  for (const chunk of doc.iter()) {
    for (let index = 0; index < chunk.length; index++) {
      hash = Math.imul(hash ^ chunk.charCodeAt(index), 16777619);
    }
  }
  return doc.length + ':' + (hash >>> 0).toString(16);
}

function restoreFolds(key: string, doc: Text) {
  try {
    const saved = JSON.parse(localStorage.getItem(key) ?? 'null');
    if (!Array.isArray(saved?.ranges) || saved.fingerprint !== documentFingerprint(doc)) return [];
    const ranges: FoldRange[] = [];
    for (const range of saved.ranges) {
      const { from, to } = range ?? {};
      if (Number.isSafeInteger(from) && Number.isSafeInteger(to) &&
          from >= 0 && from < to && to <= doc.length && doc.lineAt(from).to < to) {
        ranges.push({ from, to });
      }
    }
    // Older saves listed nested folds after other ranges in the outer layer.
    ranges.sort((a, b) => a.from - b.from || b.to - a.to);
    return ranges.map((range) => foldEffect.of(range));
  } catch {
    return [];
  }
}

function rememberFolds(key: string, state: EditorState) {
  const ranges: FoldRange[] = [];
  for (const cursor = foldedRanges(state).iter(); cursor.value; cursor.next()) {
    ranges.push({ from: cursor.from, to: cursor.to });
  }
  try {
    if (ranges.length) {
      localStorage.setItem(key, JSON.stringify({ fingerprint: documentFingerprint(state.doc), ranges }));
    } else {
      localStorage.removeItem(key);
    }
  } catch {
    // Folding still works when local storage is unavailable.
  }
}

function selectedText({ doc, selection }: EditorState) {
  return selection.ranges.filter(range => !range.empty)
    .map(range => doc.sliceString(range.from, range.to)).join('\n');
}

function selectDocument(view: EditorView) {
  view.focus();
  selectAll(view);
}

export default function RemoteEditor({ toolbar, path, foldStorageKey, content, theme, onChange, onSave, canSave, markdownPreview, onMarkdownPreviewChange }: Props) {
  const toast = useToast();
  const openContextMenu = useContextMenu();
  const host = useRef<HTMLDivElement>(null);
  const viewRef = useRef<EditorView | null>(null);
  const [themeExtension] = React.useState(() => new Compartment());
  const saveRef = useRef(onSave);
  const [fontSize, setFontSize] = useEditorFontSize();
  const markdownFile = /\.(?:md|markdown)$/i.test(path);
  saveRef.current = onSave;

  useLayoutEffect(() => {
    host.current?.style.setProperty('--editor-font-size', `${fontSize}px`);
  }, [fontSize]);

  // 打开新文件时重建编辑器
  useLayoutEffect(() => {
    if (!host.current) return;

    const state = EditorState.create({
      doc: content,
      extensions: [
        lineNumbers(),
        EditorView.domEventHandlers({
          click(event, view) {
            if (event.button !== 0 || event.detail < 4 || !view.contentDOM.contains(event.target as Node)) return false;
            event.preventDefault();
            selectDocument(view);
            return true;
          },
        }),
        foldGutter({
          markerDOM(open) {
            const marker = document.createElement('span');
            marker.textContent = open ? '⌄' : '›';
            marker.title = open ? t('折叠代码块') : t('展开代码块');
            marker.classList.toggle('editor-fold-marker-open', open);
            return marker;
          },
        }),
        EditorState.phrases.of({
          'unfold': t('展开代码块'),
          Find: t('查找'),
          Replace: t('替换'),
          next: t('下一个'),
          previous: t('上一个'),
          all: t('全选匹配项'),
          'match case': t('区分大小写'),
          regexp: t('正则表达式'),
          'by word': t('全字匹配'),
          replace: t('替换'),
          'replace all': t('全部替换'),
          close: t('关闭'),
        }),
        search({ top: true }),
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
          ...foldKeymap,
        ]),
        languageOf(path),
        themeExtension.of([]),
        EditorView.updateListener.of((u) => {
          const folds = foldedRanges(u.state);
          if (!u.transactions.some((transaction) => transaction.annotation(externalChange)) &&
              (folds !== foldedRanges(u.startState) || (u.docChanged && folds.size > 0))) {
            rememberFolds(foldStorageKey, u.state);
          }
          if (u.docChanged && u.transactions.some((transaction) => transaction.docChanged && !transaction.annotation(externalChange))) {
            onChange(u.state.doc.toString());
          }
        }),
      ],
    });

    const view = new EditorView({
      state: state.update({ effects: restoreFolds(foldStorageKey, state.doc) }).state,
      parent: host.current,
    });
    viewRef.current = view;
    return () => {
      view.destroy();
      viewRef.current = null;
    };
    // 内容变化时不重建（由下面的 effect 同步），只在切换文件时重建
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [path, foldStorageKey]);

  useLayoutEffect(() => {
    viewRef.current?.dispatch({
      effects: themeExtension.reconfigure(theme === 'dark' ? oneDark : syntaxHighlighting(defaultHighlightStyle)),
    });
  }, [path, foldStorageKey, theme, themeExtension]);

  // 外部内容变化时同步（例如重新从服务器读取）
  useLayoutEffect(() => {
    const view = viewRef.current;
    if (!view) return;
    const current = view.state.doc.toString();
    if (current === content) return;
    const nextDoc = view.state.toText(content);
    view.dispatch({
      changes: { from: 0, to: current.length, insert: nextDoc },
      effects: restoreFolds(foldStorageKey, nextDoc),
      annotations: [externalChange.of(true), Transaction.addToHistory.of(false)],
    });
  }, [content, foldStorageKey]);

  const clearDocument = () => {
    const view = viewRef.current;
    if (!view?.state.doc.length) return;
    view.dispatch({
      changes: { from: 0, to: view.state.doc.length },
      selection: { anchor: 0 },
      annotations: isolateHistory.of('full'),
      userEvent: 'delete',
      scrollIntoView: true,
    });
    view.focus();
  };

  const copy = async () => {
    const state = viewRef.current?.state;
    if (!state?.doc.length) return;
    try {
      await copyMenuText(selectedText(state) || state.doc.toString());
      toast.success(t('已复制到系统剪贴板'));
    } catch (error) {
      toast.error(diagnostic(error));
    }
  };

  return <>
    {toolbar && createPortal(<>
      <button type="button" className="icon-btn" title={t('全选')} aria-label={t('全选')}
        onClick={() => viewRef.current && selectDocument(viewRef.current)}>
        <svg viewBox="0 0 24 24" aria-hidden="true">
          <rect x="3" y="3" width="18" height="18" rx="2" strokeDasharray="3 3" />
          <path d="M8 9h8M8 12h8M8 15h5" />
        </svg>
      </button>
      <button type="button" className="icon-btn" title={t('复制选中内容，未选中时复制全文')} aria-label={t('复制')}
        disabled={!content.length} onClick={() => void copy()}>
        <svg viewBox="0 0 24 24" aria-hidden="true">
          <rect x="8" y="8" width="13" height="13" rx="2" />
          <path d="M15 5V4a1 1 0 0 0-1-1H5a2 2 0 0 0-2 2v9a1 1 0 0 0 1 1h1" />
        </svg>
      </button>
      <button type="button" className="icon-btn" title={t('查找和替换')} aria-label={t('查找和替换')}
        onClick={() => viewRef.current && openSearchPanel(viewRef.current)}>
        <svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="10" cy="10" r="7" /><path d="m15 15 6 6" /></svg>
      </button>
      <button type="button" className="icon-btn" title={t('清空')} aria-label={t('清空')}
        disabled={!content.length} onClick={clearDocument}>
        <svg viewBox="0 0 24 24" aria-hidden="true">
          <path d="m3 13 10-10a2 2 0 0 1 3 0l5 5a2 2 0 0 1 0 3L11 21H8l-5-5a2 2 0 0 1 0-3ZM7 9l8 8M11 21h10" />
        </svg>
      </button>
    </>, toolbar)}
    <div className="cm-host" ref={host} onContextMenu={(event) => {
    const view = viewRef.current;
    if (!view) return;
    const { doc, selection } = view.state;
    const text = selectedText(view.state);
    const replaceSelection = (value: string) => {
      if (viewRef.current !== view || view.state.doc !== doc || !view.state.selection.eq(selection)) return;
      view.focus();
      view.dispatch(view.state.replaceSelection(value), { scrollIntoView: true, userEvent: 'input' });
    };
    const openFontMenu = () => openContextMenu(event, t("编辑器字号"), [
      editorFontSizes.map(size => ({ label: `${size}px`, run: () => setFontSize(size) })),
    ]);
    openContextMenu(event, t("编辑器操作"), [
      [{ label: t("保存"), disabled: !canSave, run: () => saveRef.current() }],
      ...(markdownFile ? [[{ label: t(markdownPreview ? '编辑 Markdown' : '预览 Markdown'), run: () => onMarkdownPreviewChange?.(!markdownPreview) }]] : []),
      [
        { label: t("剪切"), disabled: !text, run: async () => {
          await copyMenuText(text);
          replaceSelection('');
        } },
        { label: t("复制"), disabled: !text, run: () => copyMenuText(text) },
        { label: t("粘贴"), run: async () => {
          const value = await pasteMenuText();
          if (value) replaceSelection(value);
        } },
        { label: t("全选"), run: () => selectDocument(view) },
      ],
      [{ label: `${fontSize}px`, hasSubmenu: true, run: openFontMenu }],
    ]);
    }} />
  </>;
}
