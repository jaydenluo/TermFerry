/** 文件树和连接目录的展开、收起箭头。 */
export function TreeCaretIcon({ open, className }: { open: boolean; className?: string }) {
  return (
    <svg className={className} width="11" height="11" viewBox="0 0 11 11" aria-hidden="true">
      <path
        d={open ? 'M2 4.2 L9 4.2 L5.5 8.2 Z' : 'M3.4 1.6 L3.4 9.4 L8.8 5.5 Z'}
        fill="currentColor"
      />
    </svg>
  );
}

/** 文件夹图标（暖黄色实心）。 */
export function FolderIcon() {
  return (
    <svg width="15" height="15" viewBox="0 0 15 15" aria-hidden="true">
      <path
        d="M1 4.2a1.2 1.2 0 0 1 1.2-1.2h3.1c.35 0 .68.15.9.42l.7.83h6.9A1.2 1.2 0 0 1 14 5.45v6.1a1.2 1.2 0 0 1-1.2 1.2H2.2A1.2 1.2 0 0 1 1 11.55Z"
        fill="var(--folder-dark)"
      />
      <path
        d="M1 6.35h13v5.2a1.2 1.2 0 0 1-1.2 1.2H2.2A1.2 1.2 0 0 1 1 11.55Z"
        fill="var(--folder)"
      />
    </svg>
  );
}

/** 文件图标（灰色）。 */
export function FileIcon() {
  return (
    <svg width="13" height="15" viewBox="0 0 13 15" aria-hidden="true">
      <path
        d="M1.5 1.2a1 1 0 0 1 1-1h5.1c.27 0 .53.11.72.3l2.98 2.98c.19.19.3.45.3.72v9.5a1 1 0 0 1-1 1h-8a1 1 0 0 1-1-1Z"
        fill="var(--file)"
      />
      <path d="M7.4 .4 L11.4 4.4 H7.4Z" fill="#ffffff" opacity="0.55" />
    </svg>
  );
}
