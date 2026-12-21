import { useLayoutEffect } from 'react';
import type { RefObject } from 'react';

type PopupElement = HTMLElement & { showPopover?: () => void; hidePopover?: () => void };

interface Options {
  minWidth?: number;
  maxHeight?: number;
  align?: 'start' | 'end';
  fitContent?: boolean;
}

export function useAnchoredPopup(
  open: boolean,
  anchorRef: RefObject<HTMLElement>,
  popupRef: RefObject<HTMLElement>,
  { minWidth = 0, maxHeight = 240, align = 'start', fitContent = false }: Options = {},
) {
  useLayoutEffect(() => {
    const anchor = anchorRef.current;
    const popup = popupRef.current as PopupElement | null;
    if (!open || !anchor || !popup) return;

    // The top layer lets a popup escape scroll containers, including inside native dialogs.
    const native = typeof popup.showPopover === 'function';
    if (native) {
      popup.setAttribute('popover', 'manual');
      popup.showPopover?.();
    }

    let anchorVisible = true;
    const place = () => {
      const anchorRect = anchor.getBoundingClientRect();
      const viewportWidth = document.documentElement.clientWidth || window.innerWidth;
      const viewportHeight = document.documentElement.clientHeight || window.innerHeight;
      const edge = 8;
      const gap = 4;
      if (fitContent) popup.style.width = 'max-content';
      const preferredWidth = fitContent ? popup.offsetWidth : anchorRect.width;
      const width = Math.max(0, Math.min(Math.max(preferredWidth, minWidth), viewportWidth - 2 * edge));
      const left = align === 'start' ? anchorRect.left : anchorRect.right - width;
      popup.style.width = width + 'px';
      popup.style.left = Math.max(edge, Math.min(left, viewportWidth - width - edge)) + 'px';

      const below = Math.max(0, viewportHeight - edge - anchorRect.bottom - gap);
      const above = Math.max(0, anchorRect.top - gap - edge);
      const border = popup.offsetHeight - popup.clientHeight;
      const preferred = Math.min(maxHeight, popup.scrollHeight + border);
      const upward = below < preferred && above > below;
      popup.style.maxHeight = Math.min(maxHeight, upward ? above : below) + 'px';
      popup.style.top = upward ? 'auto' : anchorRect.bottom + gap + 'px';
      popup.style.bottom = upward ? viewportHeight - anchorRect.top + gap + 'px' : 'auto';
      popup.style.visibility = anchorVisible && anchorRect.width > 0 && anchorRect.height > 0 &&
        anchorRect.bottom > 0 && anchorRect.top < viewportHeight ? '' : 'hidden';
    };
    const onScroll = (event: Event) => {
      if (!(event.target instanceof Node) || !popup.contains(event.target)) place();
    };
    place();
    const observer = typeof ResizeObserver !== 'undefined' ? new ResizeObserver(place) : undefined;
    observer?.observe(anchor);
    observer?.observe(popup);
    const intersection = typeof IntersectionObserver !== 'undefined' ? new IntersectionObserver(([entry]) => {
      anchorVisible = entry.isIntersecting && entry.intersectionRect.width > 0 && entry.intersectionRect.height > 0;
      place();
    }) : undefined;
    intersection?.observe(anchor);
    const dialog = anchor.closest('dialog, .modal');
    const dialogPosition = dialog && typeof MutationObserver !== 'undefined' ? new MutationObserver(place) : undefined;
    if (dialog) dialogPosition?.observe(dialog, { attributes: true, attributeFilter: ['style'] });
    window.addEventListener('scroll', onScroll, true);
    window.addEventListener('resize', place);
    return () => {
      observer?.disconnect();
      intersection?.disconnect();
      dialogPosition?.disconnect();
      window.removeEventListener('scroll', onScroll, true);
      window.removeEventListener('resize', place);
      if (native) {
        popup.hidePopover?.();
        popup.removeAttribute('popover');
      }
    };
  }, [open, anchorRef, popupRef, minWidth, maxHeight, align, fitContent]);
}
