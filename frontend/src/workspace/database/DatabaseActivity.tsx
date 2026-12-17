import { createContext, useContext, useLayoutEffect, useSyncExternalStore } from 'react';
import type { useConfirmation } from '../../components/ConfirmationDialog';
import { t } from '../../i18n';

type Scope = { workspaceId: string; profileId: string; tabId: string };
type Activity = Scope & { kind: 'draft' | 'saving' | 'transfer' };
export const DatabaseTabScope = createContext<Scope | undefined>(undefined);

// The directory can invalidate a profile across several SSH workspaces.
// Keep one entry per mounted operation, without storing any cell values.
const activities = new Set<Activity>();

const listeners = new Set<() => void>();
function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}
export function useTabActivity(workspaceId: string) {
  const snapshot = useSyncExternalStore(subscribe, () => JSON.stringify(
    matching({ workspaceId }).map(({ tabId, kind }) => [tabId, kind])
  ));
  return new Map<string, Activity['kind']>(JSON.parse(snapshot));
}

export function trackDatabaseActivity(entry: Activity) {
  activities.add(entry);
  listeners.forEach(listener => listener());
  return () => {
    activities.delete(entry);
    listeners.forEach(listener => listener());
  };
}

export function useDatabaseActivity(kind: Activity['kind'], active: boolean) {
  const { workspaceId, profileId, tabId } = useContext(DatabaseTabScope) ?? {};
  useLayoutEffect(() => {
    if (!workspaceId || !profileId || !tabId || !active) return;
    return trackDatabaseActivity({ workspaceId, profileId, tabId, kind });
  }, [workspaceId, profileId, tabId, kind, active]);
}

function matching({ workspaceId, profileId, tabId }: Partial<Scope>) {
  return [...activities].filter(item =>
    (workspaceId === undefined || item.workspaceId === workspaceId) &&
    (profileId === undefined || item.profileId === profileId) &&
    (tabId === undefined || item.tabId === tabId));
}

export function profileHasActivity(profileId: string) {
  return matching({ profileId }).length > 0;
}

export async function allowDatabaseClose(confirm: ReturnType<typeof useConfirmation>, scope: Partial<Scope>) {
  const pending = matching(scope);
  if (!pending.length) return true;
  if (pending.some(item => item.kind !== 'draft')) {
    await confirm({
      title: t('数据库任务进行中'),
      message: t('请等待提交或传输结束，或先在原标签中取消任务。'),
    });
    return false;
  }
  const discard = await confirm({
    title: t('放弃未提交的表数据？'),
    message: t('此操作将丢弃相关标签中未提交的修改，且无法恢复。'),
    actionLabel: t('放弃修改'), cancelLabel: t('继续编辑'), danger: true,
  });
  return discard && matching(scope).every(item => pending.includes(item));
}
