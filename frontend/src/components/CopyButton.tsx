import { t } from '../i18n';
import { useEffect, useRef, useState } from 'react';
import Tooltip from './Tooltip';

type Props = {
  /** 要复制的文本 */
  text: string;
  /** 自定义按钮文字 */
  label?: string;
  iconOnly?: boolean;
  /** 悬停提示 */
  hint?: string;
  className?: string;
};

/**
 * 复制按钮。
 *
 * 优先用 navigator.clipboard（WKWebView 在 localhost 属于安全上下文，可用），
 * 失败时回退到 execCommand，保证任何环境下都能复制成功。
 */
export default function CopyButton({ text, label, hint, className, iconOnly }: Props) {
  const [done, setDone] = useState(false);
  const timer = useRef<number | undefined>(undefined);

  useEffect(() => () => window.clearTimeout(timer.current), []);

  const copy = async () => {
    if (!text) return;
    let ok = false;
    try {
      await navigator.clipboard.writeText(text);
      ok = true;
    } catch {
      // 回退方案：临时 textarea + execCommand
      try {
        const ta = document.createElement('textarea');
        ta.value = text;
        ta.style.position = 'fixed';
        ta.style.opacity = '0';
        document.body.appendChild(ta);
        ta.select();
        ok = document.execCommand('copy');
        document.body.removeChild(ta);
      } catch {
        ok = false;
      }
    }
    if (!ok) return;
    setDone(true);
    window.clearTimeout(timer.current);
    timer.current = window.setTimeout(() => setDone(false), 1600);
  };

  const btn = (
    <button
      type="button"
      className={`btn btn-ghost btn-sm copy-btn ${iconOnly ? 'copy-btn-icon' : ''} ${done ? 'copied' : ''} ${className ?? ''}`}
      onClick={copy}
      disabled={!text}
      aria-label={hint ?? t("复制")}
    >
      {iconOnly ? <span className="copy-symbol" aria-hidden="true" /> : (done ? t("已复制") : label ?? t("复制"))}
    </button>
  );

  return hint ? <Tooltip text={iconOnly && done ? t("已复制") : hint}>{btn}</Tooltip> : btn;
}
