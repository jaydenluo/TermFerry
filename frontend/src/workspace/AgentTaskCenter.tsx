import React, { useState } from 'react';
import { WorkspaceAI } from '../api';
import type { WorkspaceAIGrant, WorkspaceAITask } from '../api';
import { diagnostic, t } from '../i18n';
import { AgentAuthorization, authorize } from './AgentAuthorization';
import type { GrantDrafts } from './AgentAuthorization';
import { DiagnosticCards } from './DiagnosticCards';
import { evidenceAction, parent } from './diagnosticEvidence';
import type { DiagnosticAction } from './diagnosticEvidence';

const statuses: Record<string, string> = {
  running: '运行中', waiting_approval: '等待审批', paused: '已暂停', cancel_pending: '等待确认停止',
  canceled: '已取消', failed: '失败', completed: '已完成', succeeded: '已完成', remote_running: '远端在途',
  recovery_required: '待对账', interrupted: '已中断', unknown: '写入结果未知', plan_changed: '已修改计划',
};

export function agentTaskStatus(status: string) {
  return t(statuses[status] ?? status);
}

function currentGrant(original: WorkspaceAIGrant, grants: WorkspaceAIGrant[]) {
  const sameHost = (item: WorkspaceAIGrant) => item.serverId === original.serverId && item.account === original.account;
  const exact = grants.filter(item => item.kind === original.kind && sameHost(item) &&
    (item.kind === 'workspace' || item.resourceId === original.resourceId) &&
    item.connectionId === original.connectionId && item.database === original.database && item.schema === original.schema);
  const matched = exact.find(item => item.workspaceId === original.workspaceId) ?? (exact.length === 1 ? exact[0] : undefined);
  if (matched) return { ...original, workspaceId: matched.workspaceId, resourceId: matched.resourceId };
  if (original.kind === 'database') {
    const connections = new Set(grants.filter(item => item.kind === 'database' && item.connectionId === original.connectionId)
      .map(item => item.workspaceId));
    const workspaceId = connections.has(original.workspaceId) ? original.workspaceId
      : connections.size === 1 ? [...connections][0] : undefined;
    if (workspaceId) return { ...original, workspaceId };
  }
  if (original.kind === 'remote_directory' || original.kind === 'local_directory') {
    const hosts = grants.filter(item => item.kind === 'workspace' && sameHost(item));
    const host = hosts.find(item => item.workspaceId === original.workspaceId) ?? (hosts.length === 1 ? hosts[0] : undefined);
    if (host) return { ...original, workspaceId: host.workspaceId };
  }
}

function locate(task: WorkspaceAITask, step: WorkspaceAITask['steps'][number], grants: WorkspaceAIGrant[], index: number): DiagnosticAction | undefined {
  const selected = task.selections?.[index];
  if (!selected) return undefined;
  const original = task.selections ?? [];
  const located = index === step.resource && step.evidence && evidenceAction(step.evidence, original);
  const matched = currentGrant(selected, grants);
  if (located && (!matched || matched.workspaceId === selected.workspaceId)) return located;
  const grant = matched ?? selected;
  const { workspaceId, serverId, resourceId } = grant;
  if (grant.kind === 'remote_directory' && resourceId.startsWith('/')) {
    const path = step.name === 'files.write' ? step.arguments.match(/(?:^| · )path=("(?:[^"\\]|\\.)*")/)?.[1] : undefined;
    if (path) {
      const relative: string = JSON.parse(path);
      if (!relative.startsWith('/') && relative.split('/').every(part => part && part !== '.' && part !== '..') && !/[\\\u0000-\u001f]/.test(relative)) {
        const full = resourceId.replace(/\/$/, '') + '/' + relative;
        return { kind: 'file', workspaceId, serverId, directory: parent(full), path: full };
      }
    }
    return { kind: 'file', workspaceId, serverId, directory: resourceId };
  }
  if (grant.kind === 'workspace' && workspaceId) {
    return { kind: 'monitor', workspaceId, serverId, section: { source: serverId, time: '', zone: '', truncated: false, missing: [] } };
  }
  if (grant.kind === 'database' && workspaceId) {
    const field = index === step.peer || step.name === 'database.compare' ? 'sourceTable' : 'targetTable';
    const table = step.arguments.match(new RegExp('(?:^| · )(?:table|' + field + ')="([A-Za-z_][A-Za-z0-9_]*)"'))?.[1];
    return { kind: 'database', structure: true, endpoint: {
      workspaceId, connectionId: grant.connectionId, database: grant.database, schema: grant.schema, table: table ?? '',
    } };
  }
}

export function AgentTaskCenter({ task, grants, onNavigate }: {
  task: WorkspaceAITask;
  grants: WorkspaceAIGrant[];
  onNavigate(action: DiagnosticAction): void;
}) {
  const [editing, setEditing] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [authorization, setAuthorization] = useState<{ key: string; drafts: GrantDrafts }>();
  const [resuming, setResuming] = useState(false);
  const [error, setError] = useState('');
  const terminal = task?.status === 'completed' || task?.status === 'canceled';
  const inFlight = task?.active || task?.steps.some(step => step.status === 'running' || step.status === 'waiting_approval' || step.remote);
  const completed = task?.steps.filter(step => step.status === 'succeeded').length ?? 0;

  const resources = (task?.selections ?? []).map(item => currentGrant(item, grants));
  const key = JSON.stringify([task?.id, resources]);
  const drafts = authorization?.key === key ? authorization.drafts : {};

  async function resume(task: WorkspaceAITask) {
    const selections = (task.selections ?? []).map(item => currentGrant(item, grants));
    if (selections.some(item => !item)) throw new Error(t('请重新连接任务所引用的资源'));
    setAuthorization(undefined);
    await WorkspaceAI.resumeTask(task.id, authorize(selections as WorkspaceAIGrant[], drafts));
  }

  async function control(command: string) {
    if (!task || busy || (command === 'resume' && resuming)) return;
    if (command === 'resume') setResuming(true);
    else setBusy(true);
    setError('');
    try {
      if (command === 'resume') {
        await resume(task);
      } else {
        await WorkspaceAI.controlTask(task.id, command, editing ?? '');
        if (command === 'edit') setEditing(undefined);
        if (command === 'cancel' && !task.active) {
          const pending = (await WorkspaceAI.tasks()).find(item => item.id === task.id && item.cancelRequested && !item.active && item.status === 'cancel_pending');
          if (pending) await resume(pending);
        }
      }
    } catch (error) {
      setError(diagnostic(error));
    } finally {
      if (command === 'resume') setResuming(false);
      else setBusy(false);
    }
  }

  return <section className="ai-task-center" aria-label={t('AI 执行')}>
      <h3>{task.goal}</h3>
      <p role="status">{agentTaskStatus(task.status)}{inFlight && task.status === 'paused' ? ' · ' + t('有在途步骤') : ''}
        {' · '}{t('完成步骤')} {completed}/{task.steps.length}</p>
      {!task.active && !terminal && <AgentAuthorization
        grants={resources.filter((item): item is WorkspaceAIGrant => !!item)}
        drafts={drafts} onChange={drafts => setAuthorization({ key, drafts })} />}
      <div className="ai-task-controls">
        {task.active && (task.status === 'running' || task.status === 'waiting_approval') &&
          <button type="button" className="btn btn-sm" onClick={() => void control('pause')}>{t('暂停')}</button>}
        {!terminal && !task.cancelRequested &&
          <button type="button" className="btn btn-sm" onClick={() => void control('cancel')}>{t('取消任务')}</button>}
        {!task.active && !terminal && <>
          <button type="button" className="btn btn-sm" disabled={busy || resuming} onClick={() => void control('resume')}>
            {t(task.cancelRequested ? '检查远端是否停止' : task.status === 'failed' ? '重试' : '继续')}
          </button>
          {!task.cancelRequested && <button type="button" className="btn btn-sm" disabled={busy}
            onClick={() => setEditing((task.plan ?? []).join('\n'))}>{t('修改计划')}</button>}
        </>}
      </div>
      <h4>{t('执行计划')}</h4>
      {editing !== undefined && !task.active ? <div>
        <textarea rows={4} aria-label={t('执行计划')} value={editing} onChange={event => setEditing(event.target.value)} />
        <button type="button" className="btn btn-sm" disabled={busy || !editing.trim()} onClick={() => void control('edit')}>{t('保存计划')}</button>
        <button type="button" className="btn btn-sm" onClick={() => setEditing(undefined)}>{t('取消编辑')}</button>
      </div> : <ol>{(task.plan ?? []).map((item, index) => <li key={index}>{item}</li>)}</ol>}
      {!!task.result?.steps?.length && <ol>{task.result.steps.map((step, index) =>
        <li key={index}>{step.action} · {step.risk}</li>)}</ol>}
      <h4>{t('执行步骤')}</h4>
      {task.steps.map((step, index) => <details className="ai-task-step" key={task.id + '/' + index}>
        <summary>{index + 1}. {step.name} · {agentTaskStatus(step.status)}</summary>
        <p>{step.arguments}</p>
        {[step.resource, step.peer].filter(i => i >= 0).map(i => {
          const action = locate(task, step, grants, i);
          const resource = task.selections[i];
          return <p key={i}>{resource.resourceId || resource.connectionId} {action && <button type="button" className="btn btn-sm"
            onClick={() => onNavigate(action)}>{t('定位资源')}</button>}</p>;
        })}
        {step.evidence?.error && <p>{step.evidence.error}</p>}
        {step.evidence?.content && <pre>{step.evidence.content}</pre>}
        {step.evidence?.view && <DiagnosticCards evidence={[step.evidence]} grants={task.selections} onNavigate={onNavigate} remaining={[]} />}
      </details>)}
      {task.result?.answer && <p className="ai-answer">{task.result.answer}</p>}
      {task.result?.reason && <p>{task.result.reason}</p>}
      <details className="ai-task-log"><summary>{t('运行日志')} ({task.log.length})</summary>
        <ol>{task.log.map((entry, index) => <li key={index}>
          <time dateTime={entry.at}>{new Date(entry.at).toLocaleTimeString()}</time>{' · '}{agentTaskStatus(entry.status)} {entry.message}
        </li>)}</ol>
      </details>
    {error && <p className="ai-error" role="alert">{error}</p>}
  </section>;
}
