import { useLayoutEffect, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { t } from '../../i18n';

export type ObjectBrowserState = { kind: string; selected?: string; search: string };
export type ObjectColumn<T> = [keyof T, string];

export function useObjectList<T extends { name: string }>(items: T[], columns: ObjectColumn<T>[], keyOf: (item: T) => string,
  view: ObjectBrowserState, setView: (view: ObjectBrowserState) => void, visible: boolean) {
  const [sort, setSort] = useState<{ field: keyof T; desc: boolean }>({ field: 'name', desc: false });
  const active = useRef<HTMLButtonElement>(null);
  const needle = view.search.trim().toLowerCase();
  const rows = items.filter(item => !needle || columns.some(([key]) => String(item[key] ?? '').toLowerCase().includes(needle)));
  rows.sort((a, b) => (sort.desc ? -1 : 1) * (sort.field === 'oid' || sort.field === 'fillfactor'
    ? Number(a[sort.field]) - Number(b[sort.field]) : String(a[sort.field] ?? '').localeCompare(String(b[sort.field] ?? ''))));
  const selected = rows.find(item => keyOf(item) === view.selected) ?? rows[0];
  function select(item: T) {
    setView({ ...view, selected: keyOf(item) });
  }
  useLayoutEffect(() => {
    if (!visible) return;
    if (selected && keyOf(selected) !== view.selected) select(selected);
    const table = active.current?.closest('.db-routine-table');
    if (!table) return;
    const reveal = () => active.current?.scrollIntoView({ block: 'nearest', inline: 'nearest' });
    reveal();
    if (typeof ResizeObserver === 'undefined') return;
    const resize = new ResizeObserver(reveal);
    resize.observe(table);
    return () => resize.disconnect();
  }, [selected, sort, view.search, visible]);

  function renderList(title: string, icon: ReactNode, open: (item: T) => void, empty?: ReactNode) {
    return <div className="db-routine-table">
      <table aria-label={title}>
        <thead><tr>{columns.map(([key, label]) => <th key={String(key)} scope="col"
          aria-sort={sort.field !== key ? 'none' : sort.desc ? 'descending' : 'ascending'}>
          <button type="button" onClick={() => setSort({ field: key, desc: sort.field === key && !sort.desc })}>{label}
            {sort.field === key && <span aria-hidden="true">{sort.desc ? ' ↓' : ' ↑'}</span>}
          </button></th>)}</tr></thead>
        <tbody>{rows.map((item, index) => <tr key={keyOf(item)} aria-selected={item === selected}
          onClick={() => select(item)} onDoubleClick={() => open(item)}>
          {columns.map(([key]) => <td key={String(key)} title={String(item[key] ?? '')}>
            {key === 'name' ? <button type="button" ref={item === selected ? active : undefined} tabIndex={item === selected ? 0 : -1}
              onKeyDown={event => {
                if (!['ArrowDown', 'ArrowUp'].includes(event.key)) return;
                event.preventDefault();
                const next = rows[index + (event.key === 'ArrowDown' ? 1 : -1)];
                if (next) { select(next); requestAnimationFrame(() => active.current?.focus()); }
              }}>{icon}<span>{item.name}</span></button> : String(item[key] ?? '') || '—'}
          </td>)}
        </tr>)}</tbody>
      </table>
      {!rows.length && (empty ?? <p className="db-message">{t(needle ? '没有匹配的对象。' : '暂无对象。')}</p>)}
    </div>;
  }
  return { selected, count: rows.length, renderList };
}
