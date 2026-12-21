import { diagnostic, currentLanguage, t } from '../i18n';
import Dropdown from './Dropdown';
import React, { useMemo, useState } from 'react';
import CopyButton from './CopyButton';
import Tooltip from './Tooltip';
import { CopyServerConnection } from '../../wailsjs/go/main/App';
import { copyMenuText, useContextMenu } from './ContextMenu';
import ServerMetrics, { useServerMetrics } from './ServerMetrics';
import { useServerLatency } from './useServerLatency';
import { useToast } from './Toast';
import type { ServerWithKeys } from '../types';

export type ServerView = 'list' | 'groups' | 'cards';

interface Props {
  active: boolean;
  servers: ServerWithKeys[];
  groups: string[];
  view: ServerView;
  toolbarActions: React.ReactNode;
  onAddToGroup(group: string): void;
  onEditGroup(group: string): void;
  onMoveToGroup(id: string, group: string): Promise<void>;
  checked: string[];
  onCheck(ids: string[], checked: boolean): void;
  onSelect(id: string): void;
  onDetails(id: string): void;
  selectedId?: string;
  onEdit(id: string): void;
  onRename(id: string, alias: string): Promise<void>;
  onDelete(id: string): Promise<void>;
  onOpenWorkspace(id: string): void;
}

function ServerName({ server, onRename, draggable, onDragStart, onDragEnd }: {
  server: ServerWithKeys;
  onRename: Props['onRename'];
  draggable: boolean;
  onDragStart(event: React.DragEvent<HTMLButtonElement>): void;
  onDragEnd(): void;
}) {
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState(server.alias);
  const [saving, setSaving] = useState(false);
  const busy = React.useRef(false);
  const cancelled = React.useRef(false);
  const toast = useToast();
  const save = async () => {
    if (busy.current || cancelled.current) return;
    const alias = draft.trim();
    if (!alias) {toast.error(t('别名不能为空'));return;}
    if (alias === server.alias) {setEditing(false);return;}
    busy.current = true;
    setSaving(true);
    try {
      await onRename(server.id, alias);
      setEditing(false);
    } catch (error) {
      toast.error(diagnostic(error));
    } finally {
      busy.current = false;
      setSaving(false);
    }
  };
  if (editing) return <input className="input input-sm inventory-name-input" autoFocus
    aria-label={t('服务器名称')} value={draft} disabled={saving}
    onFocus={(event) => event.currentTarget.select()} onChange={(event) => setDraft(event.target.value)}
    onBlur={() => void save()} onKeyDown={(event) => {
      event.stopPropagation();
      if (event.key === 'Enter') {event.preventDefault();void save();}
      if (event.key === 'Escape') {event.preventDefault();cancelled.current=true;setEditing(false);}
    }} />;
  return <button type="button" className="inventory-name inventory-name-button" title={t('点击修改名称')}
    draggable={draggable} onDragStart={onDragStart} onDragEnd={onDragEnd}
    onClick={() => {cancelled.current=false;setDraft(server.alias);setEditing(true);}}>{server.alias}</button>;
}

function ServerSelection({ label, servers, selected, onCheck }: {
  label: string;
  servers: ServerWithKeys[];
  selected: ReadonlySet<string>;
  onCheck: Props['onCheck'];
}) {
  const checkedCount = servers.filter(({ id }) => selected.has(id)).length;
  const allChecked = servers.length > 0 && checkedCount === servers.length;

  return (
    <input
      ref={(input) => {
        if (input) input.indeterminate = checkedCount > 0 && !allChecked;
      }}
      type="checkbox"
      aria-label={label}
      checked={allChecked}
      disabled={servers.length === 0}
      onChange={(event) => onCheck(servers.map(({ id }) => id), event.target.checked)}
    />
  );
}

/** 计算一台服务器的整体状态。 */
export function serverStatus(s: ServerWithKeys): {
  level: 'ok' | 'warn' | 'error';
  label: string;
} {
  if (s.lastCheckStatus === 'key_failed' || s.lastCheckStatus === 'error') {
    return { level: 'error', label: t("验证失败") };
  }
  if (s.lastCheckStatus === 'password_reopened') {
    return { level: 'error', label: t("密码登录被重开") };
  }
  // 密码登录仍开启 → 警告级
  if (s.passwordAuthState === 'enabled') {
    return { level: 'warn', label: t("密码登录开启") };
  }
  if (!s.primaryFingerprint && !s.keys?.length) {
    return { level: 'warn', label: t("未绑定密钥") };
  }
  return { level: 'ok', label: t("正常") };
}

// 将本地日历日期转换成 UTC 的整天编号，避免夏令时改变两天之间的小时数。
function localDay() {
  const now = new Date();
  return Date.UTC(now.getFullYear(), now.getMonth(), now.getDate());
}

const SORT_COLUMNS = [
  ['alias', '名称'],
  ['host', '地址'],
  ['security', '安全状态'],
  ['expiryDate', '到期日期'],
] as const;
const SECURITY_ORDER = { error: 0, warn: 1, ok: 2 };
const SERVER_PAGE_SIZE = 20;
const columnWidthsKey = 'termferry.server-column-widths';
const columnMinimums = [32, 90, 100, 90, 90, 70, 160, 70, 150];
const columnLabels = ['选择', '名称', '地址', '安全状态', '到期日期', '备注', '信息', '延迟', '操作'];
const columnClasses = ['check', 'name', 'host', 'status', 'expiry', 'note', 'metrics', 'latency', 'actions'];

function readColumnWidths(): number[] | undefined {
  try {
    const saved = JSON.parse(localStorage.getItem(columnWidthsKey) ?? 'null');
    if (Array.isArray(saved) && saved.length === columnMinimums.length
      && saved.every((width, index) => Number.isFinite(width) && width >= columnMinimums[index] && width <= 2000)) {
      return saved;
    }
  } catch {
    // 使用默认列宽。
  }
}

export default function ServerList(p: Props) {
  const toast = useToast();
  const openContextMenu = useContextMenu();
  const table = React.useRef<HTMLTableElement>(null);
  const scroll = React.useRef<HTMLDivElement>(null);
  const resizingColumn = React.useRef<{ index: number; x: number; widths: number[] }>();
  const [columnWidths, setColumnWidths] = useState(readColumnWidths);
  React.useEffect(() => {
    if (!columnWidths) return;
    try {
      localStorage.setItem(columnWidthsKey, JSON.stringify(columnWidths));
    } catch {
      // 存储不可用时仍允许本次调整。
    }
  }, [columnWidths]);

  const measureColumnWidths = () => Array.from(table.current?.tHead?.rows[0].cells ?? [])
    .map((cell) => cell.getBoundingClientRect().width);

  const resizeHandle = (index: number) => (
    <span className="inventory-column-resizer" role="separator" tabIndex={0}
      aria-orientation="vertical" aria-label={t("调整「{0}」列宽", t(columnLabels[index]))}
      aria-valuemin={columnMinimums[index]} aria-valuemax={2000}
      aria-valuenow={columnWidths ? Math.round(columnWidths[index]) : undefined}
      title={t("拖动调整列宽，方向键微调")}
      onPointerDown={(event) => {
        if (event.button !== 0 || !event.isPrimary) return;
        event.preventDefault();
        event.stopPropagation();
        const widths = measureColumnWidths();
        resizingColumn.current = { index, x: event.clientX, widths };
        setColumnWidths(widths);
        event.currentTarget.setPointerCapture(event.pointerId);
      }}
      onPointerMove={(event) => {
        const drag = resizingColumn.current;
        if (!drag || drag.index !== index || !event.currentTarget.hasPointerCapture(event.pointerId)) return;
        const widths = [...drag.widths];
        widths[index] = Math.max(columnMinimums[index], Math.min(2000, drag.widths[index] + event.clientX - drag.x));
        setColumnWidths(widths);
      }}
      onPointerUp={(event) => {
        if (event.currentTarget.hasPointerCapture(event.pointerId)) event.currentTarget.releasePointerCapture(event.pointerId);
        resizingColumn.current = undefined;
      }}
      onLostPointerCapture={() => { resizingColumn.current = undefined; }}
      onClick={(event) => event.stopPropagation()}
      onKeyDown={(event) => {
        if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight') return;
        event.preventDefault();
        event.stopPropagation();
        const widths = measureColumnWidths();
        widths[index] = Math.max(columnMinimums[index], Math.min(2000, widths[index] + (event.key === 'ArrowRight' ? 10 : -10)));
        setColumnWidths(widths);
      }} />
  );
  const dragging = React.useRef<ServerWithKeys | null>(null);
  const [draggedId, setDraggedId] = useState('');
  const [dropGroup, setDropGroup] = useState<string | null>(null);
  const [moving, setMoving] = useState(false);
  const [deleting, setDeleting] = useState<ReadonlySet<string>>(() => new Set());
  const [filter, setFilter] = useState('');
  const [today, setToday] = useState(localDay);
  const [groupFilter, setGroupFilter] = useState<string | null>(null);
  const [collapsed, setCollapsed] = useState<ReadonlySet<string>>(() => new Set());
  const [sort, setSort] = useState<{ field: typeof SORT_COLUMNS[number][0]; descending: boolean }>();
  const [page, setPage] = useState(1);
  const groupedView = p.view === 'groups';
  const hasUngrouped = p.servers.some((server) => !server.group);
  const showUngrouped = hasUngrouped || (groupedView && p.servers.length > 0);
  const groupNames = showUngrouped ? [...p.groups, ''] : p.groups;
  const activeGroup = groupFilter !== null && groupNames.includes(groupFilter) ? groupFilter : null;
  const keyword = filter.trim().toLowerCase();

  const locale = currentLanguage();
  const filtered = useMemo(() => p.servers.filter((server) => {
    if (!groupedView && activeGroup !== null && server.group !== activeGroup) return false;
    return [server.alias, server.host, server.user, server.primaryFingerprint, server.note, server.group || t("未分组")]
      .some((part) => part?.toLowerCase().includes(keyword));
  }), [p.servers, keyword, activeGroup, groupedView, locale]);

  const rows = sort ? [...filtered].sort((left, right) => {
    const { field, descending } = sort;
    const direction = descending ? -1 : 1;
    if (field === 'security') {
      return (SECURITY_ORDER[serverStatus(left).level] - SECURITY_ORDER[serverStatus(right).level]) * direction;
    }
    if (field === 'expiryDate') {
      // 空日期在两个排序方向都放在最后。
      if (!left.expiryDate || !right.expiryDate) return Number(!left.expiryDate) - Number(!right.expiryDate);
      return left.expiryDate.localeCompare(right.expiryDate) * direction;
    }
    return left[field].localeCompare(right[field], locale, { numeric: true }) * direction;
  }) : filtered;
  const groupedRows = new Map<string, ServerWithKeys[]>();
  if (groupedView) {
    for (const server of rows) {
      const members = groupedRows.get(server.group);
      if (members) members.push(server);
      else groupedRows.set(server.group, [server]);
    }
  }
  const shownGroups = groupedView ? groupNames.filter((name) =>
    draggedId || groupedRows.has(name) || (name || t("未分组")).toLowerCase().includes(keyword),
  ) : [];
  const pageCount = Math.max(1, Math.ceil(rows.length / SERVER_PAGE_SIZE));
  const currentPage = Math.min(page, pageCount);
  const pageStart = (currentPage - 1) * SERVER_PAGE_SIZE;
  const visibleRows = groupedView
    ? rows.filter((server) => !collapsed.has(server.group))
    : rows.slice(pageStart, pageStart + SERVER_PAGE_SIZE);
  const visibleIds = visibleRows.map((server) => server.id);
  const metrics = useServerMetrics(p.active, visibleIds);
  const latency = useServerLatency(p.active, visibleIds);
  const hasResults = groupedView ? shownGroups.length > 0 : rows.length > 0;
  const isEmpty = p.servers.length === 0 && (groupedView ? p.groups.length === 0 : activeGroup === null);
  const selected = new Set(p.checked);

  React.useLayoutEffect(() => {
    if (scroll.current) scroll.current.scrollTop = 0;
  }, [currentPage]);

  React.useEffect(() => {
    if (page > pageCount) setPage(pageCount);
  }, [page, pageCount]);

  React.useEffect(() => {
    const updateToday = () => setToday(localDay());
    const timer = window.setInterval(updateToday, 60_000);
    window.addEventListener('focus', updateToday);
    return () => {
      window.clearInterval(timer);
      window.removeEventListener('focus', updateToday);
    };
  }, []);

  const updateSearch = (value: string) => {
    setFilter(value);
    setCollapsed(new Set());
    setPage(1);
  };

  const toggleGroup = (group: string) => {
    setCollapsed((current) => {
      const next = new Set(current);
      if (next.has(group)) next.delete(group);
      else next.add(group);
      return next;
    });
  };

  const endDrag = () => {
    dragging.current = null;
    setDraggedId('');
    setDropGroup(null);
  };

  const moveToGroup = async (event: React.DragEvent, group: string) => {
    const server = dragging.current;
    if (!server || server.group === group) return;
    event.preventDefault();
    endDrag();
    setMoving(true);
    try {
      await p.onMoveToGroup(server.id, group);
      setCollapsed((current) => {
        const next = new Set(current);
        next.delete(group);
        return next;
      });
    } catch (error) {
      toast.error(diagnostic(error));
    } finally {
      setMoving(false);
    }
  };

  const renderActions = (server: ServerWithKeys) => (
    <div className="inventory-row-actions">
      <button type="button" className="btn btn-primary btn-sm" onClick={() => p.onOpenWorkspace(server.id)}>{t("连接")}</button>
      <button type="button" className="btn btn-ghost btn-sm" onClick={() => p.onEdit(server.id)}>{t("编辑")}</button>
      <button type="button" className="btn btn-ghost btn-sm inventory-delete" aria-haspopup="menu"
        aria-label={t("删除服务器「{0}」", server.alias)} disabled={deleting.has(server.id)}
        onClick={(event) => openContextMenu(event, t("删除服务器「{0}」的本地记录？", server.alias), [[{
          label: t("确认删除「{0}」", server.alias),
          danger: true,
          run: async () => {
            setDeleting((current) => new Set(current).add(server.id));
            try {
              await p.onDelete(server.id);
            } finally {
              setDeleting((current) => {
                const next = new Set(current);
                next.delete(server.id);
                return next;
              });
            }
          },
        }]], event.currentTarget)}>
        {t("删除")}<span className="dropdown-arrow" aria-hidden="true" />
      </button>
    </div>
  );

  const addressActions = (server: ServerWithKeys) => (
    <span className="inventory-address-actions">
      <CopyButton text={server.host} hint={t("复制 IP")} iconOnly />
      <Tooltip text={t("复制连接信息")}>
        <button type="button" className="btn btn-ghost btn-sm copy-btn copy-btn-icon" aria-label={t("复制连接信息")}
          onClick={async () => {
            try {
              await CopyServerConnection(server.id);
              toast.success(t("已复制到系统剪贴板"));
            } catch (error) {
              toast.error(diagnostic(error));
            }
          }}>
          <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor"
            strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
            <circle cx="16" cy="8" r="5" />
            <path d="m12.5 11.5-9 9H7v-3h3v-3l2.5-3M17 7h.01" />
          </svg>
        </button>
      </Tooltip>
    </span>
  );

  const renderServer = (server: ServerWithKeys) => {
    const probe = latency.results[server.id];
    const status = serverStatus(server);
    const daysToExpiry = (Date.parse(server.expiryDate) - today) / 86_400_000;
    const expiryStatus = daysToExpiry < 0 ? t("已过期") : daysToExpiry === 0 ? t("今天到期") : daysToExpiry <= 7 ? t("即将到期") : '';
    return (
      <tr
        key={server.id}
        className={`server-row${selected.has(server.id) ? ' inventory-checked' : ''}`}
        aria-current={p.selectedId === server.id || undefined}
        onClick={(event) => {
          if (!(event.target as HTMLElement).closest('button, input, a, [role="button"]')) p.onSelect(server.id);
        }}
        data-dragging={draggedId === server.id || undefined}
        onDoubleClick={(event) => {
          if (!(event.target as HTMLElement).closest('button, input')) p.onOpenWorkspace(server.id);
        }}
      >
        <td><input type="checkbox" checked={selected.has(server.id)} aria-label={t("选择 {0}", server.alias)}
          onChange={(event) => p.onCheck([server.id], event.target.checked)} /></td>
        <th scope="row" className={groupedView ? 'inventory-tree-leaf' : undefined}>
          <ServerName server={server} onRename={p.onRename}
            draggable={groupedView && !moving}
            onDragStart={(event) => {
              event.dataTransfer.effectAllowed = 'move';
              event.dataTransfer.setData('text/plain', server.alias);
              dragging.current = server;
              setDraggedId(server.id);
            }}
            onDragEnd={endDrag} />
          {!groupedView && server.group && <span className="inventory-group" title={server.group}>{server.group}</span>}
        </th>
        <td>
          <div className="inventory-address">
            {addressActions(server)}
            <code title={server.host}>{server.host}</code>
          </div>
        </td>
        <td><button type="button" className={`status-pill inventory-security-button pill-${status.level}`}
          title={t('管理用户密钥')} onClick={() => p.onDetails(server.id)}>{status.label}</button></td>
        <td>
          {server.expiryDate ? (
            <div className={expiryStatus ? 'inventory-expiry inventory-expiry-urgent' : 'inventory-expiry'}>
              <time dateTime={server.expiryDate}>{server.expiryDate}</time>
              {expiryStatus && <span>{expiryStatus}</span>}
            </div>
          ) : '—'}
        </td>
        <td><span className="inventory-note" title={server.note}>{server.note || '—'}</span></td>
        <td><ServerMetrics reading={metrics.readings[server.id]} realtime={metrics.realtime} /></td>
        <td className="inventory-latency">
          {probe?.error ? (
            <span className="inventory-latency-error" title={diagnostic(probe.error || t("未收到服务器 SSH 响应"))}>{t("不可达")}</span>
          ) : probe ? (
            <span className="inventory-latency-value">{probe.millis === 0 ? '<1' : probe.millis} ms</span>
          ) : <span className="inventory-metric-unavailable">—</span>}
        </td>
        <td>{renderActions(server)}</td>
      </tr>
    );
  };

  return (
    <section className="panel server-inventory" aria-label={t("服务器列表")}>
      <div className="inventory-toolbar">
        <div className="inventory-search">
          <input
            className="input input-sm"
            type="search"
            aria-label={t("搜索服务器")}
            placeholder={t("搜索名称、地址、备注或指纹")}
            value={filter}
            onChange={(event) => updateSearch(event.target.value)}
          />
          {!groupedView && groupNames.length > 0 && (
            <Dropdown
              className="input input-sm"
              aria-label={t("服务器分组")}
              value={activeGroup === null ? '' : `group:${activeGroup}`}
              onValueChange={(value) => {
                setGroupFilter(value ? value.slice('group:'.length) : null);
                setPage(1);
              }}
            >
              <option value="">{t("全部分组")}</option>
              {groupNames.map((name) => (
                <option key={name} value={`group:${name}`}>{name || t("未分组")}</option>
              ))}
            </Dropdown>
          )}
        </div>
        {p.toolbarActions}
      </div>

      <div className="inventory-scroll" ref={scroll}>
        {!hasResults && (
          <div className="empty-state">
            <div className="empty-icon" aria-hidden="true">
              <svg viewBox="0 0 24 24" width="30" height="30" fill="none" stroke="currentColor" strokeWidth="1.5">
                <rect x="3" y="4" width="18" height="7" rx="1.5" />
                <rect x="3" y="13" width="18" height="7" rx="1.5" />
                <circle cx="7" cy="7.5" r="1" fill="currentColor" />
                <circle cx="7" cy="16.5" r="1" fill="currentColor" />
              </svg>
            </div>
            <div className="empty-text">
              {isEmpty ? t("还没有服务器") : groupedView ? t("没有匹配的分组或服务器") : t("没有匹配的服务器")}
            </div>
            {isEmpty && (
              <div className="empty-hint">{t("点击「添加服务器」开始")}</div>
            )}
            {!isEmpty && (
              <button
                className="link-btn"
                onClick={() => {
                  updateSearch('');
                  if (!groupedView) setGroupFilter(null);
                }}
              >
                {t("清除筛选")}
              </button>
            )}
          </div>
        )}

        {hasResults && p.view === 'cards' && (
          <>
            <div className="server-cards-toolbar">
              <label className="server-cards-select">
                <ServerSelection label={t("选择当前可见的服务器")} servers={visibleRows} selected={selected} onCheck={p.onCheck} />
                {t("全选")}
              </label>
              <div className="inventory-info-head">
                {t("实时信息")}
                <button type="button" className="inventory-realtime-switch" role="switch"
                  aria-label={t("实时信息")} aria-checked={metrics.realtime}
                  onClick={() => metrics.toggleRealtime(!metrics.realtime)}><span /></button>
              </div>
              <button type="button" className="btn btn-ghost btn-sm" disabled={latency.probing}
                onClick={latency.refresh}>{t("重新探测延迟")}</button>
            </div>
            <div className="server-cards" role="list" aria-label={t("服务器卡片")}>
              {visibleRows.map((server) => {
                const status = serverStatus(server);
                const probe = latency.results[server.id];
                const daysToExpiry = (Date.parse(server.expiryDate) - today) / 86_400_000;
                return (
                  <article key={server.id} role="listitem" aria-label={server.alias}
                    className={`server-card${selected.has(server.id) ? ' is-checked' : ''}`}
                    onClick={(event) => {
                      if (!(event.target as HTMLElement).closest('button, input, a, label')) p.onSelect(server.id);
                    }}
                    onDoubleClick={(event) => {
                      if (!(event.target as HTMLElement).closest('button, input, a, label')) p.onOpenWorkspace(server.id);
                    }}>
                    <header className="server-card-head">
                      <input type="checkbox" checked={selected.has(server.id)} aria-label={t("选择 {0}", server.alias)}
                        onChange={(event) => p.onCheck([server.id], event.target.checked)} />
                      <ServerName server={server} onRename={p.onRename} draggable={false} onDragStart={() => {}} onDragEnd={() => {}} />
                      <button type="button" className={`status-pill inventory-security-button pill-${status.level}`}
                        title={t('管理用户密钥')} onClick={() => p.onDetails(server.id)}>{status.label}</button>
                    </header>
                    <div className="inventory-address server-card-address">
                      {addressActions(server)}
                      <code>{server.host}</code>
                      <span className="server-card-latency">
                        {probe?.error ? <span className="inventory-latency-error" title={diagnostic(probe.error || t("未收到服务器 SSH 响应"))}>{t("不可达")}</span>
                          : probe ? <span className="inventory-latency-value">{probe.millis === 0 ? '<1' : probe.millis} ms</span> : '—'}
                      </span>
                    </div>
                    <div className="server-card-resources">
                      <ServerMetrics reading={metrics.readings[server.id]} realtime={metrics.realtime} />
                    </div>
                    <div className="server-card-meta">
                      <span title={server.group}>{server.group || t("未分组")}</span>
                      <span className={daysToExpiry <= 7 ? 'inventory-expiry-urgent' : undefined}>
                        {t("到期日期")} {server.expiryDate ? <time dateTime={server.expiryDate}>{server.expiryDate}</time> : '—'}
                      </span>
                    </div>
                    {server.note && <p className="server-card-note" title={server.note}>{server.note}</p>}
                    <footer className="server-card-footer">{renderActions(server)}</footer>
                  </article>
                );
              })}
            </div>
          </>
        )}
        {hasResults && p.view !== 'cards' && (
          <table ref={table} className="inventory-table inventory-table-with-metrics" aria-label={t("服务器台账")}
            style={columnWidths ? { width: columnWidths.reduce((sum, width) => sum + width, 0), minWidth: 0 } : undefined}>
            <colgroup>
              {columnClasses.map((name, index) => <col key={name} className={`inventory-col-${name}`}
                style={columnWidths ? { width: columnWidths[index] } : undefined} />)}
            </colgroup>
            <thead>
              <tr>
                <th scope="col">
                  <ServerSelection label={t("选择当前可见的服务器")} servers={visibleRows} selected={selected} onCheck={p.onCheck} />
                  {resizeHandle(0)}
                </th>
                {SORT_COLUMNS.map(([field, label], index) => (
                  <th key={field} scope="col" aria-sort={sort?.field === field ? (sort.descending ? 'descending' : 'ascending') : 'none'}>
                    <button type="button" className="inventory-sort" onClick={() => {
                      setSort({ field, descending: sort?.field === field && !sort.descending });
                      setPage(1);
                    }}>
                      {t(label)}
                      <span aria-hidden="true">{sort?.field === field ? (sort.descending ? '↓' : '↑') : '↕'}</span>
                    </button>
                    {resizeHandle(index + 1)}
                  </th>
                ))}
                <th scope="col">{t("备注")}{resizeHandle(5)}</th>
                <th scope="col">
                  <div className="inventory-info-head">
                    {t("信息")}
                    <button type="button" className="inventory-realtime-switch" role="switch"
                      aria-label={t("实时信息")} aria-checked={metrics.realtime}
                      title={metrics.realtime ? t("关闭实时信息，显示硬件配置") : t("开启实时信息，显示资源用量")}
                      onClick={() => metrics.toggleRealtime(!metrics.realtime)}>
                      <span />
                    </button>
                  </div>
                  {resizeHandle(6)}
                </th>
                <th scope="col" aria-busy={latency.probing}>
                  <div className="inventory-latency-head" title={t("从本机沿配置的代理和跳板机连接，直到收到目标服务器 SSH 响应的耗时。")}>
                    {t("延迟")}
                    <button type="button" className="btn btn-ghost btn-sm inventory-latency-refresh"
                      title={t("重新探测延迟")} aria-label={t("重新探测延迟")} disabled={latency.probing || !visibleRows.length}
                      onClick={latency.refresh}><span aria-hidden="true">↻</span></button>
                  </div>
                  {resizeHandle(7)}
                </th>
                <th scope="col">{t("操作")}{resizeHandle(8)}</th>
              </tr>
            </thead>
            {groupedView ? shownGroups.map((name) => {
              const members = groupedRows.get(name) ?? [];
              const expanded = !collapsed.has(name);
              const label = name || t("未分组");
              return (
                <tbody key={name} className="inventory-tree-group"
                  data-drop-target={dropGroup === name || undefined}
                  onDragOver={(event) => {
                    if (!dragging.current || dragging.current.group === name) return;
                    event.preventDefault();
                    event.dataTransfer.dropEffect = 'move';
                    setDropGroup(name);
                  }}
                  onDragLeave={(event) => {
                    if (event.relatedTarget instanceof Node && event.currentTarget.contains(event.relatedTarget)) return;
                    setDropGroup((current) => current === name ? null : current);
                  }}
                  onDrop={(event) => void moveToGroup(event, name)}>
                  <tr className="inventory-tree-heading" onContextMenu={(event) => {
                    const copy = { label: t("复制"), run: () => copyMenuText(label) };
                    openContextMenu(event, t("分组操作"), [[
                      ...(name ? [{ label: t("编辑"), run: () => p.onEditGroup(name) }] : []),
                      copy,
                    ]]);
                  }}>
                    <td>
                      <ServerSelection label={t("选择「{0}」内的服务器", label)} servers={members} selected={selected} onCheck={p.onCheck} />
                    </td>
                    <th scope="rowgroup" colSpan={7}>
                      <button type="button" className="inventory-tree-toggle" aria-expanded={expanded} onClick={() => toggleGroup(name)}>
                        <span className="inventory-tree-chevron" aria-hidden="true"></span>
                        <span className="inventory-tree-name" title={label}>{label}</span>
                        <span className="inventory-tree-count" aria-label={t("{0} 台服务器", members.length)}>{members.length}</span>
                      </button>
                    </th>
                    <td>
                      <button type="button" className="btn btn-ghost btn-sm" aria-label={t("添加服务器到{0}", label)}
                        onClick={() => p.onAddToGroup(name)}>{t("添加服务器")}</button>
                    </td>
                  </tr>
                  {expanded && members.map(renderServer)}
                  {expanded && members.length === 0 && (
                    <tr className="inventory-tree-empty"><td></td><td colSpan={8}>
                      {keyword ? t("没有匹配的服务器") : t("此分组暂无服务器")}
                    </td></tr>
                  )}
                </tbody>
              );
            }) : <tbody>{visibleRows.map(renderServer)}</tbody>}
          </table>
        )}
      </div>
      {!groupedView && pageCount > 1 && (
        <nav className="inventory-pagination" aria-label={t("服务器列表分页")}>
          <span role="status">{t("第 {0} 页 / 共 {1} 页 · {2} 台服务器", currentPage, pageCount, rows.length)}</span>
          <button type="button" className="btn btn-ghost btn-sm" disabled={currentPage === 1}
            onClick={() => setPage(currentPage - 1)}>{t("上一页")}</button>
          <button type="button" className="btn btn-ghost btn-sm" disabled={currentPage === pageCount}
            onClick={() => setPage(currentPage + 1)}>{t("下一页")}</button>
        </nav>
      )}
    </section>
  );
}
