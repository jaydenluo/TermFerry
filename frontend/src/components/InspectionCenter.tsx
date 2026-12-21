import ActionMenu from './ActionMenu';
import { useCallback, useEffect, useId, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import * as api from '../../wailsjs/go/main/App';
import type { inspectionnotify, service } from '../../wailsjs/go/models';
import { EventsOn } from '../../wailsjs/runtime/runtime';
import type { ServerWithKeys } from '../types';
import { diagnostic, t } from '../i18n';
import { OpsIcon } from './OpsIcon';
import Dropdown from './Dropdown';
import { useConfirmation } from './ConfirmationDialog';
import { useToast } from './Toast';
import { duration, OperationTime } from './OperationTime';
import './inspectionCenter.css';

const rules = {
  disk: { name: '磁盘用量', threshold: 85, unit: '%' },
  certificate: { name: '证书到期', threshold: 14, unit: '天' },
  container: { name: '容器重启', threshold: 1, unit: '次' },
  database: { name: '数据库连接', threshold: 0, unit: '' },
  backup: { name: '备份失败', threshold: 0, unit: '' },
  latency: { name: '服务耗时', threshold: 1000, unit: 'ms' },
  growth: { name: '资源增长', threshold: 25, unit: '%' },
} as const;
type RuleKind = keyof typeof rules;
type Check = service.InspectionCheck;
type Sample = service.InspectionSample;
const status: Record<string, string> = {
  healthy: '健康', alarm: '异常', stopped: '已停止', watching: '观察中', offline: '离线', no_data: '无数据',
};
const eventLabel: Record<string, string> = {
  alarm: '巡检异常', unavailable: '采样中断', recovered: '已恢复', data_resumed: '采样已恢复',
  repair_started: '已尝试启动容器', repair_succeeded: '启动并复测通过', repair_failed: '处置失败，授权已暂停',
};
const deliveryText: Record<string, string> = {
  prompt: '尚未授权系统通知，巡检事件仅在应用内显示。',
  denied: '系统已拒绝通知，巡检事件仅在应用内显示。可在系统设置中允许通知。',
  limited: '系统已限制通知显示，请在应用内查看巡检记录。',
  failed: '系统通知发送失败，巡检记录已保留在应用内。',
  unavailable: '系统通知不可用，巡检事件仅在应用内显示。',
  allowed: '已启用系统通知。专注模式等系统设置可能影响送达。',
};
async function notificationStatus(): Promise<inspectionnotify.Status> {
  try {
    return await api.GetInspectionNotificationStatus();
  } catch {
    return { permission: 'unavailable', eventId: '', sequence: 0 };
  }
}

function inspectionBackend() {
  return (window as Window & { go?: { main?: { App?: Partial<typeof api> } } }).go?.main?.App;
}

const details: Record<string, string> = {
  inspection_timeout: '巡检采样超时',
  ssh_unavailable: '无法建立已信任的 SSH 连接', host_metrics_unavailable: '无法读取主机指标',
  mount_unavailable: '挂载点缺少有效样本', memory_bytes: '内存使用量', disk_bytes: '磁盘使用量',
  disk_percent: '磁盘使用率', invalid_target: '目标格式无效', tls_unavailable: 'TLS 握手失败',
  certificate_unavailable: '未取得匹配目标的证书', certificate_days: '证书剩余天数',
  https_unavailable: 'HTTPS 请求失败', latency_ms: 'HTTPS 响应耗时',
  profile_unavailable: '连接资料不可用', backup_history_unavailable: '未取得已完成的备份记录',
  backup_succeeded: '最近一次备份成功', backup_failed: '最近一次备份失败',
  backup_missed: '最近一次计划备份错过', backup_canceled: '最近一次备份已取消',
  database_credentials_unavailable: '数据库凭据不可用', database_probe_unavailable: '无法建立数据库探测',
  database_connection_failed: '数据库连接测试失败', database_connected: '数据库连接正常',
  container_unavailable: '无法读取容器状态', container_running: '容器正在运行', container_restarted: '检测到容器重启',
  container_exited: '容器已退出', container_not_running: '容器未运行', container_unhealthy: '容器健康检查失败',
  container_health_starting: '容器健康检查启动中', repair_interrupted: '应用退出时处置结果未确认，请核对容器状态',
  repair_start_failed: '启动失败或未收到回执，请核对容器状态', repair_verification_failed: '启动后复测未通过',
  repair_preflight_failed: '处置前无法验证容器或授权目标',
};
const valueUnit: Record<string, string> = {
  memory_bytes: 'B', disk_bytes: 'B', disk_percent: '%', certificate_days: '天', latency_ms: 'ms',
  container_running: '次', container_restarted: '次', container_exited: '次',
};
const formatValue = (value: number) => value.toLocaleString(undefined, { maximumFractionDigits: 2 });
const time = (value: string) => new Date(value).toLocaleString();
export function sampleText(sample: Sample) {
  const http = /^http_status_(\d+)$/.exec(sample.detail);
  return [
    http ? `HTTP ${http[1]}` : t(details[sample.detail] ?? sample.detail),
    sample.observed && t(details[sample.observed] ?? sample.observed),
    sample.value != null && `${formatValue(sample.value)} ${t(valueUnit[sample.detail] ?? '')}`.trim(),
    sample.baseline != null && t('历史基线 {0}', formatValue(sample.baseline)),
  ].filter(Boolean).join(' · ');
}

function needsAttention(check: Check) {
  return [check.open, check.gap].some(event => event && !event.ignored);
}

function readingState(check: Check) {
  const latest = check.samples.at(-1);
  if (!latest) return 'pending';
  const age = Date.now() - Date.parse(latest.at);
  if (age < 0 || age > check.rule.intervalMinutes * 60000 + 20000) return 'stale';
  return latest.status;
}

function thresholdText(rule: service.InspectionRule) {
  if (!rule.threshold) return '—';
  return formatValue(rule.threshold) + ' ' + t(rules[rule.kind as RuleKind].unit);
}

function Trend({ check }: { check: Check }) {
  const samples = check.samples.slice(-30);
  const values = samples.flatMap(sample => sample.value == null ? [] : [sample.value]);
  if (values.length < 2) return null;
  const max = Math.max(...values, 1);
  const min = Math.min(...values, 0);
  return <div className="inspection-trend" aria-label={t('指标趋势')}>
    {samples.map((sample, index) => <span key={index} data-status={sample.status}
      title={time(sample.at) + ' · ' + sampleText(sample)}
      style={{ height: sample.value == null ? '2px' : Math.max(4, (sample.value - min) / (max - min) * 100) + '%' }} />)}
  </div>;
}

const checkFilters = {
  all: '全部', attention: '待处理', alarm: '异常', offline: '离线', healthy: '健康', pending: '待采样',
};
type Filter = keyof typeof checkFilters;
function checkGroup(check: Check) {
  const state = readingState(check);
  if (state === 'stopped' || state === 'alarm') return 'alarm';
  if (state === 'healthy' || state === 'offline') return state;
  return 'pending';
}

export type InspectionRequest = { rule: service.InspectionRule; target: string; evidence: string; before: string; at?: string; threshold: string };

export default function InspectionCenter({ servers, active, onOpen, onAttentionChange, onPending, onAnalyze, onTerminal }: {
  onAnalyze?(request: InspectionRequest): void;
  onTerminal?(serverId: string): void;
  servers: ServerWithKeys[];
  active: boolean;
  onOpen(): void;
  onAttentionChange?(count: number): void;
  onPending?(items: InspectionRequest[]): void;
}) {
  const [state, setState] = useState<service.InspectionState>();
  const [background, setBackground] = useState<service.InspectionBackground>();
  const [profiles, setProfiles] = useState<service.DatabaseProfile[]>([]);
  const [tab, setTab] = useState<'checks' | 'events'>('checks');
  const [adding, setAdding] = useState(false);
  const [settings, setSettings] = useState(false);
  const [filter, setFilter] = useState<Filter>('all');
  const [search, setSearch] = useState('');
  const [serverFilter, setServerFilter] = useState('');
  const [kindFilter, setKindFilter] = useState('');
  const [editing, setEditing] = useState<service.InspectionRule>();
  const [formVersion, setFormVersion] = useState(0);
  const [testing, setTesting] = useState('');
  const [dense, setDense] = useState(() => {
    try { return localStorage.getItem('termferry.inspection-density') === 'compact'; } catch { return false; }
  });
  const [expanded, setExpanded] = useState('');
  const [grant, setGrant] = useState<Check>();
  const [result, setResult] = useState<{ id: string; sample: Sample }>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const toast = useToast();
  const confirm = useConfirmation();
  const seen = useRef<Set<string>>();
  const generation = useRef(0);
  const [permission, setPermission] = useState('');
  const [location, setLocation] = useState<inspectionnotify.Status>();
  const lastClick = useRef(0);
  const destination = useRef<HTMLElement>(null);

  const refresh = useCallback(async (notify = true) => {
    const request = ++generation.current;
    try {
      // Read history after the click so a concurrent commit cannot make the
      // newly selected record look expired.
      const delivery = await notificationStatus();
      if (request !== generation.current) return;
      setPermission(delivery.permission);
      const [next, worker] = await Promise.all([
        api.GetInspections(),
        typeof inspectionBackend()?.GetInspectionBackground === 'function' ? api.GetInspectionBackground() : undefined,
      ]);
      if (request !== generation.current) return;
      setBackground(worker);
      if (delivery.eventId && delivery.sequence > lastClick.current) {
        lastClick.current = delivery.sequence;
        setLocation(delivery);
        setTab('events');
        onOpen();
      }
      const previous = seen.current;
      seen.current = new Set(next.events.map(event => event.id));
      if (notify && previous) {
        const alerts = next.events.filter((event, i, events) => {
          if (event.ignored || previous.has(event.id)) return false;
          if (event.kind === 'data_resumed') {
            const following = events[i + 1];
            return following?.rule.id !== event.rule.id || following.sample.at !== event.sample.at ||
              !['alarm', 'recovered'].includes(following.kind);
          }
          return ['alarm', 'unavailable', 'recovered', 'repair_failed'].includes(event.kind);
        });
        const first = alerts[0];
        if (first) {
          const show = alerts.some(event => event.kind === 'repair_failed') ? toast.error
            : alerts.some(event => event.kind === 'alarm' || event.kind === 'unavailable') ? toast.warn : toast.success;
          show(alerts.length === 1 ? `${t(eventLabel[first.kind])} · ${t(rules[first.rule.kind as RuleKind].name)}`
            : t('有 {0} 条新巡检通知', alerts.length));
        }
      }
      setState(next);
    } catch (cause) {
      if (request === generation.current) setError(diagnostic(cause));
    }
  }, [onOpen, toast]);

  useEffect(() => {
    if (typeof inspectionBackend()?.GetInspections !== 'function') return;
    void refresh(false);
    const sync = () => void refresh();
    window.addEventListener('focus', sync);
    const timer = window.setInterval(sync, 15000);
    const runtime = (window as Window & { runtime?: { EventsOnMultiple?: unknown } }).runtime;
    const unsubscribe = runtime?.EventsOnMultiple ? EventsOn('inspection:changed', () => void refresh()) : undefined;
    return () => { ++generation.current; window.removeEventListener('focus', sync); window.clearInterval(timer); unsubscribe?.(); };
  }, [refresh]);

  useEffect(() => {
    if (!active || typeof inspectionBackend()?.GetInspections !== 'function') return;
    let mounted = true;
    void refresh();
    api.ListSavedDatabaseProfiles().then(profiles => {
      if (mounted) setProfiles(profiles ?? []);
    }).catch(cause => { if (mounted) setError(diagnostic(cause)); });
    return () => { mounted = false; };
  }, [active, refresh]);

  useEffect(() => {
    if (active && tab === 'events' && location) {
      destination.current?.focus({ preventScroll: true });
      destination.current?.scrollIntoView({ block: 'center' });
    }
  }, [active, tab, location]);

  async function update(operation: () => Promise<void>) {
    setBusy(true);
    setError('');
    try {
      await operation();
      await refresh();
    } catch (cause) {
      setError(diagnostic(cause));
    } finally {
      setBusy(false);
    }
  }

  function configure(action: 'enable' | 'disable' | 'uninstall') {
    void update(async () => {
      if (action !== 'disable' && !await confirm({
        title: t(action === 'enable' ? '启用后台巡检' : '卸载后台巡检'),
        message: t(action === 'enable'
          ? '将为当前用户添加登录启动项。退出桌面后，后台使用已保存的连接按计划只读采样和告警，不执行自动处置。'
          : '停止后台采样并移除登录启动项。保留桌面巡检配置和历史记录。'),
        actionLabel: t(action === 'enable' ? '启用' : '卸载'),
        danger: action === 'uninstall',
      })) return;
      try {
        await api.ConfigureInspectionBackground(action);
      } catch (cause) {
        await refresh(false);
        throw cause;
      }
    });
  }

  const checks = state?.checks ?? [];
  const unread = checks.filter(needsAttention).length;
  useEffect(() => onAttentionChange?.(unread), [onAttentionChange, unread]);
  const targetLabel = (rule: service.InspectionRule) => {
    const alias = servers.find(server => server.id === rule.serverId)?.alias ?? rule.serverId;
    const target = profiles.find(profile => profile.id === rule.target)?.name ?? rule.target;
    return [alias, target].filter(Boolean).join(' · ');
  };

  const matching = checks.filter(({ rule }) => (!serverFilter || rule.serverId === serverFilter)
    && (!kindFilter || rule.kind === kindFilter)
    && [targetLabel(rule), t(rules[rule.kind as RuleKind].name)].join(' ').toLowerCase().includes(search.trim().toLowerCase()));
  const groups = (key: Filter) => matching.filter(check => key === 'all' ||
    (key === 'attention' ? needsAttention(check) : checkGroup(check) === key));
  const visible = groups(filter).sort((a, b) => Number(needsAttention(b)) - Number(needsAttention(a)));

  function locate(id: string) {
    setSearch('');
    setKindFilter('');
    setServerFilter('');
    setFilter('all');
    setTab('checks');
    setSettings(false);
    setAdding(false);
    setExpanded(id);
    requestAnimationFrame(() => {
      const row = document.getElementById('inspection-' + id);
      row?.focus({ preventScroll: true });
      row?.scrollIntoView?.({ block: 'nearest' });
    });
  }

  function analysisRequest(check: Check): InspectionRequest {
    const { rule, samples } = check;
    const target = targetLabel(rule);
    const before = samples.length ? sampleText(samples[samples.length - 1]) : t('等待采样');
    const evidence = [target, t(rules[rule.kind as RuleKind].name), t('阈值') + ' ' + thresholdText(rule),
      ...samples.slice(-8).map(sample => time(sample.at) + ' · ' + t(status[sample.status]) + ' · ' + sampleText(sample))].join('\n');
    return { rule, target, evidence, before, at: samples.at(-1)?.at, threshold: thresholdText(rule) };
  }

  useEffect(() => {
    if (state && onPending) onPending(state.checks.filter(needsAttention).map(analysisRequest));
  }, [state, servers, profiles, onPending]);

  const [showFilters, setShowFilters] = useState(false);
  const filterCount = Number(!!serverFilter) + Number(!!kindFilter);
  function resetFilters() {
    setFilter('all');
    setSearch('');
    setServerFilter('');
    setKindFilter('');
  }

  return <div className="ops-page inspection-page" hidden={!active} data-dense={dense}>
    <header className="ops-page-heading">
      <h1>{t('巡检')}</h1>
      <div className="inspection-actions">
        <button type="button" className="btn btn-ghost" aria-expanded={tab === 'checks' && settings} onClick={() => {
          setSettings(tab !== 'checks' || !settings);
          setAdding(false);
          setTab('checks');
        }}>{t('巡检设置')}</button>
        <button type="button" className="btn btn-primary" disabled={busy}
          aria-expanded={tab === 'checks' && adding} onClick={() => {
            setAdding(tab !== 'checks' || !adding);
            setSettings(false);
            setTab('checks');
          }}>{!adding && <OpsIcon name="plus" />}{t(tab === 'checks' && adding ? '收起配置' : '添加巡检')}</button>
      </div>
    </header>
    <div className="ops-page-tabs" aria-label={t('巡检')}>
      <button type="button" aria-pressed={tab === 'checks'} onClick={() => setTab('checks')}>
        {t('巡检项目')} <span>{checks.length}</span>
      </button>
      <button type="button" aria-pressed={tab === 'events'} onClick={() => setTab('events')}>
        {t('通知记录')} <span>{state?.events.length ?? 0}</span>
      </button>
    </div>
    <div className="inspection-body">
      {error && <p role="alert">{error}</p>}
      {permission && <div className="inspection-delivery" role="status" data-permission={permission}>
        <span>{t(deliveryText[permission] ?? deliveryText.unavailable)}</span>
        {permission === 'prompt' && <button type="button" className="btn btn-ghost" disabled={busy}
          onClick={() => void update(() => api.RequestInspectionNotifications())}>{t('允许系统通知')}</button>}
      </div>}
      <div className="inspection-body-content" hidden={tab !== 'checks'}>
        {settings && <section className="inspection-options" aria-label={t('巡检设置')}>
          <label className="inspection-toggle">
            <input type="checkbox" checked={state?.autoRepair ?? false} disabled={!state || busy}
              onChange={event => { const enabled = event.target.checked; void update(() => api.SetInspectionAutoRepair(enabled)); }} />
            {t('启用预授权处置')}
          </label>
          <p className="inspection-muted">{t('仅桌面运行期间可执行有效的预授权处置。后台只采样和告警。')}</p>
          {background && <div className="inspection-toolbar">
            <span role="status">{t(background.enabled
              ? background.running ? '后台巡检已启用' : '后台巡检未运行'
              : background.installed ? '后台巡检已停用' : '仅桌面巡检')}</span>
            <div className="inspection-actions">
              {(!background.enabled || !background.running) &&
                <button type="button" className="btn btn-ghost" disabled={busy}
                  onClick={() => configure('enable')}>{t('启用后台巡检')}</button>}
              {background.enabled && <button type="button" className="btn btn-ghost" disabled={busy}
                onClick={() => configure('disable')}>{t('停用后台巡检')}</button>}
              {background.installed && <button type="button" className="btn btn-danger-ghost" disabled={busy}
                onClick={() => configure('uninstall')}>{t('卸载后台巡检')}</button>}
            </div>
          </div>}
        </section>}
        <div hidden={!adding}>
          <InspectionForm key={formVersion} servers={servers} profiles={profiles} busy={busy} onSave={batch => update(async () => {
            if (batch.length > 1) await api.AddInspections(batch);
            else await api.AddInspection(batch[0]);
            setFormVersion(value => value + 1);
            setAdding(false);
            setFilter('all');
            setKindFilter('');
            setServerFilter('');
            setSearch('');
          })} />
        </div>
        <section aria-label={t('巡检项目')} className="inspection-list">
          {!!checks.length && <>
            <div className="inspection-filter" role="group" aria-label={t('巡检状态')}>
              {(Object.keys(checkFilters) as Filter[]).map(key => <button key={key} type="button" aria-pressed={filter === key}
                data-attention={key === 'attention' && unread > 0} onClick={() => setFilter(key)}>
                {t(checkFilters[key])} <span>{groups(key).length}</span>
              </button>)}
            </div>
            <div className="inspection-toolbar">
              <label className="ops-search">
                <OpsIcon name="search" />
                <input type="search" className="input" aria-label={t('搜索巡检')} placeholder={t('搜索服务器或巡检项目')}
                  value={search} onChange={event => setSearch(event.target.value)} />
              </label>
              <button type="button" className="btn btn-ghost" aria-expanded={showFilters}
                onClick={() => setShowFilters(value => !value)}>
                <OpsIcon name="filter" />{t('筛选')}{filterCount > 0 && ' · ' + filterCount}
              </button>
              <button type="button" className="btn btn-ghost" aria-pressed={dense} onClick={() => {
                try { localStorage.setItem('termferry.inspection-density', dense ? 'normal' : 'compact'); } catch {}
                setDense(!dense);
              }} ><OpsIcon name="list" />{t('紧凑')}</button>
              {(!!search || filterCount > 0 || filter !== 'all') &&
                <button type="button" className="btn btn-ghost" onClick={resetFilters}>{t('重置筛选')}</button>}
            </div>
            {showFilters && <div className="inspection-filters">
              <Dropdown aria-label={t('筛选服务器')} value={serverFilter} onValueChange={setServerFilter}>
                <option value="">{t('全部服务器')}</option>
                {servers.filter(server => checks.some(check => check.rule.serverId === server.id))
                  .map(server => <option key={server.id} value={server.id}>{server.alias}</option>)}
              </Dropdown>
              <Dropdown aria-label={t('筛选巡检类型')} value={kindFilter} onValueChange={setKindFilter}>
                <option value="">{t('全部类型')}</option>
                {Object.entries(rules).map(([key, rule]) => <option key={key} value={key}>{t(rule.name)}</option>)}
              </Dropdown>
            </div>}
          </>}
          {!visible.length && <div className="ops-empty" role="status">{t(!state ? '加载中…'
            : checks.length ? '没有符合筛选条件的巡检' : '还没有配置巡检。')}</div>}
          {!!visible.length && <div className="inspection-columns inspection-labels" aria-hidden="true">
            {['服务器 / 目标', '当前值', '阈值', '状态', '最近采样', '操作'].map(label => <span key={label}>{t(label)}</span>)}
          </div>}
          {visible.map(check => {
            const { rule, samples } = check;
            const latest = samples.at(-1);
            const reading = readingState(check);
            const currentStatus = reading === 'stale' ? '过期样本' : status[reading] ?? '等待采样';
            const attention = needsAttention(check);
            const incident = check.open ?? check.gap;
            const opened = expanded === rule.id;
            const measured = latest?.value != null && valueUnit[latest.detail]
              ? formatValue(latest.value) + ' ' + t(valueUnit[latest.detail]) : latest && sampleText(latest);
            return <article className="inspection-card inspection-check" id={'inspection-' + rule.id}
              key={rule.id} data-attention={attention} data-reading={reading} tabIndex={-1}>
              <div className="inspection-columns inspection-reading">
                <button type="button" className="inspection-name" title={targetLabel(rule)} aria-expanded={opened}
                  onClick={() => setExpanded(opened ? '' : rule.id)}>
                  <OpsIcon name={rule.kind === 'disk' ? 'disk' : rule.kind === 'database' || rule.kind === 'backup' ? 'backup' : 'pulse'} size={20} />
                  <span>{targetLabel(rule)}<small>{t(rules[rule.kind as RuleKind].name)}</small></span>
                </button>
                <div className="inspection-value" title={latest && sampleText(latest)}>
                  <strong>{measured || '—'}</strong>
                  {latest?.detail === 'disk_percent' && latest.value != null &&
                    <span className="inspection-meter" aria-hidden="true">
                      <span style={{ width: Math.max(0, Math.min(100, latest.value)) + '%' }} />
                      {!!rule.threshold && <i style={{ left: rule.threshold + '%' }} />}
                    </span>}
                </div>
                <span className="inspection-limit" data-label={t('阈值')}>
                  {rule.kind === 'disk' ? '≥ ' : rule.kind === 'certificate' ? '≤ ' : ''}{thresholdText(rule)}
                </span>
                <div><span className="inspection-status" data-status={reading}>{t(currentStatus)}</span>
                  {incident && !attention && <small>{t('已忽略')}</small>}</div>
                {latest ? <OperationTime value={latest.at} /> : <span>—</span>}
                <div className="inspection-actions">
                  <button type="button" className="btn btn-ghost btn-sm" disabled={busy} onClick={() => void update(async () => {
                    setTesting(rule.id);
                    setResult(undefined);
                    try {
                      const sample = await api.DiagnoseInspection(rule.id);
                      setResult({ id: rule.id, sample });
                    } finally { setTesting(''); }
                  })}>{t(testing === rule.id ? '复测中…' : '立即复测')}</button>
                  {onAnalyze && <button type="button" className={'btn btn-sm ' + (attention ? 'btn-primary' : 'btn-ghost')}
                    onClick={() => onAnalyze(analysisRequest(check))}><OpsIcon name="ai" />{t('AI 分析')}</button>}
                  <button type="button" className="btn btn-ghost btn-sm" aria-expanded={opened}
                    onClick={() => setExpanded(opened ? '' : rule.id)}>{t(opened ? '收起' : '详情')}</button>
                </div>
              </div>
              {result?.id === rule.id && <p role="status">{t('只读复测')} · {time(result.sample.at)} · {t(status[result.sample.status])} · {sampleText(result.sample)}</p>}
              {opened && <div className="inspection-expanded">
                <strong>{targetLabel(rule)}</strong>
                {latest && <p>{time(latest.at)} · {sampleText(latest)} · {t('预计下次采样')} {time(new Date(Date.parse(latest.at) + rule.intervalMinutes * 60000).toISOString())}</p>}
                {incident && <p>{t('首次发现')} {time(incident.sample.at)} · {t('持续')} {duration(Math.max(0, Date.now() - Date.parse(incident.sample.at)) / 1000)}</p>}
                <Trend check={check} />
              {check.open && latest?.status !== 'alarm' && latest?.status !== 'stopped' &&
                <p className="inspection-muted">{t('待确认恢复')} · {sampleText(check.open.sample)}</p>}
              {check.grant && <p className="inspection-muted">
                {t(check.grant.paused ? '授权已暂停' : Date.parse(check.grant.expiresAt) <= Date.now() ? '授权已过期' : '已授权启动此容器')}
                {' · '}{t('每 {0} 分钟至多一次', check.grant.cooldownMinutes)}{' · '}{t('到期 {0}', time(check.grant.expiresAt))}
              </p>}
              <div className="inspection-actions">
                {rule.serverId && onTerminal && <button type="button" className="btn btn-ghost" onClick={() => onTerminal(rule.serverId)}>{t('打开终端')}</button>}
                <button type="button" className="btn btn-ghost" disabled={busy || check.pending || !!check.grant}
                  title={check.grant ? t('请等待处置结束并撤销预授权后再编辑') : undefined}
                  onClick={() => setEditing(editing?.id === rule.id ? undefined : rule)}>{t('编辑规则')}</button>
                {attention &&
                  <button type="button" className="btn btn-ghost" disabled={busy} onClick={() => void update(async () => {
                    for (const event of [check.open, check.gap]) {
                      if (event && !event.ignored) await api.IgnoreInspectionEvent(event.id);
                    }
                  })}>{t('忽略当前通知')}</button>}
                {check.rule.kind === 'container' && <button type="button" className="btn btn-ghost" disabled={busy || check.pending}
                  onClick={() => setGrant(grant?.rule.id === check.rule.id ? undefined : check)}>{t('预授权启动')}</button>}
                {check.grant && <button type="button" className="btn btn-ghost" disabled={busy}
                  onClick={() => void update(() => api.RevokeInspectionStart(check.rule.id))}>{t('撤销授权')}</button>}
                <ActionMenu label={t('更多操作')}>
                <button type="button" className="btn btn-danger-ghost" disabled={busy}
                  onClick={() => void update(async () => {
                    if (await confirm({ title: t('移除巡检'), message: targetLabel(check.rule), actionLabel: t('移除'), danger: true })) {
                      await api.RemoveInspection(check.rule.id);
                    }
                  })}>{t('移除')}</button></ActionMenu>
              </div>
              {editing?.id === rule.id && <form className="inspection-form" onSubmit={event => {
                event.preventDefault();
                const data = new FormData(event.currentTarget);
                void update(async () => {
                  await api.EditInspection(editing, Number(data.get('minutes')), Number(data.get('threshold')));
                  setEditing(undefined);
                });
              }}>
                <div className="inspection-fields">
                  <label>{t('采样间隔（分钟）')}<input className="input" required type="number" name="minutes" min={1} max={1440} defaultValue={editing.intervalMinutes} /></label>
                  {!!editing.threshold && <label>{t('阈值')}<input className="input" required type="number" name="threshold" min={1} defaultValue={editing.threshold} /></label>}
                </div>
                <button className="btn btn-primary" disabled={busy}>{t('保存规则')}</button>
              </form>}
              <details><summary>{t('采样记录')} · {samples.length}</summary><ol className="inspection-history">
                {check.samples.slice().reverse().map((sample, index) =>
                  <li key={index}>{time(sample.at)} · {t(status[sample.status])} · {sampleText(sample)}</li>)}
              </ol></details>
              {grant?.rule.id === check.rule.id && <GrantForm key={check.rule.id} busy={busy} target={targetLabel(check.rule)}
                onSubmit={(cooldown, expiry) => update(async () => {
                  if (await confirm({
                    title: t('确认预授权启动容器'),
                    message: [targetLabel(check.rule), t('每 {0} 分钟至多一次', cooldown), t('授权将在 {0} 分钟后失效', expiry)].join('\n'),
                    actionLabel: t('授权启动'), danger: true,
                  })) {
                    await api.AuthorizeInspectionStart(check.rule.id, cooldown, expiry);
                    setGrant(undefined);
                  }
                })} />}
              </div>}
            </article>;
          })}
        </section>
        </div>
        {tab === 'events' && <section aria-label={t('通知记录')} className="inspection-list">
          {!state?.events.length && !location && <div className="ops-empty">{t('暂无巡检通知。')}</div>}
          {location && !state?.events.some(event => event.id === location.eventId) &&
            <article className="inspection-card" tabIndex={-1} ref={destination}>{t('该通知已不在巡检记录中。')}</article>}
          {state?.events.slice().reverse().map(event => <article className="inspection-card" key={event.id}
            ref={location?.eventId === event.id ? destination : undefined} tabIndex={-1}
            aria-current={location?.eventId === event.id ? 'true' : undefined}>
            <strong>{t(eventLabel[event.kind] ?? event.kind)}</strong>
            {event.ignored && <span className="inspection-muted"> · {t('已忽略')}</span>}
            <p className="inspection-target">{targetLabel(event.rule)}</p>
            <p className="inspection-muted">{time(event.sample.at)} · {sampleText(event.sample)}</p>
            {checks.some(check => check.rule.id === event.rule.id) && <button type="button" className="btn btn-sm btn-ghost"
              onClick={() => locate(event.rule.id)}>{t('定位巡检项目')}</button>}
          </article>)}
        </section>}
    </div>
  </div>;
}

function InspectionForm({ servers, profiles, busy, onSave }: {
  servers: ServerWithKeys[];
  profiles: service.DatabaseProfile[];
  busy: boolean;
  onSave(batch: service.InspectionRule[]): Promise<void>;
}) {
  const id = useId();
  const [kind, setKind] = useState<RuleKind>('disk');
  const [serverId, setServerId] = useState('');
  const [target, setTarget] = useState('/');
  const [minutes, setMinutes] = useState(5);
  const [threshold, setThreshold] = useState<number>(rules.disk.threshold);
  const [batchHosts, setBatchHosts] = useState<string[]>([]);
  const [template, setTemplate] = useState(false);
  const hostBased = ['disk', 'growth', 'container'].includes(kind);
  const hasProfile = kind === 'database' || kind === 'backup';
  const profileOptions = profiles;
  const selectedProfile = profileOptions.find(profile => profile.id === target);
  const targetName = kind === 'container' ? '完整容器 ID' : kind === 'growth' ? '挂载点或 memory'
    : kind === 'disk' ? '挂载点' : 'HTTPS 地址';
  function submit(event: FormEvent) {
    event.preventDefault();
    if ((hostBased && !serverId) || (hasProfile && !selectedProfile)) return;
    const hosts = hostBased ? [...new Set([serverId, ...batchHosts])] : [selectedProfile?.serverId ?? ''];
    const batch = hosts.flatMap(host => {
      const items: service.InspectionRule[] = [{ id: '', kind, serverId: host, target, intervalMinutes: minutes, threshold }];
      if (template && kind === 'disk') items.push({ id: '', kind: 'growth', serverId: host, target: 'memory',
        intervalMinutes: minutes, threshold: rules.growth.threshold });
      if (template && kind === 'certificate') items.push({ id: '', kind: 'latency', serverId: '', target,
        intervalMinutes: minutes, threshold: rules.latency.threshold });
      return items;
    });
    void onSave(batch);
  }
  return <form className="inspection-form" onSubmit={submit}>
    <label htmlFor={id + '-kind'}>{t('巡检类型')}</label>
    <Dropdown id={id + '-kind'} value={kind} onValueChange={value => {
      const next = value as RuleKind;
      setKind(next);
      setTemplate(false);
      setBatchHosts([]);
      setTarget(next === 'disk' ? '/' : next === 'growth' ? 'memory' : '');
      setThreshold(rules[next].threshold);
    }}>{Object.entries(rules).map(([key, rule]) => <option value={key} key={key}>{t(rule.name)}</option>)}</Dropdown>
    {hostBased && <>
      <label htmlFor={id + '-server'}>{t('服务器')}</label>
      <Dropdown id={id + '-server'} required value={serverId} onValueChange={setServerId}>
        <option value="">{t('请选择服务器')}</option>
        {servers.map(server => <option key={server.id} value={server.id}>{server.alias}</option>)}
      </Dropdown>
      <ActionMenu label={t('批量添加服务器') + ' · ' + batchHosts.filter(host => host !== serverId).length}>
        <div className="inspection-hosts">{servers.filter(server => server.id !== serverId).map(server =>
          <label key={server.id}><input type="checkbox" checked={batchHosts.includes(server.id)}
            onChange={event => setBatchHosts(event.target.checked ? [...batchHosts, server.id] : batchHosts.filter(id => id !== server.id))} /> {server.alias}</label>)}</div>
      </ActionMenu>
    </>}
    {(kind === 'disk' || kind === 'certificate') && <label><input type="checkbox" checked={template}
      onChange={event => setTemplate(event.target.checked)} /> {t(kind === 'disk'
        ? '主机模板，同时巡检内存增长（25%）' : 'HTTPS 模板，同时巡检服务耗时（1000 ms）')}</label>}
    <label htmlFor={id + '-target'}>{t(hasProfile ? '数据库连接' : targetName)}</label>
    {hasProfile ? <Dropdown id={id + '-target'} required value={target} onValueChange={setTarget}>
      <option value="">{t('请选择数据库连接')}</option>
      {profileOptions.map(profile => <option key={profile.id} value={profile.id}>
        {profile.name || profile.database || profile.host}
      </option>)}
    </Dropdown> : <input id={id + '-target'} className="input" type={hostBased ? 'text' : 'url'} required value={target}
      pattern={kind === 'container' ? '[0-9a-f]{64}' : undefined} onChange={event => setTarget(event.target.value)} />}
    <div className="inspection-fields">
      <label>{t('采样间隔（分钟）')}<input className="input" type="number" min={1} max={1440} required value={minutes}
        onChange={event => setMinutes(Number(event.target.value))} /></label>
      {!hasProfile && <label>{t('阈值')} ({t(rules[kind].unit)})<input className="input" type="number" min={1} required value={threshold}
        onChange={event => setThreshold(Number(event.target.value))} /></label>}
    </div>
    <button className="btn btn-primary" type="submit" disabled={busy}>{t('保存巡检')}</button>
  </form>;
}

function GrantForm({ target, busy, onSubmit }: {
  target: string;
  busy: boolean;
  onSubmit(cooldown: number, expiry: number): Promise<void>;
}) {
  const [cooldown, setCooldown] = useState(30);
  const [expiry, setExpiry] = useState(60);
  return <form className="inspection-form" onSubmit={event => { event.preventDefault(); void onSubmit(cooldown, expiry); }}>
    <strong>{t('启动已退出的容器')}</strong>
    <p className="inspection-target">{target}</p>
    <div className="inspection-fields">
      <label>{t('最短执行间隔（分钟）')}<input className="input" type="number" min={5} max={1440} required value={cooldown}
        onChange={event => setCooldown(Number(event.target.value))} /></label>
      <label>{t('有效期（分钟）')}<input className="input" type="number" min={5} max={1440} required value={expiry}
        onChange={event => setExpiry(Number(event.target.value))} /></label>
    </div>
    <button className="btn btn-primary" type="submit" disabled={busy}>{t('确认授权范围')}</button>
  </form>;
}
