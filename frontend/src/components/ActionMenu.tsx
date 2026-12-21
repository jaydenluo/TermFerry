import React, { useEffect, useRef, useState } from 'react';
import { useAnchoredPopup } from './useAnchoredPopup';

export default function ActionMenu({ label, icon, children }: {
  label: string;
  icon?: React.ReactNode;
  children: React.ReactNode;
}) {
  const [open, setOpen] = useState(false);
  const popup = useRef<HTMLDivElement>(null);
  const menu = useRef<HTMLDetailsElement>(null);
  const trigger = useRef<HTMLElement>(null);

  function close() {
    setOpen(false);
  }

  useAnchoredPopup(open, trigger, popup, { minWidth: icon ? 218 : 148, align: icon ? 'start' : 'end' });

  useEffect(() => {
    function closeFromOutside(event: PointerEvent) {
      if (event.target instanceof Node && !menu.current?.contains(event.target)) close();
    }
    document.addEventListener('pointerdown', closeFromOutside);
    return () => document.removeEventListener('pointerdown', closeFromOutside);
  }, []);

  return (
    <details
      ref={menu} open={open}
      className={icon ? 'action-menu action-menu-icon' : 'action-menu'}
      onBlur={(event) => {
        if (event.relatedTarget && !event.currentTarget.contains(event.relatedTarget)) close();
      }}
      onKeyDown={(event) => {
        if (event.key === 'Escape' && open) {
          event.preventDefault();
          event.stopPropagation();
          close();
          trigger.current?.focus({ preventScroll: true });
        }
      }}
    >
      <summary ref={trigger} className="btn btn-ghost" aria-label={label} title={icon ? label : undefined}
        onClick={(event) => { event.preventDefault(); setOpen(current => !current); }}>
        {icon ? <span aria-hidden="true">{icon}</span> : <>{label}<span className="dropdown-arrow" aria-hidden="true" /></>}
      </summary>
      <div ref={popup} className="action-menu-items anchored-popup" onClick={(event) => {
        if (event.target instanceof Element && event.target.closest('button')) {
          close();
          trigger.current?.focus({ preventScroll: true });
        }
      }}>
        {children}
      </div>
    </details>
  );
}
