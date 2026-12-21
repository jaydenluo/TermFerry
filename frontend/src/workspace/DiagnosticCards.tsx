import { useMemo, useState } from 'react';
import type { WorkspaceAIGrant } from '../api';
import { t } from '../i18n';
import { ResourceTrend } from './ResourceTrend';
import { clockEstimate, containerIdentity, evidenceAction, logEvents, object, parse, sections, trendPoints, utc } from './diagnosticEvidence';
import type { DiagnosticAction, DiagnosticEvidence, Section } from './diagnosticEvidence';
import './DiagnosticCards.css';

const date = (time?: number) => time === undefined ? t('时间待核实') : new Date(time).toISOString();
const formatBytes = (value: number) => value >= 1024 * 1024 ? (value / (1024 * 1024)).toFixed(2) + ' MiB' : value + ' B';

export function DiagnosticTrend({ section }: { section: Section }) {
  const start = utc(section.window?.from), end = utc(section.window?.until);
  if (start === undefined || end === undefined || end <= start) return <p>{t('时间范围待核实')}</p>;
  return <div className="diagnostic-trends">
    <p>{date(start)} – {date(end)} · UTC</p>
    <ResourceTrend title="CPU" start={start} end={end} format={value => value.toFixed(1) + '%'}
      series={[{ id: 'cpu', label: 'CPU', color: '#4c90d9', points: trendPoints(section, 'cpu') }]}
      emptyMessage={t('无观测数据')} />
    <ResourceTrend title={t('内存')} start={start} end={end} format={formatBytes}
      series={[{ id: 'memory', label: t('内存'), color: '#4ba58c', points: trendPoints(section, 'memory') }]}
      emptyMessage={t('无观测数据')} />
  </div>;
}

export function SectionCoverage({ section }: { section: Section }) {
  return <>
    {section.truncated && <p className="diagnostic-uncertain">{t('证据已截断，覆盖范围待核实')}</p>}
    {section.missing.map((message, index) => <p key={index} className="diagnostic-uncertain">{t('待验证')} · {message}</p>)}
  </>;
}

type TimelineEvent = {
  key: string;
  evidence: string;
  source: string;
  time?: number;
  text: string;
  pending: boolean;
  uncertain?: string;
  role?: string;
  estimatedTime?: number;
};
function roleFor(label: string): string | undefined {
  if (/nginx|traefik|haproxy|caddy|proxy/i.test(label)) return '反向代理';
  if (/redis|memcached|valkey|cache/i.test(label)) return '缓存';
  if (/mysql|postgres|mariadb|database|mongo/i.test(label)) return '数据库';
  if (/app|api|backend|web|service/i.test(label)) return '应用';
  return undefined;
}

export function faultTimeline(evidence: DiagnosticEvidence[]): TimelineEvent[] {
  const events: TimelineEvent[] = [];
  for (const item of evidence) {
    const source = [item.source?.serverId, item.source?.account, item.source?.resourceId].filter(Boolean).join(' / ');
    const peer = item.view?.peerSource;
    const peerLabel = peer ? [peer.serverId, peer.account, peer.resourceId].filter(Boolean).join(' / ') : '';
    const all = sections(item);
    const host = all.find(([key]) => key === 'host')?.[1];
    const clock = clockEstimate(host);
    const container = containerIdentity(item);
    const add = (suffix: string, origin: string, text: string, time?: number,
      options: { uncertain?: string; role?: string; remote?: boolean; pending?: boolean } = {}) =>
      events.push({ key: item.id + ':' + suffix, evidence: item.id, source: [source, peerLabel && '↔ ' + peerLabel, origin].filter(Boolean).join(' · '),
        time, text, pending: options.pending ?? false, uncertain: options.uncertain, role: options.role,
        estimatedTime: options.remote && clock && time !== undefined ? time - clock.offset : undefined });
    if (item.error) add('error', item.tool, item.error, utc(item.at), { pending: true });
    if (item.view?.snapshotOmitted || (!all.length && item.truncated)) {
      add('omitted', item.tool, t('证据不完整'), utc(item.at), { pending: true });
    }
    for (const [key, section] of all) {
      const remote = key === 'host' || key === 'logs' || key === 'trend';
      const chronology = clock ? t('时钟偏移估计 {0} ms，误差 ±{1} ms；历史偏移待验证', Math.round(clock.offset), Math.ceil(clock.uncertainty))
        : t('远程时钟偏移未知');
      const role = key === 'logs' || key === 'trend' ? roleFor(container.label) : undefined;
      const origin = [section.source, (key === 'logs' || key === 'trend') && container.name, section.zone].filter(Boolean).join(' · ');
      if (key === 'logs') {
        logEvents(section.data).forEach((event, index) => add(key + index, origin, event.text, event.time,
          { uncertain: chronology, role, remote: true }));
      } else if (key === 'trend') {
        const metrics = new Map<number, string[]>();
        for (const point of trendPoints(section, 'cpu')) metrics.set(point.time, ['CPU ' + point.value + '%']);
        for (const point of trendPoints(section, 'memory')) {
          metrics.set(point.time, [...(metrics.get(point.time) ?? []), t('内存') + ' ' + formatBytes(point.value)]);
        }
        for (const [time, values] of metrics) {
          add(key + time, origin, values.join(' · '), time, { uncertain: chronology, role, remote: true });
        }
      } else if (section.data !== undefined && section.data !== null) {
        // Host measurements have a remote timestamp. Other probe timestamps are local collection times.
        const time = key === 'host' ? utc(object(section.data).collectedAt) : utc(section.time);
        add(key, origin, t('已返回观测证据'), time, { uncertain: remote ? chronology : undefined, remote });
      }
      for (const [index, missing] of section.missing.entries()) {
        const range = section.window ? section.window.from + ' – ' + section.window.until : '';
        add(key + ':missing' + index, origin, [range, missing].filter(Boolean).join(' · '), undefined, { pending: true, role });
      }
      if (section.truncated) add(key + ':truncated', origin, t('证据已截断，覆盖范围待核实'), undefined, { pending: true, role });
    }
    if (!all.length && item.status === 'succeeded') {
      const snapshot = parse(item.view?.snapshot ?? item.content);
      const database = item.tool.startsWith('database.');
      const role = database ? '数据库' : roleFor(item.source?.resourceId ?? '');
      const observations = Array.isArray(snapshot.observations) ? snapshot.observations : [];
      if (item.tool === 'files.read_lines' && Array.isArray(snapshot.lines)) {
        const role = roleFor([item.source?.resourceId, snapshot.path].join('/'));
        snapshot.lines.forEach((line, index) => {
          const record = object(line);
          const event = logEvents(record.text)[0];
          if (event) add('line' + index, String(snapshot.path) + ':' + String(record.number), event.text,
            event.time, { uncertain: t('远程时钟偏移未知'), role });
        });
      } else if (observations.length) {
        observations.forEach((observation, index) => {
          const row = object(observation);
          add('query' + index, item.tool, JSON.stringify(row), utc(row.at), { role });
        });
      } else if (Object.keys(snapshot).length) {
        add('collection', item.tool, t('工具采集时间'), utc(item.at), { role: item.tool === 'database.slow_queries' ? undefined : role });
      }
    }
  }
  return events.sort((a, b) => (a.time ?? Infinity) - (b.time ?? Infinity));
}

export function DiagnosticCards({ evidence, grants, remaining, onNavigate }: {
  evidence: DiagnosticEvidence[];
  grants: WorkspaceAIGrant[];
  remaining?: string[];
  onNavigate(action: DiagnosticAction): void;
}) {
  const [limit, setLimit] = useState(100);
  const timeline = useMemo(() => faultTimeline(evidence), [evidence]);
  const roles = new Set(timeline.filter(event => !event.pending).map(event => event.role));
  function link(item: DiagnosticEvidence, title: string, key?: string, file?: string) {
    const action = evidenceAction(item, grants, key, file);
    return action && <button type="button" className="btn btn-sm" onClick={() => onNavigate(action)}>{t(title)}</button>;
  }
  return <div className="diagnostic-cards">
    <details open className="diagnostic-timeline">
      <summary>{t('跨服务器故障时间线')} · UTC ({timeline.length})</summary>
      <p>{t('事实按原始时间换算为 UTC 排列。时钟偏移估计仅用于提示，事件因果关系待验证。')}</p>
      <div className="diagnostic-coverage">
        {['反向代理', '应用', '数据库', '缓存'].map(role => <span key={role}>{t(role)} · {roles.has(role) ? t('有相关证据（角色推测）') : t('缺少证据')}</span>)}
      </div>
      {timeline.slice(0, limit).map(event => <div className="diagnostic-event" key={event.key}>
        <time>{date(event.time)}</time>
        <strong>{event.evidence} · {event.source}</strong>
        {event.role && <span>{t('角色推测')} · {t(event.role)}</span>}
        <span>{event.pending ? t('待验证') : t('事实')} · {event.text}</span>
        {event.uncertain && <span className="diagnostic-uncertain">{t('待验证')} · {event.uncertain}</span>}
        {event.estimatedTime !== undefined && <span className="diagnostic-uncertain">{t('推测对齐时间')} · {date(event.estimatedTime)}</span>}
      </div>)}
      {timeline.length > limit && <button type="button" className="btn btn-sm" onClick={() => setLimit(value => value + 100)}>{t('更多')}</button>}
      {remaining?.map((entry, index) => <p key={index} className="diagnostic-uncertain">{t('待验证')} · {entry}</p>)}
    </details>
    {evidence.map(item => {
      const entries = sections(item);
      const snapshot = parse(item.view?.snapshot);
      const files = Array.isArray(snapshot.paths) ? snapshot.paths.filter((x): x is string => typeof x === 'string') : [];
      const differences = (item.tool === 'database.compare' || item.tool === 'files.compare') && Array.isArray(snapshot.changes)
        ? snapshot.changes.map(object) : undefined;
      return <details className="diagnostic-card" key={item.id}>
        <summary>{item.id} · {item.tool} · {item.source?.serverId || item.source?.resourceId} · {item.status}</summary>
        <p>{[item.source?.account, item.source?.resourceId, date(utc(item.at))].filter(Boolean).join(' · ')}</p>
        {item.error && <p role="alert">{item.error}</p>}
        {item.view?.snapshotOmitted && <p className="diagnostic-uncertain">{t('证据超过回放上限')}</p>}
        {entries.map(([key, section]) => {
          const ranked = object(section.data).largestFiles;
          return <section key={key} className="diagnostic-section">
            <h4>{section.source} · {section.zone}</h4>
            <SectionCoverage section={section} />
            {key === 'host' && link(item, '打开服务器监控', key)}
            {key === 'logs' && link(item, '打开原始日志', key)}
            {key === 'trend' && <>{link(item, '打开资源趋势', key)}<DiagnosticTrend section={section} /></>}
            {key === 'disk' && <>
              {link(item, '打开目录', key)}
              {Array.isArray(ranked) && <ol className="diagnostic-ranking">{ranked.map((entry, index) => {
                const file = object(entry);
                return <li key={index}><span>{String(file.path)} · {typeof file.sizeBytes === 'number' ? formatBytes(file.sizeBytes) : '—'}</span>
                  {typeof file.path === 'string' && link(item, '定位文件', key, file.path)}</li>;
              })}</ol>}
            </>}
            {section.data !== undefined && key !== 'trend' && <details><summary>{t('原始证据')}</summary>
              <pre>{typeof section.data === 'string' ? section.data : JSON.stringify(section.data, null, 2)}</pre></details>}
          </section>;
        })}
        {!entries.length && <>
          {link(item, item.tool === 'database.compare' ? '打开数据库对比' : item.tool.startsWith('database.') ? '打开原始查询或表' : '打开目录')}
          {files.map((file, index) => <p key={index}>{file} {link(item, '定位文件', undefined, file)}</p>)}
          {differences && <div className="diagnostic-differences">
            <p>{t('差异')} · {differences.length}</p>
            {differences.map((change, index) => <div key={index} className="diagnostic-difference">
              <strong>{[change.object, change.name ?? change.path, change.kind].filter(Boolean).join(' · ')}</strong>
              {change.source !== undefined && <span>{t('源端')} · {typeof change.source === 'string' ? change.source : JSON.stringify(change.source)}</span>}
              {change.target !== undefined && <span>{t('目标端')} · {typeof change.target === 'string' ? change.target : JSON.stringify(change.target)}</span>}
            </div>)}
          </div>}
          <details open={!differences || undefined}><summary>{t('原始证据')}</summary>
            <pre>{item.view?.snapshot ? JSON.stringify(snapshot, null, 2) : item.content}</pre>
          </details>
          {item.truncated && <p className="diagnostic-uncertain">{t('证据已截断，覆盖范围待核实')}</p>}
        </>}
      </details>;
    })}
  </div>;
}
