import { createContext, memo, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { t } from '../i18n';

export interface ResourcePoint {
  time: number;
  value: number;
  breakBefore: boolean;
}

export interface ResourceSeries {
  id: string;
  label: string;
  color: string;
  points: ResourcePoint[];
  emptyMessage?: string;
}

type Hover = { time: number; tolerance: number };
const InteractionContext = createContext<{
  hover?: Hover;
  highlighted?: string;
  solo?: string;
  setHover(hover?: Hover): void;
  setHighlighted(id?: string): void;
  toggleSolo(id: string): void;
} | null>(null);

export function ResourceTrendGroup({ children }: { children: ReactNode }) {
  const [hover, setHover] = useState<Hover>();
  const [highlighted, setHighlighted] = useState<string>();
  const [solo, setSolo] = useState<string>();
  const toggleSolo = useCallback((id: string) => setSolo((current) => current === id ? undefined : id), []);
  const value = useMemo(() => ({ hover, highlighted, solo, setHover, setHighlighted, toggleSolo }), [hover, highlighted, solo, toggleSolo]);
  const root = useRef<HTMLDivElement>(null);
  const scrollFrame = useRef<number>();
  const scrollSource = useRef<HTMLElement>();
  useEffect(() => () => { if (scrollFrame.current !== undefined) cancelAnimationFrame(scrollFrame.current); }, []);
  return <InteractionContext.Provider value={value}>
    <div ref={root} className="container-trend-grid" onScrollCapture={(event) => {
      const source = event.target;
      if (!(source instanceof HTMLElement) || !source.classList.contains('resource-trend-legend')) return;
      // Programmatic scroll events already match and do not schedule another frame.
      const peers = [...(root.current?.querySelectorAll<HTMLElement>('.resource-trend-legend') ?? [])];
      if (peers.every((peer) => Math.abs(peer.scrollTop - source.scrollTop) < 1)) return;
      scrollSource.current = source;
      if (scrollFrame.current !== undefined) return;
      scrollFrame.current = requestAnimationFrame(() => {
        scrollFrame.current = undefined;
        const current = scrollSource.current;
        if (!current) return;
        root.current?.querySelectorAll<HTMLElement>('.resource-trend-legend').forEach((peer) => {
          if (peer !== current && Math.abs(peer.scrollTop - current.scrollTop) >= 1) peer.scrollTop = current.scrollTop;
        });
      });
    }}>{children}</div>
  </InteractionContext.Provider>;
}

function nearestPoint(points: ResourcePoint[], time: number) {
  let left = 0;
  let right = points.length;
  while (left < right) {
    const mid = Math.floor((left + right) / 2);
    if (points[mid].time < time) left = mid + 1;
    else right = mid;
  }
  const before = points[left - 1];
  const after = points[left];
  if (!before) return after;
  if (!after) return before;
  return time - before.time <= after.time - time ? before : after;
}

export const ResourceTrend = memo(function ResourceTrend({ title, series, format, start, end, minimumScaleMax = 0, scaleMax, emptyMessage, loading, zoomable = false }: {
  title: string;
  series: ResourceSeries[];
  format(value: number): string;
  start: number;
  end: number;
  minimumScaleMax?: number;
  scaleMax?: number;
  emptyMessage?: string;
  loading?: boolean;
  zoomable?: boolean;
}) {
  const interaction = useContext(InteractionContext);
  const [zoom, setZoom] = useState(false);
  const displayedSeries = useMemo(() => interaction?.solo ? series.filter(({ id }) => id === interaction.solo) : series, [series, interaction?.solo]);
  const activeId = interaction?.solo ?? interaction?.highlighted;
  const canvas = useRef<HTMLCanvasElement>(null);
  const paintHover = useRef<() => void>(() => {});
  const hoverPosition = useRef<number>();
  const hoverFrame = useRef<number>();
  const nextHover = useRef<{ time: number; tolerance: number }>();
  const [localHover, setLocalHover] = useState<Hover>();
  const hover = interaction?.hover ?? localHover;
  const setHover = interaction?.setHover ?? setLocalHover;
  const [peak, hasPoints] = useMemo(() => displayedSeries.reduce(([peak, found], line) => [
    line.points.reduce((value, point) => Math.max(value, point.value), peak),
    found || line.points.length > 0,
  ], [minimumScaleMax, false] as [number, boolean]), [displayedSeries, minimumScaleMax]);
  const max = !zoom && scaleMax !== undefined && scaleMax > 0 ? scaleMax : Math.max(peak, zoom ? 1 : 0);
  const hovered = hover && series.map(({ points }) => {
    const point = nearestPoint(points, hover.time);
    return point && Math.abs(point.time - hover.time) <= hover.tolerance ? point : undefined;
  });
  const hoverTime = hover?.time;
  const emptyReason = loading ? t("正在读取历史指标…") : emptyMessage ?? ([...new Set(displayedSeries.map((line) => line.emptyMessage).filter(Boolean))].join(" · ") || t("此周期暂无采样"));
  hoverPosition.current = hoverTime;

  useEffect(() => {
    paintHover.current();
  }, [hoverTime]);

  useEffect(() => {
    const node = canvas.current;
    return () => {
      if (hoverFrame.current !== undefined) cancelAnimationFrame(hoverFrame.current);
      if (node) node.width = node.height = 0;
    };
  }, []);

  useEffect(() => {
    const node = canvas.current;
    const ctx = node?.getContext('2d');
    if (!node || !ctx) return;
    const background = document.createElement('canvas');
    const backgroundContext = background.getContext('2d');
    let visible = true;
    let frame: number | undefined;
    const overlay = () => {
      if (!visible || document.visibilityState === 'hidden' || !background.width || !background.height) return;
      ctx.setTransform(1, 0, 0, 1, 0, 0);
      ctx.clearRect(0, 0, node.width, node.height);
      ctx.drawImage(background, 0, 0);
      const time = hoverPosition.current;
      if (time === undefined) return;
      const ratio = Math.min(window.devicePixelRatio || 1, 2);
      ctx.setTransform(ratio, 0, 0, ratio, 0, 0);
      ctx.strokeStyle = getComputedStyle(node).getPropertyValue('--text-3').trim();
      ctx.lineWidth = 1;
      const x = node.clientWidth * (time - start) / Math.max(1, end - start);
      ctx.beginPath(); ctx.moveTo(x, 0); ctx.lineTo(x, node.clientHeight); ctx.stroke();
    };
    paintHover.current = overlay;
    const draw = () => {
      const width = node.clientWidth;
      const height = node.clientHeight;
      if (!width || !height) return;
      if (!visible || document.visibilityState === 'hidden') return;
      const ratio = Math.min(window.devicePixelRatio || 1, 2);
      const pixelWidth = Math.round(width * ratio);
      const pixelHeight = Math.round(height * ratio);
      if (node.width !== pixelWidth) node.width = pixelWidth;
      if (node.height !== pixelHeight) node.height = pixelHeight;
      ctx.setTransform(ratio, 0, 0, ratio, 0, 0);
      ctx.clearRect(0, 0, width, height);
      ctx.strokeStyle = getComputedStyle(node).getPropertyValue('--border').trim();
      for (let row = 0; row <= 4; row++) {
        const y = 6 + (height - 12) * row / 4;
        ctx.beginPath();
        ctx.moveTo(0, y);
        ctx.lineTo(width, y);
        ctx.stroke();
      }
      const x = (time: number) => width * (time - start) / Math.max(1, end - start);
      for (const { id, color, points } of displayedSeries) {
        ctx.globalAlpha = activeId && activeId !== id ? 0.15 : 1;
        ctx.strokeStyle = ctx.fillStyle = color;
        ctx.lineWidth = 1;
        ctx.beginPath();
        points.forEach(({ time, value, breakBefore }, index) => {
          const px = x(time);
          const py = height - 6 - (height - 12) * Math.min(max, Math.max(0, value)) / (max || 1);
          if (index > 0 && !breakBefore) ctx.lineTo(px, py);
          else {
            ctx.moveTo(px, py);
            ctx.fillRect(px - 1, py - 1, 2, 2);
          }
        });
        ctx.stroke();
      }
      ctx.globalAlpha = 1;
      if (background.width !== node.width) background.width = node.width;
      if (background.height !== node.height) background.height = node.height;
      backgroundContext?.clearRect(0, 0, background.width, background.height);
      backgroundContext?.drawImage(node, 0, 0);
      overlay();
    };
    const schedule = () => {
      if (frame !== undefined) return;
      frame = requestAnimationFrame(() => {frame = undefined;draw();});
    };
    const observer = new ResizeObserver(schedule);
    observer.observe(node);
    const onVisibility = () => { if (document.visibilityState !== 'hidden') schedule(); };
    document.addEventListener('visibilitychange', onVisibility);
    const intersection = new IntersectionObserver(([entry]) => {
      visible = entry.isIntersecting;
      if (visible) schedule();
    });
    intersection.observe(node);
    schedule();
    return () => {
      document.removeEventListener('visibilitychange', onVisibility);
      observer.disconnect();
      intersection.disconnect();
      if (frame !== undefined) cancelAnimationFrame(frame);
      paintHover.current = () => {};
      background.width = background.height = 0;
    };
  }, [displayedSeries, start, end, max, activeId]);

  return <section className="resource-trend" data-highlighted={activeId} data-solo={interaction?.solo}>
    <div className="resource-trend-heading">
      <h3 title={title}>{title}</h3>
      {!hasPoints && <span className="resource-trend-note" title={emptyReason} role="status">{emptyReason}</span>}
      {hoverTime !== undefined && <time className="resource-trend-note">{new Date(hoverTime).toLocaleString()}</time>}
      {zoomable && <button type="button" className="resource-trend-zoom" aria-pressed={zoom}
        title={zoom ? t("恢复固定刻度") : t("按当前数据放大纵轴")}
        onClick={() => setZoom((current) => !current)}>{zoom ? t("恢复刻度") : t("局部放大")}</button>}
    </div>
    <div className="resource-trend-scale">{(max > 0 ? [1, .75, .5, .25, 0] : [0]).map((fraction) => <span key={fraction}>{format(max * fraction)}</span>)}</div>
    <canvas ref={canvas} role="img" aria-label={title}
      onPointerLeave={() => {nextHover.current = undefined;setHover(undefined);}}
      onPointerMove={(event) => {
        const bounds = event.currentTarget.getBoundingClientRect();
        if (!bounds.width) return;
        const scale = (end - start) / bounds.width;
        nextHover.current = { time: start + scale * (event.clientX - bounds.left), tolerance: scale * 12 };
        if (hoverFrame.current !== undefined) return;
        hoverFrame.current = requestAnimationFrame(() => {
          hoverFrame.current = undefined;
          setHover(nextHover.current);
        });
      }} />
    <div className="resource-trend-times"><span>{new Date(start).toLocaleString()}</span><span>{new Date(end).toLocaleString()}</span></div>
    <div className="resource-trend-legend">
      {series.map(({ id, label, color }, index) => {
        const point = hovered?.[index];
        return <button type="button" key={id} title={label + (!series[index].points.length && series[index].emptyMessage ? '\n' + series[index].emptyMessage : '') + '\n' + t("悬停高亮，点击单独查看，再次点击恢复")}
          aria-label={t("单独查看 {0}", label)} aria-pressed={interaction?.solo === id}
          data-dimmed={!!activeId && activeId !== id}
          onPointerEnter={() => interaction?.setHighlighted(id)} onPointerLeave={() => interaction?.setHighlighted(undefined)}
          onFocus={() => interaction?.setHighlighted(id)} onBlur={() => interaction?.setHighlighted(undefined)}
          onClick={() => interaction?.toggleSolo(id)}><i style={{ background: color }} /><span className="resource-trend-label">{label}</span>
          {point && <strong>{format(point.value)}</strong>}</button>;
      })}
    </div>
  </section>;
});
