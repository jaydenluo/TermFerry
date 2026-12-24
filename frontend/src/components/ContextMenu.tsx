import { diagnostic, t } from '../i18n';
import React, { createContext, useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { ClipboardGetText, ClipboardSetText } from '../../wailsjs/runtime/runtime';
import { useToast } from './Toast';
import { useAnchoredPopup } from './useAnchoredPopup';

export interface ContextMenuItem {
  label: string;
  icon?: React.ReactNode;
  run(): void | Promise<void>;
  disabled?: boolean;
  danger?: boolean;
  shortcut?: MenuShortcut;
  hasSubmenu?: boolean;
}

export interface MenuShortcut {
  key: string;
  modifier?: 'Meta' | 'Control';
  shift?: boolean;
}

export function matchesMenuShortcut(event: React.KeyboardEvent, shortcut: MenuShortcut) {
  return !event.nativeEvent.isComposing && !event.repeat && !event.altKey
    && event.metaKey === (shortcut.modifier === 'Meta')
    && event.ctrlKey === (shortcut.modifier === 'Control')
    && event.shiftKey === !!shortcut.shift
    && event.key.toLowerCase() === shortcut.key.toLowerCase();
}

function shortcutLabel({ modifier, shift, key }: MenuShortcut) {
  const label = key === 'Backspace' ? '⌫' : key;
  if (modifier === 'Meta') return '⌘' + (shift ? '⇧' : '') + label;
  return [modifier && 'Ctrl', shift && 'Shift', label].filter(Boolean).join('+');
}

type OpenMenu = (event: React.MouseEvent, label: string, groups: ContextMenuItem[][], anchor?: HTMLElement) => void;
type TextInput = HTMLInputElement | HTMLTextAreaElement;

const MenuContext = createContext<OpenMenu | null>(null);

export function useContextMenu(): OpenMenu {
  const open = useContext(MenuContext);
  if (!open) throw new Error(t("缺少右键菜单容器"));
  return open;
}

export async function copyMenuText(text: string) {
  if (await ClipboardSetText(text) === false) throw new Error(t("无法写入系统剪贴板"));
}

export function pasteMenuText() {
  return ClipboardGetText();
}

function editInput(input: TextInput, start: number, end: number, original: string, text: string) {
  if (!input.isConnected || input.value !== original) return;
  input.focus();
  input.setSelectionRange(start, end);
  const command = text ? 'insertText' : 'delete';
  if (!document.execCommand(command, false, text)) {
    input.setRangeText(text, start, end, 'end');
    input.dispatchEvent(new Event('input', { bubbles: true }));
  }
}

function inputItems(input: TextInput): ContextMenuItem[] {
  const start = input.selectionStart ?? 0;
  const end = input.selectionEnd ?? start;
  const original = input.value;
  const selected = original.slice(start, end);
  const items: ContextMenuItem[] = [];
  const password = input instanceof HTMLInputElement && input.type === 'password';

  if (!password && !input.readOnly) {
    items.push({ label: t("剪切"), disabled: !selected, run: async () => {
      await copyMenuText(selected);
      editInput(input, start, end, original, '');
    } });
  }
  if (!password) items.push({ label: t("复制"), disabled: !selected, run: () => copyMenuText(selected) });
  if (!input.readOnly) {
    items.push({ label: t("粘贴"), run: async () => {
      const text = await pasteMenuText();
      if (text) editInput(input, start, end, original, text);
    } });
  }
  items.push({ label: t("全选"), disabled: !original, run: () => {
    input.focus();
    input.select();
  } });
  return items;
}

interface MenuState {
  x: number;
  y: number;
  label: string;
  groups: ContextMenuItem[][];
  container: Element;
  origin: HTMLElement | null;
  anchor?: HTMLElement;
}

export function ContextMenuProvider({ children }: { children: React.ReactNode }) {
  const [menu, setMenu] = useState<MenuState>();
  const box = useRef<HTMLDivElement>(null);
  const anchor = useMemo(() => ({ current: menu?.anchor ?? null }), [menu]);
  useAnchoredPopup(!!menu?.anchor, anchor, box, { fitContent: true, align: 'end' });
  const toast = useToast();

  const show = useCallback((event: MouseEvent | React.MouseEvent, label: string, groups: ContextMenuItem[][], anchor?: HTMLElement) => {
    event.preventDefault();
    const target = event.target instanceof Element ? event.target : null;
    // Keyboard and synthetic context menus may lack pointer coordinates.
    const hasPoint = Number.isFinite(event.clientX) && Number.isFinite(event.clientY)
      && (event.clientX !== 0 || event.clientY !== 0);
    const bounds = hasPoint ? undefined : target?.getBoundingClientRect();
    setMenu((current) => anchor && current?.anchor === anchor ? undefined : {
      x: hasPoint ? event.clientX : bounds?.left ?? 0,
      y: hasPoint ? event.clientY : bounds?.bottom ?? 0,
      label,
      groups: groups.filter((group) => group.length),
      container: target?.closest('dialog[open]') ?? document.body,
      origin: anchor ?? (document.activeElement instanceof HTMLElement ? document.activeElement : null),
      anchor,
    });
  }, []);

  const open = useCallback<OpenMenu>((event, label, groups, anchor) => {
    event.stopPropagation();
    show(event, label, groups, anchor);
  }, [show]);

  useEffect(() => {
    const onContextMenu = (event: MouseEvent) => {
      const handled = event.defaultPrevented;
      event.preventDefault();
      if (handled) return;
      if (event.target instanceof Element && event.target.closest('.ctx-menu')) return;
      const target = event.target;
      if ((target instanceof HTMLInputElement || target instanceof HTMLTextAreaElement)
        && !target.disabled && target.selectionStart !== null) {
        target.focus();
        show(event, t("文本编辑"), [inputItems(target)]);
        return;
      }
      const selection = window.getSelection();
      if (selection && !selection.isCollapsed && target instanceof Node && selection.containsNode(target, true)) {
        const text = selection.toString();
        show(event, t("文本操作"), [[{ label: t("复制"), run: () => copyMenuText(text) }]]);
        return;
      }
      setMenu(undefined);
    };
    document.addEventListener('contextmenu', onContextMenu);
    return () => document.removeEventListener('contextmenu', onContextMenu);
  }, [show]);

  useLayoutEffect(() => {
    const element = box.current;
    if (!menu || !element) return;
    if (!menu.anchor) {
      element.style.width = '';
      element.style.bottom = '';
      element.style.maxHeight = '';
      element.style.visibility = '';
      element.style.left = Math.max(6, Math.min(menu.x, window.innerWidth - element.offsetWidth - 6)) + 'px';
      element.style.top = Math.max(6, Math.min(menu.y, window.innerHeight - element.offsetHeight - 6)) + 'px';
    }
    (element.querySelector<HTMLElement>('button:not(:disabled)') ?? element).focus({ preventScroll: true });
  }, [menu]);

  useEffect(() => {
    if (!menu) return;
    const closeOutside = (event: Event) => {
      if (event.target instanceof Node && !box.current?.contains(event.target)
        && !(event.type === 'pointerdown' && menu.anchor?.contains(event.target))) setMenu(undefined);
    };
    const close = () => setMenu(undefined);
    document.addEventListener('pointerdown', closeOutside);
    window.addEventListener('scroll', closeOutside, true);
    window.addEventListener('resize', close);
    window.addEventListener('blur', close);
    return () => {
      document.removeEventListener('pointerdown', closeOutside);
      window.removeEventListener('scroll', closeOutside, true);
      window.removeEventListener('resize', close);
      window.removeEventListener('blur', close);
    };
  }, [menu]);

  async function runItem(item: ContextMenuItem) {
    setMenu(undefined);
    menu?.origin?.focus({ preventScroll: true });
    try {
      await item.run();
    } catch (error) {
      toast.error(diagnostic(error));
    }
  }

  return (
    <MenuContext.Provider value={open}>
      {children}
      {menu && createPortal(
        <div
          ref={box}
          className={menu.label === t("快捷命令操作") ? 'ctx-menu ctx-menu-command'
            : menu.label === t("远程文件操作") ? 'ctx-menu ctx-menu-files' : 'ctx-menu ctx-menu-compact'}
          role="menu"
          tabIndex={-1}
          aria-label={menu.label}
          onContextMenu={(event) => event.preventDefault()}
          onClick={(event) => event.stopPropagation()}
          onKeyDown={(event) => {
            if (event.key === 'Escape') {
              event.preventDefault();
              event.stopPropagation();
              setMenu(undefined);
              menu.origin?.focus({ preventScroll: true });
              return;
            }
            const shortcutItem = menu.groups.flat().find((item) =>
              !item.disabled && item.shortcut && matchesMenuShortcut(event, item.shortcut));
            if (shortcutItem) {
              event.preventDefault();
              event.stopPropagation();
              void runItem(shortcutItem);
              return;
            }
            if (event.key !== 'ArrowDown' && event.key !== 'ArrowUp') return;
            const items = Array.from(event.currentTarget.querySelectorAll<HTMLButtonElement>('button:not(:disabled)'));
            const current = items.indexOf(document.activeElement as HTMLButtonElement);
            const step = event.key === 'ArrowDown' ? 1 : -1;
            items[(current + step + items.length) % items.length]?.focus();
            event.preventDefault();
          }}
        >
          {menu.groups.map((group) => (
            <div className="ctx-group" role="group" key={group[0].label}>
              {group.map((item) => {
                const { label, icon, disabled, danger, shortcut } = item;
                return (
                  <button
                    key={label}
                    type="button"
                    role="menuitem"
                    aria-haspopup={item.hasSubmenu ? 'menu' : undefined}
                    className={'ctx-item' + (danger ? ' ctx-danger' : '') + (shortcut ? ' ctx-item-with-shortcut' : '')}
                    disabled={disabled}
                    aria-keyshortcuts={shortcut && [shortcut.modifier, shortcut.shift && 'Shift', shortcut.key].filter(Boolean).join('+')}
                    onClick={() => void runItem(item)}
                  >
                    {icon && <span className="ctx-item-icon" aria-hidden="true">{icon}</span>}
                    <span className="ctx-item-label">{label}</span>
                    {shortcut && <kbd aria-hidden="true">{shortcutLabel(shortcut)}</kbd>}
                    {item.hasSubmenu && (
                      <svg width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
                        <path d="m6 3.5 4.5 4.5L6 12.5" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" />
                      </svg>
                    )}
                  </button>
                );
              })}
            </div>
          ))}
        </div>,
        menu.container,
      )}
    </MenuContext.Provider>
  );
}
