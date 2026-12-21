import { t } from '../i18n';
import React, { useState } from 'react';
import appMark from '../assets/images/app-mark.png';

const PAGES = [
  { id: 'workspace', label: '远程工作台' },
  { id: 'servers', label: '服务器' },
  { id: 'databases', label: '数据库' },
  { id: "sync", label: "文件同步" },
  { id: 'ai', label: 'AI 助手' },
  { id: 'tasks', label: '任务中心' },
  { id: 'inspection', label: '巡检' },
  { id: 'logs', label: '日志' },
  { id: 'keys', label: '密钥' },
  { id: 'settings', label: '设置' },
] as const;

type SidebarPage = typeof PAGES[number]['id'];
export type ViewMode = SidebarPage | 'containers';
const sidebarCollapsedKey = 'termferry.sidebar-collapsed';

const NAV_ICON_PATHS: Record<SidebarPage, string> = {
  workspace: 'M3 2h14a1 1 0 0 1 1 1v14a1 1 0 0 1-1 1H3a1 1 0 0 1-1-1V3a1 1 0 0 1 1-1ZM6 6.5 9 10l-3 3.5m5-.5h3',
  servers: 'M3 2h14a1 1 0 0 1 1 1v14a1 1 0 0 1-1 1H3a1 1 0 0 1-1-1V3a1 1 0 0 1 1-1Zm-1 8h16M6 6h.1M6 14h.1m4-8h4m-4 8h4',
  databases: 'M3 5c0-1.7 3.1-3 7-3s7 1.3 7 3-3.1 3-7 3-7-1.3-7-3Zm0 0v10c0 1.7 3.1 3 7 3s7-1.3 7-3V5M3 10c0 1.7 3.1 3 7 3s7-1.3 7-3',
  sync: 'M3 7h14m-5-5 5 5-5 5m5 1H3m5-5-5 5 5 5',
  keys: 'M10.5 10.2a5 5 0 1 0-3.7-3.7L2 11.3V18h5v-3h3v-3l1.8-1.8M14 6h.01',
  logs: 'M4 2h8l4 4v11a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V2Zm8 0v4h4M7 9h6m-6 3h6m-6 3h4',
  ai: 'M4 3h12a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H9l-4 3v-3H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2Zm2 5h8m-8 3h5',
  tasks: 'M8 5h9M8 10h9M8 15h9M2.5 5l1 1L5 4M2.5 10l1 1L5 9M3.5 15h.01',
  inspection: 'M2 10h4l2-5 4 10 2-5h4M3 3h14a1 1 0 0 1 1 1v12a1 1 0 0 1-1 1H3a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1Z',
  settings: 'M8 2h4l.6 2 1.5.8 2-.5 2 3.4-1.5 1.5v1.6l1.5 1.5-2 3.4-2-.5-1.5.8-.6 2H8l-.6-2-1.5-.8-2 .5-2-3.4 1.5-1.5V9.2L1.9 7.7l2-3.4 2 .5L7.4 4 8 2Zm4.6 8a2.6 2.6 0 1 0-5.2 0 2.6 2.6 0 0 0 5.2 0Z',
};


export default function Sidebar({
  view, version, workspaceCount, runningTaskCount, approvalCount = 0, inspectionAttention, onViewChange,
}: {
  view: SidebarPage;
  version?: string;
  workspaceCount: number;
  runningTaskCount: number;
  inspectionAttention: number;
  approvalCount?: number;
  onViewChange(view: SidebarPage): void;
}) {
  const [collapsed, setCollapsed] = useState(() => {
    try {
      return localStorage.getItem(sidebarCollapsedKey) === 'true';
    } catch {
      return false;
    }
  });
  const toggleLabel = collapsed ? t("展开侧栏") : t("折叠侧栏");
  const toggleCollapsed = () => {
    const next = !collapsed;
    setCollapsed(next);
    try {
      localStorage.setItem(sidebarCollapsedKey, String(next));
    } catch {
      // 无法保存时，本次会话仍可折叠或展开。
    }
  };

  return (
    <aside className={`app-sidebar${collapsed ? ' is-collapsed' : ''}`}>
      <div className="sidebar-brand" title={version ? `TermFerry ${version}` : 'TermFerry'}>
        <button type="button" className="sidebar-brand-toggle" aria-label={toggleLabel}
          title={toggleLabel} aria-expanded={!collapsed} onClick={toggleCollapsed}>
          <img src={appMark} alt="" draggable={false} />
        </button>
        <span className="sidebar-brand-name">TermFerry</span>
        {version && <span className="sidebar-brand-version">{version}</span>}
      </div>
      <nav className="sidebar-nav" aria-label={t("主导航")}>
        {PAGES.map(({ id, label }) => (
          <button
            key={id}
            className="sidebar-link"
            aria-current={view === id ? 'page' : undefined}
            aria-label={t(label)}
            title={collapsed ? t(label) : undefined}
            onClick={() => onViewChange(id)}
          >
            <svg className="sidebar-icon sidebar-nav-icon" viewBox="0 0 20 20" aria-hidden="true"
              fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round">
              <path d={NAV_ICON_PATHS[id]} />
            </svg>
            <span className="sidebar-link-label">{t(label)}</span>
            {id === 'workspace' && workspaceCount > 0 && <span className="sidebar-count">{workspaceCount}</span>}
            {id === 'inspection' && inspectionAttention > 0 && (
              <span className="sidebar-count" title={t('{0} 项巡检需要关注', inspectionAttention)}>{inspectionAttention}</span>
            )}
            {id === 'tasks' && approvalCount > 0 &&
              <span className="sidebar-count" title={t('{0} 项等待审批', approvalCount)}>{approvalCount}</span>}
            {id === 'logs' && runningTaskCount > 0 && (
              <span className="sidebar-count" aria-label={t("{0} 个任务进行中", runningTaskCount)} title={t("进行中的任务")}>{runningTaskCount}</span>
            )}
          </button>
        ))}
      </nav>
      <button
        type="button"
        className="sidebar-link sidebar-toggle"
        aria-label={toggleLabel}
        title={toggleLabel}
        aria-expanded={!collapsed}
        onClick={toggleCollapsed}
      >
        <span className="sidebar-icon sidebar-toggle-icon" aria-hidden="true" />
        <span className="sidebar-link-label">{toggleLabel}</span>
      </button>
    </aside>
  );
}
