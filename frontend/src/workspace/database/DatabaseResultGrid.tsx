import { csvText, jsonText, insertText, referenceDDL, type GridTarget } from './databaseGridFormats';
import { useEffect, useId, useImperativeHandle, useLayoutEffect, useRef, useState } from 'react';
import type { FormEvent, MouseEvent, ReactNode } from 'react';
import { createPortal } from 'react-dom';
import { service } from '../../../wailsjs/go/models';
import { copyMenuText, pasteMenuText, useContextMenu } from '../../components/ContextMenu';
import { useConfirmation } from '../../components/ConfirmationDialog';
import { useToast } from '../../components/Toast';
import { diagnostic, t } from '../../i18n';
import { formatDatabaseClipboard, maxPasteBytes, parseDatabaseClipboard } from './databaseClipboard';
import { rowIdentity, type DraftRows } from './databaseEdits';
import { ColumnResize, columnMeasurer, columnWidth, displayOrder, useColumnSizes, useGridLayout, type GridColumns } from './databaseGridLayout';

export function Grid({ columns, rows, emptyMessage = t('没有返回数据。'), sortedColumn, descending, resultRows = false, cellEditable, cellTitle, cellChanged, cellSelected, cellDeleted, cellMatch, onEditCell, onOpenRow, visible = true, sizing, keyboardCell }: {
  columns: ReactNode[];
  rows: ReactNode[][];
  emptyMessage?: string;
  sortedColumn?: number;
  descending?: boolean;
  resultRows?: boolean;
  cellTitle?(row: number, column: number): string | undefined;
  cellChanged?(row: number, column: number): boolean;
  cellEditable?(row: number, column: number): boolean;
  cellSelected?(row: number, column: number): boolean;
  cellMatch?(row: number, column: number): string | undefined;
  cellDeleted?(row: number, column: number): boolean;
  onEditCell?(event: MouseEvent<HTMLTableCellElement>, row: number, column: number): void;
  onOpenRow?(index: number): void;
  visible?: boolean;
  sizing?: GridColumns;
  keyboardCell?: GridPosition;
}) {
  const grid = useRef<HTMLDivElement>(null);
  const sizes = useColumnSizes(grid, sizing);
  // Native autofocus doesn't account for the sticky row gutter, columns or header.
  useLayoutEffect(() => {
    const el = grid.current;
    if (!el || (!sizing?.editor && !keyboardCell)) return;
    const cell = keyboardCell
      ? el.querySelector('tbody')?.rows[keyboardCell.row]?.cells[keyboardCell.column + 1]
      : el.querySelector('.db-inline-edit')?.closest('td');
    if (!cell) return;
    const bounds = el.getBoundingClientRect();
    const rect = cell.getBoundingClientRect();
    const top = bounds.top + (el.querySelector('thead')?.offsetHeight ?? 0);
    if (rect.top < top) el.scrollTop += rect.top - top;
    else if (rect.bottom > bounds.top + el.clientHeight) el.scrollTop += rect.bottom - bounds.top - el.clientHeight;
    if (cell.dataset.pinned) return;
    const pinnedWidth = sizes?.pinnedWidth ?? el.querySelector('th')?.offsetWidth ?? 0;
    const left = bounds.left + pinnedWidth;
    if (rect.left < left || rect.width > el.clientWidth - pinnedWidth) el.scrollLeft += rect.left - left;
    else if (rect.right > bounds.left + el.clientWidth) el.scrollLeft += rect.right - bounds.left - el.clientWidth;
  }, [sizing?.editor, sizes?.pinnedWidth, keyboardCell]);
  const scroll = useRef({ top: sizing?.scrollTop.current ?? 0, left: 0 });
  useLayoutEffect(() => {
    if (visible && grid.current) {
      grid.current.scrollTop = scroll.current.top;
      grid.current.scrollLeft = scroll.current.left;
    }
  }, [visible]);
  return <div className="db-grid-wrap" tabIndex={0} ref={grid} onScroll={({ currentTarget }) => {
    if (!visible) return;
    scroll.current = { top: currentTarget.scrollTop, left: currentTarget.scrollLeft };
    if (sizing) sizing.scrollTop.current = currentTarget.scrollTop;
  }}>
    <table className={resultRows ? 'db-grid db-grid-with-row-numbers' : 'db-grid'}
      style={sizes && { width: sizes.total }} data-sized={sizes ? true : undefined}>
      {sizes && <colgroup>{sizes.cells.map(({ width }, i) => <col key={i} style={{ width }} />)}</colgroup>}
      <thead><tr>{columns.map((column, index) => <th key={index} scope="col"
        style={sizes && { left: sizes.cells[index].left }} data-pinned={sizes?.cells[index].left !== undefined || undefined}
        aria-sort={index === sortedColumn ? (descending ? 'descending' : 'ascending') : undefined}>{column}</th>)}</tr></thead>
      <tbody>{rows.map((cells, index) => <tr key={index}
        onDoubleClick={onOpenRow && (() => onOpenRow(index))}>
        {cells.map((cell, column) => {
          const editable = cellEditable?.(index, column);
          const left = sizes?.cells[column].left;
          return <td key={column} title={cellTitle?.(index, column) ?? (typeof cell === 'string' ? cell : undefined)}
            style={left === undefined ? undefined : { left }} data-pinned={left !== undefined || undefined}
            data-changed={cellChanged?.(index, column) || undefined}
            data-editable={editable || undefined} data-selected={cellSelected?.(index, column) || undefined}
            data-match={cellMatch?.(index, column)} data-deleted={cellDeleted?.(index, column) || undefined}
            data-row={resultRows ? index : undefined} data-column={resultRows ? column - 1 : undefined}
            tabIndex={resultRows && column > 0 ? -1 : undefined}
            onDoubleClick={editable ? (event) => onEditCell?.(event, index, column) : undefined}>{cell}</td>;
        })}
      </tr>)}</tbody>
    </table>
    {!rows.length && <p className="db-result-message" role="status">{emptyMessage}</p>}
  </div>;
}

export function StructureTables({ structure, target }: { structure: service.DatabaseTableStructure; target: GridTarget }) {
  const columns = structure.columns ?? [];
  const constraints = structure.constraints ?? [];
  const indexes = structure.indexes ?? [];
  const foreign = constraints.filter(item => /foreign|^f$/i.test(item.kind) || /foreign key/i.test(item.definition));
  const pages = [t('字段'), t('索引'), t('外键'), t('约束'), 'DDL'];
  const counts = [columns.length, indexes.length, foreign.length, constraints.length];
  const [page, setPage] = useState(0);
  const ddl = referenceDDL(target, structure);
  const toast = useToast();
  return <div>
    <div role="group" className="db-structure-tabs" aria-label={t('表结构')}>
      {pages.map((label, i) => <button key={label} type="button" aria-pressed={i === page}
        onClick={() => setPage(i)}>{label}{i < counts.length && ' · ' + counts[i]}</button>)}
    </div>
    {page === 0 && <Grid columns={[t('名称'), t('类型'), t('可为空'), t('默认值'), t('自增'), t('生成列')]}
      rows={columns.map(({ name, type, nullable, default: value, autoIncrement, generated }) =>
        [name, type, t(nullable ? '是' : '否'), value ?? '—', t(autoIncrement ? '是' : '否'), t(generated ? '是' : '否')])} />}
    {page === 1 && <Grid columns={[t('名称'), t('字段'), t('唯一'), t('主键'), t('定义')]}
      rows={indexes.map(({ name, columns, unique, primary, definition }) => [name, (columns ?? []).join(', '),
        t(unique ? '是' : '否'), t(primary ? '是' : '否'), definition || '—'])} />}
    {(page === 2 || page === 3) && <Grid columns={[t('名称'), t('类型'), t('定义')]}
      rows={(page === 2 ? foreign : constraints).map(({ name, kind, definition }) => [name, kind, definition])} />}
    {page === 4 && <section>
      <p>{t('参考 DDL 仅根据字段与主键生成，未包含默认值、索引、其他约束及引擎属性。')}</p>
      <button type="button" className="btn btn-sm" disabled={!columns.length}
        onClick={() => void copyMenuText(ddl).catch(error => toast.error(diagnostic(error)))}>{t('复制 DDL')}</button>
      <pre>{columns.length ? ddl : t('没有返回数据。')}</pre>
    </section>}
  </div>;
}

type SaveCell = (row: (string | null)[], column: number, value: string | null) => Promise<void>;
type GridPosition = { row: number; column: number };
type GridSelection = { anchor: GridPosition; end: GridPosition; keyboard?: boolean } | { rows: Set<number>; anchor: number };
type SaveRows = (result: service.DatabaseQueryResult, rows: service.DatabaseRowChange[]) => Promise<void>;
export type AppendPaste = { values: (string | null)[][]; header: boolean; mapping: string[] };

export function appendMapping(firstRow: (string | null)[], header: boolean, page: service.DatabaseQueryResult, frozen: string[]) {
  const writable = page.editing?.insertColumns ?? [];
  // Full-width selections include identity/generated cells. Preserve their
  // positions but never redirect their values to the next writable column.
  const fields = displayOrder(page.columns ?? [], frozen).map(i => page.columns[i].name);
  const positional = firstRow.length === fields.length ? fields : fields.filter(name => writable.includes(name));
  return firstRow.map((value, index) => {
    const name = header ? value : positional[index];
    return name && writable.includes(name) ? name : '';
  });
}

function gridPosition(target: EventTarget): GridPosition | undefined {
  const cell = target instanceof Element ? target.closest<HTMLTableCellElement>('td[data-row]') : null;
  return cell ? { row: Number(cell.dataset.row), column: Number(cell.dataset.column) } : undefined;
}

function RecordDetails({ columns, rows, offset, initialRow, canEdit, onSave, onClose, visible }: {
  columns: service.DatabaseQueryColumn[];
  rows: (string | null)[][];
  offset: number;
  initialRow: number;
  canEdit(row: number, column: number): boolean;
  onSave?: SaveCell;
  onClose(): void;
  visible: boolean;
}) {
  const [row, setRow] = useState(initialRow);
  const [edit, setEdit] = useState<{ column: number; value: string; isNull: boolean }>();
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');
  const dialog = useRef<HTMLDialogElement>(null);
  const body = useRef<HTMLDivElement>(null);
  const title = useId();
  const editLabel = useId();
  const editor = useRef<HTMLTextAreaElement>(null);

  useEffect(() => {
    if (!visible) return;
    const element = dialog.current;
    element?.showModal();
    return () => element?.close();
  }, [visible]);

  useEffect(() => {
    if (edit && !edit.isNull) editor.current?.focus({ preventScroll: true });
  }, [edit?.column, edit?.isNull]);

  function chooseRow(nextRow: number) {
    if (nextRow < 0 || nextRow >= rows.length) return;
    setRow(nextRow);
    if (body.current) body.current.scrollTop = 0;
  }

  function close() {
    dialog.current?.close();
    onClose();
  }

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!edit || !onSave || saving) return;
    setSaving(true);
    setError('');
    try {
      await onSave(rows[row], edit.column, edit.isNull ? null : edit.value);
      close();
    } catch (failure) {
      setError(diagnostic(failure));
    } finally {
      setSaving(false);
    }
  }

  return <dialog ref={dialog} className="modal db-record-dialog" aria-labelledby={title}
    onCancel={(event) => { event.preventDefault(); if (!saving) close(); }}>
    <header className="modal-head">
      <h2 className="modal-title" id={title}>{t('第 {0} 行详情', offset + row + 1)}</h2>
    </header>
    <div ref={body} className="modal-body db-record-body">
      {edit ? <form id={editLabel} className="db-cell-edit" onSubmit={(event) => void save(event)}>
        <label className="field">
          <span className="field-label">{columns[edit.column].name} · {columns[edit.column].type}</span>
          <textarea ref={editor} className="input" value={edit.value} rows={5} spellCheck={false} readOnly={saving || edit.isNull}
            onChange={(event) => setEdit({ ...edit, value: event.target.value })} />
        </label>
        <label className="db-form-check"><input type="checkbox" checked={edit.isNull} disabled={saving}
          onChange={(event) => setEdit({ ...edit, isNull: event.target.checked })} />{t('设为 NULL')}</label>
        {error && <p className="alert alert-error" role="alert">{error}</p>}
      </form> :
      <dl className="db-record-fields">
        {columns.map(({ name, type }, index) => {
          const value = rows[row]?.[index] ?? null;
          return <div key={index} className="db-record-field">
            <dt><span>{name}</span>{type && <small>{type}</small>}</dt>
            <dd>{value === null ? <i>NULL</i> : value === '' ? <i>{t('空字符串')}</i> : <pre>{value}</pre>}
              {canEdit(row, index) && <button type="button" className="btn btn-sm btn-ghost"
                aria-label={t('编辑字段 {0}', name)} onClick={() => {
                  setError('');
                  setEdit({ column: index, value: value ?? '', isNull: value === null });
                }}>{t('编辑')}</button>}
            </dd>
          </div>;
        })}
      </dl>}
    </div>
    <footer className="modal-footer db-form-actions">
      {edit ? <>
        <button className="btn btn-sm btn-ghost" type="button" disabled={saving}
          onClick={() => setEdit(undefined)}>{t('取消')}</button>
        <button className="btn btn-sm btn-primary" type="submit" form={editLabel} disabled={saving ||
          (edit.isNull ? null : edit.value) === rows[row][edit.column]}>{t(saving ? '正在暂存…' : '暂存')}</button>
      </> : <>
      <button className="btn btn-sm" type="button" aria-disabled={row === 0} onClick={() => chooseRow(row - 1)}>{t('上一条记录')}</button>
      <button className="btn btn-sm" type="button" aria-disabled={row === rows.length - 1} onClick={() => chooseRow(row + 1)}>{t('下一条记录')}</button>
      <button className="btn btn-sm btn-ghost" type="button" onClick={close} autoFocus>{t('关闭')}</button>
      </>}
    </footer>
  </dialog>;
}

export function ResultGrid({ table, findOpen, onFind, result, onSort, orders = [], offset = 0, onSave, drafts, onSelectionChange, visible, preferences }: {
  table?: GridTarget;
  findOpen?: boolean;
  onFind?(show: boolean): void;
  drafts?: DraftRows;
  result: service.DatabaseQueryResult;
  onSort?(column: string): void;
  orders?: service.DatabasePreviewSort[];
  offset?: number;
  onSave?: SaveRows;
  onSelectionChange?(result: service.DatabaseQueryResult, rows: number[]): void;
  visible: boolean;
  preferences?: ReturnType<typeof useGridLayout>;
}) {
  const confirm = useConfirmation();
  const toast = useToast();
  const openMenu = useContextMenu();
  const [detail, setDetail] = useState<{ result: service.DatabaseQueryResult; index: number }>();
  const [selected, setSelected] = useState<{ result: service.DatabaseQueryResult; range: GridSelection }>();
  const [inline, setInline] = useState<GridPosition & { result: typeof result; value: string; isNull: boolean }>();
  const activeResult = useRef<typeof result>();
  const drag = useRef<{ result: typeof result; anchor: GridPosition }>();
  const pending = useRef(false);
  const grid = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    activeResult.current = visible ? result : undefined;
    setInline(undefined);
    drag.current = undefined;
    return () => { activeResult.current = undefined; };
  }, [result, visible]);
  const selection = selected?.result === result ? selected.range : undefined;
  // All grid interactions use visual coordinates. Keep the original result for stale-request
  // checks and address mutations by field name and primary key, never by display position.
  const source = result.columns ?? [];
  const layout = preferences?.layout;
  const order = displayOrder(source, layout?.frozen ?? []);
  const fields = order.map(i => source[i]);
  const editing = result.editing;
  const keyIndexes = editing ? editing.key.map((name) => fields.findIndex((field) => field.name === name)) : [];
  function canEdit(row: number, column: number) {
    return Boolean(onSave && editing && fields[column] && editing.columns.includes(fields[column].name) &&
      keyIndexes.length && keyIndexes.every((index) => typeof rows[row]?.[index] === 'string') &&
      drafts?.get(rowKeys[row])?.operation !== 'delete');
  }
  function keyFor(row: (string | null)[], sourceOrder = false) {
    return Object.fromEntries(editing ? editing.key.map((name, i) => {
      const index = keyIndexes[i];
      return [name, row[sourceOrder ? order[index] : index] as string];
    }) : []);
  }

  const sourceRows = result.rows ?? [];
  const rowKeys = sourceRows.map(row => rowIdentity(keyFor(row, true)));
  const staged = rowKeys.map(key => new Map((drafts?.get(key)?.changes ?? []).map(c => [c.column, c])));
  const rows = sourceRows.map((row, index) => order.map((i, column) => {
    const value = row[i];
    const change = staged[index].get(fields[column].name);
    return change ? change.value ?? null : value;
  }));

  useImperativeHandle(preferences?.fitColumns, () => () => {
    const measure = columnMeasurer(grid.current?.querySelector('table') ?? null);
    if (!measure || !preferences || !layout) return;
    const widths = Object.fromEntries(fields.map(({ name }, index) =>
      [name, measure(name, rows.map(row => row[index]))]));
    preferences.update({ ...layout, widths });
  });

  const [search, setSearch] = useState('');
  const [position, setPosition] = useState(0);
  const query = findOpen && search.toLowerCase();
  const hits: number[] = [];
  if (query) rows.forEach((row, y) => row.forEach((value, x) => {
    if ((value ?? 'NULL').toLowerCase().includes(query)) hits.push(y * fields.length + x);
  }));
  const matches = new Set(hits);
  const hit = hits.length ? position % hits.length : 0;
  const activeHit = hits[hit];
  useLayoutEffect(() => {
    if (visible && activeHit !== undefined) {
      grid.current?.querySelector('[data-match=active]')?.scrollIntoView?.({ block: 'center', inline: 'center' });
    }
  }, [visible, activeHit, result]);
  const move = (direction: number) => setPosition(hits.length ? (hit + direction + hits.length) % hits.length : 0);

  function begin(row: number, column: number) {
    const value = rows[row][column];
    selectRange({ row, column });
    setInline({ result, row, column, value: value ?? '', isNull: value === null });
  }

  const leavingEditor = useRef(false);
  function finish(direction: -1 | 0 | 1 | 'down', restoreFocus = true) {
    if (!inline || inline.result !== activeResult.current || !onSave) return;
    const { row, column, isNull, value } = inline;
    const next = isNull ? null : value;
    if (next !== rows[row][column]) {
      void onSave(result, [service.DatabaseRowChange.createFrom({
        key: keyFor(rows[row]), changes: [{ column: fields[column].name, before: rows[row][column], value: next }],
      })]).catch(error => toast.error(diagnostic(error)));
    }
    if (direction === 'down') {
      for (let i = row + 1; i < rows.length; i++) {
        if (canEdit(i, column)) {
          selectRange({ row: i, column }, undefined, true);
          break;
        }
      }
    } else if (direction) {
      const width = fields.length;
      for (let i = row * width + column + direction; i >= 0 && i < rows.length * width; i += direction) {
        if (canEdit(Math.floor(i / width), i % width)) return begin(Math.floor(i / width), i % width);
      }
    }
    setInline(undefined);
    if (restoreFocus) {
      leavingEditor.current = true;
      grid.current?.focus({ preventScroll: true });
      leavingEditor.current = false;
    }
  }

  function renderCell(value: string | null, row: number, column: number) {
    if (!inline || inline.result !== result || inline.row !== row || inline.column !== column || !canEdit(row, column)) {
      return value === null ? <i>NULL</i> : value === '' ? <i>""</i> : value;
    }
    return <div className="db-inline-edit" onMouseDown={e => e.stopPropagation()} onDoubleClick={e => e.stopPropagation()}
      onCopy={e => e.stopPropagation()} onPaste={e => e.stopPropagation()} onContextMenu={e => e.stopPropagation()}
      onBlur={e => {
        if (!leavingEditor.current && !e.currentTarget.contains(e.relatedTarget)) finish(0, false);
      }}
      onKeyDown={e => {
        e.stopPropagation();
        if (e.nativeEvent.isComposing || !['Escape', 'Enter', 'Tab'].includes(e.key) || (e.key === 'Enter' && e.shiftKey)) return;
        e.preventDefault();
        if (e.key === 'Escape') {
          setInline(undefined);
          leavingEditor.current = true;
          grid.current?.focus();
          leavingEditor.current = false;
        } else finish(e.key === 'Tab' ? (e.shiftKey ? -1 : 1) : 'down');
      }}>
      <textarea autoFocus rows={2} aria-label={fields[column].name} value={inline.value} readOnly={inline.isNull}
        onChange={e => setInline({ ...inline, value: e.target.value })} />
      <label><input type="checkbox" checked={inline.isNull}
        onChange={e => setInline({ ...inline, isNull: e.target.checked })} /> NULL</label>
    </div>;
  }

  function selectRange(anchor: GridPosition, end = anchor, keyboard = false) {
    setSelected({ result, range: { anchor, end, keyboard } });
    onSelectionChange?.(result, []);
  }

  function selectRow(event: MouseEvent<HTMLButtonElement>, row: number) {
    const previous = selection && 'rows' in selection ? selection : undefined;
    const anchor = previous?.anchor ?? row;
    const next = new Set(previous?.rows);
    if (event.shiftKey) {
      for (let index = Math.min(anchor, row); index <= Math.max(anchor, row); index++) next.add(index);
    } else if (next.has(row)) {
      next.delete(row);
    } else {
      next.add(row);
    }
    setSelected(next.size ? { result, range: { rows: next, anchor: event.shiftKey ? anchor : row } } : undefined);
    onSelectionChange?.(result, [...next]);
    grid.current?.focus({ preventScroll: true });
  }

  function isSelected(row: number, column: number) {
    if (!selection) return false;
    if ('rows' in selection) return selection.rows.has(row);
    const { anchor, end } = selection;
    return row >= Math.min(anchor.row, end.row) && row <= Math.max(anchor.row, end.row) &&
      column >= Math.min(anchor.column, end.column) && column <= Math.max(anchor.column, end.column);
  }

  function extract(range: GridSelection) {
    if ('rows' in range) return { columns: fields, data: [...range.rows].sort((a, b) => a - b).map(i => rows[i]) };
    const { anchor, end } = range;
    const left = Math.min(anchor.column, end.column);
    const right = Math.max(anchor.column, end.column) + 1;
    return {
      columns: fields.slice(left, right),
      data: rows.slice(Math.min(anchor.row, end.row), Math.max(anchor.row, end.row) + 1).map(row => row.slice(left, right)),
    };
  }

  function copyText(range: GridSelection) {
    return formatDatabaseClipboard(extract(range).data);
  }

  function pasteFromClipboard(range: { anchor: GridPosition; end: GridPosition }) {
    const { anchor, end } = range;
    const target = { row: Math.min(anchor.row, end.row), column: Math.min(anchor.column, end.column) };
    return pasteMenuText().then((text) => paste(target, text));
  }

  async function paste(target: GridPosition, text: string) {
    if (!onSave || pending.current || activeResult.current !== result || !text.length) return;
    if (text.length > maxPasteBytes || new TextEncoder().encode(text).byteLength > maxPasteBytes) {
      toast.error(t('剪贴板数据超过 2 MiB。'));
      return;
    }
    const values = parseDatabaseClipboard(text);
    if (!values) {
      toast.error(t('请粘贴列数一致的表格数据，最多 1000 行、2000 个单元格。'));
      return;
    }
    const width = values[0].length;
    if (target.row + values.length > rows.length || target.column + width > fields.length) {
      toast.error(t('粘贴范围超出当前页，请调整起始单元格或每页行数。'));
      return;
    }
    const changes: service.DatabaseRowChange[] = [];
    for (const [y, entry] of values.entries()) {
      const row = rows[target.row + y];
      const cells: service.DatabaseCellChange[] = [];
      for (const [x, value] of entry.entries()) {
        const column = target.column + x;
        if (row[column] === value) continue;
        if (!canEdit(target.row + y, column)) {
          toast.error(t('粘贴选区包含不可编辑的字段 {0}。', fields[column].name));
          return;
        }
        cells.push(service.DatabaseCellChange.createFrom({ column: fields[column].name, before: row[column], value }));
      }
      if (cells.length) changes.push(service.DatabaseRowChange.createFrom({ key: keyFor(row), changes: cells }));
    }
    if (!changes.length) {
      toast.info(t('粘贴内容与现有数据相同。'));
      return;
    }
    pending.current = true;
    try {
      const total = changes.reduce((count, row) => count + (row.changes?.length ?? 0), 0);
      if (!await confirm({
        title: t('粘贴表格数据'),
        message: t('覆盖第 {0}–{1} 行，从「{2}」到「{3}」，将修改 {4} 行、{5} 个单元格。',
          offset + target.row + 1, offset + target.row + values.length, fields[target.column].name,
          fields[target.column + width - 1].name, changes.length, total),
        actionLabel: t('暂存'),
      }) || activeResult.current !== result) return;
      await onSave(result, changes);
      if (activeResult.current === result) toast.success(t('已暂存 {0} 行。', changes.length));
    } catch (error) {
      if (activeResult.current === result) toast.error(diagnostic(error));
    } finally {
      pending.current = false;
    }
  }
  const columns = fields.map(({ name, type }, column) => {
    const index = orders.findIndex((order) => order.column === name);
    if (!onSort || !layout || !preferences) return <span title={type}>{name}</span>;
    const pinned = layout.frozen.includes(name);
    const pinLabel = t(pinned ? '取消冻结字段 {0}' : '冻结字段 {0}', name);
    return <div className="db-column-header">
      <button type="button" className="db-column-sort" onClick={() => onSort(name)} title={name + ' · ' + type}>
        {name} <span aria-hidden="true">{index >= 0 && `${orders[index].descending ? '↓' : '↑'}${orders.length > 1 ? index + 1 : ''}`}</span>
      </button>
      <button type="button" className="db-column-pin" title={pinLabel} aria-label={pinLabel} aria-pressed={pinned}
        onClick={() => preferences.update({ ...layout, frozen: pinned
          ? layout.frozen.filter(field => field !== name) : [...layout.frozen, name] })}>
        <svg width="13" height="13" viewBox="0 0 16 16" stroke="currentColor" fill={pinned ? 'currentColor' : 'none'} aria-hidden="true">
          <path d="M5 2h6l-1 5 3 3H3l3-3zM8 10v5" />
        </svg>
      </button>
      <ColumnResize key={name} name={name} visible={visible} width={columnWidth(layout, name)} values={() => rows.map(row => row[column])}
        onResize={width => preferences.update({ ...layout, widths: { ...layout.widths, [name]: width } })} />
    </div>;
  });
  const sortedIndex = orders.length ? fields.findIndex(({ name }) => name === orders[0].column) : -1;
  return <>
    <div ref={grid} className="db-result-selection" tabIndex={0} role="group" aria-label={t('结果表格')}
      onMouseDown={(event) => {
        const cell = gridPosition(event.target);
        if (event.button !== 0 || !cell || cell.column < 0) return;
        event.preventDefault();
        const anchor = event.shiftKey && selection && 'end' in selection ? selection.anchor : cell;
        drag.current = { result, anchor };
        selectRange(anchor, cell);
        grid.current?.focus({ preventScroll: true });
      }}
      onMouseOver={(event) => {
        const cell = gridPosition(event.target);
        if (!(event.buttons & 1)) drag.current = undefined;
        if (drag.current?.result === result && cell && cell.column >= 0) selectRange(drag.current.anchor, cell);
      }}
      onMouseUp={() => { drag.current = undefined; }}
      onKeyDown={(event) => {
        if (event.target !== grid.current || event.nativeEvent.isComposing) return;
        const modifier = event.metaKey || event.ctrlKey;
        const key = event.key.toLowerCase();
        if (!modifier && !event.altKey && selection && 'end' in selection) {
          const { anchor, end } = selection;
          if (['ArrowUp', 'ArrowDown', 'ArrowLeft', 'ArrowRight'].includes(event.key)) {
            event.preventDefault();
            event.stopPropagation();
            const row = end.row + (event.key === 'ArrowUp' ? -1 : event.key === 'ArrowDown' ? 1 : 0);
            const column = end.column + (event.key === 'ArrowLeft' ? -1 : event.key === 'ArrowRight' ? 1 : 0);
            if (row < 0 || row >= rows.length || column < 0 || column >= fields.length) return;
            const next = { row, column };
            selectRange(event.shiftKey ? anchor : next, next, true);
          } else if (!event.shiftKey && (event.key === 'Enter' || event.key === 'F2') && canEdit(end.row, end.column)) {
            event.preventDefault();
            event.stopPropagation();
            if (!event.repeat) begin(end.row, end.column);
          }
        }
        if (modifier && key === 'f' && onFind) {
          event.preventDefault();
          onFind(true);
          grid.current?.querySelector<HTMLInputElement>('.db-grid-find input')?.focus();
        }
        if (event.key === 'Escape' && selection) {
          event.preventDefault();
          event.stopPropagation();
          setSelected(undefined);
          onSelectionChange?.(result, []);
        }
        if (modifier && key === 'a' && rows.length) {
          event.preventDefault();
          const all = rows.map((_, i) => i);
          setSelected({ result, range: { rows: new Set(all), anchor: 0 } });
          onSelectionChange?.(result, all);
        }
        if (modifier && key === 'c' && selection) {
          event.preventDefault();
          void copyMenuText(copyText(selection)).catch((error) => toast.error(diagnostic(error)));
        }
        if (modifier && key === 'v' && onSave && editing && selection && 'end' in selection) {
          event.preventDefault();
          void pasteFromClipboard(selection).catch((error) => toast.error(diagnostic(error)));
        }
      }}
      onCopy={(event) => {
        if (!selection) return;
        event.preventDefault();
        event.clipboardData.setData('text/plain', copyText(selection));
      }}
      onPaste={(event) => {
        if (!onSave || !editing || !selection || 'rows' in selection) return;
        event.preventDefault();
        const { anchor, end } = selection;
        void paste({ row: Math.min(anchor.row, end.row), column: Math.min(anchor.column, end.column) },
          event.clipboardData.getData('text/plain'));
      }}
      onContextMenu={(event) => {
        const cell = gridPosition(event.target);
        if (!cell) return;
        const range = isSelected(cell.row, cell.column) && selection ? selection
          : cell.column < 0 ? { rows: new Set([cell.row]), anchor: cell.row } : { anchor: cell, end: cell };
        setSelected({ result, range });
        onSelectionChange?.(result, 'rows' in range ? [...range.rows] : []);
        grid.current?.focus({ preventScroll: true });
        const target = 'end' in range ? range : undefined;
        const { columns, data } = extract(range);
        const names = columns.map(column => column.name);
        const fullRows = 'rows' in range ? data : rows.slice(Math.min(range.anchor.row, range.end.row), Math.max(range.anchor.row, range.end.row) + 1);
        openMenu(event, t('表格操作'), [[{ label: t('复制'), run: () => copyMenuText(copyText(range)) },
          { label: t('复制列名'), run: () => copyMenuText(formatDatabaseClipboard([names])) },
          { label: t('复制整行'), run: () => copyMenuText(formatDatabaseClipboard(fullRows)) },
          { label: t('复制为 CSV'), run: () => copyMenuText(csvText(names, data)) },
          { label: t('复制为 JSON'), run: () => copyMenuText(jsonText(names, data)) },
          ...(table && ['mysql', 'mariadb', 'postgres', 'sqlite', 'doris'].includes(table.engine)
            ? [{ label: t('复制为 INSERT'), disabled: result.truncated, run: async () => copyMenuText(insertText(table, columns, data)) }] : []),
        ], [
          { label: t('粘贴'), disabled: !onSave || !editing || !target, run: async () => {
            if (target) await pasteFromClipboard(target);
          } }]]);
      }}>
    {findOpen && <div className="db-grid-find" onMouseDown={e => e.stopPropagation()} onCopy={e => e.stopPropagation()}
      onPaste={e => e.stopPropagation()} onKeyDown={e => {
        if (e.nativeEvent.isComposing) return;
        if (e.key === 'Enter' && e.target instanceof HTMLInputElement) move(e.shiftKey ? -1 : 1);
        else if (e.key === 'Escape') { onFind?.(false); grid.current?.focus(); }
        else return;
        e.stopPropagation();
        e.preventDefault();
      }}>
      <input autoFocus className="input" aria-label={t('查找当前页')} placeholder={t('查找当前页')}
        value={search} onChange={e => { setSearch(e.target.value); setPosition(0); }} />
      <output>{hits.length ? hit + 1 : 0} / {hits.length}</output>
      <button className="btn btn-sm btn-ghost" type="button" disabled={!hits.length} onClick={() => move(-1)}>{t('上一个')}</button>
      <button className="btn btn-sm btn-ghost" type="button" disabled={!hits.length} onClick={() => move(1)}>{t('下一个')}</button>
      <button className="btn btn-sm btn-ghost" type="button" onClick={() => onFind?.(false)}>{t('关闭')}</button>
    </div>}
    <Grid resultRows visible={visible}
      keyboardCell={selection && 'end' in selection && selection.keyboard ? selection.end : undefined}
      cellMatch={query ? (row, column) => {
        const index = row * fields.length + column - 1;
        if (column && matches.has(index)) return index === activeHit ? 'active' : 'match';
      } : undefined} columns={[<span aria-label={t('行号')}>#</span>, ...columns]}
      sizing={layout && preferences && { scrollTop: preferences.scrollTop, widths: fields.map(field => columnWidth(layout, field.name)), frozen: layout.frozen.length,
        editor: inline && JSON.stringify([inline.row, inline.column]) }}
      cellChanged={(row, column) => column > 0 && staged[row].has(fields[column - 1].name)}
      cellDeleted={(row) => drafts?.get(rowKeys[row])?.operation === 'delete'}
      cellTitle={(row, column) => {
        if (!column || canEdit(row, column - 1)) return;
        const name = fields[column - 1].name;
        const reason = !onSort ? t('查询结果只读') : !onSave ? t('只读模式') : result.truncated ? t('结果已截断') :
          !editing ? t('缺少可用主键或表不支持编辑') : editing.key.includes(name) ? t('主键只读') :
          !editing.columns.includes(name) ? t('字段类型、生成规则或权限限制') : t('当前行缺少主键或正在处理请求');
        return reason + ' · ' + t('可复制') + '\n' + (rows[row][column - 1] ?? 'NULL');
      }}
      cellEditable={editing ? (row, column) => canEdit(row, column - 1) : undefined}
      cellSelected={(row, column) => isSelected(row, column - 1)}
      onEditCell={(event, row, column) => {
        event.currentTarget.focus({ preventScroll: true });
        begin(row, column - 1);
      }}
      sortedColumn={sortedIndex < 0 ? undefined : sortedIndex + 1} descending={orders[0]?.descending}
      rows={rows.map((row, index) => [
        <div className="db-record-controls" data-operation={drafts?.get(rowKeys[index])?.operation === 'delete'
          ? 'delete' : staged[index].size ? 'update' : undefined}>
          <button type="button" className="db-record-select" aria-label={t('选择第 {0} 行', offset + index + 1)}
            aria-pressed={selection && 'rows' in selection ? selection.rows.has(index) : false}
            onClick={(event) => selectRow(event, index)}><span aria-hidden="true">✓</span></button>
          <button type="button" className="db-record-number" aria-label={t('查看第 {0} 行详情', offset + index + 1)}
            aria-haspopup="dialog" onClick={(event) => {
              event.currentTarget.focus({ preventScroll: true });
              setDetail({ result, index });
            }}>{offset + index + 1}</button>
        </div>,
        ...row.map((value, column) => renderCell(value, index, column)),
      ])} />
    </div>
    {detail?.result === result && createPortal(<RecordDetails columns={fields} rows={rows} offset={offset} visible={visible}
      initialRow={detail.index} canEdit={canEdit} onSave={onSave && (async (row, column, value) => {
        await onSave(result, [service.DatabaseRowChange.createFrom({
          key: keyFor(row), changes: [{ column: fields[column].name, before: row[column], value }],
        })]);
      })}
      onClose={() => setDetail(undefined)} />, document.body)}
  </>;
}
