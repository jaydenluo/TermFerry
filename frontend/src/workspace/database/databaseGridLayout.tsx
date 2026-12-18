import { useLayoutEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import type { RefObject } from 'react';
import { t } from '../../i18n';
import type { TableTarget } from './DatabaseTabs';

export type GridLayout = { widths: Record<string, number>; frozen: string[] };
const empty: GridLayout = { widths: {}, frozen: [] };
const minWidth = 80;
const maxWidth = 960;
const gutter = 80;
const clamp = (width: number) => Math.max(minWidth, Math.min(maxWidth, Math.round(width)));

function readLayout(key: string): GridLayout {
  try {
    const saved = JSON.parse(localStorage.getItem(key) || 'null');
    if (!saved || !Array.isArray(saved.frozen)) return empty;
    const widths = Object.entries(saved.widths ?? {}).flatMap(([name, value]) =>
      typeof value === 'number' && Number.isFinite(value) ? [[name, clamp(value)]] : []);
    const frozen = saved.frozen.filter((name: unknown): name is string => typeof name === 'string') as string[];
    return { widths: Object.fromEntries(widths), frozen: [...new Set(frozen)] };
  } catch { return empty; }
}

// TablePreview is keyed by the entire target. Workspace IDs are transient across reconnects.
export function useGridLayout(engine: string, target: TableTarget, columns?: { name: string }[]) {
  const key = 'termferry.database-grid-layout.' + JSON.stringify([
    engine, target.connectionId, target.database, target.schema, target.table,
  ]);
  const [layout, setLayout] = useState(() => readLayout(key));
  const [failed, setFailed] = useState(false);
  const scrollTop = useRef(0);
  const fitColumns = useRef<() => void>(null);
  useLayoutEffect(() => { scrollTop.current = 0; }, [columns]);
  function update(next: GridLayout) {
    setLayout(next);
    try {
      if (next.frozen.length || Object.keys(next.widths).length) localStorage.setItem(key, JSON.stringify(next));
      else localStorage.removeItem(key);
      setFailed(false);
    } catch { setFailed(true); }
  }
  // Only a successful preview establishes which fields still exist.
  useLayoutEffect(() => {
    if (!columns?.length) return;
    const names = new Set(columns.map(c => c.name));
    const frozen = layout.frozen.filter(name => names.has(name));
    const widths = Object.entries(layout.widths).filter(([name]) => names.has(name));
    if (frozen.length !== layout.frozen.length || widths.length !== Object.keys(layout.widths).length) {
      update({ frozen, widths: Object.fromEntries(widths) });
    }
  }, [columns]);
  return { layout, failed, update, scrollTop, fitColumns, reset: () => update(empty) };
}

export function displayOrder(columns: { name: string }[], frozen: string[]) {
  const rank = new Map(frozen.map((name, index) => [name, index]));
  return columns.map((_, i) => i).sort((a, b) =>
    (rank.get(columns[a].name) ?? rank.size) - (rank.get(columns[b].name) ?? rank.size));
}

export type GridColumns = { widths: number[]; frozen: number; editor?: string; scrollTop: { current: number } };

export function useColumnSizes(grid: RefObject<HTMLDivElement>, columns?: GridColumns) {
  const [viewport, setViewport] = useState(0);
  useLayoutEffect(() => {
    const el = grid.current;
    if (!el || !columns) return;
    const measure = () => { if (el.clientWidth) setViewport(el.clientWidth); };
    measure();
    if (typeof ResizeObserver === 'undefined') return;
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    return () => observer.disconnect();
  }, [grid, !!columns]);
  if (!columns) return;
  // Retain a usable scrolling lane even when a saved layout came from a much wider window.
  const space = viewport ? Math.max(0, viewport - gutter - 96) : Infinity;
  const count = Math.min(columns.frozen, Math.floor(space / minWidth));
  let remaining = space;
  let total = 0;
  const cells = [gutter, ...columns.widths].map((width, index) => {
    if (index > 0 && index <= count) {
      width = Math.min(width, remaining - (count - index) * minWidth);
      remaining -= width;
    }
    const left = index <= count ? total : undefined;
    total += width;
    return { width, left };
  });
  return { cells, total, pinnedWidth: cells[count].left! + cells[count].width };
}

export function columnWidth(layout: GridLayout, name: string) {
  return Object.hasOwn(layout.widths, name) ? layout.widths[name] : 140;
}

// Measure the rendered grid fonts once per fit, including room for sort and pin controls.
export function columnMeasurer(table: HTMLTableElement | null) {
  const header = table?.querySelector('.db-column-sort');
  if (!table || !header) return;
  const context = document.createElement('canvas').getContext('2d');
  if (!context) return;
  const headerFont = getComputedStyle(header).font;
  const cellFont = getComputedStyle(table).font;
  return (name: string, values: (string | null)[]) => {
    context.font = headerFont;
    let size = context.measureText(name).width + 60;
    context.font = cellFont;
    for (const value of values) {
      const text = value === null ? 'NULL' : value === '' ? '""' : value;
      size = Math.max(size, context.measureText(text.replace(/\s+/g, ' ')).width + 20);
      if (size >= maxWidth) break;
    }
    return clamp(Math.ceil(size));
  };
}

export function ColumnResize({ name, width, values, onResize, visible }: {
  name: string; visible: boolean; width: number; values: () => (string | null)[]; onResize(width: number): void;
}) {
  const drag = useRef<{ id: number; start: number; width: number; left: number }>();
  const [guide, setGuide] = useState<{ left: number; top: number; height: number }>();
  function cancel() {
    drag.current = undefined;
    setGuide(undefined);
  }
  useLayoutEffect(() => {
    if (!visible) cancel();
  }, [visible]);
  function fit(handle: HTMLElement) {
    const measure = columnMeasurer(handle.closest('table'));
    if (measure) onResize(measure(name, values()));
  }
  return <><span className="db-column-resize" role="separator" tabIndex={0} aria-orientation="vertical"
    title={t('拖动调整列宽，双击适配当前页内容')} aria-label={t('调整 {0} 列宽', name)}
    aria-valuemin={minWidth} aria-valuemax={maxWidth} aria-valuenow={width}
    onDoubleClick={event => fit(event.currentTarget)}
    onKeyDown={event => {
      if (event.key === 'Enter') fit(event.currentTarget);
      else if (['ArrowLeft', 'ArrowRight'].includes(event.key)) {
        event.preventDefault();
        onResize(clamp(width + (event.key === 'ArrowLeft' ? -10 : 10)));
      }
    }}
    onPointerDown={event => {
      if (event.button !== 0 || !event.isPrimary) return;
      event.preventDefault();
      event.currentTarget.setPointerCapture(event.pointerId);
      const rect = event.currentTarget.closest('th')!.getBoundingClientRect();
      drag.current = { id: event.pointerId, start: event.clientX, width: rect.width, left: rect.left };
    }}
    onPointerMove={event => {
      const current = drag.current;
      if (!current || current.id !== event.pointerId) return;
      const rect = event.currentTarget.closest('.db-grid-wrap')!.getBoundingClientRect();
      const left = current.left + clamp(current.width + event.clientX - current.start);
      setGuide({ left: Math.min(rect.right - 2, left), top: rect.top, height: rect.height });
    }}
    onPointerUp={event => {
      const current = drag.current;
      if (current?.id === event.pointerId && event.clientX !== current.start)
        onResize(clamp(current.width + event.clientX - current.start));
    }}
    onPointerCancel={cancel} onLostPointerCapture={cancel} />
    {guide && createPortal(<div aria-hidden="true" className="db-column-guide" style={guide} />, document.body)}
  </>;
}
