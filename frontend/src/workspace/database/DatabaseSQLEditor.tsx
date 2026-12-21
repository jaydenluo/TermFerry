import { referenceText, useAIReferences, useAIWorkspace } from '../AIWorkspace';
import { useAnchoredPopup } from '../../components/useAnchoredPopup';
import type { AIReference } from '../AIWorkspace';
import { useEffect, useId, useLayoutEffect, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { defaultKeymap, history, historyKeymap, isolateHistory } from '@codemirror/commands';
import { HighlightStyle, syntaxHighlighting } from '@codemirror/language';
import { Annotation, EditorSelection, EditorState, Transaction } from '@codemirror/state';
import { EditorView, keymap, lineNumbers, placeholder } from '@codemirror/view';
import { tags } from '@lezer/highlight';
import { CancelDatabaseRequest, GetDatabaseTableStructure } from '../../../wailsjs/go/main/App';
import { t } from '../../i18n';
import { queryDialect, sqlCompletionContext, sqlFormatting, sqlSuggestions, sqlTableKey } from './databaseSQL';
import type { SQLSuggestion, SQLTable } from './databaseSQL';

type Catalog = { database: string; schema: string; schemas?: string[]; tables: readonly SQLTable[] };
type Completion = NonNullable<ReturnType<typeof sqlCompletionContext>>;
const syncSQL = Annotation.define<boolean>();
const emptyColumns = new Map<string, readonly string[]>();
const sqlHighlight = syntaxHighlighting(HighlightStyle.define([
  { tag: [tags.keyword, tags.operatorKeyword], color: 'var(--log-step)', fontWeight: '600' },
  { tag: [tags.string, tags.special(tags.string)], color: 'var(--ok)' },
  { tag: [tags.number, tags.bool, tags.null], color: 'var(--warn)' },
  { tag: [tags.comment], color: 'var(--text-3)', fontStyle: 'italic' },
  { tag: [tags.typeName, tags.standard(tags.name)], color: 'var(--accent)' },
]));

export type SQLExecutionRange = { sql: string; from: number; to: number };

export default function DatabaseSQLEditor({ children, work, profile, engine, value, catalog, visible, includeAIReference = visible, aiSource, onChange, onRun, onRange }: {
  children?: ReactNode;
  work: string;
  profile: string;
  engine: string;
  value: string;
  catalog: Catalog;
  visible: boolean;
  includeAIReference?: boolean;
  aiSource?: string;
  onChange(value: string): void;
  onRun(): void;
  onRange?(range: SQLExecutionRange): void;
}) {
  const host = useRef<HTMLDivElement>(null);
  const editor = useRef<EditorView>();
  const callbacks = useRef({ onChange, onRun, onRange });
  const [state, setState] = useState<EditorState>();
  const [mode, setMode] = useState<'typing' | 'explicit'>();
  const [selected, setSelected] = useState(0);
  const selectedOption = useRef<HTMLButtonElement>(null);
  const listId = useId();
  const keyboard = useRef<{ count: number; accept(): boolean }>({ count: 0, accept: () => false });
  const dialect = queryDialect(engine);
  const ai = useAIWorkspace();
  const selection = state?.selection.main;
  const sql = selection && !selection.empty ? state?.doc.sliceString(selection.from, selection.to) : value;
  const sqlReference: AIReference | undefined = sql?.trim() && aiSource ? {
    id: JSON.stringify([work, profile, 'sql', listId]), kind: 'sql',
    name: t(selection && !selection.empty ? 'SQL 选区' : 'SQL 查询语句'),
    source: aiSource, workspaceId: work, text: referenceText(sql),
  } : undefined;
  useAIReferences(includeAIReference && sqlReference ? [sqlReference] : []);


  useLayoutEffect(() => { callbacks.current = { onChange, onRun, onRange }; }, [onChange, onRun, onRange]);
  useLayoutEffect(() => {
    if (!host.current) return;
    const view = new EditorView({
      parent: host.current,
      state: EditorState.create({
        doc: value,
        extensions: [
          dialect.extension, sqlHighlight, history(), lineNumbers(), placeholder('SELECT 1;'),
          EditorView.contentAttributes.of({ 'aria-label': t('SQL 查询语句'), spellcheck: 'false', autocapitalize: 'off' }),
          keymap.of([
            { key: 'Ctrl-Enter', run: runQuery },
            { key: 'Meta-Enter', run: runQuery },
            { key: 'Ctrl-Space', run: () => { setMode('explicit'); setSelected(0); return true; } },
            { key: 'Escape', run: () => {
              if (!keyboard.current.count) return false;
              setMode(undefined);
              return true;
            } },
            { key: 'ArrowDown', run: () => move(1) },
            { key: 'ArrowUp', run: () => move(-1) },
            { key: 'Enter', run: () => keyboard.current.accept() },
            ...defaultKeymap, ...historyKeymap,
          ]),
          EditorView.updateListener.of((update) => {
            if (!update.docChanged && !update.selectionSet) return;
            setState(update.state);
            reportRange(update.state);
            setSelected(0);
            const external = update.transactions.some((transaction) => transaction.annotation(syncSQL));
            const typed = update.transactions.some((transaction) => transaction.isUserEvent('input.type'));
            setMode(typed && !external ? 'typing' : undefined);
            if (update.docChanged && !external) callbacks.current.onChange(update.state.doc.toString());
          }),
        ],
      }),
    });
    function reportRange(state: EditorState) {
      const { from, to } = state.selection.main;
      callbacks.current.onRange?.({ sql: state.doc.toString(), from, to });
    }
    function runQuery() {
      reportRange(view.state);
      callbacks.current.onRun();
      return true;
    }
    function move(delta: number) {
      const { count } = keyboard.current;
      if (!count) return false;
      setSelected((index) => (index + count + delta) % count);
      return true;
    }
    editor.current = view;
    setState(view.state);
    reportRange(view.state);
    return () => { editor.current = undefined; view.destroy(); };
  }, [dialect]);

  useLayoutEffect(() => {
    const view = editor.current;
    if (!view || view.state.doc.toString() === value) return;
    view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: value },
      annotations: [syncSQL.of(true), Transaction.addToHistory.of(false)] });
  }, [value]);

  useLayoutEffect(() => {
    if (visible) editor.current?.requestMeasure();
    else setMode(undefined);
  }, [visible]);

  const completion = visible && state && mode
    ? sqlCompletionContext(state, dialect, catalog.tables, catalog.schema, mode === 'explicit') : undefined;
  const targets = [...new Set(completion?.refs.map(({ table }) => sqlTableKey(table)))].sort().slice(0, 16);
  const columns = useSQLColumns(work, profile, catalog, JSON.stringify(targets));
  const options = state && completion ? sqlSuggestions(state, dialect, completion, catalog, columns) : [];
  const active = Math.min(selected, options.length - 1);

  function complete(option: SQLSuggestion | undefined, range: Completion | undefined) {
    const view = editor.current;
    if (!view || !state || view.state.doc !== state.doc || !view.state.selection.eq(state.selection) || !option || !range) return false;
    view.dispatch({
      changes: { from: range.from, to: range.to, insert: option.apply },
      selection: { anchor: range.from + option.apply.length },
      userEvent: 'input.complete',
      scrollIntoView: true,
    });
    view.focus();
    return true;
  }

  const entry = useRef<HTMLDivElement>(null);
  const suggestions = useRef<HTMLDivElement>(null);
  useAnchoredPopup(options.length > 0, entry, suggestions, { minWidth: 240, maxHeight: 160, align: 'end' });

  useLayoutEffect(() => {
    keyboard.current = { count: options.length, accept: () => complete(options[active], completion) };
    const content = editor.current?.contentDOM;
    if (options.length) {
      content?.setAttribute('aria-controls', listId);
      content?.setAttribute('aria-activedescendant', `${listId}-${active}`);
      const option = selectedOption.current;
      const list = option?.parentElement;
      if (list && option) {
        if (option.offsetTop < list.scrollTop) list.scrollTop = option.offsetTop;
        else if (option.offsetTop + option.offsetHeight > list.scrollTop + list.clientHeight) {
          list.scrollTop = option.offsetTop + option.offsetHeight - list.clientHeight;
        }
      }
    } else {
      content?.removeAttribute('aria-controls');
      content?.removeAttribute('aria-activedescendant');
    }
  });

  function format(selectionOnly: boolean) {
    const view = editor.current;
    if (!view) return;
    const { main } = view.state.selection;
    const changes = view.state.changes(sqlFormatting(view.state, dialect, selectionOnly ? main.from : 0,
      selectionOnly ? main.to : view.state.doc.length));
    if (!changes.empty) view.dispatch({
      changes,
      selection: selectionOnly ? EditorSelection.create([main.map(changes)]) : undefined,
      annotations: isolateHistory.of('full'),
      userEvent: 'input.format',
    });
    setMode(undefined);
    view.focus();
  }

  return <div className="db-sql-entry" ref={entry} onBlur={(event) => {
    if (!event.currentTarget.contains(event.relatedTarget)) setMode(undefined);
  }}>
    <div className="db-sql-editor" ref={host} />
    {options.length > 0 && <div className="db-sql-suggestions anchored-popup" ref={suggestions} id={listId} role="listbox" aria-label={t('SQL 补全')}>
      {options.map((option, index) => <button key={index} id={`${listId}-${index}`} type="button" role="option"
        aria-selected={active === index} ref={active === index ? selectedOption : undefined} tabIndex={-1}
        onMouseDown={(event) => event.preventDefault()} onClick={() => complete(option, completion)}>
        <span>{option.label}</span>{option.detail && <small>{option.detail}</small>}
      </button>)}
    </div>}
    <div className="db-sql-tools db-data-toolbar">
      {children}
      <div className="db-sql-edit-actions">
        <button type="button" className="btn btn-sm btn-ghost" title={t('SQL 补全') + ' (Ctrl + Space)'} onClick={() => {
          editor.current?.focus();
          setMode(mode ? undefined : 'explicit');
          setSelected(0);
        }}>{t('SQL 补全')}</button>
        <button type="button" className="btn btn-sm btn-ghost" disabled={!value.trim()} onClick={() => format(false)}>{t('格式化全文')}</button>
        {visible && ai && sqlReference && <button type="button" className="btn btn-sm btn-ghost"
          onClick={() => ai.attach(sqlReference, true)}>{t('用 AI 解释 SQL')}</button>}
        {state?.selection.main.empty === false &&
          <button type="button" className="btn btn-sm btn-ghost" onClick={() => format(true)}>{t('格式化选区')}</button>}
      </div>
    </div>
  </div>;
}

function useSQLColumns(work: string, profile: string, catalog: Catalog, targetJSON: string) {
  const cache = useRef<{ work: string; profile: string; catalog: Catalog; values: Map<string, readonly string[]> }>();
  const [, render] = useState(0);
  useEffect(() => {
    if (!cache.current || cache.current.work !== work || cache.current.profile !== profile || cache.current.catalog !== catalog) {
      cache.current = { work, profile, catalog, values: new Map() };
    }
    const { values } = cache.current;
    const pending = new Set<string>();
    const targets: string[] = JSON.parse(targetJSON);
    let alive = true;
    async function read() {
      for (const key of targets) {
        if (!alive || values.has(key)) continue;
        const [schema, table] = JSON.parse(key);
        const request = crypto.randomUUID();
        pending.add(request);
        try {
          const structure = await GetDatabaseTableStructure(work, { connectionId: profile, database: catalog.database, schema, table }, request);
          if (alive) values.set(key, (structure.columns ?? []).map(({ name }) => name));
        } catch {
          if (alive) values.set(key, []);
        } finally {
          pending.delete(request);
        }
        if (alive) render((revision) => revision + 1);
      }
    }
    void read();
    return () => {
      alive = false;
      for (const request of pending) void CancelDatabaseRequest(work, request).catch(() => {});
    };
  }, [work, profile, catalog, targetJSON]);
  return cache.current?.work === work && cache.current.profile === profile && cache.current.catalog === catalog
    ? cache.current.values : emptyColumns;
}
