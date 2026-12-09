import { diagnostic, t } from '../i18n';
import React, { useEffect, useRef, useState } from 'react';
import AppAPI from '../api';
import type { service } from '../../wailsjs/go/models';
import { bytes, cpuUsage, networkRates, resourceWarningThreshold } from '../workspace/WorkspaceMonitor';

const batchSize = 4;
const refreshInterval = 15000;
const realtimeKey = 'termferry.server-metrics-realtime';
type Reading = { sample?: service.MonitorSample; previous?: service.MonitorSample; error?: string };

export function useServerMetrics(active: boolean, ids: string[]) {
  const [realtime, setRealtime] = useState(() => {
    try { return localStorage.getItem(realtimeKey) !== 'false'; } catch { return true; }
  });
  const [readings, setReadings] = useState<Record<string, Reading>>({});
  const readingsRef = useRef(readings);
  readingsRef.current = readings;
  const inFlight = useRef<Promise<service.ServerMonitorResult[]>>();
  const serverIDs = JSON.stringify([...ids].sort());

  const toggleRealtime = (value: boolean) => {
    setRealtime(value);
    try { localStorage.setItem(realtimeKey, String(value)); } catch { /* 当前会话仍可切换 */ }
  };

  useEffect(() => {
    if (!active) return;
    const ids: string[] = JSON.parse(serverIDs);
    const targets = realtime ? ids : ids.filter((id) => !readingsRef.current[id]?.sample);
    if (targets.length === 0) return;
    let stopped = false;
    let timer: number;
    let first = true;

    const poll = async () => {
      for (let i = 0; !stopped && i < targets.length; i += batchSize) {
        if (document.hidden) break;
        if (inFlight.current) await inFlight.current.catch(() => {});
        if (stopped) return;
        const batch = targets.slice(i, i + batchSize);
        const request = AppAPI.GetServerMonitors(batch);
        inFlight.current = request;
        try {
          const results = await request;
          if (stopped) return;
          setReadings((current) => {
            const next = { ...current };
            for (const result of results ?? []) {
              next[result.serverId] = result.sample
                ? { sample: result.sample, previous: current[result.serverId]?.sample }
                : { error: result.error || t("暂无指标") };
            }
            return next;
          });
        } catch (error) {
          if (stopped) return;
          setReadings((current) => ({
            ...current,
            ...Object.fromEntries(batch.map((id) => [id, { error: diagnostic(error) }])),
          }));
        } finally {
          if (inFlight.current === request) inFlight.current = undefined;
        }
      }
      if (!stopped && realtime) {
        timer = window.setTimeout(poll, first ? 5000 : refreshInterval);
        first = false;
      }
    };
    void poll();
    return () => {
      stopped = true;
      window.clearTimeout(timer);
    };
  }, [active, realtime, serverIDs]);
  return { realtime, toggleRealtime, readings };
}

function Usage({ label, percent, title }: { label: string; percent?: number; title?: string }) {
  const high = percent !== undefined && percent >= resourceWarningThreshold;
  return (
    <div className="inventory-metric" title={title}>
      <span>{label}</span>
      <span className={high ? 'inventory-metric-value inventory-metric-warning' : 'inventory-metric-value'}
        aria-label={high ? t("{0}%，高占用", percent?.toFixed(1)) : undefined}>
        {percent === undefined ? '—' : percent.toFixed(1) + '%'}
      </span>
    </div>
  );
}

export default function ServerMetrics({ reading, realtime = true }: { reading?: Reading; realtime?: boolean }) {
  if (!reading?.sample) {
    return <span className="inventory-metric-unavailable" title={reading?.error ? diagnostic(reading.error) : undefined}>{reading?.error ? t("暂无指标") : t("采集中…")}</span>;
  }
  const { sample, previous } = reading;
  const cpu = cpuUsage(sample, previous).get('cpu');
  const cores = sample.cpus.filter((item) => item.name !== 'cpu').length;
  const disk = sample.disks.reduce<service.MonitorDisk | undefined>((highest, item) =>
    !highest || item.usedPercent > highest.usedPercent ? item : highest, undefined);
  if (!realtime) {
    const rootDisk = sample.disks.find((item) => item.mount === '/') ?? disk;
    const capacity = (value: number) => bytes(value).replace('.0 ', ' ').replace(/ ([KMGTPE])iB$/, '$1').replace(' B', 'B');
    return (
      <div className="inventory-specs">
        <span title={sample.system}>{sample.system?.split(/\s+\d/)[0] || t("未知系统")}</span>
        <span>{cores ? cores + t(" 核") : t("核数未知")}</span>
        <span>{capacity(sample.memoryTotal)}{' '}{t("内存")}</span>
        <span title={rootDisk?.mount}>{rootDisk ? capacity(rootDisk.total) + t(" 硬盘") : t("硬盘未知")}</span>
      </div>
    );
  }
  const network = networkRates(sample, previous);
  const rate = (value?: number) => value === undefined ? '—' : bytes(value) + '/s';
  return (
    <div className="inventory-metrics">
      <Usage label={cores ? t("核心 ({0}C)", cores) : 'CPU'} percent={cpu} />
      <div className="inventory-metric inventory-metric-network" aria-label={t("实时网速")}>
        <span title={t("上传")} aria-label={t("上传 ") + rate(network.sent)}>↑ {rate(network.sent)}</span>
        <span title={t("下载")} aria-label={t("下载 ") + rate(network.received)}>↓ {rate(network.received)}</span>
      </div>
      <Usage label={t("内存 ({0})", bytes(sample.memoryTotal))} percent={sample.memoryUsed / sample.memoryTotal * 100} />
      <Usage label={disk ? t("磁盘 ({0})", bytes(disk.total)) : t("磁盘")} percent={disk?.usedPercent} title={disk?.mount} />
    </div>
  );
}
