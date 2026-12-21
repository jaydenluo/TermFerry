import { useEffect, useLayoutEffect, useRef, useState } from 'react';
import {
  ListSavedDatabaseProfiles, FileSyncProgress, ListDatabaseBackupJobs, ListFileSyncTasks, ListWorkspaceTransfers,
} from '../../wailsjs/go/main/App';
import type { filesync, workspace, service } from '../../wailsjs/go/models';
import { WorkspaceAI } from '../api';
import type { WorkspaceAIGrant, WorkspaceAITask } from '../api';
import { diagnostic, t } from '../i18n';
import { AgentTaskCenter, agentTaskStatus } from '../workspace/AgentTaskCenter';
import type { DiagnosticAction } from '../workspace/diagnosticEvidence';
import TransferQueuePanel from '../workspace/TransferQueuePanel';
import { bytes } from '../workspace/WorkspaceMonitor';
import { OpsIcon } from './OpsIcon';
import { copyMenuText } from './ContextMenu';
import { duration, OperationTime } from './OperationTime';
import './GlobalTaskCenter.css';

const categories = {
  ai: 'AI 执行',
  transfer: '文件传输',
  sync: '文件同步',
  backup: '数据库备份',
} as const;
type Kind = keyof typeof categories;
type Task = {
  key: string;
  title: string;
  status: string;
  time?: string;
  target?: string;
} & (
  | { kind: 'ai'; task: WorkspaceAITask }
  | { kind: 'transfer'; job: workspace.WorkspaceTransfer }
  | { kind: 'sync'; taskId: string; progress?: filesync.Progress }
  | { kind: 'backup'; job: service.DatabaseBackupJob }
);
type Source<T> = { data?: T; error?: string };
const statusFilters = [
  { value: 'all', label: '全部状态' },
  { value: 0, label: '等待审批' },
  { value: 1, label: '运行中' },
  { value: 2, label: '失败及中断' },
  { value: 4, label: '已完成' },
] as const;

const statusGroups: Record<string, number> = {
  waiting_approval: 0,
  running: 1, cancelling: 1, remote_running: 1,
  failed: 2, interrupted: 2, missed: 2, recovery_required: 2, unknown: 2,
  queued: 3, paused: 3, cancel_pending: 3, plan_changed: 3,
};
const statuses: Record<string, string> = {
  queued: '等待传输', running: '运行中', cancelling: '正在取消…',
  completed: '已完成', success: '已完成', succeeded: '已完成',
  cancelled: '已取消', canceled: '已取消', failed: '失败', missed: '已错过', paused: '已暂停',
};

function useTaskSource<T>(read: () => Promise<T>, interval: number, enabled: boolean, revision: number) {
  const [source, setSource] = useState<Source<T>>({});
  useEffect(() => {
    if (!enabled) return;
    let alive = true;
    let timer: number;
    async function refresh() {
      try {
        const data = await read();
        if (alive) setSource({ data });
      } catch (error) {
        if (alive) setSource(current => ({ ...current, error: diagnostic(error) }));
      } finally {
        if (alive) timer = window.setTimeout(refresh, interval);
      }
    }
    void refresh();
    return () => { alive = false; window.clearTimeout(timer); };
  }, [read, interval, enabled, revision]);
  return source;
}

function priority(status: string) {
  return statusGroups[status] ?? 4;
}

function timestamp(time?: string) {
  const parsed = Date.parse(time ?? '');
  return Number.isFinite(parsed) && parsed > 0 ? parsed : 0;
}

function matchesStatus(task: Task, filter: number) {
  return filter === 4 ? ['completed', 'success', 'succeeded'].includes(task.status) : priority(task.status) === filter;
}

function taskStatus(task: Task) {
  return task.kind === 'ai' ? agentTaskStatus(task.status) : t(statuses[task.status] ?? task.status);
}

function taskError(task: Task) {
  switch (task.kind) {
    case 'backup': return task.job.error;
    case 'transfer': return task.job.error;
    case 'sync': return task.progress?.errors?.join('\n');
    case 'ai': return task.task.result?.reason || task.task.steps?.find(step => step.evidence?.error)?.evidence?.error;
  }
}

function taskProgress(task: Task) {
  if (priority(task.status) !== 1) return;
  if (task.kind === 'transfer') {
    const { total, bytes: done, rate } = task.job;
    return { total, done, text: [bytes(done), total > 0 && '/ ' + bytes(total),
      rate > 0 && bytes(rate) + '/s', rate > 0 && total > done && t('剩余约 {0}', duration((total - done) / rate))].filter(Boolean).join(' ') };
  }
  if (task.kind === 'sync' && task.progress) {
    const { completed, total } = task.progress;
    return { total, done: completed, text: t('已处理 {0}/{1} 项', completed, total) };
  }
  if (task.kind === 'ai') {
    const steps = task.task.steps ?? [];
    const done = steps.filter(step => step.status === 'succeeded').length;
    return { done, total: Math.max(steps.length, task.task.plan?.length ?? 0),
      text: steps.find(step => step.status === 'running')?.name || t('完成步骤') + ' ' + done };
  }
}

export default function GlobalTaskCenter({ grants, onNavigate, onTransfer, onSync, onBackup, active = true,
  servers = [], onAttention, target, reviews }: {
  active?: boolean;
  servers?: { id: string; alias: string }[];
  target?: { id: string };
  onAttention?(count: number): void;
  reviews?: Record<string, string>;
  grants: WorkspaceAIGrant[];
  onNavigate(action: DiagnosticAction): boolean;
  onTransfer(job: workspace.WorkspaceTransfer): boolean;
  onSync(taskId: string, runId?: string): void;
  onBackup(jobId: string): void;
}) {
  const [revision, setRevision] = useState(0);
  const [query, setQuery] = useState('');
  const [copyStatus, setCopyStatus] = useState('');
  const ai = useTaskSource(WorkspaceAI.tasks, active ? 1000 : 8000, active || !!onAttention, revision);
  const transfer = useTaskSource(ListWorkspaceTransfers, 1000, active, revision);
  const sync = useTaskSource(FileSyncProgress, 1000, active, revision);
  const syncTasks = useTaskSource(ListFileSyncTasks, 4000, active, revision);
  const backup = useTaskSource(ListDatabaseBackupJobs, 5000, active, revision);
  const profiles = useTaskSource(ListSavedDatabaseProfiles, 30000, active, revision);
  const serverName = (id: string) => servers.find(server => server.id === id)?.alias || id;
  const profileName = (id: string) => {
    const profile = profiles.data?.find(item => item.id === id);
    return profile ? [serverName(profile.serverId), profile.name || profile.host].filter(Boolean).join(' · ') : id;
  };
  useEffect(() => {
    if (ai.data) onAttention?.(ai.data.filter(task => task.status === 'waiting_approval').length);
  }, [ai.data, onAttention]);
  const [category, setCategory] = useState<Kind | 'all'>('all');
  const [statusFilter, setStatusFilter] = useState<typeof statusFilters[number]['value']>('all');
  const [detail, setDetail] = useState<string>();
  const [transferUnavailable, setTransferUnavailable] = useState('');
  const list = useRef<HTMLUListElement>(null);
  const detailPanel = useRef<HTMLElement>(null);
  const returnRow = useRef<HTMLButtonElement>();
  const progress = sync.data;
  const tasks: Task[] = [
    ...(ai.data ?? []).map((task): Task => ({
      kind: 'ai', key: 'ai:' + task.id, title: task.goal, status: task.status, task,
      time: task.log?.at(-1)?.at,
      target: [...new Set(task.selections?.map(item => item.connectionId ? profileName(item.connectionId)
        : [serverName(item.serverId), item.account].filter(Boolean).join(' · ')))].join(' / '),
    })),
    ...(transfer.data ?? []).map((job): Task => ({
      kind: 'transfer', key: 'transfer:' + job.id,
      title: (job.direction === 'upload' ? job.localPath : job.remotePath).split(/[\\/]/).filter(Boolean).at(-1) ?? job.remotePath,
      status: job.status, time: job.updatedAt, job, target: job.server,
    })),
    ...(syncTasks.data ?? []).filter(task => task.lastRun && task.lastResult && task.id !== progress?.taskId).map((task): Task => ({
      kind: 'sync', key: 'sync:' + task.id, title: task.name, status: task.lastResult, time: task.lastRun,
      taskId: task.id, target: [task.left?.serverId, task.right?.serverId].filter(Boolean).map(serverName).join(' · '),
    })),
    ...(backup.data ?? []).filter(job => job.kind === 'backup').map((job): Task => ({
      kind: 'backup', key: 'backup:' + job.id, title: job.presetName || job.database || job.path || t('数据库备份'),
      target: [profileName(job.profileId), job.database !== job.presetName && job.presetName && job.database].filter(Boolean).join(' · '),
      status: job.status, time: timestamp(job.finishedAt) ? job.finishedAt : job.startedAt, job,
    })),
  ];
  if (progress?.id && progress.state) {
    const config = (syncTasks.data ?? []).find(task => task.id === progress.taskId);
    tasks.push({
      kind: 'sync', key: 'sync:' + (progress.taskId || progress.id), title: config?.name || t('文件同步'),
      status: progress.paused && progress.state === 'running' ? 'paused' : progress.state,
      time: progress.state !== 'running' ? config?.lastRun : undefined, taskId: config?.id ?? '',
      progress, target: config && [config.left?.serverId, config.right?.serverId].filter(Boolean).map(serverName).join(' · '),
    });
  }
  tasks.sort((a, b) => priority(a.status) - priority(b.status)
    || timestamp(b.time) - timestamp(a.time) || a.key.localeCompare(b.key));
  const sources = { ai, transfer, sync, backup };
  const categorized = tasks.filter(task => (category === 'all' || task.kind === category)
    && [task.title, task.target, task.kind === 'backup' && task.job.profileId, task.key].join(' ').toLowerCase().includes(query.trim().toLowerCase()));
  const visible = statusFilter === 'all' ? categorized : categorized.filter(task => matchesStatus(task, statusFilter));
  const selected = detail ? tasks.find(task => task.key === detail) : undefined;
  const errors = (Object.keys(sources) as Kind[])
    .filter(kind => kind === category || category === 'all')
    .map(kind => ({ kind, error: sources[kind].error || (kind === 'sync' ? syncTasks.error : undefined) }))
    .filter(({ error }) => !!error);
  const loading = (Object.keys(sources) as Kind[]).some(kind => (category === 'all' || kind === category)
    && sources[kind].data === undefined && sources[kind].error === undefined)
    || ((category === 'all' || category === 'sync') && syncTasks.data === undefined && syncTasks.error === undefined);

  const selectedKey = selected?.key;
  const errorText = selected && taskError(selected);
  const page = useRef<HTMLElement>(null);
  const scroll = useRef(0);
  useEffect(() => {
    if (!target) return;
    setQuery('');
    setCategory('all');
    setStatusFilter('all');
    setDetail('ai:' + target.id);
  }, [target]);

  useLayoutEffect(() => {
    if (!active || !page.current) return;
    if (!selectedKey) {
      page.current.scrollTop = scroll.current;
      return;
    }
    page.current.scrollTop = 0;
    if (list.current?.getClientRects().length) {
      list.current.querySelector<HTMLElement>('[aria-pressed=true]')?.scrollIntoView?.({ block: 'nearest' });
    } else {
      detailPanel.current?.focus({ preventScroll: true });
      detailPanel.current?.scrollIntoView?.({ block: 'nearest' });
    }
  }, [active, selectedKey]);

  useEffect(() => setCopyStatus(''), [selectedKey, errorText]);

  function clearFilters() {
    setQuery('');
    setCategory('all');
    setStatusFilter('all');
    setDetail(undefined);
  }

  function closeDetail() {
    setDetail(undefined);
    window.requestAnimationFrame(() => returnRow.current?.focus());
  }

  return <section className="ops-page task-page" data-detail={!!selected} hidden={!active} ref={page}
    onScroll={event => { if (!selectedKey && active) scroll.current = event.currentTarget.scrollTop; }} aria-labelledby="task-page-title">
    <header className="ops-page-heading">
      <h1 id="task-page-title">{t('任务中心')}</h1>
      <div className="task-search">
        <label className="ops-search">
          <OpsIcon name="search" />
          <input className="input" type="search" aria-label={t('搜索任务')} placeholder={t('搜索任务、服务器或连接')}
            value={query} onChange={event => { setQuery(event.target.value); setDetail(undefined); }} />
        </label>
        <button type="button" className="btn btn-ghost" onClick={() => setRevision(value => value + 1)}><OpsIcon name="sync" />{t('刷新')}</button>
      </div>
      {selected && <button type="button" className="btn btn-ghost" onClick={closeDetail}><OpsIcon name="back" />{t('返回任务列表')}</button>}
    </header>
    <div className="task-page-filters">
      <div className="ops-page-tabs" role="group" aria-label={t('任务类型')}>
        <button type="button" aria-pressed={category === 'all'} onClick={() => { setCategory('all'); setDetail(undefined); }}>{t('全部类型')}</button>
        {(Object.keys(categories) as Kind[]).map(kind => <button type="button" key={kind} aria-pressed={category === kind}
          onClick={() => { setCategory(kind); setDetail(undefined); }}>{t(categories[kind])}</button>)}
      </div>
      <div className="task-status-filters" role="group" aria-label={t('任务状态')}>
        {statusFilters.map(({ value, label }) => <button type="button" key={value} data-priority={value}
          aria-pressed={statusFilter === value} onClick={() => { setStatusFilter(value); setDetail(undefined); }}>
          {t(label)}
          <span>{value === 'all' ? categorized.length : categorized.filter(task => matchesStatus(task, value)).length}</span>
        </button>)}
      </div>
    </div>
    {errors.map(({ kind, error }) => <p key={kind} className="alert alert-error task-page-error" role="alert">
      {t('无法读取{0}任务', t(categories[kind]))} · {error}
    </p>)}
    <div className="task-page-layout" data-selected={!!selected}>
      {!visible.length && <div className="ops-empty task-page-empty" role="status">
        <OpsIcon name="list" size={26} />
        <strong>{t(loading ? '加载中…' : errors.length ? '暂无可显示的任务' : tasks.length ? '没有符合筛选条件的任务' : '暂无执行任务')}</strong>
        {!loading && !errors.length && (tasks.length
          ? <button type="button" className="btn btn-ghost" onClick={clearFilters}>{t('重置筛选')}</button>
          : <span>{t('AI 执行、文件传输、同步和数据库备份会显示在这里。')}</span>)}
      </div>}
      {!!visible.length && <ul className="task-page-list" ref={list} aria-label={t('任务列表')}>
        {visible.map(task => {
          const progress = taskProgress(task);
          const preview = !selected && priority(task.status) === 2 ? taskError(task) : undefined;
          return <li key={task.key}>
          <button type="button" className="task-page-row" aria-pressed={task.key === selected?.key}
            data-priority={priority(task.status)} onClick={event => {
              returnRow.current = event.currentTarget;
              setDetail(task.key);
              setTransferUnavailable('');
            }}>
            <OpsIcon name={task.kind} size={19} />
            <span className="task-page-name">
              <strong>{task.title}</strong>
              <span className="task-page-context">{t(categories[task.kind])}
                {task.target && ' · ' + task.target}</span>
              {preview && <span className="task-error-preview">{diagnostic(preview)}</span>}
              {progress && <span className="task-live"><progress max={progress.total || undefined}
                value={progress.total ? progress.done : undefined} />{progress.text}</span>}
            </span>
            <span className="task-page-state" data-priority={priority(task.status)}>{taskStatus(task)}</span>
            {timestamp(task.time) > 0 && <OperationTime value={task.time!} />}
          </button>
        </li>;
        })}
      </ul>}
      {selected && <section className="task-page-detail" ref={detailPanel} aria-label={t('任务详情')} tabIndex={-1}>
        {selected.kind !== 'ai' && <header className="task-detail-heading">
          <OpsIcon name={selected.kind} size={20} />
          <h2>{selected.title}</h2>
          <span className="task-page-state" data-priority={priority(selected.status)}>{taskStatus(selected)}</span>
        </header>}
        {selected.target && <div className="task-target">{selected.target}</div>}
        {reviews?.[selected.key] && <p role="status">{reviews[selected.key]}</p>}
        {selected.kind === 'ai' ? <AgentTaskCenter key={selected.key} task={selected.task} grants={grants} onNavigate={onNavigate} />
          : <>
            {selected.kind === 'transfer' && <>
              <TransferQueuePanel active={active} key={selected.key} jobId={selected.job.id} />
              <button type="button" className="btn btn-sm" onClick={() => {
                if (!onTransfer(selected.job)) setTransferUnavailable(selected.key);
              }}>{t('打开工作台传输队列')}</button>
              {transferUnavailable === selected.key && <p role="status">{t('原工作台已断开连接。')}</p>}
            </>}
            {selected.kind === 'sync' && <>
              <p>{selected.progress ? t('已处理 {0}/{1} 项', selected.progress.completed, selected.progress.total) : t('最近执行结果')}</p>
              {selected.progress?.current && <p className="mono">{selected.progress.current}</p>}
              {selected.progress?.state === 'running' && <progress aria-label={t('同步进度')}
                max={selected.progress.total || undefined} value={selected.progress.total ? selected.progress.completed : undefined} />}
              {!!selected.progress?.errors?.length && <ul className="task-detail-errors">
                {selected.progress.errors.map((error, index) => <li key={index}>{diagnostic(error)}</li>)}
              </ul>}
              {selected.taskId && <button type="button" className="btn btn-sm"
                onClick={() => onSync(selected.taskId, selected.progress?.id)}>{t('打开同步任务')}</button>}
            </>}
            {selected.kind === 'backup' && <>
              {selected.job.database && selected.job.database !== selected.title && <p>{selected.job.database}</p>}
              {selected.job.path && <p className="mono">{selected.job.partialPath || selected.job.path}</p>}
              {selected.job.error && <p className="task-detail-errors">{diagnostic(selected.job.error)}</p>}
              <p>{t('开始时间')} · {new Date(selected.job.startedAt).toLocaleString()}</p>
              {timestamp(selected.job.finishedAt) >= timestamp(selected.job.startedAt) && timestamp(selected.job.startedAt) > 0 &&
                <p>{t('执行耗时')} · {duration((timestamp(selected.job.finishedAt) - timestamp(selected.job.startedAt)) / 1000)}</p>}
              <button type="button" className="btn btn-sm" onClick={() => onBackup(selected.job.id)}>{t('打开备份记录')}</button>
            </>}
          </>}
        {errorText && <div className="task-copy">
          <button type="button" className="btn btn-ghost btn-sm" onClick={() => {
            void copyMenuText(errorText).then(() => setCopyStatus(t('已复制')), error => setCopyStatus(diagnostic(error)));
          }}>{t('复制错误')}</button>
          <span role="status">{copyStatus}</span>
        </div>}
      </section>}
    </div>
  </section>;
}
