import { diagnostic, currentLanguage, t } from '../i18n';
import Dropdown from './Dropdown';
import React, { useMemo, useState } from 'react';
import CopyButton from './CopyButton';
import { copyMenuText, useContextMenu } from './ContextMenu';
import ServerMetrics, { useServerMetrics } from './ServerMetrics';
import { useServerLatency } from './useServerLatency';
import { useToast } from './Toast';
import type { ServerWithKeys } from '../types';

interface Props {
  active: boolean;
  servers: ServerWithKeys[];
  groups: string[];
  view: 'list' | 'groups';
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
  onOpenWorkspace(id: string): void;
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
  if (!s.primaryFingerprint) {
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

export default function ServerList(p: Props) {
  const toast = useToast();
  const openContextMenu = useContextMenu();
  const dragging = React.useRef<ServerWithKeys | null>(null);
  const [draggedId, setDraggedId] = useState('');
  const [dropGroup, setDropGroup] = useState<string | null>(null);
  const [moving, setMoving] = useState(false);
  const [filter, setFilter] = useState('');
  const [today, setToday] = useState(localDay);
  const [groupFilter, setGroupFilter] = useState<string | null>(null);
  const [collapsed, setCollapsed] = useState<ReadonlySet<string>>(() => new Set());
  const [sort, setSort] = useState<{ field: typeof SORT_COLUMNS[number][0]; descending: boolean }>();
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
    return left[field].localeCompare(right[field], currentLanguage(), { numeric: true }) * direction;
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
  const visibleRows = groupedView ? rows.filter((server) => !collapsed.has(server.group)) : rows;
  const visibleIds = visibleRows.map((server) => server.id);
  const metrics = useServerMetrics(p.active, visibleIds);
  const latency = useServerLatency(p.active, visibleIds);
  const hasResults = groupedView ? shownGroups.length > 0 : rows.length > 0;
  const isEmpty = p.servers.length === 0 && (groupedView ? p.groups.length === 0 : activeGroup === null);
  const selected = new Set(p.checked);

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

  const renderServer = (server: ServerWithKeys) => {
    const probe = latency.results[server.id];
    const status = serverStatus(server);
    const daysToExpiry = (Date.parse(server.expiryDate) - today) / 86_400_000;
    const expiryStatus = daysToExpiry < 0 ? t("已过期") : daysToExpiry === 0 ? t("今天到期") : daysToExpiry <= 7 ? t("即将到期") : '';
    const sshAddress = `${server.user}@${server.host}:${server.port}`;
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
          <button type="button" className="inventory-name inventory-name-button"
            onClick={() => p.onDetails(server.id)}
            title={groupedView ? t("{0} · 拖到分组以移动", server.alias) : server.alias}
            draggable={groupedView && !moving}
            onDragStart={(event) => {
              event.dataTransfer.effectAllowed = 'move';
              event.dataTransfer.setData('text/plain', server.alias);
              dragging.current = server;
              setDraggedId(server.id);
            }}
            onDragEnd={endDrag}>
            {server.alias}
          </button>
          {!groupedView && server.group && <span className="inventory-group" title={server.group}>{server.group}</span>}
        </th>
        <td>
          <div className="inventory-address">
            <code title={server.host}>{server.host}</code>
            <CopyButton text={sshAddress} hint={t("复制 SSH 地址")} iconOnly />
          </div>
        </td>
        <td><span className={`status-pill pill-${status.level}`}>{status.label}</span></td>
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
            <span className="inventory-latency-error" title={t("无法直连此服务器的 SSH 端口")}>{t("不可达")}</span>
          ) : probe ? (
            <span className="inventory-latency-value">{probe.millis === 0 ? '<1' : probe.millis} ms</span>
          ) : <span className="inventory-metric-unavailable">—</span>}
        </td>
        <td><div className="inventory-row-actions">
          <button type="button" className="btn btn-primary btn-sm" onClick={() => p.onOpenWorkspace(server.id)}>{t("连接")}</button>
          <button type="button" className="btn btn-ghost btn-sm" onClick={() => p.onEdit(server.id)}>{t("编辑")}</button>
        </div></td>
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
              onValueChange={(value) => setGroupFilter(value ? value.slice('group:'.length) : null)}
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

      <div className="inventory-scroll">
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

        {hasResults && (
          <table className="inventory-table inventory-table-with-metrics" aria-label={t("服务器台账")}>
            <colgroup>
              <col className="inventory-col-check" /><col className="inventory-col-name" />
              <col className="inventory-col-host" /><col className="inventory-col-status" />
              <col className="inventory-col-expiry" /><col />
              <col className="inventory-col-metrics" />
              <col className="inventory-col-latency" />
              <col className="inventory-col-actions" />
            </colgroup>
            <thead>
              <tr>
                <th scope="col">
                  <ServerSelection label={t("选择当前可见的服务器")} servers={visibleRows} selected={selected} onCheck={p.onCheck} />
                </th>
                {SORT_COLUMNS.map(([field, label]) => (
                  <th key={field} scope="col" aria-sort={sort?.field === field ? (sort.descending ? 'descending' : 'ascending') : 'none'}>
                    <button type="button" className="inventory-sort" onClick={() => setSort({ field, descending: sort?.field === field && !sort.descending })}>
                      {t(label)}
                      <span aria-hidden="true">{sort?.field === field ? (sort.descending ? '↓' : '↑') : '↕'}</span>
                    </button>
                  </th>
                ))}
                <th scope="col">{t("备注")}</th>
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
                </th>
                <th scope="col" aria-busy={latency.probing}>
                  <div className="inventory-latency-head" title={t("本机直连 SSH 端口的 TCP 连接耗时")}>
                    {t("延迟")}
                    <button type="button" className="btn btn-ghost btn-sm inventory-latency-refresh"
                      title={t("重新探测延迟")} aria-label={t("重新探测延迟")} disabled={latency.probing || !visibleRows.length}
                      onClick={latency.refresh}><span aria-hidden="true">↻</span></button>
                  </div>
                </th>
                <th scope="col">{t("操作")}</th>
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
            }) : <tbody>{rows.map(renderServer)}</tbody>}
          </table>
        )}
      </div>
    </section>
  );
}
