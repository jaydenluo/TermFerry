import { createContext, useCallback, useContext, useEffect, useId, useLayoutEffect, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { createPortal } from 'react-dom';
import { useContextMenu } from '../../components/ContextMenu';
import './DatabaseTabs.css';
import { t } from '../../i18n';

export type TableTarget = {
  connectionId: string;
  database: string;
  schema: string;
  table: string;
};

export type TableTab = TableTarget & { id: string; kind: 'table'; view: 'data' | 'structure' };
export type QueryTab = {
  id: string;
  kind: 'query';
  connectionId: string;
  database: string;
  number: number;
  schema?: string;
  sql: string;
  transaction?: { id: string; state: 'starting' | 'active' | 'failed' | 'unknown' | 'busy' };
};
export type QueryTransaction = NonNullable<QueryTab["transaction"]>;
export type DatabaseTab = TableTab | QueryTab;

export function databaseTabLabel(tab: DatabaseTab, profileName: string) {
  const name = tab.kind === 'table'
    ? [tab.schema, tab.table].filter(Boolean).join('.')
    : t('查询 {0}', tab.number);
  return [profileName, tab.database, name].filter(Boolean).join(' / ');
}

export function CloseQueryDialog({ label, onClose }: {
  label: string;
  onClose(choice: 'cancel' | 'discard' | 'keep'): void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const title = useId();
  useLayoutEffect(() => {
    const element = dialog.current;
    element?.showModal();
    return () => element?.close();
  }, []);
  return createPortal(<dialog ref={dialog} className="file-action-dialog app-confirmation" aria-labelledby={title}
    onCancel={(event) => { event.preventDefault(); onClose('cancel'); }}>
    <header className="modal-head"><h2 className="modal-title" id={title}>{t('关闭查询标签')}</h2></header>
    <div className="modal-body">
      <p>{t('要保留「{0}」的 SQL 草稿吗？', label)}</p>
      <footer className="modal-footer db-form-actions">
        <button type="button" className="btn btn-ghost" autoFocus onClick={() => onClose('cancel')}>{t('取消')}</button>
        <button type="button" className="btn btn-danger-ghost" onClick={() => onClose('discard')}>{t('放弃草稿')}</button>
        <button type="button" className="btn btn-primary" onClick={() => onClose('keep')}>{t('保留草稿并关闭')}</button>
      </footer>
    </div>
  </dialog>, document.body);
}

export type WorkspaceTabItem = {
  id: string;
  profileId: string;
  label: string;
  caption: string;
  active: boolean;
  disabled?: boolean;
  locked?: boolean;
  activate(): Promise<boolean>;
  close(batch: boolean): Promise<boolean>;
};

type TabOwner = { workspaceId: string; items: WorkspaceTabItem[] };
type Publish = (workspaceId: string, items?: WorkspaceTabItem[]) => void;
const TabRegistry = createContext<Publish | null>(null);
type Activate = (workspaceId: string, profileId: string) => void;

// Workspace panels keep ownership of editors, requests and confirmations.
// Only lightweight labels and actions travel to the shared strip.
export function DatabaseTabsProvider({ slot, enabled = true, onActivate, onToggleMaximize, children }: {
  slot: HTMLDivElement | null; enabled?: boolean; onActivate: Activate; onToggleMaximize?(): void; children: ReactNode;
}) {
  const [owners, setOwners] = useState<TabOwner[]>([]);
  const publish = useCallback<Publish>((workspaceId, items) => {
    setOwners(current => {
      const next = current.filter(owner => owner.workspaceId !== workspaceId);
      return items?.length ? [...next, { workspaceId, items }] : next;
    });
  }, []);
  return <TabRegistry.Provider value={slot ? publish : null}>
    {children}
    {slot && createPortal(<TabStrip owners={owners} enabled={enabled} onActivate={onActivate} onToggleMaximize={onToggleMaximize} />, slot)}
  </TabRegistry.Provider>;
}

export function WorkspaceTabs({ workspaceId, items, enabled }: TabOwner & { enabled: boolean }) {
  const publish = useContext(TabRegistry);
  useLayoutEffect(() => {
    if (!publish) return;
    publish(workspaceId, items);
    return () => publish(workspaceId);
  }, [publish, workspaceId, items]);
  return publish ? null : <TabStrip owners={[{ workspaceId, items }]} enabled={enabled} />;
}

function TabStrip({ owners, enabled, onActivate, onToggleMaximize }: {
  owners: TabOwner[]; enabled: boolean; onActivate?: Activate; onToggleMaximize?(): void;
}) {
  const menu = useContextMenu();
  const strip = useRef<HTMLDivElement>(null);
  const drag = useRef('');
  const closing = useRef(false);
  const [order, setOrder] = useState<string[]>([]);
  const [pins, setPins] = useState<string[]>([]);
  const entries = owners.flatMap(({ workspaceId, items }) => items.map(item => ({
    ...item, workspaceId, key: JSON.stringify([workspaceId, item.id]),
  })));
  const keys = entries.map(item => item.key);
  const ordered = [...order.filter(key => keys.includes(key)), ...keys.filter(key => !order.includes(key))];
  const tabs = ordered.map(key => entries.find(item => item.key === key)!)
    .sort((a, b) => Number(pins.includes(b.key)) - Number(pins.includes(a.key)));
  const active = tabs.find(item => item.active);
  const latest = useRef(tabs);
  latest.current = tabs;
  useLayoutEffect(() => {
    if (ordered.length !== order.length || ordered.some((key, i) => order[i] !== key)) setOrder(ordered);
    if (pins.some(key => !keys.includes(key))) setPins(pins.filter(key => keys.includes(key)));
  });
  useLayoutEffect(() => {
    if (enabled && active) strip.current?.querySelector('[aria-pressed="true"]')?.scrollIntoView({ block: 'nearest', inline: 'nearest' });
  }, [enabled, active?.key]);

  type Item = typeof tabs[number];
  async function activate(item: Item) {
    if (!item.disabled && await item.activate()) onActivate?.(item.workspaceId, item.profileId);
  }
  async function close(items: Item[], batch = false) {
    if (closing.current) return;
    closing.current = true;
    try {
      for (const { key } of items) {
        const item = latest.current.find(entry => entry.key === key);
        if (!item || item.locked || item.disabled || pins.includes(key)) continue;
        if (!await item.close(batch)) break;
      }
    } finally { closing.current = false; }
  }

  useEffect(() => {
    if (!enabled || !tabs.length) return;
    function shortcut(event: KeyboardEvent) {
      if (event.defaultPrevented || event.isComposing || event.altKey || event.repeat ||
          (!event.metaKey && !event.ctrlKey) || document.querySelector('dialog[open]')) return;
      if (event.key === 'Tab') {
        event.preventDefault();
        const index = active ? tabs.indexOf(active) : event.shiftKey ? 0 : -1;
        void activate(tabs[(index + (event.shiftKey ? -1 : 1) + tabs.length) % tabs.length]);
      } else if (event.key.toLowerCase() === 'w' && !event.shiftKey && active) {
        event.preventDefault();
        void close([active]);
      }
    }
    window.addEventListener('keydown', shortcut);
    return () => window.removeEventListener('keydown', shortcut);
  });

  if (!tabs.length) return null;
  return <div ref={strip} className="db-open-tabs" role="group" aria-label={t('已打开的数据库标签')}
    onDoubleClick={event => {
      if (event.target === event.currentTarget || (event.target instanceof Element && event.target.closest('.db-open-tab-label'))) {
        onToggleMaximize?.();
      }
    }}>
    {tabs.map((item, index) => {
      const pinned = pins.includes(item.key);
      const togglePin = () => setPins(current => pinned ? current.filter(key => key !== item.key) : [...current, item.key]);
      const eligible = (list: Item[]) => list.filter(tab => !pins.includes(tab.key) && !tab.locked && !tab.disabled);
      const others = eligible(tabs.filter(tab => tab !== item));
      const right = eligible(tabs.slice(index + 1));
      return <div key={item.key} className="db-open-tab" data-pinned={pinned}
        draggable onDragStart={event => {
          drag.current = item.key;
          event.dataTransfer.setData('application/x-termferry-tab', item.key);
          event.dataTransfer.effectAllowed = 'move';
        }} onDragEnd={() => { drag.current = ''; }}
        onDragOver={event => { if (drag.current && pinned === pins.includes(drag.current)) event.preventDefault(); }}
        onDrop={event => {
          const moved = drag.current;
          if (!moved || moved === item.key || pinned !== pins.includes(moved)) return;
          event.preventDefault();
          const next = tabs.map(tab => tab.key).filter(key => key !== moved);
          next.splice(index, 0, moved);
          setOrder(next);
          drag.current = '';
        }}
        onMouseDown={event => { if (event.button === 1) event.preventDefault(); }}
        onAuxClick={event => { if (event.button === 1) { event.preventDefault(); void close([item]); } }}
        onContextMenu={event => menu(event, item.label, [
          [...(onToggleMaximize ? [{ label: t('放大或恢复工作区'), run: onToggleMaximize }] : []),
            { label: t(pinned ? '取消固定' : '固定标签'), run: togglePin }],
          [{ label: t('关闭标签'), disabled: !eligible([item]).length, run: () => close([item]) },
            { label: t('关闭其他标签'), disabled: !others.length, run: () => close(others, true) },
            { label: t('关闭右侧标签'), disabled: !right.length, run: () => close(right, true) },
            { label: t('关闭全部标签'), disabled: !eligible(tabs).length, run: () => close(tabs, true) }],
        ])}>
        <button className="db-open-tab-label" type="button" disabled={item.disabled} title={item.label}
          aria-pressed={item.active} onClick={() => void activate(item)}>{item.caption}</button>
        {pinned ? <button type="button" className="db-open-tab-pin" aria-label={t('取消固定')} onClick={togglePin}>
          <svg viewBox="0 0 16 16" width="13" height="13" fill="none" stroke="currentColor" aria-hidden="true">
            <path d="M8 1l7 7M9 2L5 7H2l7 7v-3l5-4M5.5 10.5L1 15" />
          </svg>
        </button> : <button className="db-open-tab-close" type="button" disabled={item.disabled || item.locked}
          aria-label={t('关闭 {0}', item.label)} onClick={() => void close([item])}>×</button>}
      </div>;
    })}
  </div>;
}
