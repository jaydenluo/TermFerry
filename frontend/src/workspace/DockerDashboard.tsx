import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import { GetContainerHost, GetContainerHistory, SetContainerMonitoring, GetDockerContainerLogs, ListDockerContainers } from '../../wailsjs/go/main/App';
import type { ServerWithKeys } from '../types';
import { bytes } from './WorkspaceMonitor';
import { ResourceTrend } from './ResourceTrend';
import type { ResourcePoint } from './ResourceTrend';
import CopyButton from '../components/CopyButton';
import { diagnostic, t } from '../i18n';
import './DockerDashboard.css';

type Container = Awaited<ReturnType<typeof ListDockerContainers>>[number];

const stateLabels: Record<string, string> = {
  created: '已创建', running: '运行中', paused: '已暂停', restarting: '正在重启',
  removing: '正在移除', exited: '已退出', dead: '已失效',
};

const healthLabels: Record<string, string> = {
  healthy: '健康', unhealthy: '不健康', starting: '健康检查中',
};

function useDockerPoll<T>(load: () => Promise<T>, active: boolean, interval: number) {
  const [data, setData] = useState<T>();
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [request, setRequest] = useState(0);

  useEffect(() => {
    if (!active) return;
    let disposed = false;
    let timer: number | undefined;

    async function poll() {
      setBusy(true);
      try {
        const result = await load();
        if (disposed) return;
        setData(result);
        setError('');
      } catch (failure) {
        if (!disposed) setError(diagnostic(failure));
      } finally {
        if (!disposed) {
          setBusy(false);
          if (interval > 0) timer = window.setTimeout(poll, interval);
        }
      }
    }

    void poll();
    return () => {
      disposed = true;
      window.clearTimeout(timer);
    };
  }, [load, active, interval, request]);

  return { data, error, busy, refresh: () => setRequest((value) => value + 1) };
}

function DockerLogs({ workspaceId, container, active, goBack }: {
  workspaceId: string;
  container: Container;
  active: boolean;
  goBack(): void;
}) {
  const [live, setLive] = useState(true);
  const log = useRef<HTMLPreElement>(null);
  const stickToTail = useRef(true);
  const load = useCallback(() => GetDockerContainerLogs(workspaceId, container.id), [workspaceId, container.id]);
  const { data, error, busy, refresh } = useDockerPoll(load, active, live ? 2000 : 0);

  useLayoutEffect(() => {
    const node = log.current;
    if (node && stickToTail.current) node.scrollTop = node.scrollHeight;
  }, [data?.text]);

  return (
    <>
      <div className="docker-dashboard-toolbar">
        <button type="button" className="btn btn-ghost btn-sm" onClick={goBack}>‹ {t("返回容器")}</button>
        <button type="button" className="btn btn-ghost btn-sm" onClick={refresh} disabled={busy}>{t("刷新")}</button>
      </div>
      <div className="docker-log-heading">
        <strong title={container.name}>{container.name}</strong>
        {data?.text && <CopyButton text={data.text} hint={t("复制容器日志")} />}
      </div>
      <label className="docker-log-live">
        <input type="checkbox" checked={live} onChange={(event) => setLive(event.target.checked)} />
        {t("自动刷新日志")}
      </label>
      {error && <p className="docker-dashboard-message" role="alert">{error}</p>}
      {data?.truncated && <p className="docker-dashboard-message">{t("输出过长，显示日志末尾。")}</p>}
      {data?.text ? (
        <pre className="docker-log-output" ref={log} aria-label={t("容器日志")} tabIndex={0} onScroll={(event) => {
          const node = event.currentTarget;
          stickToTail.current = node.scrollHeight - node.scrollTop - node.clientHeight < 28;
        }}>{data.text}</pre>
      ) : !error && <p className="docker-dashboard-message" role="status">{data ? t("暂无容器日志") : t("正在读取容器日志…")}</p>}
    </>
  );
}

type Sample = Awaited<ReturnType<typeof GetContainerHistory>>[number];
const periods = [
  [15, '15 分钟'], [60, '1 小时'], [360, '6 小时'], [1440, '24 小时'], [10080, '7 天'],
] as const;

const formatCPU = (value: number) => value.toFixed(1) + '%';
const formatRate = (value: number) => bytes(value) + '/s';
const gap = 48_000;

function showSample(value: number | undefined, format: (value: number) => string) {
  return value === undefined || value < 0 ? '—' : format(value);
}

function rate(current: number, previous: number | undefined, seconds: number) {
  return previous === undefined || previous < 0 || current < previous ? undefined : (current - previous) / seconds;
}

function ContainerTrends({ serverId, containerId, minutes, latest }: {
  serverId: string;
  containerId: string;
  minutes: number;
  latest?: Sample;
}) {
  const load = useCallback(() => GetContainerHistory(serverId, containerId, minutes), [serverId, containerId, minutes]);
  const { data, error, busy } = useDockerPoll(load, true, 10_000);
  const samples = data ?? [];
  const end = Date.now();
  const start = end - minutes * 60_000;
  const points = (fields: (keyof Pick<Sample, 'cpu' | 'memory' | 'netRx' | 'netTx' | 'diskRead' | 'diskWrite'>)[], counters = false): ResourcePoint[] =>
    samples.flatMap((sample, index) => {
      if (sample.time < start) return [];
      const previous = samples[index - 1];
      const elapsed = previous ? sample.time - previous.time : 0;
      const breakBefore = !previous || elapsed > gap || elapsed <= 0 || previous.started !== sample.started;
      return [{
        time: sample.time, breakBefore,
        values: fields.map((field) => counters
          ? breakBefore ? undefined : rate(sample[field], previous?.[field], elapsed / 1000)
          : sample[field] >= 0 ? sample[field] : undefined),
      }];
    });
  const summary = (field: 'cpu' | 'memory', format: (value: number) => string) => {
    const values = samples.filter((sample) => sample.time >= start && sample[field] >= 0).map((sample) => sample[field]);
    return [
      [t("当前值"), showSample(latest?.[field], format)],
      [t("平均值"), values.length ? format(values.reduce((sum, value) => sum + value, 0) / values.length) : '—'],
      [t("峰值"), values.length ? format(Math.max(...values)) : '—'],
    ];
  };

  return <div className="container-trends">
    {error && <p className="docker-dashboard-message" role="alert">{error}</p>}
    {!data && busy && <p className="docker-dashboard-message" role="status">{t("加载中…")}</p>}
    <div className="container-summaries">
      {(['cpu', 'memory'] as const).map((field) => <section key={field}>
        <h3>{field === 'cpu' ? 'CPU' : t("内存")}</h3>
        <dl>{summary(field, field === 'cpu' ? formatCPU : bytes).map(([label, value]) =>
          <div key={label}><dt>{label}</dt><dd>{value}</dd></div>)}</dl>
      </section>)}
    </div>
    <div className="container-trend-grid">
      <ResourceTrend title={t("CPU 使用率")} points={points(['cpu'])} labels={['CPU']} format={formatCPU} start={start} end={end} />
      <ResourceTrend title={t("内存占用")} points={points(['memory'])} labels={[t("内存")]} format={bytes} start={start} end={end} />
      <ResourceTrend title={t("网络速率")} points={points(['netRx', 'netTx'], true)} labels={[t("接收"), t("发送")]} format={formatRate} start={start} end={end} />
      <ResourceTrend title={t("磁盘 I/O 速率")} points={points(['diskRead', 'diskWrite'], true)} labels={[t("读取"), t("写入")]} format={formatRate} start={start} end={end} />
    </div>
  </div>;
}

function DockerHost({ serverId, onConnect, minutes }: {
  serverId: string;
  onConnect(): void;
  minutes: number;
}) {
  const loadHost = useCallback(() => GetContainerHost(serverId), [serverId]);
  const host = useDockerPoll(loadHost, true, 5000);
  const workspaceId = host.data?.workspaceId ?? '';
  const loadContainers = useCallback(() => ListDockerContainers(workspaceId), [workspaceId]);
  const containers = useDockerPoll(loadContainers, !!workspaceId, 5000);
  const latest = host.data?.latest ?? [];
  const lastTime = latest[0]?.time;
  const stats = new Map(latest.map((sample) => [sample.id, sample]));
  const live = (id: string) => {
    const sample = stats.get(id);
    return sample && workspaceId && host.data?.monitoring && Date.now() - sample.time < gap ? sample : undefined;
  };
  const [sort, setSort] = useState<'name' | 'cpu' | 'memory'>('name');
  const [selected, setSelected] = useState<{ id: string; name: string }>();
  const [tab, setTab] = useState<'trends' | 'logs'>('trends');
  const [changeError, setChangeError] = useState('');
  const [changing, setChanging] = useState(false);

  async function toggleMonitoring() {
    setChanging(true);
    setChangeError('');
    try {
      await SetContainerMonitoring(serverId, !host.data?.monitoring);
      host.refresh();
    } catch (err) {
      setChangeError(diagnostic(err));
    } finally {
      setChanging(false);
    }
  }

  const groups = new Map<string, Container[]>();
  const currentContainers = workspaceId ? containers.data ?? [] : [];
  const listed = new Set(currentContainers.map(({ id }) => id));
  for (const container of currentContainers) {
    const items = groups.get(container.project) ?? [];
    items.push(container);
    groups.set(container.project, items);
  }
  const historical = latest.filter(({ id }) => !listed.has(id));
  const compare = (a: Container, b: Container) => {
    if (sort !== 'name') {
      const aValue = a.state === 'running' ? live(a.id)?.[sort] : undefined;
      const bValue = b.state === 'running' ? live(b.id)?.[sort] : undefined;
      const difference = (bValue ?? -1) - (aValue ?? -1);
      if (difference) return difference;
    }
    return a.name.localeCompare(b.name);
  };

  function select(item: { id: string; name: string }) {
    setSelected(item);
    setTab('trends');
  }

  return <>
    <div className="container-host-status">
      <span className="container-connection" data-connected={!!workspaceId}>
        {host.data ? workspaceId ? t("已连接") : t("未连接") : t("加载中…")}
      </span>
      {!workspaceId && <button type="button" className="btn btn-ghost" onClick={onConnect}>{t("连接服务器")}</button>}
      <span>{t("最后采样 {0}", lastTime ? new Date(lastTime).toLocaleString() : '—')}</span>
      <label className="container-monitor-toggle">
        <input type="checkbox" checked={host.data?.monitoring ?? false} disabled={changing || !host.data}
          onChange={() => void toggleMonitoring()} />
        {t("采集容器指标")}
      </label>
    </div>
    <p className="docker-dashboard-message">{t("启用后，应用在 SSH 连接期间每 30 秒采样一次，历史保留 7 天。")}</p>
    {[host.error, host.data?.error && diagnostic(host.data.error), changeError, workspaceId && containers.error].filter(Boolean).map((message, index) =>
      <p key={index} className="docker-dashboard-message" role="alert">{message}</p>)}
    {selected ? <>
      <div className="docker-dashboard-toolbar">
        <button type="button" className="btn btn-ghost" onClick={() => setSelected(undefined)}>‹ {t("返回容器")}</button>
        <strong className="mono">{selected.name}</strong>
        <div className="container-detail-tabs" role="group" aria-label={selected.name}>
          <button type="button" className="btn btn-ghost" aria-pressed={tab === 'trends'} onClick={() => setTab('trends')}>{t("资源趋势")}</button>
          <button type="button" className="btn btn-ghost" aria-pressed={tab === 'logs'} disabled={!listed.has(selected.id)}
            onClick={() => setTab('logs')}>{t("日志")}</button>
        </div>
      </div>
      {tab === 'logs' && workspaceId && listed.has(selected.id)
        ? <DockerLogs workspaceId={workspaceId} container={currentContainers.find(({ id }) => id === selected.id)!} active goBack={() => setTab('trends')} />
        : <ContainerTrends key={selected.id + ':' + minutes} serverId={serverId} containerId={selected.id} minutes={minutes}
        latest={currentContainers.some(({ id, state }) => id === selected.id && state === 'running') ? live(selected.id) : undefined} />}
    </> : <>
      <div className="docker-dashboard-toolbar">
        <strong>{t("{0} 个容器", currentContainers.length)}</strong>
        <label className="container-control">{t("排序")}
          <select className="input" value={sort} onChange={(event) => setSort(event.target.value as typeof sort)}>
            <option value="name">{t("名称")}</option><option value="cpu">CPU</option><option value="memory">{t("内存")}</option>
          </select>
        </label>
      </div>
      {workspaceId && !containers.error && !currentContainers.length &&
        <p className="docker-dashboard-message">{containers.data ? t("这台服务器暂无容器") : t("正在读取 Docker 容器…")}</p>}
      {!workspaceId && !historical.length && <p className="docker-dashboard-message">{t("连接服务器后可查看 Docker 容器。")}</p>}
      <div className="docker-dashboard-list">
        {(sort === 'name' ? [...groups.entries()].sort(([a], [b]) => a ? b ? a.localeCompare(b) : -1 : 1)
          : currentContainers.length ? [['', currentContainers] as const] : []).map(([project, items]) =>
          <section key={project} className="docker-project">
            {sort === 'name' && <h3>{project || t("独立容器")}</h3>}
            <table className="container-table">
              <thead><tr><th>{t("容器")}</th>{sort !== 'name' && <th>{t("项目")}</th>}<th>{t("状态")}</th><th>CPU</th><th>{t("内存")}</th><th>{t("端口")}</th></tr></thead>
              <tbody>{[...items].sort(compare).map((container) => {
                const sample = container.state === 'running' ? live(container.id) : undefined;
                return <tr key={container.id}>
                  <td><button type="button" className="container-name" onClick={() => select(container)}>{container.name}</button>
                    <div className="docker-container-image" title={container.image}>{container.image}</div></td>
                  {sort !== 'name' && <td>{container.project || '—'}</td>}
                  <td><div className="docker-container-state" data-state={container.state}>
                    <span>{t(stateLabels[container.state] ?? "未知状态")}</span>
                    {container.health && <span data-health={container.health}>{t(healthLabels[container.health] ?? container.health)}</span>}
                  </div></td>
                  <td className="mono">{showSample(sample?.cpu, formatCPU)}</td>
                  <td className="mono">{showSample(sample?.memory, bytes)}</td>
                  <td className="docker-container-ports">{container.ports || '—'}</td>
                </tr>;
              })}</tbody>
            </table>
          </section>)}
        {historical.length > 0 && <section className="docker-project">
          <h3>{t("历史容器")}</h3>
          <ul>{historical.map((item) => <li key={item.id}>
            <button type="button" className="container-name" onClick={() => select(item)}>{item.name} · {item.id.slice(0, 12)}</button>
            <time>{new Date(item.time).toLocaleString()}</time>
          </li>)}</ul>
        </section>}
      </div>
    </>}
  </>;
}

export default function DockerDashboard({ servers, serverId, onServerChange, onConnect }: {
  servers: ServerWithKeys[];
  serverId: string;
  onServerChange(id: string): void;
  onConnect(id: string): void;
}) {
  const selected = servers.find((server) => server.id === serverId) ?? servers[0];
  const [minutes, setMinutes] = useState(15);
  return <section className="docker-dashboard" aria-label={t("容器")}>
    <header className="container-page-header">
      <h1>{t("容器")} <span>Docker</span></h1>
      <div className="container-page-controls">
        <label className="container-control">{t("服务器")}
          <select className="input" value={selected?.id ?? ''} onChange={(event) => onServerChange(event.target.value)}>
            {!selected && <option value="">{t("暂无服务器")}</option>}
            {servers.map(({ id, alias, host }) => <option key={id} value={id}>{alias} · {host}</option>)}
          </select>
        </label>
        <label className="container-control">{t("历史周期")}
          <select className="input" value={minutes} onChange={(event) => setMinutes(Number(event.target.value))}>
            {periods.map(([value, label]) => <option key={value} value={value}>{t(label)}</option>)}
          </select>
        </label>
      </div>
    </header>
    {selected && <DockerHost key={selected.id} serverId={selected.id} minutes={minutes} onConnect={() => onConnect(selected.id)} />}
  </section>;
}
