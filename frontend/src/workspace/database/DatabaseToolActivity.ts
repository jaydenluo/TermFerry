import { createContext, useContext, useLayoutEffect } from 'react';
import { trackDatabaseActivity } from './DatabaseActivity';

type Endpoint = { workspaceId: string; connectionId: string };
export const ToolActivity = createContext<((name: string, busy: boolean) => void) | undefined>(undefined);

export function useToolActivity(name: string, busy: boolean, first: Endpoint, second?: Endpoint) {
  const notify = useContext(ToolActivity);
  const { workspaceId, connectionId } = first;
  const targetWorkspace = second?.workspaceId;
  const targetProfile = second?.connectionId;
  useLayoutEffect(() => {
    if (!notify || !busy) return;
    notify(name, true);
    const release = trackDatabaseActivity({ workspaceId, profileId: connectionId, tabId: 'tool:' + name, kind: 'transfer' });
    const releaseTarget = targetWorkspace && targetProfile ? trackDatabaseActivity({
      workspaceId: targetWorkspace, profileId: targetProfile, tabId: 'tool:' + name, kind: 'transfer',
    }) : undefined;
    return () => { notify(name, false); release(); releaseTarget?.(); };
  }, [notify, name, busy, workspaceId, connectionId, targetWorkspace, targetProfile]);
}
