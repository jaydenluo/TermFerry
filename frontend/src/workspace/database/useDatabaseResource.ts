import { useLayoutEffect, useState } from 'react';
import { CancelDatabaseRequest } from '../../../wailsjs/go/main/App';
import { diagnostic } from '../../i18n';

export function useDatabaseResource<T>(workspaceId: string, load: (requestId: string) => Promise<T>, enabled = true) {
  const [result, setResult] = useState<{ load: typeof load; revision: number; data?: T; error?: string }>();
  const [revision, setRevision] = useState(0);
  useLayoutEffect(() => {
    if (!enabled) return;
    let alive = true;
    let pending = true;
    const requestId = crypto.randomUUID();
    void load(requestId).then((data) => {
      if (alive) setResult({ load, revision, data });
    }, (failure) => {
      if (alive) setResult((previous) => ({
        load, revision, data: previous?.load === load ? previous.data : undefined, error: diagnostic(failure),
      }));
    }).finally(() => { pending = false; });
    return () => {
      alive = false;
      if (pending) void CancelDatabaseRequest(workspaceId, requestId).catch(() => {});
    };
  }, [workspaceId, load, enabled, revision]);
  const active = result?.load === load ? result : undefined;
  const busy = enabled && active?.revision !== revision;
  return { data: active?.data, error: busy ? undefined : active?.error, busy, revision, refresh: () => setRevision((value) => value + 1) };
}
