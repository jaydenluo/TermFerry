import { useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';

type Props = {
  /** 提示文字 */
  text: string;
  /** 被包裹的触发元素 */
  children: React.ReactNode;
};

/**
 * 悬停提示（Tooltip）。
 *
 * 实现要点：提示框用 portal 挂到 body 上，并用 position: fixed 按视口坐标定位。
 * 原因：应用里的 .panel / .detail-body 都是 overflow:hidden，
 * 普通绝对定位的提示框会被容器裁掉一半。
 */
export default function Tooltip({ text, children }: Props) {
  const anchor = useRef<HTMLSpanElement>(null);
  const hideTimer = useRef<number | undefined>(undefined);
  const [pos, setPos] = useState<{ left: number; top: number } | null>(null);

  const show = () => {
    window.clearTimeout(hideTimer.current);
    const el = anchor.current;
    if (!el) return;
    const r = el.getBoundingClientRect();
    // 左右各留 150px，避免提示框贴到屏幕边缘被截断
    const half = 150;
    const left = Math.min(Math.max(r.left + r.width / 2, half), window.innerWidth - half);
    setPos({ left, top: r.bottom + 8 });
  };

  const hide = () => {
    hideTimer.current = window.setTimeout(() => setPos(null), 180);
  };

  const keep = () => window.clearTimeout(hideTimer.current);

  useEffect(() => () => window.clearTimeout(hideTimer.current), []);

  return (
    <>
      <span ref={anchor} className="tip-anchor" onMouseEnter={show} onMouseLeave={hide}>
        {children}
      </span>
      {pos &&
        createPortal(
          <div className="tip-pop" style={{ left: pos.left, top: pos.top }} onMouseEnter={keep} onMouseLeave={hide}>
            {text}
          </div>,
          document.body,
        )}
    </>
  );
}
