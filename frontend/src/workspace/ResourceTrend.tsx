import { useEffect, useRef, useState } from 'react';
import { t } from '../i18n';

export interface ResourcePoint {
  time: number;
  values: (number | undefined)[];
  breakBefore: boolean;
}

const colors = ['#46b68f', '#709cf4'];

export function ResourceTrend({ title, points, labels, format, start, end }: {
  title: string;
  points: ResourcePoint[];
  labels: string[];
  format(value: number): string;
  start: number;
  end: number;
}) {
  const canvas = useRef<HTMLCanvasElement>(null);
  const [index, setIndex] = useState<number>();
  const point = points[index ?? -1];
  const max = points.reduce((peak, item) => Math.max(peak, ...item.values.map((value) => value ?? 0)), 0);

  useEffect(() => {
    const node = canvas.current;
    const ctx = node?.getContext('2d');
    if (!node || !ctx) return;
    const draw = () => {
      const width = node.clientWidth;
      const height = node.clientHeight;
      const ratio = window.devicePixelRatio || 1;
      node.width = width * ratio;
      node.height = height * ratio;
      ctx.scale(ratio, ratio);
      ctx.strokeStyle = getComputedStyle(node).getPropertyValue('--border').trim();
      for (let row = 0; row <= 4; row++) {
        const y = 6 + (height - 12) * row / 4;
        ctx.beginPath();
        ctx.moveTo(0, y);
        ctx.lineTo(width, y);
        ctx.stroke();
      }
      const x = (time: number) => width * (time - start) / Math.max(1, end - start);
      labels.forEach((_, series) => {
        ctx.strokeStyle = ctx.fillStyle = colors[series];
        ctx.lineWidth = 1.7;
        ctx.beginPath();
        let continuous = false;
        for (const sample of points) {
          const value = sample.values[series];
          if (value === undefined) { continuous = false; continue; }
          const px = x(sample.time);
          const py = height - 6 - (height - 12) * value / (max || 1);
          if (continuous && !sample.breakBefore) ctx.lineTo(px, py);
          else {
            ctx.moveTo(px, py);
            ctx.fillRect(px - 1, py - 1, 2, 2);
          }
          continuous = true;
        }
        ctx.stroke();
      });
      if (point) {
        ctx.strokeStyle = getComputedStyle(node).getPropertyValue('--text-3').trim();
        ctx.lineWidth = 1;
        ctx.beginPath();
        ctx.moveTo(x(point.time), 0);
        ctx.lineTo(x(point.time), height);
        ctx.stroke();
      }
    };
    const observer = new ResizeObserver(draw);
    observer.observe(node);
    draw();
    return () => observer.disconnect();
  }, [points, labels, start, end, max, point]);

  return <section className="resource-trend">
    <h3>{title}</h3>
    <div className="resource-trend-scale"><span>{format(max)}</span><span>{format(0)}</span></div>
    <canvas ref={canvas} role="img" aria-label={title}
      onPointerLeave={() => setIndex(undefined)}
      onPointerMove={(event) => {
        const bounds = event.currentTarget.getBoundingClientRect();
        const time = start + (end - start) * (event.clientX - bounds.left) / bounds.width;
        let closest = -1;
        let distance = Infinity;
        points.forEach((sample, index) => {
          const delta = Math.abs(sample.time - time);
          if (delta < distance) { closest = index; distance = delta; }
        });
        setIndex(distance <= (end - start) * 12 / bounds.width ? closest : undefined);
      }} />
    <div className="resource-trend-times"><span>{new Date(start).toLocaleString()}</span><span>{new Date(end).toLocaleString()}</span></div>
    <div className="resource-trend-legend">
      {labels.map((label, index) => <span key={label}><i style={{ background: colors[index] }} />{label}
        {point && <strong>{point.values[index] === undefined ? '—' : format(point.values[index]!)}</strong>}</span>)}
      {point && <time>{new Date(point.time).toLocaleString()}</time>}
      {!points.length && <span>{t("此周期暂无采样")}</span>}
    </div>
  </section>;
}
