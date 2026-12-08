import { t } from '../i18n';
import { useEffect, useRef, useState } from 'react';
import AppAPI from '../api';
import type { service } from '../../wailsjs/go/models';

const batchSize = 8;

export function useServerLatency(active: boolean, ids: string[]) {
  const targetsKey = JSON.stringify([...ids].sort());
  const [results, setResults] = useState<Record<string, service.ServerLatency>>({});
  const [refreshCount, setRefreshCount] = useState(0);
  const [probing, setProbing] = useState(false);
  const inFlight = useRef<Promise<service.ServerLatency[]>>();

  useEffect(() => {
    const ids: string[] = JSON.parse(targetsKey);
    if (!active || ids.length === 0) {
      setProbing(false);
      return;
    }
    let cancelled = false;
    setResults({});
    setProbing(true);

    const probe = async () => {
      for (let i = 0; i < ids.length; i += batchSize) {
        await inFlight.current?.catch(() => {});
        if (cancelled) return;
        const batch = ids.slice(i, i + batchSize);
        const request = AppAPI.ProbeServerLatency(batch);
        inFlight.current = request;
        let readings: service.ServerLatency[];
        try {
          readings = await request;
        } catch {
          readings = batch.map((serverId) => ({ serverId, millis: 0, error: t("探测失败") }));
        } finally {
          if (inFlight.current === request) inFlight.current = undefined;
        }
        if (cancelled) return;
        setResults((current) => ({
          ...current,
          ...Object.fromEntries((readings ?? []).map((result) => [result.serverId, result])),
        }));
      }
      setProbing(false);
    };
    void probe();
    return () => { cancelled = true; };
  }, [active, refreshCount, targetsKey]);

  return { results, probing, refresh: () => setRefreshCount((count) => count + 1) };
}
