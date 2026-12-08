import React, { useEffect, useRef } from 'react';

export default function ActionMenu({ label, icon, children }: {
  label: string;
  icon?: React.ReactNode;
  children: React.ReactNode;
}) {
  const menu = useRef<HTMLDetailsElement>(null);
  const trigger = useRef<HTMLElement>(null);

  function close() {
    if (menu.current) menu.current.open = false;
  }

  useEffect(() => {
    function closeFromOutside(event: PointerEvent) {
      if (event.target instanceof Node && !menu.current?.contains(event.target)) close();
    }
    document.addEventListener('pointerdown', closeFromOutside);
    return () => document.removeEventListener('pointerdown', closeFromOutside);
  }, []);

  return (
    <details
      ref={menu}
      className={icon ? 'action-menu action-menu-icon' : 'action-menu'}
      onBlur={(event) => {
        if (event.relatedTarget && !event.currentTarget.contains(event.relatedTarget)) close();
      }}
      onKeyDown={(event) => {
        if (event.key === 'Escape' && menu.current?.open) {
          event.stopPropagation();
          close();
          trigger.current?.focus();
        }
      }}
    >
      <summary ref={trigger} className="btn btn-ghost" aria-label={label} title={icon ? label : undefined}>
        {icon ? <span aria-hidden="true">{icon}</span> : <>{label}<span className="dropdown-arrow" aria-hidden="true" /></>}
      </summary>
      <div className="action-menu-items" onClick={(event) => {
        if (event.target instanceof Element && event.target.closest('button')) {
          close();
          trigger.current?.focus();
        }
      }}>
        {children}
      </div>
    </details>
  );
}
