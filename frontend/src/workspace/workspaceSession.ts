export interface WorkspaceTab {
  id: number;
  serverId: string;
  login?: { username: string; keyId: string };
  takePassword?: () => string;
  started: boolean;
}

interface WorkspaceSession {
  tabs: WorkspaceTab[];
  activeId?: number;
}

const key = 'termferry.workspace-session.v1';

export function readWorkspaceSession(): WorkspaceSession {
  try {
    const value = JSON.parse(localStorage.getItem(key) ?? 'null');
    if (!Array.isArray(value?.tabs)) return { tabs: [] };
    const ids = new Set<number>();
    const tabs: WorkspaceTab[] = [];
    for (const tab of value.tabs) {
      if (!tab || !Number.isSafeInteger(tab.id) || tab.id <= 0 || ids.has(tab.id)
        || typeof tab.serverId !== 'string' || !tab.serverId) continue;
      ids.add(tab.id);
      const login = typeof tab.login?.username === 'string' && typeof tab.login.keyId === 'string'
        ? { username: tab.login.username, keyId: tab.login.keyId }
        : undefined;
      tabs.push({ id: tab.id, serverId: tab.serverId, login, started: false });
    }
    return { tabs, activeId: ids.has(value.activeId) ? value.activeId : tabs[tabs.length - 1]?.id };
  } catch {
    return { tabs: [] };
  }
}

export function saveWorkspaceSession({ tabs, activeId }: WorkspaceSession) {
  localStorage.setItem(key, JSON.stringify({ tabs: tabs.map(({ id, serverId, login }) => ({ id, serverId, login })), activeId }));
}
