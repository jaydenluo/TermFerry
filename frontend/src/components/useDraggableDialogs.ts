import { useEffect } from 'react';

/** 统一处理标题栏拖动，同时覆盖原生 dialog、普通弹窗和 portal 中的弹窗。 */
export function useDraggableDialogs() {
  useEffect(() => {
    const moved = new Map<HTMLElement, { left: number; top: number; originalStyle: string | null }>();
    let drag: {
      dialog: HTMLElement;
      handle: HTMLElement;
      pointerId: number;
      offsetX: number;
      offsetY: number;
    } | undefined;

    function place(dialog: HTMLElement, left: number, top: number) {
      const position = moved.get(dialog);
      if (!position) return;
      const bounds = dialog.getBoundingClientRect();
      const layer = dialog.closest('.page-dialog-layer, .app-shell .modal-overlay');
      const minimum = layer?.getBoundingClientRect().left ?? 0;
      position.left = Math.max(minimum, Math.min(left, window.innerWidth - bounds.width));
      position.top = Math.max(0, Math.min(top, window.innerHeight - bounds.height));
      Object.assign(dialog.style, {
        position: 'fixed',
        left: position.left + 'px',
        top: position.top + 'px',
        right: 'auto',
        bottom: 'auto',
        margin: '0',
      });
    }

    function finish(event?: Event) {
      if (!drag || (event instanceof PointerEvent && drag.pointerId !== event.pointerId)) return;
      const current = drag;
      drag = undefined;
      current.handle.classList.remove('is-dialog-dragging');
      if (current.handle.hasPointerCapture(current.pointerId)) {
        current.handle.releasePointerCapture(current.pointerId);
      }
    }

    function start(event: PointerEvent) {
      if (event.button !== 0 || !event.isPrimary || !(event.target instanceof Element)) return;
      if (event.target.closest('button, input, select, textarea, a, label, summary, [role="button"], [contenteditable]')) return;
      const handle = event.target.closest<HTMLElement>('.modal-head');
      const dialog = handle?.closest<HTMLElement>('.modal, dialog.file-action-dialog');
      if (!handle || !dialog || drag) return;
      const bounds = dialog.getBoundingClientRect();
      event.preventDefault();
      if (!moved.has(dialog)) {
        moved.set(dialog, { left: bounds.left, top: bounds.top, originalStyle: dialog.getAttribute('style') });
        sizes.observe(dialog);
      }
      drag = {
        dialog, handle, pointerId: event.pointerId,
        offsetX: event.clientX - bounds.left,
        offsetY: event.clientY - bounds.top,
      };
      handle.classList.add('is-dialog-dragging');
      handle.setPointerCapture(event.pointerId);
    }

    function move(event: PointerEvent) {
      if (!drag || drag.pointerId !== event.pointerId) return;
      place(drag.dialog, event.clientX - drag.offsetX, event.clientY - drag.offsetY);
    }

    const finishOnBlur = () => finish();

    function keepInWindow() {
      for (const [dialog, position] of moved) place(dialog, position.left, position.top);
    }

    function forget(dialog: HTMLElement) {
      if (drag?.dialog === dialog) finish();
      sizes.unobserve(dialog);
      const original = moved.get(dialog)?.originalStyle;
      if (original == null) dialog.removeAttribute('style');
      else dialog.setAttribute('style', original);
      moved.delete(dialog);
    }

    const sizes = new ResizeObserver((entries) => {
      for (const entry of entries) {
        const dialog = entry.target as HTMLElement;
        const position = moved.get(dialog);
        if (position) place(dialog, position.left, position.top);
      }
    });
    const changes = new MutationObserver(() => {
      for (const dialog of moved.keys()) {
        if (!dialog.isConnected || (dialog instanceof HTMLDialogElement && !dialog.open)) forget(dialog);
      }
    });
    changes.observe(document.body, { childList: true, subtree: true, attributes: true, attributeFilter: ['open'] });
    document.addEventListener('pointerdown', start);
    document.addEventListener('pointermove', move);
    document.addEventListener('pointerup', finish);
    document.addEventListener('pointercancel', finish);
    document.addEventListener('lostpointercapture', finish);
    window.addEventListener('blur', finishOnBlur);
    window.addEventListener('resize', keepInWindow);

    return () => {
      finish();
      changes.disconnect();
      sizes.disconnect();
      for (const dialog of moved.keys()) forget(dialog);
      document.removeEventListener('pointerdown', start);
      document.removeEventListener('pointermove', move);
      document.removeEventListener('pointerup', finish);
      document.removeEventListener('pointercancel', finish);
      document.removeEventListener('lostpointercapture', finish);
      window.removeEventListener('blur', finishOnBlur);
      window.removeEventListener('resize', keepInWindow);
    };
  }, []);
}
