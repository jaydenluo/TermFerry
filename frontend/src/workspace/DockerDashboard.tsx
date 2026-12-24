import { useAnchoredPopup } from '../components/useAnchoredPopup';
import { referenceText, useAIReferences, useAIWorkspace } from './AIWorkspace';
import type { AIReference } from './AIWorkspace';
import { copyMenuText, useContextMenu } from '../components/ContextMenu';
import { createContext, useContext, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { EventsOn } from '../../wailsjs/runtime/runtime';
import { GetContainerWorkspaceID, GetLiveContainerSamples, GetDockerContainerLogs, ListDockerContainers, ConfigureRemoteCollector, QueryRemoteCollectorRequest, CancelContainerQuery } from '../../wailsjs/go/main/App';
import { bytes } from './WorkspaceMonitor';
import { ResourceTrend, ResourceTrendGroup } from './ResourceTrend';
import type { ResourcePoint, ResourceSeries } from './ResourceTrend';
import CopyButton from '../components/CopyButton';
import Dropdown from '../components/Dropdown';
import { diagnostic, t } from '../i18n';
import './DockerDashboard.css';
import { DiagnosticTrend, SectionCoverage } from './DiagnosticCards';
import type { DiagnosticAction } from './diagnosticEvidence';

type Container = Awaited<ReturnType<typeof ListDockerContainers>>[number];

const stateLabels: Record<string, string> = {
  created: '已创建', running: '运行中', paused: '已暂停', restarting: '正在重启',
  removing: '正在移除', exited: '已退出', dead: '已失效',
};

const healthLabels: Record<string, string> = {
  healthy: '健康', unhealthy: '不健康', starting: '健康检查中',
};

async function queryCollector(signal: AbortSignal, workspaceId: string, containerId: string, minutes: number) {
  if (signal.aborted) throw new DOMException('Cancelled', 'AbortError');
  const requestId = crypto.randomUUID();
  const cancel = () => { void CancelContainerQuery(requestId).catch(() => {}); };
  signal.addEventListener('abort', cancel, { once: true });
  try {
    return await QueryRemoteCollectorRequest(workspaceId, containerId, minutes, requestId);
  } finally {
    signal.removeEventListener('abort', cancel);
  }
}

const DockerPageVisible = createContext(true);

function useDockerPoll<T>(load: (signal: AbortSignal) => Promise<T>, active: boolean, interval: number) {
  const pageVisible = useContext(DockerPageVisible);
  const [data, setData] = useState<T>();
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [request, setRequest] = useState(0);
  const [visible, setVisible] = useState(() => document.visibilityState !== 'hidden');
  useEffect(() => {
    const update = () => setVisible(document.visibilityState !== 'hidden');
    document.addEventListener('visibilitychange', update);
    return () => document.removeEventListener('visibilitychange', update);
  }, []);

  useEffect(() => {
    if (!active || !visible || !pageVisible) return;
    const controller = new AbortController();
    let timer: number | undefined;

    async function poll() {
      setBusy(true);
      try {
        const result = await load(controller.signal);
        if (controller.signal.aborted) return;
        setData(result);
        setError('');
      } catch (failure) {
        if (!controller.signal.aborted) setError(diagnostic(failure));
      } finally {
        if (!controller.signal.aborted) {
          setBusy(false);
          if (interval > 0) timer = window.setTimeout(poll, interval);
        }
      }
    }

    void poll();
    return () => {
      controller.abort();
      window.clearTimeout(timer);
    };
  }, [load, active, visible, pageVisible, interval, request]);

  return { data, error, busy, refresh: () => setRequest((value) => value + 1) };
}

function containerReference(workspaceId: string, source: string, container: Container, serverId?: string, account?: string): AIReference {
  return { id: JSON.stringify([workspaceId, 'container', container.id]), kind: 'container', name: container.name,
    source, workspaceId, containerId: container.id, detail: container.id, text: referenceText(JSON.stringify({ state: container.state, image: container.image, status: container.status })),
    grant: serverId && account ? { kind: 'workspace', workspaceId, serverId, account, resourceId: workspaceId,
      connectionId: '', database: '', schema: '' } : undefined };
}

function DockerLogs({ workspaceId, serverId, account, source, container, active, goBack }: {
  workspaceId: string;
  serverId: string;
  account: string;
  container: Container;
  source: string;
  active: boolean;
  goBack(): void;
}) {
  const ai = useAIWorkspace();
  const contextMenu = useContextMenu();
  const [selectedLog, setSelectedLog] = useState<AIReference>();
  useAIReferences([containerReference(workspaceId, source, container, serverId, account), ...(selectedLog ? [selectedLog] : [])]);
  const [live, setLive] = useState(true);
  const log = useRef<HTMLPreElement>(null);
  const stickToTail = useRef(true);
  const load = useCallback(() => GetDockerContainerLogs(workspaceId, container.id), [workspaceId, container.id]);
  const { data, error, busy, refresh } = useDockerPoll(load, active, live ? 2000 : 0);

  const capture = useCallback((): AIReference | undefined => {
    const node = log.current;
    const selection = window.getSelection();
    if (!node || !selection?.rangeCount || selection.isCollapsed) return;
    const range = selection.getRangeAt(0);
    if (!node.contains(range.startContainer) || !node.contains(range.endContainer)) return;
    const text = referenceText(range.toString());
    if (!text) return;
    const prefix = range.cloneRange();
    prefix.selectNodeContents(node);
    prefix.setEnd(range.startContainer, range.startOffset);
    const start = prefix.toString().length;
    const full = node.textContent ?? '';
    const lineStart = full.lastIndexOf('\n', start - 1) + 1;
    const end = start + range.toString().trimEnd().length;
    const nextLine = full.indexOf('\n', end);
    const lines = full.slice(lineStart, nextLine === -1 ? undefined : nextLine);
    const timestamps = [...lines.matchAll(/^(\d{4}-\d{2}-\d{2}T[\d:.]+(?:Z|[+-]\d{2}:\d{2}))(?=\s)/gm)]
      .map(match => match[1]);
    const from = timestamps[0], until = timestamps[timestamps.length - 1];
    return { ...containerReference(workspaceId, source, container, serverId, account), id: JSON.stringify([workspaceId, 'log', container.id]),
      kind: 'log', text, window: from ? { from, until } : undefined };
  }, [workspaceId, source, container, serverId, account]);
  useEffect(() => {
    if (!ai) return;
    const onSelection = () => {
      const entry = capture();
      if (entry) setSelectedLog(entry);
    };
    document.addEventListener('selectionchange', onSelection);
    return () => document.removeEventListener('selectionchange', onSelection);
  }, [ai, capture]);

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
        <pre className="docker-log-output" ref={log} aria-label={t("容器日志")} tabIndex={0}
          onContextMenu={event => {
            const entry = capture();
            if (!ai || !entry) return;
            setSelectedLog(entry);
            contextMenu(event, t('容器日志'), [[
              { label: t('复制'), run: () => copyMenuText(entry.text ?? '') },
              { label: t('用 AI 解释选区'), run: () => ai.attach(entry, true) },
              { label: t('添加到 AI 引用'), run: () => ai.attach(entry) },
            ]]);
          }} onScroll={(event) => {
          const node = event.currentTarget;
          stickToTail.current = node.scrollHeight - node.scrollTop - node.clientHeight < 28;
        }}>{data.text}</pre>
      ) : !error && <p className="docker-dashboard-message" role="status">{data ? t("暂无容器日志") : t("正在读取容器日志…")}</p>}
    </>
  );
}

type Sample = Awaited<ReturnType<typeof GetLiveContainerSamples>>[number];
const periods = [
  [15, '15 分钟'], [60, '1 小时'], [360, '6 小时'], [1440, '24 小时'], [10080, '7 天'],
  [43200, '30 天'], [86400, '60 天'],
] as const;

const formatCPU = (value: number) => value.toFixed(1) + '%';
const formatRate = (value: number) => bytes(value) + '/s';


function showSample(value: number | undefined, format: (value: number) => string) {
  return value === undefined || value < 0 ? '—' : format(value);
}

function rate(current: number, previous: number | undefined, seconds: number) {
  return previous === undefined || previous < 0 || current < previous ? undefined : (current - previous) / seconds;
}

type ChartContainer = { id: string; label: string; color: string };
type ChartField = keyof Pick<Sample, 'cpu' | 'memory' | 'diskRead' | 'diskWrite' | 'throttled' | 'oomKills'>;

function ContainerTrends({ containers, minutes, latest, workspaceId, interval, diskIO, memoryTotal, messageTarget }: {
  containers: ChartContainer[];
  minutes: number;
  latest: Sample[];
  workspaceId: string;
  interval: number;
  diskIO: boolean;
  memoryTotal: number;
  messageTarget: HTMLDivElement | null;
}) {
  const trends = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const root = trends.current;
    const area = root?.closest('.container-chart-content');
    const grid = root?.querySelector<HTMLElement>('.container-trend-grid');
    if (!root || !area || !grid) return;
    let frame: number | undefined;
    const fit = () => {
      frame = undefined;
      const cards = [...grid.querySelectorAll<HTMLElement>('.resource-trend')];
      const columns = getComputedStyle(grid).gridTemplateColumns.split(' ').length;
      const gap = parseFloat(getComputedStyle(grid).rowGap) || 0;
      let overhead = 0;
      for (let index = 0; index < cards.length; index += columns) {
        overhead += Math.max(...cards.slice(index, index + columns).map((card) =>
          card.getBoundingClientRect().height - (card.querySelector('canvas')?.getBoundingClientRect().height ?? 0)));
      }
      const rows = Math.ceil(cards.length / columns);
      const summary = root.querySelector<HTMLElement>('.container-summaries');
      const summaryHeight = summary ? summary.getBoundingClientRect().height + 12 : 0;
      const height = Math.max(60, Math.min(300, Math.floor((area.clientHeight - summaryHeight - overhead - gap * (rows - 1) - 4) / Math.max(1, rows))));
      root.style.setProperty('--plot-height', height + 'px');
    };
    const schedule = () => { if (frame === undefined) frame = requestAnimationFrame(fit); };
    const observer = new ResizeObserver(schedule);
    observer.observe(area);
    root.querySelectorAll('.resource-trend-legend, .resource-trend-times, .container-summaries').forEach((node) => observer.observe(node));
    schedule();
    return () => { observer.disconnect(); if (frame !== undefined) cancelAnimationFrame(frame); };
  }, [containers.length, diskIO]);
  const containerIds = containers.map(({ id }) => id).join(',');
  const historyKey = JSON.stringify([workspaceId, minutes, containerIds]);
  const [partialHistory, setPartialHistory] = useState<{
    key: string; histories: Map<string, Sample[]>; failures: number; failedIds: Set<string>; completed: number;
  }>();
  const load = useCallback(async (signal: AbortSignal) => {
    const ids = containerIds.split(',');
    const histories = new Map<string, Sample[]>();
    let failures = 0;
    const failedIds = new Set<string>();
    let next = 0;
    let completed = 0;
    let publishTimer: number | undefined;
    const publish = () => {
      publishTimer = undefined;
      if (signal.aborted) return;
      const updates = new Map(histories);
      const failed = failures;
      const count = completed;
      setPartialHistory((current) => ({ key: historyKey,
        histories: new Map([...(current?.key === historyKey ? current.histories : []), ...updates]),
        failures: failed, failedIds: new Set(failedIds), completed: count }));
    };
    const cancelPublish = () => window.clearTimeout(publishTimer);
    signal.addEventListener('abort', cancelPublish, { once: true });
    async function fetchHistory() {
      while (!signal.aborted && next < ids.length) {
        const id = ids[next++];
        try {
          histories.set(id, (await queryCollector(signal, workspaceId, id, minutes)).latest ?? []);
        } catch {
          failures++;
          failedIds.add(id);
          histories.set(id, []);
        }
        if (signal.aborted) return;
        completed++;
        // Batch fast responses without holding up slower containers.
        if (publishTimer === undefined) publishTimer = window.setTimeout(publish, 100);
      }
    }
    try {
      await Promise.all(Array.from({ length: Math.min(2, ids.length) }, fetchHistory));
      window.clearTimeout(publishTimer);
      publish();
    } finally {
      cancelPublish();
      signal.removeEventListener('abort', cancelPublish);
    }
    return { histories, failures, failedIds };
  }, [containerIds, minutes, workspaceId, historyKey]);
  const { data: completeHistory, error, busy } = useDockerPoll(load, true, Math.max(interval * 1000, 30_000));
  const data = partialHistory?.key === historyKey ? partialHistory : completeHistory;
  const end = useMemo(() => Date.now(), [data?.histories, minutes]);
  const start = end - minutes * 60_000;
  const sampleGap = Math.max(interval * 1600, minutes * 60_000 / 400);
  const charts = useMemo(() => {
    const seriesFor = (field: ChartField | ((sample: Sample) => number), counter = false): ResourceSeries[] =>
      containers.map((container) => {
        const read = typeof field === 'function' ? field : (sample: Sample) => sample[field] ?? -1;
        const samples = data?.histories.get(container.id) ?? [];
        const points: ResourcePoint[] = [];
        let previousValue: number | undefined;
        samples.forEach((sample, index) => {
          const previous = samples[index - 1];
          const elapsed = previous ? sample.time - previous.time : 0;
          const breakBefore = !previous || elapsed > sampleGap || elapsed <= 0 || previous.started !== sample.started;
          const current = read(sample);
          const value = counter
            ? breakBefore ? undefined : rate(current, read(previous), elapsed / 1000)
            : current >= 0 ? current : undefined;
          if (sample.time >= start && value !== undefined) {
            points.push({ time: sample.time, value, breakBefore: breakBefore || previousValue === undefined });
          }
          previousValue = value;
        });
        const emptyMessage = data?.failedIds.has(container.id) ? t("历史指标读取失败")
          : !samples.length ? t("此周期暂无采样")
          : typeof field === 'function' && samples.every((sample) => sample.memoryLimit <= 0) ? t("容器未设置内存上限")
          : counter && samples.length < 2 ? t("此周期采样不足，无法计算速率") : t("此指标暂不可用");
        return { ...container, points, emptyMessage };
      });
    return {
      cpu: seriesFor('cpu'), memory: seriesFor('memory'),
      oom: seriesFor('oomKills'), throttled: seriesFor('throttled'),
      memoryLimit: seriesFor(({ memory, memoryLimit }) => memoryLimit > 0 && memory >= 0 ? 100 * memory / memoryLimit : -1),
      diskRead: diskIO ? seriesFor('diskRead', true) : [],
    };
  }, [containers, data?.histories, data?.failedIds, start, sampleGap, diskIO]);
  const { cpu, memory } = charts;
  const singleLatest = containers.length === 1 ? latest.find(({ id }) => id === containers[0].id) : undefined;

  return <div ref={trends} className="container-trends">
    {messageTarget && createPortal(<>
      {error && <span className="container-history-error" role="alert" title={error}>{error}</span>}
      {!!data?.failures && <span className="container-history-error" role="alert">{t("有 {0} 个容器的历史指标读取失败。", data.failures)}</span>}
      {busy && <span role="status">{t("正在读取历史指标（{0}/{1}）…", partialHistory?.key === historyKey ? partialHistory.completed : 0, containers.length)}</span>}
    </>, messageTarget)}
    {containers.length === 1 && <div className="container-summaries">
      {([
        { field: 'cpu', label: 'CPU', series: cpu, format: formatCPU },
        { field: 'memory', label: t("内存"), series: memory, format: bytes },
      ] as const).map(({ field, label, series, format }) => {
        const values = series[0].points.map(({ value }) => value);
        const summary = [
          [t("当前值"), showSample(singleLatest?.[field], format)],
          [t("平均值"), values.length ? format(values.reduce((sum, value) => sum + value, 0) / values.length) : '—'],
          [t("峰值"), values.length ? format(Math.max(...values)) : '—'],
        ];
        return <section key={field}>
          <h3>{label}</h3>
          <dl>{summary.map(([name, value]) => <div key={name}><dt>{name}</dt><dd>{value}</dd></div>)}</dl>
        </section>;
      })}
    </div>}
    <ResourceTrendGroup key={containerIds}>
      <ResourceTrend loading={busy} zoomable title={t("CPU 使用率")} series={cpu} format={formatCPU} start={start} end={end} scaleMax={100} />
      <ResourceTrend loading={busy} title={t("内存占用")} series={memory} format={bytes} start={start} end={end} scaleMax={memoryTotal} />
      <ResourceTrend loading={busy} title={t("OOM 终止次数")} series={charts.oom} format={String} start={start} end={end} />
      <ResourceTrend loading={busy} title={t("内存上限使用率")}
        series={charts.memoryLimit}
        format={formatCPU}
        start={start} end={end} scaleMax={100} />
      <ResourceTrend loading={busy} title={t("CPU 限流次数")} series={charts.throttled} format={String} start={start} end={end} />
      {diskIO && <>
        <ResourceTrend loading={busy} title={t("磁盘读取速率")} series={charts.diskRead} format={formatRate} start={start} end={end} />
      </>}
    </ResourceTrendGroup>
  </div>;
}

function ContainerHostStatus({ target, label, lastTime }: {
  target: HTMLDivElement | null;
  label: string;
  lastTime?: number;
}) {
  if (!target) return null;
  return createPortal(<>
    <span className="container-connection" data-connected="true">{label}</span>
    <span>{t("最后采样 {0}", lastTime ? new Date(lastTime).toLocaleString() : '—')}</span>
  </>, target);
}

const containerColumns = [
  { id: 'name', label: '容器', width: 28 },
  { id: 'project', label: '项目', width: 14 },
  { id: 'state', label: '状态', width: 14 },
  { id: 'cpu', label: 'CPU', width: 8 },
  { id: 'memory', label: '内存', width: 12 },
  { id: 'ports', label: '端口', width: 38 },
] as const;

function LiveContainers({ workspaceId, serverId, account, source, statusTarget }: {
  source: string;
  workspaceId: string;
  serverId: string;
  account: string;
  statusTarget: HTMLDivElement | null;
}) {
  const [sort, setSort] = useState<'name' | 'cpu' | 'memory'>('name');
  const [selected, setSelected] = useState<Container>();
  const [projectFilter, setProjectFilter] = useState<string | null>(null);
  const grouped = sort === 'name';
  const columns = containerColumns.filter(({ id }) => !grouped || id !== 'project');
  const [columnWidths, setColumnWidths] = useState<{ grouped?: number[]; sorted?: number[] }>({});
  const layout = grouped ? 'grouped' : 'sorted';
  const widths = columnWidths[layout] ?? columns.map(({ id, width }) => !grouped && id === 'name' ? width - 14 : width);
  const resizeStart = useRef<{ left: number; x: number; tableWidth: number; widths: number[] }>();

  function resizeBoundary(left: number, delta: number, original: number[]) {
    const minimum = 5;
    const change = Math.max(minimum - original[left], Math.min(original[left + 1] - minimum, delta));
    const next = [...original];
    next[left] += change;
    next[left + 1] -= change;
    setColumnWidths((current) => ({ ...current, [layout]: next }));
  }

  const loadContainers = useCallback(() => ListDockerContainers(workspaceId), [workspaceId]);
  const loadSamples = useCallback(() => GetLiveContainerSamples(workspaceId), [workspaceId]);
  const containers = useDockerPoll(loadContainers, !selected, 5000);
  const samples = useDockerPoll(loadSamples, !selected, 10_000);
  useAIReferences((containers.data ?? []).map(container => containerReference(workspaceId, source, container, serverId, account)));
  const latest = samples.data ?? [];
  const lastTime = samples.error ? undefined : latest[0]?.time;
  const stats = new Map(latest.map((sample) => [sample.id, sample]));
  const live = (id: string) => {
    const sample = stats.get(id);
    return !samples.error && sample && Date.now() - sample.time < 25_000 ? sample : undefined;
  };
  const groups = new Map<string, Container[]>();
  const currentContainers = containers.data ?? [];
  for (const container of currentContainers) {
    const items = groups.get(container.project) ?? [];
    items.push(container);
    groups.set(container.project, items);
  }
  const projects = [...groups.keys()].sort((a, b) => a && b ? a.localeCompare(b) : b ? 1 : a ? -1 : 0);
  const activeProject = projectFilter !== null && groups.has(projectFilter) ? projectFilter : null;
  const visibleContainers = activeProject === null ? currentContainers : groups.get(activeProject)!;
  const visibleProjects = activeProject === null ? projects : [activeProject];
  const tables = sort === 'name'
    ? visibleProjects.map((project) => ({ project, items: groups.get(project)! }))
    : visibleContainers.length ? [{ project: '', items: visibleContainers }] : [];
  const compare = (a: Container, b: Container) => {
    if (sort !== 'name') {
      const aValue = a.state === 'running' ? live(a.id)?.[sort] : undefined;
      const bValue = b.state === 'running' ? live(b.id)?.[sort] : undefined;
      const difference = (bValue ?? -1) - (aValue ?? -1);
      if (difference) return difference;
    }
    return a.name.localeCompare(b.name);
  };

  if (selected) {
    return <DockerLogs workspaceId={workspaceId} serverId={serverId} account={account} source={source} container={selected} active goBack={() => setSelected(undefined)} />;
  }

  return <>
    <ContainerHostStatus target={statusTarget} label={t("已连接")} lastTime={lastTime} />
    {containers.error && <p className="docker-dashboard-message" role="alert">{containers.error}</p>}
    {!containers.error && samples.error && <p className="docker-dashboard-message" role="alert">{samples.error}</p>}
    <div className="docker-dashboard-toolbar container-list-toolbar">
      <div className="container-project-filters" role="group" aria-label={t("按容器项目筛选")}>
        <button type="button" className="btn btn-ghost btn-sm" aria-pressed={activeProject === null}
          onClick={() => setProjectFilter(null)}>{t("全部")}</button>
        {projects.map((project) => {
          const label = project || t("独立容器");
          return <button key={project} type="button" className="btn btn-ghost btn-sm" title={label}
            aria-pressed={activeProject === project} onClick={() => setProjectFilter(project)}>{label}</button>;
        })}
      </div>
      <strong className="container-list-count">{t("{0} 个容器", visibleContainers.length)}</strong>
      <label className="container-control">{t("排序")}
        <Dropdown aria-label={t("排序")} className="input input-sm" value={sort} onValueChange={(value) => setSort(value as typeof sort)}>
          <option value="name">{t("名称")}</option><option value="cpu">CPU</option><option value="memory">{t("内存")}</option>
        </Dropdown>
      </label>
    </div>
    {!containers.error && !currentContainers.length &&
      <p className="docker-dashboard-message">{containers.data ? t("这台服务器暂无容器") : t("正在读取 Docker 容器…")}</p>}
    <div className="docker-dashboard-list">
      {tables.map(({ project, items }) =>
        <section key={project} className="docker-project">
          {sort === 'name' && <h3 title={project || t("独立容器")}>{project || t("独立容器")}</h3>}
          <table className="container-table">
            <colgroup>
              {columns.map(({ id }, index) => <col key={id} style={{ width: widths[index] + '%' }} />)}
            </colgroup>
            <thead><tr>{columns.map(({ id, label }, index) => {
              const next = columns[index + 1];
              const resizePorts = next?.id === 'ports';
              const resizedIndex = resizePorts ? index + 1 : index;
              return <th key={id} scope="col">{t(label)}
                {next && <span className="inventory-column-resizer" role="separator" tabIndex={0}
                  aria-orientation="vertical" aria-label={t("调整「{0}」列宽", t(columns[resizedIndex].label))}
                  aria-valuemin={5} aria-valuemax={Math.round(widths[index] + widths[index + 1] - 5)}
                  aria-valuenow={Math.round(widths[resizedIndex])}
                  title={t("拖动调整列宽，方向键微调")}
                  onPointerDown={(event) => {
                    if (event.button !== 0 || !event.isPrimary) return;
                    const tableWidth = event.currentTarget.closest('table')?.getBoundingClientRect().width;
                    if (!tableWidth) return;
                    event.preventDefault();
                    event.currentTarget.focus();
                    event.currentTarget.setPointerCapture(event.pointerId);
                    resizeStart.current = { left: index, x: event.clientX, tableWidth, widths };
                  }}
                  onPointerMove={(event) => {
                    const drag = resizeStart.current;
                    if (drag?.left !== index || !event.currentTarget.hasPointerCapture(event.pointerId)) return;
                    resizeBoundary(index, (event.clientX - drag.x) * 100 / drag.tableWidth, drag.widths);
                  }}
                  onLostPointerCapture={() => { resizeStart.current = undefined; }}
                  onKeyDown={(event) => {
                    if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight') return;
                    event.preventDefault();
                    resizeBoundary(index, event.key === 'ArrowRight' ? 1 : -1, widths);
                  }} />}
              </th>;
            })}</tr></thead>
            <tbody>{[...items].sort(compare).map((container) => {
              const sample = container.state === 'running' ? live(container.id) : undefined;
              const status = t(stateLabels[container.state] ?? "未知状态");
              const health = container.health ? t(healthLabels[container.health] ?? container.health) : '';
              const cpu = showSample(sample?.cpu, formatCPU);
              const memory = showSample(sample?.memory, bytes);
              return <tr key={container.id}>
                <td><button type="button" className="container-name" title={container.name}
                  onClick={() => setSelected(container)}>{container.name}</button>
                  <div className="docker-container-image" title={container.image}>{container.image}</div>
                </td>
                {sort !== 'name' && <td title={container.project || undefined}>{container.project || '—'}</td>}
                <td title={health ? status + ' · ' + health : status}>
                  <div className="docker-container-state" data-state={container.state}>
                    <span>{status}</span>
                    {health && <span data-health={container.health}>{health}</span>}
                  </div>
                </td>
                <td className="mono" title={cpu}>{cpu}</td>
                <td className="mono" title={memory}>{memory}</td>
                <td className="docker-container-ports" title={container.ports || undefined}>{container.ports || '—'}</td>
              </tr>;
            })}</tbody>
          </table>
        </section>)}
    </div>
  </>;
}

type CollectorOperation = { progress: string } | { error: string };

export function useCollectorOperations() {
  const [operations, setOperations] = useState<Partial<Record<string, CollectorOperation>>>({});
  const activeServers = useRef(new Set<string>());

  async function configure(serverId: string, workspaceId: string, interval: number, days: number, diskIO: boolean) {
    if (activeServers.current.has(serverId)) return;
    activeServers.current.add(serverId);
    const updateProgress = (progress: string) => setOperations((current) => ({ ...current, [serverId]: { progress } }));
    updateProgress(t("正在连接服务器…"));

    let stopProgress: (() => void) | undefined;
    let failure: CollectorOperation | undefined;
    try {
      const requestId = crypto.randomUUID();
      stopProgress = EventsOn('collector:progress:' + requestId, (stage: string, image: string) => {
        switch (stage) {
          case 'checking': updateProgress(t("正在检查 Docker 环境…")); break;
          case 'pulling': updateProgress(t("正在拉取镜像 {0}", image)); break;
          case 'starting': updateProgress(t("正在启动采集器容器…")); break;
          case 'verifying': updateProgress(t("正在验证采集器…")); break;
          case 'configuring': updateProgress(t("正在写入采集设置…")); break;
        }
      });
      await ConfigureRemoteCollector(workspaceId, interval, days, diskIO, requestId);
    } catch (err) {
      failure = { error: diagnostic(err) };
    } finally {
      stopProgress?.();
      activeServers.current.delete(serverId);
      setOperations((current) => {
        const next = { ...current };
        if (failure) next[serverId] = failure;
        else delete next[serverId];
        return next;
      });
    }
  }

  return { operations, configure };
}

type CollectorActions = {
  operation?: CollectorOperation;
  onConfigure(workspaceId: string, interval: number, days: number, diskIO: boolean): Promise<void>;
};

const samplingIntervals = ['10', '15', '30', '60', '120', '300', '600', '3600'];
const retentionDays = ['1', '7', '14', '30', '60', '90', '180', '365'];

function CollectorSettings({ interval, days, diskIO, changing, onSave }: {
  interval: number;
  days: number;
  diskIO: boolean;
  changing: boolean;
  onSave(interval: number, days: number, diskIO: boolean): Promise<void>;
}) {
  const [intervalInput, setIntervalInput] = useState(String(interval));
  const [daysInput, setDaysInput] = useState(String(days));
  const [error, setError] = useState('');
  return <form className="container-collector-settings" onSubmit={(event) => {
    event.preventDefault();
    const samplingInterval = Number(intervalInput);
    const retention = Number(daysInput);
    if (!/^\d+$/.test(intervalInput) || samplingInterval < 10 || samplingInterval > 3600) {
      setError(t("采集间隔请输入 10 至 3600 秒的整数。"));
      return;
    }
    if (!/^\d+$/.test(daysInput) || retention < 1 || retention > 365) {
      setError(t("保留天数请输入 1 至 365 天的整数。"));
      return;
    }
    setError('');
    void onSave(samplingInterval, retention, new FormData(event.currentTarget).has('diskIO'));
  }}>
    <div className="container-control container-collector-number">{t("采集间隔（秒）")}
      <Dropdown aria-label={t("采集间隔（秒）")} className="input input-sm" inputMode="numeric"
        suggestions={samplingIntervals} value={intervalInput} disabled={changing}
        onValueChange={(value) => { setIntervalInput(value); setError(''); }} />
    </div>
    <div className="container-control container-collector-number">{t("保留天数")}
      <Dropdown aria-label={t("保留天数")} className="input input-sm" inputMode="numeric"
        suggestions={retentionDays} value={daysInput} disabled={changing}
        onValueChange={(value) => { setDaysInput(value); setError(''); }} />
    </div>
    <label className="container-monitor-toggle"><input type="checkbox" name="diskIO" defaultChecked={diskIO} disabled={changing} />
      {t("采集磁盘 I/O")}
    </label>
    <button className="btn btn-ghost btn-sm" type="submit" disabled={changing}>
      {changing ? t("正在配置采集器…") : t("保存采集设置")}
    </button>
    {error && <p className="docker-dashboard-message container-settings-error" role="alert">{error}</p>}
  </form>;
}

function ContainerCharts({ workspaceId, serverId, account, source, statusTarget, operation, onConfigure }: CollectorActions & {
  account: string;
  source: string;
  workspaceId: string;
  serverId: string;
  statusTarget: HTMLDivElement | null;
}) {
  const progress = operation && 'progress' in operation ? operation.progress : undefined;
  const changeError = operation && 'error' in operation ? operation.error : undefined;
  const changing = progress !== undefined;
  const loadRemote = useCallback((signal: AbortSignal) => queryCollector(signal, workspaceId, '', 0), [workspaceId]);
  const remote = useDockerPoll(loadRemote, !changing, 30_000);
  const state = remote.data;
  const ready = state?.status === 'ready' && !remote.error;
  const loadContainers = useCallback(() => ListDockerContainers(workspaceId), [workspaceId]);
  const containers = useDockerPoll(loadContainers, ready, 30_000);
  const preferencesKey = 'termferry.container-chart-preferences.' + serverId;
  const [preferences] = useState(() => {
    try {
      const saved = JSON.parse(localStorage.getItem(preferencesKey) ?? 'null');
      return {
        minutes: periods.some(([value]) => value === saved?.minutes) ? saved.minutes as number : 15,
        excludedIds: new Set<string>(Array.isArray(saved?.excludedIds)
          ? saved.excludedIds.filter((id: unknown) => typeof id === 'string') : []),
      };
    } catch { return { minutes: 15, excludedIds: new Set<string>() }; }
  });
  const [minutes, setMinutes] = useState(preferences.minutes);
  const [excludedIds, setExcludedIds] = useState(preferences.excludedIds);
  const picker = useRef<HTMLDetailsElement>(null);
  const pickerTrigger = useRef<HTMLElement>(null);
  const pickerMenu = useRef<HTMLDivElement>(null);
  const [pickerOpen, setPickerOpen] = useState(false);
  useAnchoredPopup(pickerOpen, pickerTrigger, pickerMenu, { minWidth: 280, maxHeight: 360 });
  const [messageTarget, setMessageTarget] = useState<HTMLDivElement | null>(null);
  useEffect(() => {
    try {
      localStorage.setItem(preferencesKey, JSON.stringify({ minutes, excludedIds: [...excludedIds] }));
    } catch { /* 当前会话仍保留选择 */ }
  }, [preferencesKey, minutes, excludedIds]);
  useEffect(() => {
    const dismiss = (event: PointerEvent) => {
      if (event.target instanceof Node && picker.current && !picker.current.contains(event.target)) setPickerOpen(false);
    };
    document.addEventListener('pointerdown', dismiss);
    return () => document.removeEventListener('pointerdown', dismiss);
  }, []);

  const progressIndicator = changing && <div className="container-collector-progress">
    <progress aria-label={t("采集器操作进度")} />
    <p role="status">{progress}</p>
  </div>;

  const chartContainers = useMemo(() => {
    const choices = new Map((state?.latest ?? []).map(({ id, name }) => [id, name]));
    for (const { id, name } of containers.data ?? []) choices.set(id, name);
    return [...choices].sort(([a], [b]) => a.localeCompare(b)).map(([id, name], index) => ({
      id, label: name,
      color: `hsl(${(156 + index * 137.508) % 360} 66% 61%)`,
    }));
  }, [state?.latest, containers.data]);
  const selectedContainers = useMemo(() => chartContainers.filter(({ id }) => !excludedIds.has(id)), [chartContainers, excludedIds]);
  useAIReferences(chartContainers.map(container => ({
    kind: 'metric', name: container.label, source, workspaceId, containerId: container.id,
    grant: account ? { kind: 'workspace', workspaceId, serverId, account, resourceId: workspaceId,
      connectionId: '', database: '', schema: '' } : undefined,
    id: JSON.stringify([workspaceId, 'container-metric', container.id]),
    detail: t('历史周期') + ' · ' + minutes + ' ' + t('分钟'),
  })));
  const latest = state?.latest ?? [];

  if (!ready || !state) {
    const repair = state?.status === 'repair';
    const dockerMissing = state?.status === 'docker_missing';
    const installable = !remote.error && (state?.status === 'missing' || repair);
    return <div className="container-chart-empty">
      {remote.error ? <>
        <p role="alert">{remote.error}</p>
        <button type="button" className="btn btn-ghost" onClick={remote.refresh}>{t("重试")}</button>
      </> : dockerMissing ? <>
        <h2>{t("请先安装 Docker")}</h2>
        <p>{t("安装 Docker 后，返回此处安装采集器。")}</p>
        <button type="button" className="btn btn-ghost" onClick={remote.refresh}>{t("重新检查")}</button>
      </> : installable ? <>
        <h2>{repair ? t("采集器需要修复") : t("安装采集器")}</h2>
        <p>{t("TermFerry 会在这台服务器上运行一个轻量 Docker 采集器，短测内存占用约 5.5 MiB。退出应用后，采集仍会继续。")}</p>
        <p>{t("拉取镜像使用目标服务器的网络。")}</p>
        <button type="button" className="btn btn-primary" disabled={changing}
          onClick={() => void onConfigure(workspaceId, 0, 0, false)}>
          {changing ? t("正在配置采集器…") : repair ? t("修复采集器") : t("安装采集器")}
        </button>
      </> : !changing && <p role="status">{t("正在检查采集器…")}</p>}
      {progressIndicator}
      {changeError && <p className="docker-dashboard-message" role="alert">{changeError}</p>}
    </div>;
  }

  const lastTime = latest[0]?.time;
  return <>
    <ContainerHostStatus target={statusTarget} label={t("采集器运行中")} lastTime={lastTime} />
    <div className="container-chart-toolbar">
      <div className="container-page-controls">
        {chartContainers.length > 0 && <details ref={picker} className="container-chart-picker" open={pickerOpen}
          onBlur={(event) => {
            if (event.relatedTarget && !event.currentTarget.contains(event.relatedTarget)) setPickerOpen(false);
          }} onKeyDown={(event) => {
            if (event.key === 'Escape' && event.currentTarget.open) {
              event.preventDefault();event.stopPropagation();setPickerOpen(false);
              event.currentTarget.querySelector('summary')?.focus();
            }
          }}>
          <summary ref={pickerTrigger} className="btn btn-ghost btn-sm" onClick={event => {
            event.preventDefault();
            setPickerOpen(current => !current);
          }}>
            {selectedContainers.length === chartContainers.length ? t("全部容器") : t("已选 {0} 个容器", selectedContainers.length)}
          </summary>
          <div ref={pickerMenu} className="container-chart-picker-menu anchored-popup">
            <div className="container-chart-picker-actions">
              <button type="button" className="btn btn-ghost btn-sm" onClick={() => setExcludedIds(new Set())}>{t("全选")}</button>
              <button type="button" className="btn btn-ghost btn-sm"
                onClick={() => setExcludedIds(new Set(chartContainers.map(({ id }) => id)))}>{t("清空选择")}</button>
            </div>
            <div className="container-chart-picker-options">
              {chartContainers.map(({ id, label, color }) => <label key={id} title={label}>
                <input type="checkbox" checked={!excludedIds.has(id)} onChange={(event) => {
                  const checked = event.currentTarget.checked;
                  setExcludedIds((current) => {
                    const next = new Set(current);
                    if (checked) next.delete(id);
                    else next.add(id);
                    return next;
                  });
                }} />
                <i style={{ background: color }} aria-hidden="true" />
                <span>{label}</span>
              </label>)}
            </div>
          </div>
        </details>}
        <div className="container-control">{t("历史周期")}
          <Dropdown aria-label={t("历史周期")} className="input input-sm" value={String(minutes)} onValueChange={(value) => setMinutes(Number(value))}>
            {periods.map(([value, label]) => <option key={value} value={value}>{t(label)}</option>)}
          </Dropdown>
        </div>
      </div>
      <div className="container-history-status" ref={setMessageTarget} />
      <CollectorSettings key={`${state.interval}:${state.days}:${state.diskIO}`} interval={state.interval}
        days={state.days} diskIO={state.diskIO} changing={changing}
        onSave={(interval, days, diskIO) => onConfigure(workspaceId, interval, days, diskIO)} />
    </div>
    <div className="container-chart-content">
    {progressIndicator}
    {changeError && <p className="docker-dashboard-message" role="alert">{changeError}</p>}
    {selectedContainers.length ? <ContainerTrends key={minutes} workspaceId={workspaceId} containers={selectedContainers}
      minutes={minutes} interval={state.interval} diskIO={state.diskIO} memoryTotal={state.memoryTotal} latest={latest} messageTarget={messageTarget} />
      : <p className="docker-dashboard-message" role="status">
        {chartContainers.length ? t("请选择要显示的容器。") : t("等待采集器记录容器指标。")}
      </p>}
    </div>
  </>;
}

const containerViewKey = 'termferry.container-view';

export default function DockerDashboard({ serverId, preferredWorkspace, account = '', source = serverId, visible = true, onBack, onConnect, operation, onConfigure, diagnosticRequest, onDismissDiagnostic }: CollectorActions & {
  serverId: string;
  preferredWorkspace?: string;
  account?: string;
  source?: string;
  visible?: boolean;
  onBack(): void;
  onConnect(): void;
  diagnosticRequest?: Extract<DiagnosticAction, { kind: 'logs' | 'trend' }>;
  onDismissDiagnostic?(): void;
}) {
  const [tab, setTab] = useState<'list' | 'charts'>(() => {
    try {
      return localStorage.getItem(containerViewKey) === 'charts' ? 'charts' : 'list';
    } catch {
      return 'list';
    }
  });
  const [statusTarget, setStatusTarget] = useState<HTMLDivElement | null>(null);

  function selectTab(next: typeof tab) {
    onDismissDiagnostic?.();
    setTab(next);
    try {
      localStorage.setItem(containerViewKey, next);
    } catch {
      // 本地存储不可用时，仍允许在当前页面切换。
    }
  }

  return <DockerPageVisible.Provider value={visible}><section className="docker-dashboard" hidden={!visible} aria-label={t("容器")}>
    <header className="container-page-header">
      <div className="container-page-title">
        <button type="button" className="btn btn-ghost" onClick={onBack}>
          <span aria-hidden="true">‹</span> {t("返回工作台")}
        </button>
        <h1>{t("容器")} <span>Docker</span></h1>
      </div>
      <div className="container-view-tabs" role="group" aria-label={t("容器视图")}>
        <button type="button" aria-pressed={tab === 'list'} onClick={() => selectTab('list')}>{t("容器列表")}</button>
        <button type="button" aria-pressed={tab === 'charts'} onClick={() => selectTab('charts')}>{t("资源趋势")}</button>
      </div>
      <div className="container-host-status" ref={setStatusTarget} />
    </header>
    {diagnosticRequest ? <section className="diagnostic-replay" aria-label={t('诊断证据回放')}>
      <div className="docker-dashboard-toolbar">
        <button type="button" className="btn btn-ghost btn-sm" onClick={onDismissDiagnostic}>{t('返回实时容器视图')}</button>
      </div>
      <h2>{diagnosticRequest.containerName} · {diagnosticRequest.containerId.slice(0, 12)}</h2>
      <p>{diagnosticRequest.section.source} · {diagnosticRequest.section.window?.from} – {diagnosticRequest.section.window?.until}</p>
      <SectionCoverage section={diagnosticRequest.section} />
      {diagnosticRequest.kind === 'trend' ? <DiagnosticTrend section={diagnosticRequest.section} /> :
        <pre className="docker-log-output" aria-label={t('容器日志')}>{typeof diagnosticRequest.section.data === 'string' ?
          diagnosticRequest.section.data : t('无观测数据')}</pre>}
    </section> : <div className={`container-page-content container-page-content-${tab}`}>
      <ConnectedContainerView key={preferredWorkspace || serverId} preferredWorkspace={preferredWorkspace} serverId={serverId} account={account} source={source} tab={tab} onConnect={onConnect} statusTarget={statusTarget}
        operation={operation} onConfigure={onConfigure} />
    </div>}
  </section></DockerPageVisible.Provider>;
}

function ConnectedContainerView({ serverId, preferredWorkspace, account, source, tab, onConnect, statusTarget, operation, onConfigure }: CollectorActions & {
  serverId: string;
  preferredWorkspace?: string;
  account: string;
  source: string;
  tab: 'list' | 'charts';
  onConnect(): void;
  statusTarget: HTMLDivElement | null;
}) {
  const loadHost = useCallback(() => preferredWorkspace ? Promise.resolve(preferredWorkspace) : GetContainerWorkspaceID(serverId), [preferredWorkspace, serverId]);
  const host = useDockerPoll(loadHost, true, 5000);
  const workspaceId = host.data;
  return <>
    {host.error ? <p className="docker-dashboard-message" role="alert">{host.error}</p>
      : host.data === undefined ? <p className="docker-dashboard-message" role="status">{t("加载中…")}</p>
      : !workspaceId ? <div className="container-chart-empty">
        <p>{t("连接服务器后可查看 Docker 容器。")}</p>
        <button type="button" className="btn btn-primary" onClick={onConnect}>{t("马上连接")}</button>
      </div>
      : tab === 'list' ? <LiveContainers key={workspaceId} workspaceId={workspaceId} serverId={serverId} account={workspaceId === preferredWorkspace ? account : ''} source={source} statusTarget={statusTarget}
        />
      : <ContainerCharts key={workspaceId} account={workspaceId === preferredWorkspace ? account : ''} workspaceId={workspaceId} source={source} serverId={serverId} statusTarget={statusTarget}
        operation={operation} onConfigure={onConfigure} />}
  </>;
}
