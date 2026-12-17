import { useToolActivity } from './DatabaseToolActivity';
import { useEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { CancelDatabaseRequest, ReadDatabaseSpace } from '../../../wailsjs/go/main/App';
import type { service } from '../../../wailsjs/go/models';
import { diagnostic, t } from '../../i18n';
import { bytes } from '../WorkspaceMonitor';
import { ResourceTrend, ResourceTrendGroup } from '../ResourceTrend';
import './DatabaseSpacePanel.css';

type Sort = 'totalBytes' | 'dataBytes' | 'indexBytes' | 'freeBytes' | 'storage';
type Scope = { database: string; schema: string; table: string };

const sizeColumns: { key: Exclude<Sort, 'storage'>; label: string }[] = [
  { key: 'totalBytes', label: '总大小' }, { key: 'dataBytes', label: '数据大小' },
  { key: 'indexBytes', label: '索引大小' }, { key: 'freeBytes', label: '表空间空闲' },
];
const kindLabels: Record<string, string> = { table: '表', partition: '分区', index: '索引' };

const formatBytes = (value: number | null | undefined) => value == null ? t('不可用') : bytes(value);
const formatCount = (value: number | null | undefined) => value == null ? '—' : value.toLocaleString();

export default function DatabaseSpacePanel({ workspaceId, profileId, database, engine }: {
  workspaceId: string;
  profileId: string;
  database: string;
  engine: string;
}) {
  const [scope, setScope] = useState<Scope>({ database, schema: '', table: '' });
  const [result, setResult] = useState<service.DatabaseSpaceResult>();
  const [requesting, setRequesting] = useState(false);
  useToolActivity('space', requesting, { workspaceId, connectionId: profileId });
  const [error, setError] = useState('');
  const [sort, setSort] = useState<Sort>('totalBytes');
  const [descending, setDescending] = useState(true);
  const [filter, setFilter] = useState('');
  const pending = useRef<string>();
  const revision = useRef(0);

  function editScope(next: Scope) {
    revision.current++;
    setScope(next);
    setResult(undefined);
    setFilter('');
    setError('');
  }

  useEffect(() => () => {
    const id = pending.current;
    pending.current = undefined;
    if (id) void CancelDatabaseRequest(workspaceId, id).catch(() => {});
  }, [workspaceId, profileId]);

  async function collect(next: Scope) {
    if (pending.current || !next.database.trim()) return;
    editScope(next);
    const id = crypto.randomUUID();
    pending.current = id;
    setRequesting(true);
    try {
      const sample = await ReadDatabaseSpace(workspaceId, profileId, next, id);
      if (pending.current === id) setResult(sample);
    } catch (failure) {
      if (pending.current === id) setError(diagnostic(failure));
    } finally {
      if (pending.current === id) {
        pending.current = undefined;
        setRequesting(false);
      }
    }
  }

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    void collect(scope);
  }

  function cancel() {
    const id = pending.current;
    if (!id) return;
    pending.current = undefined;
    setRequesting(false);
    const cancelled = revision.current;
    void CancelDatabaseRequest(workspaceId, id).catch((failure) => {
      if (revision.current === cancelled) setError(diagnostic(failure));
    });
  }

  function selectSort(key: Sort) {
    setSort(key);
    setDescending(sort === key ? !descending : key !== 'storage');
  }

  const objects = (result?.objects ?? []).filter((entry) => `${entry.schema}.${entry.name} ${entry.parent}`.toLowerCase().includes(filter.trim().toLowerCase()));
  objects.sort((left, right) => {
    const a = left[sort];
    const b = right[sort];
    if (a == null || a === '') return b == null || b === '' ? 0 : 1;
    if (b == null || b === '') return -1;
    const comparison = typeof a === 'number' && typeof b === 'number' ? a - b : String(a).localeCompare(String(b));
    return descending ? -comparison : comparison;
  });
  const logLabel = engine === 'postgres' ? t('实例 WAL') : engine === 'sqlite' ? 'WAL' :
    engine === 'doris' ? t('日志空间') : t('实例 binlog');

  return <section className="db-space" aria-label={t('空间统计')}>
    <form className="db-space-form" onSubmit={submit}>
      <fieldset className="db-form-grid" disabled={requesting}>
        <label className="field"><span className="field-label">{t('数据库名称')}</span><input className="input mono" required
          readOnly={engine === 'sqlite'} value={scope.database} onChange={(event) => editScope({ ...scope, database: event.target.value })} /></label>
        {engine === 'postgres' && <label className="field"><span className="field-label">Schema</span>
          <input className="input mono" value={scope.schema} placeholder={t('全部 Schema')}
            onChange={(event) => editScope({ ...scope, schema: event.target.value })} /></label>}
        {engine !== 'sqlite' && <label className="field"><span className="field-label">{t('表')}</span><input className="input mono" placeholder={t('全部表')}
          value={scope.table} onChange={(event) => editScope({ ...scope, table: event.target.value })} /></label>}
      </fieldset>
      <div className="db-space-actions">
        <button type="submit" className="btn btn-primary" disabled={requesting || !scope.database.trim()}>{t('采集空间统计')}</button>
        {requesting && <button className="btn" type="button" onClick={cancel}>{t('取消')}</button>}
        {requesting && <span role="status">{t('正在读取空间统计…')}</span>}
      </div>
    </form>
    {error && <p className="alert alert-error" role="alert">{error}</p>}
    {result && <>
      <p className="db-space-context"><strong className="mono">{[result.database, result.schema !== result.database ? result.schema : '', result.table].filter(Boolean).join(' / ')}</strong>
        <span>{new Date(result.collectedAt).toLocaleString()} · {result.source}</span></p>
      <dl className="db-space-overview">
        <SpaceMetric label={t('可见对象合计')} value={formatBytes(result.visibleTotalBytes)} />
        {result.databaseBytes != null && <SpaceMetric label={t('数据库总占用')} value={bytes(result.databaseBytes)} />}
        <SpaceMetric label={t('数据大小')} value={formatBytes(result.dataBytes)} />
        <SpaceMetric label={t('索引大小')} value={formatBytes(result.indexBytes)} />
        <SpaceMetric label={logLabel} value={formatBytes(result.logBytes)} />
        <SpaceMetric label={t('表空间空闲')} value={formatBytes(result.freeBytes)} />
        {result.engine === 'doris' && <>
          <SpaceMetric label={t('远端存储')} value={formatBytes(result.remoteBytes)} />
          <SpaceMetric label={t('回收站本地存储')} value={formatBytes(result.recycleBytes)} />
          <SpaceMetric label={t('回收站远端存储')} value={formatBytes(result.recycleRemoteBytes)} />
        </>}
      </dl>
      <p className="db-space-coverage">
        {result.coverage === 'known' ? t('权限覆盖 {0}/{1} 个对象', result.visibleCount, result.objectCount) : t('当前权限下可见 {0} 个对象', result.visibleCount)}
        {result.estimate && ` · ${t('估算')}`}
      </p>
      {!!result.warnings?.length && <ul className="db-space-warnings">{result.warnings.map((warning) => <li key={warning}>{diagnostic(warning)}</li>)}</ul>}
      {!!result.daily?.length && <DailyTrend days={result.daily} logLabel={logLabel} />}
      {result.engine !== 'sqlite' && <GrowthRanking result={result} collect={collect} />}
      {result.table && <button className="btn btn-sm" type="button"
        onClick={() => void collect({ database: result.database, schema: '', table: '' })}>{t('返回全库统计')}</button>}
      <div className="db-space-filter">
        <label className="field"><span className="field-label">{t('筛选对象')}</span><input className="input" value={filter}
          onChange={(event) => setFilter(event.target.value)} /></label>
      </div>
      <div className="db-grid-wrap" tabIndex={0}>
        <table className="db-grid db-space-table"><thead><tr>
          <th scope="col">{t('名称')}</th><th scope="col">{t('类型')}</th>
          {sizeColumns.map(({ key, label }) => <th scope="col" key={key} aria-sort={sort === key ? descending ? 'descending' : 'ascending' : 'none'}>
            <button className="db-column-sort" type="button" onClick={() => selectSort(key)}>{t(label)} {sort === key && (descending ? '↓' : '↑')}</button>
          </th>)}
          <th scope="col" aria-sort={sort === 'storage' ? descending ? 'descending' : 'ascending' : 'none'}>
            <button className="db-column-sort" type="button" onClick={() => selectSort('storage')}>{t('存储位置')} {sort === 'storage' && (descending ? '↓' : '↑')}</button>
          </th>
          {result.engine === 'doris' ? <th scope="col">{t('副本数')}</th> : <th scope="col">{t('估算活行')}</th>}
          {result.engine === 'postgres' && <th scope="col">{t('估算死行')}</th>}
        </tr></thead><tbody>{objects.map((object) => <tr key={JSON.stringify([object.schema, object.parent, object.name, object.kind])}>
          <td title={`${object.schema}.${object.name}`}>
            {object.kind === 'table' ? <button className="db-column-sort" type="button" onClick={() => {
              const next = { database: result.database, schema: result.engine === 'postgres' ? object.schema : '', table: object.name };
              void collect(next);
            }}>{object.schema}.{object.name}</button> : `${object.parent} / ${object.name}`}
          </td>
          <td>{t(kindLabels[object.kind] ?? object.kind)}</td>
          {sizeColumns.map(({ key }) => <td key={key}>{formatBytes(object[key])}</td>)}
          <td title={object.storage}>{object.storage || t('不可用')}</td>
          {result.engine === 'doris' ? <td>{formatCount(object.replicaCount)}</td> : <td>{formatCount(object.liveRows)}</td>}
          {result.engine === 'postgres' && <td>{formatCount(object.deadRows)}</td>}
        </tr>)}</tbody></table>
        {!objects.length && <p className="db-message">{t('没有可显示的统计对象。')}</p>}
      </div>
    </>}
  </section>;
}

function SpaceMetric({ label, value }: { label: string; value: string }) {
  return <div><dt>{label}</dt><dd>{value}</dd></div>;
}

function DailyTrend({ days, logLabel }: { days: service.DatabaseSpaceDay[]; logLabel: string }) {
  const metrics = [
    ['totalBytes', t('可见对象合计'), 'var(--accent)'],
    ['dataBytes', t('数据大小'), 'var(--log-step)'],
    ['indexBytes', t('索引大小'), '#a16bc4'],
    ['logBytes', logLabel, 'var(--warn)'],
    ['freeBytes', t('表空间空闲'), 'var(--file)'],
  ] as const;
  const series = metrics.map(([id, label, color]) => {
    let previous = NaN;
    const points = days.flatMap((sample) => {
      const value = sample[id];
      if (value == null) return [];
      const day = Date.parse(sample.day);
      const breakBefore = day - previous !== 86400000;
      previous = day;
      return [{ time: Date.parse(sample.time), value, breakBefore }];
    });
    return { id, label, color, points };
  }).filter(({ points }) => points.length);
  return <div className="db-space-trend">
    {days.length > 1 && <ResourceTrendGroup>
      <ResourceTrend title={t('每日空间趋势')} start={Date.parse(days[0].time)} end={Date.parse(days[days.length - 1].time)}
        series={series} format={bytes} />
    </ResourceTrendGroup>}
    <details><summary>{t('本机每日采样（{0}）', days.length)}</summary>
      <div className="db-grid-wrap" tabIndex={0}><table className="db-grid">
        <thead><tr><th>{t('采样时间')}</th>{metrics.map(([key, label]) => <th key={key}>{label}</th>)}</tr></thead>
        <tbody>{[...days].reverse().map((sample) => <tr key={sample.day}><td>{new Date(sample.time).toLocaleString()}</td>
          {metrics.map(([key]) => <td key={key}>{formatBytes(sample[key])}</td>)}</tr>)}</tbody>
      </table></div>
    </details>
  </div>;
}

type GrowthSort = 'growthBytes' | 'growthRate';
const growthColumns = [['growthBytes', '日增长量'], ['growthRate', '日增长率']] as const;

function GrowthRanking({ result, collect }: { result: service.DatabaseSpaceResult; collect(next: Scope): void }) {
  const [level, setLevel] = useState<'tables' | 'databases'>(result.tables?.length ? 'tables' : 'databases');
  const [sort, setSort] = useState<GrowthSort>('growthBytes');
  const [descending, setDescending] = useState(true);
  const rows = [...(result[level] ?? [])].sort((left, right) => {
    const a = left[sort], b = right[sort];
    if (a == null || b == null) return Number(a == null) - Number(b == null);
    return descending ? b - a : a - b;
  });
  return <section className="db-space-growth">
    <div className="db-space-actions">
      <h3>{t('每日增长排行')}</h3>
      {(['tables', 'databases'] as const).map((key) => <button key={key} type="button"
        className="btn btn-sm" aria-pressed={level === key} onClick={() => setLevel(key)}>
        {key === 'tables' ? t('当前范围的表') : t('本连接今日采样的库')}
      </button>)}
    </div>
    <p className="db-space-coverage">{t('按本地日期比较每日最后一次采样。缺少前一天数据时不计算增长，基数为零时不计算增长率。')}</p>
    {rows.length ? <div className="db-grid-wrap" tabIndex={0}><table className="db-grid">
      <thead><tr><th scope="col">{t('名称')}</th>
        {growthColumns.map(([key, label]) => <th key={key} scope="col"
          aria-sort={sort === key ? descending ? 'descending' : 'ascending' : 'none'}>
          <button type="button" className="db-column-sort" onClick={() => {
            setDescending(sort !== key || !descending);
            setSort(key);
          }}>{t(label)} {sort === key && (descending ? '↓' : '↑')}</button>
        </th>)}
        <th scope="col">{t('总大小')}</th><th scope="col">{t('采样时间')}</th>
      </tr></thead><tbody>{rows.map(({ database, schema, table, growthBytes, growthRate, totalBytes, firstSeen, time }) => {
        const name = table ? [schema, table].filter(Boolean).join('.') : database;
        const delta = growthBytes == null ? t('不可用') : (growthBytes > 0 ? '+' : growthBytes < 0 ? '−' : '') + bytes(Math.abs(growthBytes));
        return <tr key={JSON.stringify([database, schema, table])}>
          <td><button type="button" className="db-column-sort" title={name}
            onClick={() => collect({ database, schema: result.engine === 'postgres' ? schema : '', table })}>{name}</button></td>
          <td data-direction={growthBytes == null ? undefined : Math.sign(growthBytes)}>{firstSeen ? t('首次可见') : delta}</td>
          <td>{growthRate == null ? t('不可用') : growthRate.toLocaleString(undefined, { signDisplay: 'exceptZero', maximumFractionDigits: 2 }) + '%'}</td>
          <td>{formatBytes(totalBytes)}</td><td>{new Date(time).toLocaleString()}</td>
        </tr>;
      })}</tbody>
    </table></div> : <p className="db-message">{t('此范围暂无可比较的对象。')}</p>}
  </section>;
}
