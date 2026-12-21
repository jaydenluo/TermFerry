import { useAIReferences } from './AIWorkspace';
import type { DiagnosticAction } from './diagnosticEvidence';
import { SectionCoverage } from './DiagnosticCards';
import { diagnostic, t } from '../i18n';
import React, { useEffect, useState } from 'react';
import { Workspace } from '../api';
import CopyButton from '../components/CopyButton';

type Sample = Awaited<ReturnType<typeof Workspace.Monitor>>;
type Point = { cpu?: number; sent?: number; received?: number };

const interval = 5000;
export const resourceWarningThreshold = 85;

function warningClass(percent?: number) {
  return percent !== undefined && percent >= resourceWarningThreshold ? 'monitor-usage-warning' : undefined;
}

export function bytes(value: number) {
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit++;
  }
  return value.toFixed(unit === 0 ? 0 : 1) + ' ' + units[unit];
}

function uptime(seconds: number) {
  const minutes = Math.floor(seconds / 60);
  const days = Math.floor(minutes / 1440);
  const hours = Math.floor(minutes / 60) % 24;
  return days ? t("{0} 天 {1} 小时", days, hours) : hours ? t("{0} 小时 {1} 分", hours, minutes % 60) : t("{0} 分钟", minutes);
}

export function cpuUsage(current: Sample, previous: Sample | undefined) {
  const previousCpus = new Map(previous?.cpus.map((cpu) => [cpu.name, cpu]));
  return new Map(current.cpus.map((cpu) => {
    const old = previousCpus.get(cpu.name);
    if (!old || old.total >= cpu.total || old.idle > cpu.idle) return [cpu.name, undefined] as const;
    const idle = (cpu.idle - old.idle) / (cpu.total - old.total);
    return [cpu.name, Math.max(0, Math.min(100, (1 - idle) * 100))] as const;
  }));
}

export function networkRates(current: Sample, previous: Sample | undefined) {
  const seconds = current.uptime - (previous?.uptime ?? current.uptime);
  if (seconds <= 0 || !previous) return {};
  const oldInterfaces = new Map(previous.network.map((network) => [network.name, network]));
  let sent = 0;
  let received = 0;
  let matched = false;
  for (const network of current.network) {
    const old = oldInterfaces.get(network.name);
    if (!old || network.sent < old.sent || network.received < old.received) continue;
    matched = true;
    sent += network.sent - old.sent;
    received += network.received - old.received;
  }
  return matched ? { sent: sent / seconds, received: received / seconds } : {};
}

function Trend({ history, primary, secondary, max }: {
  history: Point[];
  primary: keyof Point;
  secondary?: keyof Point;
  max: number;
}) {
  return (
    <div className="monitor-trend" aria-hidden="true">
      {history.map((point, index) => (
        <div className="monitor-trend-slot" key={index}>
          <i style={{ height: (point[primary] ?? 0) / max * 100 + '%' }} />
          {secondary && <i style={{ height: (point[secondary] ?? 0) / max * 100 + '%' }} />}
        </div>
      ))}
    </div>
  );
}

interface Props {
  workspaceId: string;
  host: string;
  active: boolean;
  hidden: boolean;
  diagnosticRequest?: Extract<DiagnosticAction, { kind: 'monitor' }>;
}

export default function WorkspaceMonitor({ workspaceId, host, active, hidden, diagnosticRequest }: Props) {
  const [data, setData] = useState<{ sample: Sample; cpus: ReturnType<typeof cpuUsage>; history: Point[] }>();
  const [error, setError] = useState('');
  const [dismissed, setDismissed] = useState<DiagnosticAction>();
  const replay = diagnosticRequest !== dismissed ? diagnosticRequest?.section : undefined;

  useEffect(() => {
    if (!active || replay) return;
    let disposed = false;
    let pending: number | undefined;
    let previous: Sample | undefined;

    const poll = async () => {
      try {
        const sample = await Workspace.Monitor(workspaceId);
        if (disposed) return;
        const cpus = cpuUsage(sample, previous);
        const point = { cpu: cpus.get('cpu'), ...networkRates(sample, previous) };
        previous = sample;
        setData((old) => ({ sample, cpus, history: [...(old?.history ?? []).slice(-23), point] }));
        setError('');
      } catch (err) {
        if (!disposed) setError(diagnostic(err));
        previous = undefined;
      } finally {
        if (!disposed) pending = window.setTimeout(poll, interval);
      }
    };

    void poll();
    return () => {
      disposed = true;
      window.clearTimeout(pending);
    };
  }, [workspaceId, active, replay]);

  const sample = data?.sample;
  const history = data?.history ?? [];
  const current = history[history.length - 1];
  const networkMax = Math.max(1, ...history.map((point) => Math.max(point.sent ?? 0, point.received ?? 0)));
  const sent = sample?.network.reduce((total, item) => total + item.sent, 0) ?? 0;
  const received = sample?.network.reduce((total, item) => total + item.received, 0) ?? 0;
  const memoryUsage = sample && sample.memoryTotal > 0 ? sample.memoryUsed / sample.memoryTotal * 100 : undefined;

  useAIReferences(sample && !hidden ? [{
    id: JSON.stringify([workspaceId, 'monitor']), kind: 'metric', name: t("服务器监控"), source: host, workspaceId,
    text: JSON.stringify({ cpuPercent: current?.cpu, memoryTotal: sample.memoryTotal, memoryUsed: sample.memoryUsed,
      networkSentBytesPerSecond: current?.sent, networkReceivedBytesPerSecond: current?.received }),
  }] : []);

  return (
    <section className="workspace-monitor" aria-label={t("服务器监控")} hidden={hidden}>
      {replay ? <div className="monitor-scroll diagnostic-replay">
        <h3>{t('原始指标回放')}</h3>
        <p>{replay.source} · {replay.time} · {replay.zone}</p>
        <button type="button" className="btn btn-sm" onClick={() => setDismissed(diagnosticRequest)}>{t('返回实时监控')}</button>
        <SectionCoverage section={replay} />
        <pre>{JSON.stringify(replay.data, null, 2)}</pre>
      </div> :
      <div className="monitor-scroll">
        {error && <div className="monitor-message" role="status">{sample ? t("刷新失败，显示上次采集的数据。") : error}</div>}
        {!sample && !error && <div className="monitor-message" role="status">{t("正在读取服务器指标…")}</div>}
        {sample && (
          <>
            <section className="monitor-card">
              <div className="monitor-card-title"><h3>{t("系统")}</h3><CopyButton text={host} hint={t("复制服务器地址")} /></div>
              <div className="monitor-host" title={host}>{host}</div>
              <div className="monitor-system">{sample.system}</div>
              <dl className="monitor-system-details">
                <div><dt>{t("时区")}</dt><dd>{sample.zone || '—'}</dd></div>
                <div><dt>{t("运行时间")}</dt><dd>{uptime(sample.uptime)}</dd></div>
              </dl>
            </section>

            <section className="monitor-card">
              <div className="monitor-card-title"><h3>CPU</h3>
                <span className={warningClass(current?.cpu)}>{current?.cpu?.toFixed(1) ?? '—'}{current?.cpu != null && '%'}</span>
              </div>
              <Trend history={history} primary="cpu" max={100} />
              <div className="monitor-cores">
                {sample.cpus.filter((cpu) => cpu.name !== 'cpu').map((cpu) => {
                  const value = data.cpus.get(cpu.name);
                  return (
                    <div className="monitor-core" key={cpu.name}>
                      <span>{cpu.name.slice(3)}</span>
                      <div className="monitor-meter" aria-hidden="true"><i style={{ width: (value ?? 0) + '%' }} /></div>
                      <span className={warningClass(value)} aria-label={cpu.name + t(" 使用率")}>{value == null ? '—' : value.toFixed(1) + '%'}</span>
                    </div>
                  );
                })}
              </div>
            </section>

            <section className="monitor-card">
              <div className="monitor-card-title"><h3>{t("内存")}</h3><span>{bytes(sample.memoryTotal)}</span></div>
              <div className="monitor-memory-bar" aria-hidden="true">
                {[sample.memoryUsed, sample.memoryCache, sample.memoryFree].map((value, index) => (
                  <i key={index} style={{ width: value / sample.memoryTotal * 100 + '%' }} />
                ))}
              </div>
              <dl className="monitor-memory-details">
                {([[t("已用"), sample.memoryUsed, memoryUsage], [t("缓存"), sample.memoryCache], [t("空闲"), sample.memoryFree]] as const).map(([label, value, percent]) => (
                  <div key={label}><dt>{label}</dt><dd className={warningClass(percent)}>{bytes(value)}</dd></div>
                ))}
              </dl>
            </section>

            <section className="monitor-card">
              <div className="monitor-card-title"><h3>{t("网络")}</h3></div>
              {sample.network.length > 0 ? (
                <>
                  <Trend history={history} primary="sent" secondary="received" max={networkMax} />
                  <table className="monitor-table">
                    <thead><tr><th aria-label={t("方向")} /><th>{t("速度")}</th><th>{t("累计流量")}</th></tr></thead>
                    <tbody>
                      <tr><th scope="row">{t("上传")}</th><td>{current?.sent == null ? '—' : bytes(current.sent) + '/s'}</td><td>{bytes(sent)}</td></tr>
                      <tr><th scope="row">{t("下载")}</th><td>{current?.received == null ? '—' : bytes(current.received) + '/s'}</td><td>{bytes(received)}</td></tr>
                    </tbody>
                  </table>
                </>
              ) : <p className="monitor-message">{t("暂无网卡数据")}</p>}
            </section>

            <section className="monitor-card">
              <div className="monitor-card-title"><h3>{t("磁盘")}</h3></div>
              {sample.disks.length ? (
                <table className="monitor-table monitor-disks">
                  <thead><tr><th>{t("挂载")}</th><th>{t("大小")}</th><th>{t("可用")}</th><th>{t("已用")}</th></tr></thead>
                  <tbody>
                    {sample.disks.map((disk) => (
                      <tr key={disk.mount}>
                        <th scope="row" title={disk.mount}>{disk.mount}</th><td>{bytes(disk.total)}</td>
                        <td>{bytes(disk.available)}</td><td className={warningClass(disk.usedPercent)}
                          title={warningClass(disk.usedPercent) ? t("{0}%，高占用", disk.usedPercent) : undefined}>{disk.usedPercent}%</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              ) : <p className="monitor-message">{t("暂无本地挂载数据")}</p>}
            </section>
          </>
        )}
      </div>}
    </section>
  );
}
