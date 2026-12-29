import { createContext, useContext, useLayoutEffect, useRef, useState } from 'react';
import type { DialogHTMLAttributes, ReactNode } from 'react';

const DialogCount = createContext<((change: number) => void) | undefined>(undefined);

// Normally unmount inactive pages, but keep a form and its owning page alive together.
export function DialogPage({ active, children }: { active: boolean; children: ReactNode }) {
  const [count, setCount] = useState(0);
  const change = useRef((delta: number) => setCount(value => value + delta));
  return <DialogCount.Provider value={change.current}>
    <div style={{ display: active ? 'contents' : 'none' }}>{(active || count > 0) && children}</div>
  </DialogCount.Provider>;
}

export function frontDialog() {
  const dialogs = Array.from(document.querySelectorAll<HTMLDialogElement>('dialog[open]'));
  return dialogs.filter(dialog => dialog.getClientRects().length).pop();
}

// Native showModal() makes the entire window inert, including the main navigation.
// Keep the backdrop inside the page so its visibility follows the owning view.
export default function PageDialog({ open = true, ...props }: DialogHTMLAttributes<HTMLDialogElement>) {
  const ref = useRef<HTMLDialogElement>(null);
  const change = useContext(DialogCount);
  useLayoutEffect(() => {
    if (!open) return;
    change?.(1);
    const dialog = ref.current!;
    const previous = document.activeElement;
    const focus = () => (dialog.querySelector<HTMLElement>(
      '[autofocus],input:not([disabled],[type=hidden]),textarea:not([disabled]),button:not([disabled])'
    ) ?? dialog).focus({ preventScroll: true });
    if (!dialog.contains(previous)) focus();

    function escape(event: KeyboardEvent) {
      if (event.key !== 'Escape' || event.isComposing || event.defaultPrevented || frontDialog() !== dialog) return;
      event.preventDefault();
      dialog.dispatchEvent(new Event('cancel', { cancelable: true }));
    }
    function guard(event: FocusEvent) {
      if (!(event.target instanceof Element) || dialog.contains(event.target) ||
          event.target.closest('.app-sidebar, dialog[open]') || frontDialog() !== dialog) return;
      focus();
    }
    document.addEventListener('keydown', escape);
    document.addEventListener('focusin', guard);
    return () => {
      change?.(-1);
      document.removeEventListener('keydown', escape);
      document.removeEventListener('focusin', guard);
      if (previous instanceof HTMLElement && dialog.contains(document.activeElement)) previous.focus({ preventScroll: true });
    };
  }, [change, open]);

  return <div className="page-dialog-layer" hidden={!open}>
    <dialog {...props} ref={ref} open={open} />
  </div>;
}
