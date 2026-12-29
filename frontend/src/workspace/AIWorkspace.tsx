import { DialogPage } from '../components/PageDialog';
import React, { createContext, useCallback, useContext, useEffect, useId, useLayoutEffect, useRef, useState } from 'react';
import type { service } from '../../wailsjs/go/models';
import { CodexAI, pickLocalFolder, WorkspaceAI, OpsMemory } from '../api';
import type { WorkspaceAIGrant, WorkspaceAIMode, WorkspaceAIUpdate } from '../api';
import { CheckPanel, quickChecks, checkScope, RunOutcome, runProgress, type Check } from './AgentChecks';
import { currentLanguage, diagnostic, t } from '../i18n';
import { useToast } from '../components/Toast';
import { useAnchoredPopup } from '../components/useAnchoredPopup';
import Dropdown from '../components/Dropdown';
import { AgentAuthorization, authorize } from './AgentAuthorization';
import type { GrantDrafts } from './AgentAuthorization';
import { DiagnosticCards } from './DiagnosticCards';
import { isBackupRuleRequest, OpsMemoryPanel } from './OpsMemoryPanel';
import type { DiagnosticAction } from './diagnosticEvidence';
import { copyMenuText } from '../components/ContextMenu';
import { OpsIcon } from '../components/OpsIcon';
import { duration } from '../components/OperationTime';
import { addImages, AIImages, imageTypes } from './AIImages';
import type { AIImage } from './AIImages';
import { AIModelPicker, effectiveEffort, type Effort } from './AIModelPicker';
import { CodexOptions, CodexProjectPanel, EnginePicker, type Engine, type ProjectState, type ProjectTurn, type CodexSettings } from './CodexProjectPanel';
import './AIWorkspace.css';

const kinds = {
  host: '主机', terminal: '终端', file: '文件', directory: '目录', container: '容器',
  log: '选中日志', table: '表', sql: 'SQL', database: '数据库', metric: '指标',
};
const modes = { ask: '分析', diagnose: '检查', plan: '计划', agent: '执行' };
const accessOptions = [
  ['ask', '只分析引用内容，不访问实时资源'],
  ['diagnose', '读取所选资源，保持只读'],
  ['agent', '允许工具执行，逐次审批高风险操作'],
] as const;
const maxReferences = 16;
const encoder = new TextEncoder();

export type AIReference = {
  id: string;
  kind: keyof typeof kinds;
  name: string;
  source: string;
  workspaceId?: string;
  containerId?: string;
  localSummary?: boolean;
  detail?: string;
  text?: string;
  window?: { from: string; until: string };
  grant?: WorkspaceAIGrant;
};

type Turn = {
  quick?: boolean;
  images?: AIImage[];
  mode: WorkspaceAIMode;
  goal: string;
  references: AIReference[];
  restricted?: boolean;
  result?: Pick<service.AgentRunResult, 'status' | 'answer'> & Partial<service.AgentRunResult>;
  error?: string;
  usesMemory?: boolean;
};
type Conversation = CodexSettings & {
  engine?: Engine;
  project?: ProjectState;
  constraints?: string;
  extended?: boolean;
  omitHistory?: boolean;
  beforePlan?: 'ask' | 'diagnose';
  manualAccess?: boolean;
  collect?: boolean;
  localOnly?: boolean;
  images?: AIImage[];
  title?: string;
  id: string;
  goal: string;
  references: AIReference[];
  mode: WorkspaceAIMode;
  modelId: string;
  modelName?: string;
  effort?: Effort;
  memoryIDs?: string[];
  drafts?: GrantDrafts;
  turns: Turn[];
};
type Session = { threads: Conversation[]; selected: string };
type ActiveRun = { quick?: boolean; host?: string; started: number; label: string; goal: string; mode: WorkspaceAIMode; scope: string; thread: string; id: string; update?: WorkspaceAIUpdate; stopping?: boolean };

// Persist only completed dialogue. Never serialize resource grants, authorization
// drafts, images, raw selections, task state, evidence or retrieved memories.
function dialogue(sessions: Record<string, Session>) {
  const stored: Record<string, unknown> = {};
  let remaining = 3 << 20;
  for (const [key, session] of Object.entries(sessions).reverse()) {
    const threads = [];
    for (const thread of session.threads.slice(-24).reverse()) {
      const turns = thread.turns.filter(turn => turn.result?.status === 'completed' && !turn.usesMemory && !turn.quick &&
        turn.mode !== 'agent' && !turn.images?.length).slice(-24).map(turn => ({
          goal: turn.goal, mode: turn.mode, answer: referenceText(turn.result?.answer ?? '', 16384),
          restricted: !!turn.restricted || !!turn.references.length,
        }));
      const project = thread.project?.resume ? { cwd: thread.project.cwd, resume: thread.project.resume } : undefined;
      if (!turns.length && !project && !thread.constraints) continue;
      const item = { id: thread.id, title: thread.title, turns, project, engine: project ? thread.engine : undefined,
        constraints: thread.constraints };
      const bytes = encoder.encode(JSON.stringify(item)).length;
      if (bytes > remaining) continue;
      remaining -= bytes;
      threads.unshift(item);
    }
    if (threads.length) stored[key] = { selected: session.selected, threads };
  }
  return JSON.stringify(stored);
}

function restoreDialogue(raw: string): Record<string, Session> {
  const result: Record<string, Session> = {};
  for (const [key, value] of Object.entries(JSON.parse(raw) as Record<string, {
    selected: string; threads: { id: string; title?: string; constraints?: string; engine?: Engine; project?: ProjectState; turns: {
      mode: WorkspaceAIMode; goal: string; answer: string; restricted: boolean;
    }[] }[];
  }>)) {
    if (!Array.isArray(value.threads) || !value.threads.length) continue;
    const threads = value.threads.map(item => ({
      ...emptyConversation(item.id), title: item.title, constraints: item.constraints,
      ...(item.project?.resume && (item.engine === 'local' || item.engine === 'remote')
        ? { engine: item.engine, project: { cwd: item.project.cwd, resume: item.project.resume, turns: [] } } : {}),
      turns: item.turns.map(turn => ({
        goal: turn.goal, mode: turn.mode, references: [], restricted: turn.restricted,
        result: { status: 'completed', answer: turn.answer },
      })),
    }));
    result[key] = { threads, selected: threads.some(item => item.id === value.selected) ? value.selected : threads[0].id };
  }
  return result;
}

const emptyConversation = (id: string): Conversation => ({
  id, goal: '', references: [], mode: 'ask', modelId: '', turns: [],
});
const initialSession = { threads: [emptyConversation('initial')], selected: 'initial' };
const channel = createContext<{
  register(key: string, entries: AIReference[]): void;
  attach(reference: AIReference, explain?: boolean): void;
} | null>(null);

export function useAIWorkspace() {
  return useContext(channel);
}

export function useAIReferences(entries: AIReference[]) {
  const channel = useAIWorkspace();
  const key = useId();
  const snapshot = JSON.stringify(entries);
  useEffect(() => {
    if (!channel || snapshot === '[]') return;
    channel.register(key, JSON.parse(snapshot));
    return () => channel.register(key, []);
  }, [channel, key, snapshot]);
}

export function referenceText(value: string, maxBytes = 8192) {
  const bytes = encoder.encode(value.trim());
  if (bytes.length <= maxBytes) return value.trim();
  return new TextDecoder().decode(bytes.slice(0, maxBytes)) + '\n…';
}

function summaryHistory(history: Turn[]) {
  return history.map(({ goal, result }, i) => {
    const limit = i >= history.length - 4 ? 4096 : 768;
    return { goal: referenceText(goal, limit), answer: referenceText(result?.answer ?? '', limit) };
  });
}

function referenceKind(item: AIReference) {
  return item.kind === 'terminal' && item.text ? t('终端选区') : t(kinds[item.kind]);
}

function selectedGrants(references: AIReference[]) {
  return Array.from(new Map(references.flatMap(({ grant }) => grant ? [[JSON.stringify(grant), grant] as const] : [])).values());
}

function referenceLabel(item: AIReference) {
  return [referenceKind(item), item.name, item.source].filter(Boolean).join(' · ');
}

type ConversationContext = { account?: string; databaseServer?: string; workspaceId?: string; id: string; label: string; host?: { id: string; alias: string } };

function conversationKey(context: ConversationContext | undefined, project: string) {
  if (context?.host) return JSON.stringify([context.id, context.host.id, context.account, project]);
  if (context?.databaseServer) return JSON.stringify([context.id, context.databaseServer]);
  return context?.id ?? 'general';
}

export function AIWorkspace({ source, contexts, hosts, children, active: pageActive, onOpen, onNavigate,
  onSettings, onCommand }: {
  onSettings?(): void;
  onCommand?(workspaceId: string, text: string): void;
  source?: string;
  contexts: ConversationContext[];
  hosts: AIReference[];
  children: React.ReactNode;
  active: boolean;
  onOpen(): void;
  onNavigate?(action: DiagnosticAction): boolean;
}) {
  const toast = useToast();
  const toastRef = useRef(toast);
  toastRef.current = toast;
  const [catalog, setCatalog] = useState<Record<string, AIReference[]>>({});
  const [sessions, setSessions] = useState<Record<string, Session>>({});
  const [contextId, setContextId] = useState('');
  const [showMemory, setShowMemory] = useState(false);
  const [ruleRequest, setRuleRequest] = useState('');
  const [projects, setProjects] = useState<Record<string, string>>({});
  const [focusRequest, setFocusRequest] = useState(0);
  const [running, setRunning] = useState<ActiveRun[]>([]);
  const activeRuns = useRef(new Map<string,ActiveRun>());
  const saveRun = (run: ActiveRun) => {
    activeRuns.current.set(run.id, run);
    setRunning([...activeRuns.current.values()]);
  };
  const activeContext = contexts.find(item => item.id === contextId);
  useEffect(() => {
    if (!pageActive && source) setContextId(source);
  }, [pageActive, source]);
  const memoryHost = activeContext?.host;
  const projectKey = memoryHost && ('termferry.ops-project.' + memoryHost.id);
  const project = projectKey ? projects[projectKey] ?? localStorage.getItem(projectKey) ?? 'default' : '';
  const memoryScope = memoryHost && { project, serverId: memoryHost.id };
  const scope = conversationKey(activeContext, project);
  const attachmentScope = useRef({ source, contexts, projects });
  attachmentScope.current = { source, contexts, projects };
  const latestSessions = useRef(sessions);
  latestSessions.current = sessions;
  const [historyReady, setHistoryReady] = useState(false);
  const [historyError, setHistoryError] = useState(false);
  const saving = useRef(Promise.resolve());
  useEffect(() => {
    let alive = true;
    WorkspaceAI.loadHistory().then(raw => {
      if (!alive) return;
      const stored = restoreDialogue(typeof raw === 'string' ? raw : '{}');
      setSessions(current => {
        for (const [key, session] of Object.entries(current)) {
          const previous = stored[key]?.threads ?? [];
          stored[key] = { ...session, threads: [...previous.map(item => session.threads.some(t => t.id === item.id)
            ? { ...item, id: crypto.randomUUID() } : item), ...session.threads] };
        }
        return stored;
      });
      setHistoryReady(true);
    }).catch(() => { if (alive) setHistoryError(true); });
    return () => { alive = false; };
  }, []);
  const previousSave = useRef('');
  useEffect(() => {
    if (!historyReady) return;
    const save = () => {
      const raw = dialogue(latestSessions.current);
      if (previousSave.current === raw) return;
      previousSave.current = raw;
      saving.current = saving.current.then(() => WorkspaceAI.saveHistory(raw)).then(() => setHistoryError(false))
        .catch(() => { previousSave.current = ''; setHistoryError(true); });
    };
    const timer = window.setTimeout(save, 200);
    window.addEventListener('pagehide', save);
    return () => { window.clearTimeout(timer); window.removeEventListener('pagehide', save); };
  }, [historyReady, sessions]);

  const register = useCallback((key: string, entries: AIReference[]) => {
    setCatalog(current => {
      if (entries.length) return { ...current, [key]: entries };
      if (!(key in current)) return current;
      const next = { ...current };
      delete next[key];
      return next;
    });
  }, []);

  const updateSession = useCallback((scope: string, update: (session: Session) => Session) => {
    setSessions(current => ({ ...current, [scope]: update(current[scope] ?? initialSession) }));
  }, []);

  const updateThread = useCallback((scope: string, update: (thread: Conversation) => Conversation, id?: string) => {
    updateSession(scope, session => ({
      ...session,
      threads: session.threads.map(thread => thread.id === (id ?? session.selected) ? update(thread) : thread),
    }));
  }, [updateSession]);

  const attach = useCallback((item: AIReference, explain = false) => {
    const origin = attachmentScope.current;
    const context = origin.contexts.find(item => item.id === origin.source);
    const host = context?.host;
    const key = host && ('termferry.ops-project.' + host.id);
    const currentScope = conversationKey(context, key ? origin.projects[key] ?? localStorage.getItem(key) ?? 'default' : '');
    const session = latestSessions.current[currentScope] ?? initialSession;
    const thread = session.threads.find(thread => thread.id === session.selected)!;
    if (thread.project) {
      const next = emptyConversation(crypto.randomUUID());
      next.references = [item];
      next.goal = explain ? t('请解释选中的内容') : '';
      setContextId(context?.id ?? ''); setShowMemory(false); onOpen();
      updateSession(currentScope, current => ({ threads: [...current.threads, next], selected: next.id }));
      return;
    }
    if ([...activeRuns.current.values()].some(run => run.scope === currentScope && run.thread === thread.id)) {
      toastRef.current.error(t('请先停止当前 AI 会话。'));
      return;
    }
    if (thread.references.length >= maxReferences && !thread.references.some(reference => reference.id === item.id)) {
      toastRef.current.error(t('最多引用 16 个资源。'));
      return;
    }
    setContextId(context?.id ?? '');
    setShowMemory(false);
    onOpen();
    setFocusRequest(value => value + 1);
    updateThread(currentScope, thread => {
      const references = thread.references.filter(reference => reference.id !== item.id);
      const diagnosticSelection = !thread.manualAccess && thread.mode === 'ask' && explain && (item.kind === 'log' || item.kind === 'container' || item.kind === 'metric') && !thread.turns.length;

      return {
        ...thread,
        ...(diagnosticSelection ? { mode: 'diagnose' as const } : {}),
        references: [...references, item], drafts: undefined,
        goal: explain && !thread.goal.trim() ? t('请解释选中的内容') : thread.goal,
      };
    });
  }, [onOpen, updateThread, updateSession]);
  const context = React.useMemo(() => ({ register, attach }), [register, attach]);

  useEffect(() => WorkspaceAI.subscribe((id, update) => {
    const current = activeRuns.current.get(id);
    if (current && !current.stopping) saveRun({ ...current, update });
  }), []);

  async function stop() {
    const current = active ?? otherRun;
    if (!current || current.stopping) return;
    saveRun({ ...current, stopping: true });
    try {
      if (await WorkspaceAI.stop(current.id)) return;
    } catch {
      // The current run remains active if the stop request failed.
    }
    if (activeRuns.current.has(current.id)) {
      saveRun(current);
    }
  }

  const session = scope ? sessions[scope] ?? initialSession : initialSession;
  const thread = session.threads.find(({ id }) => id === session.selected)!;
  const engine = thread.engine ?? 'builtin';
  const patch = (change: Partial<Conversation>) => updateThread(scope, current => ({ ...current, ...change }), thread.id);
  const changeEngine = (next: Engine) => {
    if (next === engine || thread.project?.run) return;
    const projectEngine = next === 'local' || next === 'remote';
    if (!projectEngine && !thread.project) {
      patch({ engine: next, drafts: undefined });
      return;
    }
    // Project threads never inherit text, images, tool handles or other engine sessions.
    const item = emptyConversation(crypto.randomUUID());
    item.engine = next;
    if (projectEngine) item.project = { cwd: '', turns: [] };
    updateSession(scope, current => ({ threads: [...current.threads, item], selected: item.id }));
    setFocusRequest(value => value + 1);
  };
  const runningProjects = useRef(new Set<string>());
  function patchProject(change: Partial<ProjectState>) {
    updateThread(scope, current => current.project ? { ...current, project: { ...current.project, ...change } } : current, thread.id);
  }
  async function runProject() {
    const state = thread.project;
    const goal = thread.goal.trim();
    if (!state || state.run || !goal || runningProjects.current.has(thread.id)) return;
    const id = crypto.randomUUID();
    const workspaceId = engine === 'remote' ? activeContext?.workspaceId : '';
    if (workspaceId === undefined || lockedScope === scope) return;
    runningProjects.current.add(thread.id);
    const project: ProjectState = { ...state, run: id, turns: [...state.turns, { goal, log: [] }] };
    patch({ goal: '', project });
    function event(fields: Partial<ProjectState>, edit: (turn: ProjectTurn) => ProjectTurn) {
      updateThread(scope, current => {
        const project = current.project;
        if (!project || project.run !== id) return current;
        const turns = project.turns.slice();
        turns[turns.length - 1] = edit(turns[turns.length - 1]);
        return { ...current, project: { ...project, ...fields, turns } };
      }, thread.id);
    }
    const off = CodexAI.subscribe((runId, {kind, text}) => {
      if (runId !== id) return;
      event(kind === 'resume' ? { resume: text } : {}, turn => {
        if (kind === 'resume') return turn;
        if (kind === 'preview') return { ...turn, answer: text.slice(-262144) };
        if (kind === 'delta') return { ...turn, answer: ((turn.answer || '') + text).slice(-262144) };
        if (kind === 'diff' || kind === 'plan') return { ...turn, [kind]: text };
        return { ...turn, log: [...turn.log.slice(-99), (kind === 'command' ? '$ ' : kind === 'steer' ? t('追加指令') + ' · ' : '') + text] };
      });
    });
    const finished = { run: undefined, writable: false, stopping: false };
    try {
      const reply = await CodexAI.run(id, { workspaceId, cwd: state.cwd.trim(), resume: state.resume ?? '',
        prompt: goal, writable: !!state.writable, model: thread.codexModel?.trim() ?? '', effort: thread.codexEffort ?? '' });
      event({ ...finished, resume: reply.resume }, turn => ({ ...turn, answer: reply.answer, diff: reply.diff || turn.diff }));
    } catch (error) {
      event(finished, turn => ({ ...turn, error: diagnostic(error) + ' · ' + t('请核对项目状态后再继续。') }));
      patch({ goal });
    } finally {
      off(); runningProjects.current.delete(thread.id);
    }
  }
  async function stopProject() {
    const run = thread.project?.run;
    if (!run) return;
    patchProject({ stopping: true });
    try { if (!await WorkspaceAI.stop(run)) patchProject({ stopping: false }); }
    catch (error) { patchProject({ stopping: false }); toast.error(diagnostic(error)); }
  }
  const registered = Object.values(catalog).flat();
  const connectedHosts = new Set(registered.filter(item => item.kind === 'host').map(item => item.grant?.serverId));
  const referencesByID = new Map<string, AIReference>();
  for (const item of [...hosts.filter(item => !connectedHosts.has(item.id.slice('host:'.length))), ...registered]) {
    const previous = referencesByID.get(item.id);
    referencesByID.set(item.id, { ...previous, ...item, text: item.text ?? previous?.text });
  }
  const references = [...referencesByID.values()];
  const active = running.find(run => run.scope === scope && run.thread === thread.id);
  const history = thread.turns.filter(turn => turn.result?.status === 'completed' && !turn.usesMemory && !turn.quick).slice(-24);
  const includedHistory = thread.omitHistory ? [] : history;
  const historyReferences = includedHistory.flatMap(turn => turn.references);
  const sources = [...historyReferences, ...thread.references];
  const sourceWorkspaces = Array.from(new Set([...sources.flatMap(item => item.workspaceId ? [item.workspaceId] : []), ...(activeContext?.workspaceId ? [activeContext.workspaceId] : [])]));
  const sourceServers = Array.from(new Set([
    ...(memoryHost ? [memoryHost.id] : []),
    ...sources.flatMap(item => item.grant?.serverId ? [item.grant.serverId]
      : item.kind === 'host' && item.id.startsWith('host:') ? [item.id.slice('host:'.length)] : []),
  ]));

  const parallelHost = thread.mode !== 'agent' && sourceWorkspaces.length === 1 && sourceServers.length === 1
    && activeContext?.workspaceId === sourceWorkspaces[0] ? sourceServers[0] : undefined;
  const conflicts = (run: ActiveRun) => !parallelHost || !run.host || run.host === parallelHost || activeRuns.current.size >= 4;
  const otherRun = active ? undefined : running.find(conflicts);

  async function checkNow(check: Check) {
    if (engine !== 'builtin' || thread.project || !scope || [...activeRuns.current.values()].some(conflicts)) return;
    const id = crypto.randomUUID();
    const goal = check.title + ' · ' + checkScope(check);
    const grants = selectedGrants(check.targets);
    const turn: Turn = { quick: true, mode: 'diagnose', goal, references: check.targets, restricted: true };
    saveRun({ scope, host: parallelHost, id, started: Date.now(), label: activeContext?.label || t('快速检查'),
      thread: thread.id, mode: 'diagnose', goal, quick: true });
    try {
      turn.result = await WorkspaceAI.run(id, {
        workflow: check.kind + (currentLanguage() === 'en' ? '-en' : ''), mode: 'diagnose', goal: check.title,
        sourceServers: [...new Set(grants.map(g => g.serverId).filter(Boolean))],
        sourceWorkspaces: [...new Set(grants.map(g => g.workspaceId).filter(Boolean))],
        selected: check.kind === 'container' ? JSON.stringify({containerId: check.targets[0].containerId}) : '',
        maxTurns: 0, sensitive: true,
      }, grants);
    } catch (error) {
      turn.error = diagnostic(error);
    } finally {
      updateThread(scope, current => ({ ...current, turns: [...current.turns, turn] }), thread.id);
      activeRuns.current.delete(id);
      setRunning([...activeRuns.current.values()]);
    }
  }

  async function send(effort: Effort, localOnly: boolean) {
    if (!scope || [...activeRuns.current.values()].some(conflicts) || (!thread.goal.trim() && !thread.images?.length)) return;
    if (memoryScope && isBackupRuleRequest(thread.goal)) {
      setRuleRequest(scope);
      setShowMemory(true);
      return;
    }
    const opsMemory = memoryScope && thread.mode !== 'agent' && thread.memoryIDs?.length
      ? { scope: memoryScope, ids: thread.memoryIDs } : undefined;
    const turn: Turn = {
      mode: thread.mode, goal: thread.goal.trim() || t('请分析图片中的内容。'),
      images: thread.images, references: thread.references, usesMemory: !!opsMemory, restricted: localOnly,
    };
    const managed = engine === 'codex';
    const selected = JSON.stringify({
      references: turn.references.map(({ kind, name, source, detail, text, window }) => ({ kind, name, source, detail, text, window })),
      ...(thread.mode === 'diagnose' ? { collect: thread.collect !== false, containers: turn.references.flatMap(item => item.containerId && item.grant?.kind === 'workspace'
        ? [{ workspaceId: item.grant.workspaceId, containerId: item.containerId, window: item.window }] : []) } : {}),
      history: summaryHistory(includedHistory),
    });
    if (encoder.encode(selected).length > 131072 || sourceWorkspaces.length > 32 || sourceServers.length > 32) {
      updateThread(scope, current => ({ ...current, turns: [...current.turns, { ...turn, error: t('引用范围过大，请减少引用或新建会话。') }] }));
      return;
    }
    const run = { scope, host: parallelHost, thread: thread.id, id: crypto.randomUUID(), started: Date.now(), mode: thread.mode,
      goal: turn.goal, label: activeContext?.label || t('通用会话') };
    saveRun(run);
    const finish = (fields: Pick<Turn, 'result' | 'error'>) => updateThread(scope, current => ({
      ...current,
      drafts: undefined,
      ...(turn.mode === 'agent' ? { mode: 'ask' as const, manualAccess: true } : {}),
      images: fields.result?.status === 'completed' ? undefined : current.images,
      goal: fields.result?.status === 'completed' ? '' : current.goal,
      turns: [...current.turns, { ...turn, ...fields }],
    }), thread.id);

    try {
      const grants = thread.mode === 'diagnose' || thread.mode === 'agent'
        ? selectedGrants(turn.references)
        : [];
      const result = await WorkspaceAI.run(run.id, {
        mode: thread.mode, sourceWorkspaces, sourceServers, constraints: thread.constraints?.trim(),
        ...(managed ? {engine: 'codex', codexModel: thread.codexModel?.trim(), reasoningEffort: thread.codexEffort || undefined}
          : {modelId: thread.modelId, modelName: thread.modelName, reasoningEffort: effort || undefined}),
        goal: turn.goal, images: turn.images?.map(image => image.url), selected, sensitive: localOnly, maxTurns: thread.extended || managed ? 64 : 0, opsMemory,
      }, thread.mode === 'agent' ? authorize(grants, thread.drafts ?? {}) : grants);
      finish({ result });
    } catch (error) {
      finish({ error: diagnostic(error) });
    } finally {
      activeRuns.current.delete(run.id);
      setRunning([...activeRuns.current.values()]);
    }
  }

  const navigate = (action: DiagnosticAction) => { onNavigate?.(action); };
  const section = showMemory && memoryScope ? 'memory' : 'conversation';

  const historyId = useId();
  const [expandedHistory, setExpandedHistory] = useState(false);
  useEffect(() => { setExpandedHistory(false); }, [pageActive, section, scope]);
  const memoryAction = t(section === 'memory' ? '返回对话' : '运维记忆');

  const [lockedScope, setLockedScope] = useState('');
  useEffect(() => {
    if (!memoryHost || !pageActive || section !== 'conversation') return;
    let live = true;
    OpsMemory.localOnly({ serverId: memoryHost.id, project }).then(locked => {
      if (live) setLockedScope(locked === true ? scope : '');
    }).catch(() => {}); // Server-side checks still apply on every request.
    return () => { live = false; };
  }, [memoryHost?.id, pageActive, section, project, scope]);

  const picker = <EnginePicker engine={engine} remote={!!activeContext?.workspaceId}
    disabled={!!active || !!thread.project?.run} change={changeEngine} />;
  return <channel.Provider value={context}>
    {children}
    <DialogPage active={pageActive}><div className="ai-page ops-page">
      <header className="ops-page-heading ai-page-heading">
        <h1>{t('AI 助手')}</h1>
        <div className="ai-context">
          <Dropdown popupWidth={220} aria-label={t('会话上下文')} value={activeContext?.id ?? ''} onValueChange={id => {
            setContextId(id);
            setRuleRequest('');
            setShowMemory(false);
          }}>
            <option value="">{t('通用会话')}</option>
            {contexts.map(item => <option key={item.id} value={item.id}>{item.label}</option>)}
          </Dropdown>
        </div>
        <div className="ai-page-tools">
          {section === 'conversation' && <>
            <button type="button" className="btn" title={t('新会话')} aria-label={t('新会话')} onClick={() => {
              const next = emptyConversation(crypto.randomUUID());
              next.engine = engine;
              if (thread.project) next.project = { cwd: thread.project.cwd, turns: [] };
              updateSession(scope, current => ({ threads: [...current.threads, next], selected: next.id }));
              setFocusRequest(value => value + 1);
            }}>
              <OpsIcon name="plus" size={17} /><span>{t('新会话')}</span>
            </button>
            <button type="button" className="btn" title={t('会话历史')} aria-label={t('会话历史')}
              aria-expanded={expandedHistory} aria-controls={expandedHistory ? historyId : undefined}
              onClick={() => setExpandedHistory(value => !value)}>
              <OpsIcon name="history" size={17} /><span>{t('会话历史')}</span>
            </button>
          </>}
          {memoryScope && <button type="button" className="btn" title={memoryAction} aria-label={memoryAction}
            aria-pressed={section === 'memory'} onClick={() => {
              setShowMemory(value => !value);
              setRuleRequest('');
            }}>
            <OpsIcon name={section === 'memory' ? 'back' : 'book'} size={17} /><span>{memoryAction}</span>
          </button>}
          {onSettings && <button type="button" className="btn" title={t('配置模型')} aria-label={t('配置模型')} onClick={onSettings}>
            <OpsIcon name="settings" size={17} /><span>{t('配置模型')}</span>
          </button>}
        </div>
      </header>
      {historyError && <small role="alert">{t('会话历史读写失败，当前会话仍可使用。')}</small>}
      <div className="ai-page-content">
        {section === 'memory' && memoryScope && memoryHost ? <OpsMemoryPanel key={scope}
            scope={memoryScope} host={memoryHost.alias} selected={thread.memoryIDs ?? []}
            onSelect={memoryIDs => updateThread(scope, current => ({ ...current, memoryIDs }))}
            onProject={value => {
              if (!projectKey) return;
              localStorage.setItem(projectKey, value);
              setProjects(current => ({ ...current, [projectKey]: value }));
              setRuleRequest('');
            }}
            requestRule={ruleRequest === scope}
            onBack={() => { setShowMemory(false); setRuleRequest(''); }} />
          : <AIConversation key={scope} projectLocked={lockedScope === scope} thread={thread} session={session}
            context={activeContext} onSettings={onSettings} onCommand={onCommand}
            onDelete={id => updateSession(scope, current => {
              const threads = current.threads.filter(item => item.id !== id);
              if (!threads.length) return { threads: [emptyConversation('initial')], selected: 'initial' };
              return { threads, selected: current.selected === id ? threads[threads.length - 1].id : current.selected };
            })}
            patch={patch} picker={picker}
            projectPanel={thread.project && <CodexProjectPanel key={thread.id} engine={engine} state={thread.project} settings={thread}
              goal={thread.goal} remote={activeContext?.workspaceId} locked={lockedScope === scope} change={patch}
              patch={patchProject} send={() => void runProject()} stop={() => void stopProject()} picker={picker} />}
            onSelect={id => updateSession(scope, current => ({ ...current, selected: id }))}
            historyId={historyId} expandedHistory={expandedHistory}
            references={references} history={history} active={active} otherRun={otherRun}
            onCheck={checkNow} onSend={send} onStop={stop} focusRequest={focusRequest} onNavigate={navigate}
            onMemory={memoryScope ? () => setShowMemory(true) : undefined} />}
      </div>
    </div></DialogPage>
  </channel.Provider>;
}

function AIConversation({ picker: enginePicker, projectPanel, projectLocked, thread, session, patch, onSelect, historyId, expandedHistory, references, history, active, otherRun,
  onCheck, onSend, onStop, focusRequest, onNavigate, onMemory, context, onSettings, onCommand, onDelete }: {
  context?: ConversationContext;
  onSettings?(): void;
  onCommand?(workspaceId: string, text: string): void;
  onDelete(id: string): void;
  onMemory?(): void;
  picker: React.ReactNode;
  projectPanel?: React.ReactNode;
  projectLocked: boolean;
  thread: Conversation;
  session: Session;
  patch(change: Partial<Conversation>): void;
  onSelect(id: string): void;
  historyId: string;
  expandedHistory: boolean;
  references: AIReference[];
  history: Turn[];
  active?: ActiveRun;
  otherRun?: ActiveRun;
  onCheck(check: Check): void;
  onSend(effort: Effort, localOnly: boolean): void;
  onStop(): void;
  focusRequest: number;
  onNavigate(action: DiagnosticAction): void;
}) {
  const [models, setModels] = useState<Awaited<ReturnType<typeof WorkspaceAI.models>>>([]);
  const [policy, setPolicy] = useState<Awaited<ReturnType<typeof WorkspaceAI.policy>>>();
  const [modelError, setModelError] = useState('');
  const [remoteCatalog, setRemoteCatalog] = useState<Awaited<ReturnType<typeof WorkspaceAI.catalog>>>([]);
  const [catalogStatus, setCatalogStatus] = useState('');
  const catalogLoading = useRef(false);
  const catalogGeneration = useRef(0);
  const [picking, setPicking] = useState(false);
  const [query, setQuery] = useState('');
  const [localFolderError, setLocalFolderError] = useState('');
  const [previewReferenceId, setPreviewReferenceId] = useState<string>();
  useEffect(() => { setPicking(false); setQuery(''); setPreviewReferenceId(undefined); }, [thread.id]);
  const [historyQuery, setHistoryQuery] = useState('');
  const [rename, setRename] = useState<string>();
  const [deleting, setDeleting] = useState<string>();
  const [elapsed, setElapsed] = useState(0);
  const toast = useToast();
  const run = active || otherRun;
  useEffect(() => {
    if (!run) return;
    const update = () => setElapsed((Date.now() - run.started) / 1000);
    update();
    const timer = window.setInterval(update, 1000);
    return () => window.clearInterval(timer);
  }, [run?.id]);
  useEffect(() => {
    setRename(undefined);
    setDeleting(undefined);
  }, [thread.id]);
  const label = (item: Conversation) => item.title || item.project?.turns[0]?.goal || item.project?.cwd || item.turns[0]?.goal.slice(0, 72) || item.goal.slice(0, 72) || t('新会话');
  const copy = (text: string) => void copyMenuText(text).then(() => toast.success(t('已复制')), error => toast.error(diagnostic(error)));
  const textarea = useRef<HTMLTextAreaElement>(null);
  const imageInput = useRef<HTMLInputElement>(null);
  const [readingImages, setReadingImages] = useState(false);
  const [imageError, setImageError] = useState('');
  // A file read can finish after navigation. Never attach its result to another draft.
  const imageRead = useRef(0);
  useLayoutEffect(() => {
    setImageError('');
    setReadingImages(false);
    return () => { imageRead.current++; };
  }, [thread.id]);

  async function attachImages(files: File[]) {
    if (active || readingImages || !files.length) return;
    const request = ++imageRead.current;
    setImageError('');
    setReadingImages(true);
    try {
      const images = await addImages(thread.images ?? [], files);
      if (imageRead.current === request) {
        patch({ images });
        textarea.current?.focus();
      }
    } catch (error) {
      if (imageRead.current === request) setImageError((error as Error).message);
    } finally {
      if (imageRead.current === request) setReadingImages(false);
    }
  }

  const referenceSearch = useRef<HTMLInputElement>(null);
  const messages = useRef<HTMLDivElement>(null);
  const picker = useRef<HTMLDivElement>(null);
  const pickerTrigger = useRef<HTMLButtonElement>(null);
  const pickerId = useId();
  const referencePreviewId = useId();

  const managed = thread.engine === 'codex';
  const restricted = projectLocked || (!thread.omitHistory && history.some(turn => turn.restricted)) || thread.references.some(item => item.localSummary || item.grant?.kind === 'local_directory');
  const localOnly = !!thread.localOnly || restricted;
  const purpose = localOnly ? 'sensitive' : thread.mode === 'ask' ? 'qa' : 'complex';
  const route = policy?.routes?.find(route => route.purpose === purpose);
  const approved = new Set([route?.primary, route?.backup]);
  const savedModels = policy?.automatic ? models.filter(({ id }) => !localOnly || policy.rates?.some(rate => rate.id === id && rate.local))
    : models.filter(({ id }) => approved.has(id));
  const availableModels = [...savedModels, ...remoteCatalog.filter(item =>
    savedModels.some(saved => saved.id === item.id && saved.baseUrl === item.baseUrl && saved.provider === item.provider) &&
    !savedModels.some(saved => saved.id === item.id && saved.model === item.model))];
  const primary = route?.primary;
  const selectedModel = availableModels.find(item => item.id === (thread.modelId || primary) &&
    (!thread.modelName || item.model === thread.modelName));
  const effort = effectiveEffort(selectedModel, thread.effort);
  const requiresTools = thread.mode === 'diagnose' || thread.mode === 'agent';
  const toolsUnavailable = !managed && requiresTools && !!selectedModel && !selectedModel.tools;

  async function refreshCatalog(configurations = models) {
    if (catalogLoading.current || !configurations.length) return;
    catalogLoading.current = true;
    const generation = ++catalogGeneration.current;
    setCatalogStatus(t('正在获取模型列表…'));
    configurations = configurations.filter(config => !['glm','minimax'].includes(config.provider));
    const results = await Promise.allSettled(configurations.map(config => WorkspaceAI.catalog(config.id)));
    if (generation !== catalogGeneration.current) return;
    const remote = results.flatMap(result => result.status === 'fulfilled' ? (result.value ?? []) : []);
    // A temporarily unavailable catalog should not discard a selected model
    // from the last successful response for that connection.
    const failedIds = new Set(configurations.filter((_, index) => results[index].status === 'rejected').map(config => config.id));
    setRemoteCatalog(previous => [...remote, ...previous.filter(item => failedIds.has(item.id))]);
    const failure = results.find(result => result.status === 'rejected');
    setCatalogStatus(failure?.status === 'rejected'
      ? t('获取远程模型失败，重新展开可重试。{0}', diagnostic(failure.reason))
      : remote.length ? t('已获取 {0} 个模型', remote.length) : t('接口没有返回模型'));
    catalogLoading.current = false;
  }

  useEffect(() => {
    let alive = true;
    Promise.all([WorkspaceAI.models(), WorkspaceAI.policy()]).then(([models, policy]) => {
      if (alive) {
        setModels(models ?? []);
        setPolicy(policy);
      }
    }).catch(error => { if (alive) setModelError(diagnostic(error)); });
    return () => { alive = false; catalogGeneration.current++; catalogLoading.current = false; };
  }, []);

  useLayoutEffect(() => { textarea.current?.focus({ preventScroll: true }); }, [focusRequest]);
  useLayoutEffect(() => {
    const box = messages.current;
    if (box) box.scrollTop = box.scrollHeight;
  }, [thread.id, thread.turns, active?.update]);

  useAnchoredPopup(picking, pickerTrigger, picker, { minWidth: 320, align: 'end' });

  useLayoutEffect(() => {
    if (!picking) return;
    referenceSearch.current?.focus({ preventScroll: true });
    const dismissOutside = (event: PointerEvent) => {
      if (!(event.target instanceof Node)) return;
      if (!picker.current?.contains(event.target) && !pickerTrigger.current?.contains(event.target)) setPicking(false);
    };
    document.addEventListener('pointerdown', dismissOutside);
    return () => document.removeEventListener('pointerdown', dismissOutside);
  }, [picking]);

  function beginPicking() {
    setQuery('');
    setPicking(true);
  }

  const filtered = [...new Map([...thread.references, ...references].map(item => [item.id, item])).values()].filter(item => referenceLabel(item).toLocaleLowerCase().includes(query.toLocaleLowerCase()));
  const selectedIds = new Set(thread.references.map(item => item.id));
  const previewReference = thread.references.find(item => item.id === previewReferenceId);
  const remoteFolder = thread.references.find(item => item.grant?.kind === 'remote_directory')?.grant;
  const noModel = !managed && Boolean(policy && (!selectedModel || !primary));
  const ruleIntent = !!onMemory && isBackupRuleRequest(thread.goal);
  const remaining = 16384 - encoder.encode(thread.goal.trim()).length;
  const host = references.find(item => item.kind === 'host' && item.grant && item.workspaceId === context?.workspaceId);
  const [showChecks, setShowChecks] = useState(false);
  useEffect(() => setShowChecks(false), [thread.id,thread.mode,thread.engine]);
  const checks = !managed && !run && (thread.mode === 'ask' || thread.mode === 'diagnose')
    ? quickChecks(thread.references, host) : [];
  const hasGrant = thread.references.some(item => !!item.grant);
  const executionUnavailable = thread.mode === 'agent' && !hasGrant;
  const prompts = context?.id.startsWith('database:') || thread.references.some(item => ['database', 'sql', 'table'].includes(item.kind))
    ? ['分析慢查询', '检查数据库连接', '生成优化方案']
    : thread.references.some(item => item.text) ? ['解释选中内容', '分析错误原因', '给出修复步骤']
      : ['检查服务器状态', '排查磁盘占用', '分析错误日志', '生成运维方案'];
  const canSend = !active && !otherRun && !readingImages && (!!thread.goal.trim() || !!thread.images?.length) && remaining >= 0
    && (ruleIntent || (managed ? !localOnly && !thread.images?.length && !executionUnavailable : !!policy && !noModel && !modelError && !toolsUnavailable && !executionUnavailable && (!thread.modelId || !!selectedModel)));
  const empty = !thread.turns.length && !active;
  const emptyScope = !thread.references.length && !thread.memoryIDs?.length && !history.length;
  const [expandedScope, setExpandedScope] = useState<Turn>();
  const last = thread.turns.at(-1);
  const canFoldScope = last?.result?.status === 'completed' && last.mode === thread.mode && last.references === thread.references &&
    !thread.memoryIDs?.length && thread.mode !== 'agent' && !picking && !emptyScope;
  const folded = canFoldScope && expandedScope !== last;
  const sendLabel = t(ruleIntent ? '预览生产发布备份规则' : '发送');
  const resourceNames = thread.references.filter(item => item.grant).map(item => item.name);
  function destination(model: typeof selectedModel, includeName = true) {
    if (!model) return t('未配置');
    try {
      const url = new URL(model.baseUrl);
      const local = url.hostname === 'localhost' || url.hostname === '[::1]' || /^127\./.test(url.hostname) && /^([0-9]+\.){3}[0-9]+$/.test(url.hostname);
      return [includeName && model.model, url.host, local ? t('本机') : t('远程接口')].filter(Boolean).join(' · ');
    } catch { return model.model; }
  }
  const backup = !thread.modelId && models.find(model => model.id === route?.backup);
  const sensitiveRoute = policy?.routes.find(r => r.purpose === 'sensitive');

  function changeAccess(mode: WorkspaceAIMode) {
    patch({ mode, manualAccess: true, drafts: undefined, beforePlan: undefined });
  }

  function togglePlan() {
    if (thread.mode === 'plan') changeAccess(thread.beforePlan ?? 'ask');
    else patch({ mode: 'plan', beforePlan: thread.mode === 'diagnose' ? 'diagnose' : 'ask', drafts: undefined });
  }

  function toggleReference(item: AIReference) {
    if (selectedIds.has(item.id)) {
      if (item.id === previewReferenceId) setPreviewReferenceId(undefined);
      patch({ drafts: undefined, references: thread.references.filter(reference => reference.id !== item.id) });
    } else if (thread.references.length < maxReferences) {
      patch({ references: [...thread.references, item], drafts: undefined });
    }
  }

  async function addLocalFolder() {
    if (!remoteFolder || thread.references.length >= maxReferences) return;
    setLocalFolderError('');
    try {
      const path = await pickLocalFolder();
      if (!path) return;
      const id = 'local-directory:' + path;
      if (!selectedIds.has(id)) {
        patch({ drafts: undefined, references: [...thread.references, {
          id, kind: 'directory', name: path, source: t('本机目录'),
          grant: { ...remoteFolder, kind: 'local_directory', resourceId: path },
        }] });
      }
    } catch (error) {
      setLocalFolderError(diagnostic(error));
    }
  }

  return <div className="ai-session-layout">
    {expandedHistory && <aside id={historyId} className="ai-history" aria-label={t('会话历史')}>
      <input type="search" className="input" placeholder={t('搜索会话')} aria-label={t('搜索会话')}
        value={historyQuery} onChange={event => setHistoryQuery(event.target.value)} />
      <small>{t('仅保存加密的文字问答，不恢复授权。')}</small>
      <div className="ai-thread-list">
        {session.threads.slice().reverse().filter(item => label(item).toLowerCase().includes(historyQuery.trim().toLowerCase()))
          .map(item => <button type="button" key={item.id} aria-pressed={thread.id === item.id}
            title={label(item)} onClick={() => onSelect(item.id)}>{item.project?.run || active?.thread === item.id ? "● " : ""}{label(item)}</button>)}
      </div>
      {rename !== undefined ? <form onSubmit={event => {
        event.preventDefault();
        if (rename.trim()) patch({ title: rename.trim() });
        setRename(undefined);
      }}>
        <input className="input" autoFocus aria-label={t('会话名称')} maxLength={72} value={rename} onChange={event => setRename(event.target.value)} />
        <button className="btn btn-sm" disabled={!rename.trim()}>{t('保存')}</button>
        <button type="button" className="btn btn-sm btn-ghost" onClick={() => setRename(undefined)}>{t('取消')}</button>
      </form> : deleting === thread.id ? <div>
        <p>{t('删除会话「{0}」？', label(thread))}</p>
        <button type="button" className="btn btn-danger-ghost btn-sm" disabled={!!active || !!thread.project?.run} onClick={() => { onDelete(thread.id); setDeleting(undefined); }}>{t('确认删除')}</button>
        <button type="button" className="btn btn-sm btn-ghost" onClick={() => setDeleting(undefined)}>{t('取消')}</button>
      </div> : <div className="ai-actions">
        <button type="button" className="btn btn-sm btn-ghost" onClick={() => setRename(label(thread))}>{t('重命名')}</button>
        <button type="button" className="btn btn-sm btn-ghost" disabled={!!active} onClick={() => setDeleting(thread.id)}>{t('删除会话')}</button>
      </div>}
    </aside>}
    {projectPanel ?? <div className="ai-conversation" data-empty={empty} onKeyDown={event => {
      if (picking && event.key === 'Escape' && !event.nativeEvent.isComposing && !event.defaultPrevented) {
        event.preventDefault();
        setPicking(false);
        textarea.current?.focus({ preventScroll: true });
      }
    }}>
    {run && <header className="ai-run">
      {run.label} · {t(modes[run.mode])} · {duration(elapsed)} · {run.goal.slice(0, 60)}
    </header>}
    {empty && <div className="ai-start">
      <h2><OpsIcon name="ai" size={32} />{t('你想排查什么？')}</h2>
    </div>}
    <div className="ai-messages" ref={messages} hidden={empty} tabIndex={0} aria-label={t('会话消息')}>
      {thread.turns.map((turn, index) => <article key={index}>
        <p className="ai-user-message">{turn.goal}</p>
        {!!turn.images?.length && <AIImages images={turn.images} />}
        {turn.result && <RunOutcome result={turn.result} quick={turn.quick} />}
        {turn.result?.answer && <>
          <div className="ai-answer">{turn.result.answer.split(/```(?:bash|sh|shell|zsh)[ \t]*\r?\n([\s\S]*?)```/g).map((part, i) =>
            i % 2 === 0 ? part : <div key={i} className="ai-command">
              <code>{part.trim()}</code>
              <div className="ai-turn-actions">
                <button type="button" className="btn btn-sm btn-ghost" onClick={() => copy(part.trim())}>{t('复制命令')}</button>
                {context?.workspaceId && onCommand && <button type="button" className="btn btn-sm btn-ghost"
                  onClick={() => onCommand(context.workspaceId!, part.trim())}>{t('填入终端')} · {context.label}</button>}
              </div>
            </div>)}</div>
          <div className="ai-turn-actions">
            <button type="button" className="btn btn-sm btn-ghost" onClick={() => copy(turn.result!.answer!)}>{t('复制回复')}</button>
            {turn.quick && turn.result.status === 'completed' && !managed && !run && !thread.goal.trim() &&
              thread.mode !== 'agent' && thread.references.length < maxReferences &&
              <button type="button" className="btn btn-sm btn-ghost" onClick={() => {
                const summary: AIReference = { id: crypto.randomUUID(), kind: 'metric', localSummary: true,
                  name: t('检查摘要'), source: turn.goal, text: referenceText(turn.result!.answer!, 16384) };
                patch({ mode: 'plan', beforePlan: 'ask', drafts: undefined, modelId: '', modelName: undefined, effort: undefined,
                  references: [...thread.references.filter(item => !item.localSummary), summary],
                  goal: t('根据检查摘要制定处理计划，列出风险、验证方法和恢复步骤。') });
                textarea.current?.focus();
              }}>{t('引用摘要做计划 · 仅本机')}</button>}
            {!turn.quick && <button type="button" className="btn btn-sm btn-ghost" onClick={() => textarea.current?.focus()}>{t('继续追问')}</button>}
          </div>
        </>}
        {!!turn.result?.remaining?.length && !turn.result.evidence?.length && <p>{t('待完成')} · {turn.result.remaining.join('、')}</p>}
        {!turn.quick && turn.result?.turns === 0 && turn.result.status === 'completed' && !turn.result.model &&
          <small>{t('本机解析 · 未调用模型')}</small>}
        {turn.result?.model && <small>{turn.result.model}{turn.result.fallback && ' · ' + t('已回退') + ' · ' + turn.result.fallback}</small>}
        {index === thread.turns.length - 1 && turn.mode !== 'agent' && !turn.quick && (turn.error || (turn.result && turn.result.status !== 'completed')) &&
          <button className="btn btn-sm btn-ghost" type="button" disabled={!!active} onClick={() => {
            patch({ goal: turn.goal });
            textarea.current?.focus();
          }}>{t('重新编辑问题')}</button>}
        {!!turn.result?.opsMemory?.length && <details>
          <summary>{t('引用的运维记忆')}</summary>
          <ul>{turn.result.opsMemory.map(entry => <li key={entry.id}>
            {entry.title} · <time dateTime={entry.observedOn}>{entry.observedOn}</time> · {entry.source}
            {entry.needsReview && <> · {t('待复核')}</>}
          </li>)}</ul>
        </details>}
        {!!turn.result?.steps?.length && <ol>{turn.result.steps.map(({ action, risk }, index) => <li key={index}>{action} · {risk}</li>)}</ol>}
        {turn.mode === 'plan' && turn.result?.status === 'completed' && !!turn.result.steps?.length &&
          !thread.goal.trim() && !active && !otherRun && <button type="button" className="btn btn-sm ai-plan-review" onClick={() => {
            const steps = turn.result!.steps!.map(({ action, risk }, i) => `${i + 1}. ${action} · ${risk}`);
            patch({ mode: 'agent', drafts: undefined, beforePlan: undefined, manualAccess: true,
              goal: [t('按以下计划逐项执行并核验结果'), ...steps].join('\n') });
            textarea.current?.focus();
          }}><OpsIcon name="list" />{t('编辑计划并设置权限')}</button>}
        {!!turn.result?.evidence?.length && <DiagnosticCards evidence={turn.result.evidence}
          grants={turn.references.flatMap(item => item.grant ? [item.grant] : [])}
          remaining={turn.result.remaining} onNavigate={onNavigate} />}
        {(turn.error || turn.result?.reason) && <p className="ai-error" role={turn.result?.status === 'canceled' ? 'status' : 'alert'}>{turn.error || diagnostic(turn.result?.reason)}</p>}
      </article>)}
      {active && <article>
        <p className="ai-user-message">{active.goal}</p>
        {!active.quick && !!thread.images?.length && <AIImages images={thread.images} />}
        {active.update?.preview && <p className="ai-answer">{active.update.preview}</p>}
        <p role="status" className="ai-progress"><OpsIcon name="pulse" />{runProgress(!!active.stopping, active.update, active.quick)}</p>
      </article>}
    </div>
    <form className="ai-composer"
      onDragOver={event => { if (event.dataTransfer.types.includes('Files')) event.preventDefault(); }}
      onDrop={event => {
        if (!event.dataTransfer.files.length) return;
        event.preventDefault();
        void attachImages(Array.from(event.dataTransfer.files));
      }}
      onPaste={event => {
        // A clipboard can contain both a rendered image and the original text
        // (especially on Windows). Keep normal text paste semantics and only
        // attach an image when the clipboard has no plain-text representation.
        if (event.clipboardData.getData('text/plain').length > 0) return;
        const images = Array.from(event.clipboardData.files).filter(file => file.type.startsWith('image/'));
        if (!images.length) return;
        event.preventDefault();
        void attachImages(images);
      }}
      onSubmit={event => { event.preventDefault(); if (canSend) onSend(effort, localOnly); }}>
      <section className="ai-scope" aria-label={t('发送范围')}>
        <div className="ai-composer-top">
          {thread.mode === 'ask' && !active && !hasGrant && host && <button type="button" className="btn btn-sm ai-host-check" onClick={() => {
            patch({ references: [...thread.references.filter(item => item.id !== host.id), host],
              mode: 'diagnose', manualAccess: true, drafts: undefined });
          }} disabled={thread.references.length >= maxReferences}><OpsIcon name="pulse" />{t('只读检查当前主机')} · {host.name}</button>}
          {!folded && !!thread.references.length && <ul className="ai-references" role="list" aria-label={t('已引用资源')}>
            {thread.references.map(item => {
              const label = referenceLabel(item);
              const expanded = previewReferenceId === item.id;
              return <li key={item.id}>
                <button type="button" className="ai-reference-name" title={label} aria-expanded={expanded}
                  aria-controls={expanded ? referencePreviewId : undefined}
                  onClick={() => setPreviewReferenceId(expanded ? undefined : item.id)}>{label}</button>
                <button type="button" className="ai-reference-remove" disabled={!!active}
                  aria-label={t('移除引用 {0}', label)} onClick={() => toggleReference(item)}>×</button>
              </li>;
            })}
          </ul>}
          {canFoldScope ? <button className="ai-scope-toggle" type="button" aria-expanded={!folded}
            onClick={() => setExpandedScope(folded ? last : undefined)}>
            <span>{t('{0} 项引用', thread.references.length)} · {t('{0} 轮对话', history.length)}</span>
            {hasGrant && thread.mode === 'diagnose' && <span>{t('只读')} · {resourceNames.join('、')}</span>}
          </button> : null}
          {!!checks.length && <button type="button" className="btn btn-sm btn-ghost ai-quick" aria-expanded={showChecks}
            onClick={() => setShowChecks(open => !open)}>{t('快速检查')}</button>}
          <button type="button" ref={pickerTrigger} className="btn btn-sm ai-mention" disabled={!!active}
            aria-controls={picking ? pickerId : undefined} aria-expanded={picking} onClick={() => picking ? setPicking(false) : beginPicking()}>{t('@ 引用资源')}</button>
        </div>
        {showChecks && !!checks.length && <CheckPanel checks={checks} run={check => { setShowChecks(false); onCheck(check); }} />}
        {!folded && previewReference && <div id={referencePreviewId} className="ai-reference-preview">
          <strong>{referenceLabel(previewReference)}</strong>
          {previewReference.detail && previewReference.detail !== referenceKind(previewReference) && <small>{previewReference.detail}</small>}
          {previewReference.window && <small>{previewReference.window.from} → {previewReference.window.until}</small>}
          {thread.mode === 'diagnose' && previewReference.grant && <small>{t('允许只读诊断')}</small>}
          {previewReference.text && <pre>{previewReference.text}</pre>}
        </div>}
        {thread.mode === 'plan' && <div className="ai-intent-note"><OpsIcon name="list" />{t('仅生成步骤和风险，不调用工具。可编辑计划后再授权。')}</div>}
        {thread.mode === 'ask' && !active && hasGrant && <div className="ai-intent-note">
          {t('当前只分析引用内容。')}
          <button type="button" className="btn btn-sm btn-ghost" onClick={() => changeAccess('diagnose')}>{t('允许只读检查')}</button>
        </div>}
        {managed && (localOnly || !!thread.images?.length) && <p className="ai-error" role="alert">{t('仅本机数据或图片请切换到内置助手。')}</p>}
        {!managed && modelError && <p role="alert" className="ai-error">{modelError}</p>}
        {noModel && <p role="status">{t(localOnly ? '请先配置本机模型和敏感数据路由。' : '请先配置模型并检查当前用途的路由。')}
          {onSettings && <button type="button" className="btn btn-sm" onClick={onSettings}>{t('前往配置')}</button>}</p>}
        {toolsUnavailable && <p role="alert" className="ai-error">{t('当前模型仅支持问答，使用只读诊断或执行前请先测试工具调用。')}
          {onSettings && <button type="button" className="btn btn-sm" onClick={onSettings}>{t('前往模型设置')}</button>}</p>}
        {executionUnavailable && <p role="alert" className="ai-error">{t('请先引用要操作的主机、目录或数据库。')}</p>}
        {!!thread.images?.length && <span>{t('{0} 张图片', thread.images.length)}</span>}
        {(thread.mode === 'diagnose' || thread.mode === 'agent') && !hasGrant && !active && <div className="ai-access-note">
          {t('仅分析已提供的内容，尚未授权访问实时资源。')}
          {host && <button type="button" className="btn btn-sm btn-ghost" onClick={() => toggleReference(host)}>{t('引用当前主机')} · {host.name}</button>}
        </div>}
        {thread.mode !== 'agent' && !!thread.memoryIDs?.length && <div className="ai-actions">
          <button type="button" className="btn btn-sm" onClick={onMemory}>{t('运维记忆引用 {0} 条', thread.memoryIDs.length)}</button>
          <button type="button" className="btn btn-sm btn-ghost" disabled={!!active} onClick={() => patch({ memoryIDs: [] })}>{t('清除记忆引用')}</button>
        </div>}
        {!folded && history.length > 0 && <label><input type="checkbox" checked={!!thread.omitHistory}
          disabled={!!active} onChange={event => patch({ omitHistory: event.target.checked })} />{t('不发送历史摘要')}</label>}
        {!folded && !thread.omitHistory && history.length > 0 && <details>
          <summary>{t('前 {0} 轮对话摘要', history.length)}</summary>
          {summaryHistory(history).map((turn, index) => <div key={index}><p>{turn.goal}</p><p className="ai-answer">{turn.answer}</p><small>{history[index].references.map(referenceLabel).join('、')}</small></div>)}
        </details>}
      </section>
      {picking && <div id={pickerId} ref={picker} className="ai-picker anchored-popup">
        <input className="input" ref={referenceSearch} aria-label={t('搜索引用资源')} value={query} onChange={event => setQuery(event.target.value)}
          onKeyDown={event => {
            if (event.key === 'ArrowDown') {
              event.preventDefault();
              picker.current?.querySelector<HTMLElement>('button:not(:disabled)')?.focus();
            }
            if (event.key === 'Enter') event.preventDefault();
          }} />
        <ul className="ai-options" aria-label={t('可引用资源')} onKeyDown={event => {
          if (event.key !== 'ArrowDown' && event.key !== 'ArrowUp') return;
          const options = Array.from(event.currentTarget.querySelectorAll('button:not(:disabled)')) as HTMLButtonElement[];
          const next = options.indexOf(document.activeElement as HTMLButtonElement) + (event.key === 'ArrowDown' ? 1 : -1);
          event.preventDefault();
          if (next < 0) referenceSearch.current?.focus();
          else options[next]?.focus();
        }}>
          {filtered.map(item => <li key={item.id}>
            <button className="btn btn-sm btn-ghost" type="button" aria-label={referenceLabel(item)} aria-pressed={selectedIds.has(item.id)}
              disabled={!selectedIds.has(item.id) && selectedIds.size >= maxReferences} onClick={() => toggleReference(item)}>
              {referenceLabel(item)}
            </button>
          </li>)}
          {!filtered.length && <li>{t('没有匹配的资源')}</li>}
        </ul>
      </div>}
      {thread.mode === 'agent' && !active && <AgentAuthorization grants={selectedGrants(thread.references)}
        drafts={thread.drafts ?? {}} onChange={drafts => patch({ drafts })} />}
      {thread.mode === 'agent' && remoteFolder && <button type="button" className="btn btn-sm ai-mention"
        disabled={!!active || thread.references.length >= maxReferences} onClick={() => void addLocalFolder()}>{t('添加本机目录')}</button>}
      {localFolderError && <small role="alert" className="ai-error">{localFolderError}</small>}
      {!active && !!thread.images?.length && <div className="ai-image-draft">
        <AIImages images={thread.images} disabled={readingImages} remove={index => {
          setImageError('');
          patch({ images: thread.images?.filter((_, i) => index !== i) });
        }} />
        <small>{t('图片将随本次提问发送给模型，请先遮挡敏感信息。')}</small>
      </div>}
      {imageError && <small role="alert" className="ai-error">{imageError}</small>}
      <textarea ref={textarea} className="input" aria-label={t('向 AI 提问')} placeholder={t('向 AI 提问，输入 @ 引用资源')}
        value={thread.goal} readOnly={!!active}
        onChange={event => patch({ goal: event.target.value })}
        onKeyDown={event => {
          if (active || event.nativeEvent.isComposing) return;
          if (event.key === '@' && (event.currentTarget.selectionStart === 0 ||
            /\s/.test(event.currentTarget.value[event.currentTarget.selectionStart - 1]))) {
            event.preventDefault();
            beginPicking();
            referenceSearch.current?.focus();
          } else if (event.key === 'Enter' && (event.ctrlKey || event.metaKey) && canSend) {
            event.preventDefault();
            onSend(effort, localOnly);
          }
        }} />
      {!active && remaining < 512 && <small role={remaining < 0 ? 'alert' : undefined} className={remaining < 0 ? 'ai-error' : undefined}>
        {remaining < 0 ? t('超出 {0} 字节，请缩短问题', -remaining) : t('剩余 {0} 字节', remaining)}
      </small>}
      {active && thread.mode === 'agent' && <small>{t('停止即撤销本次授权')}</small>}
      <footer className="ai-actions ai-model-controls">
        <input hidden type="file" multiple ref={imageInput} accept={imageTypes.join(',')}
          onChange={event => {
            void attachImages(Array.from(event.currentTarget.files ?? []));
            event.currentTarget.value = '';
          }} />
        <button type="button" className="btn ai-upload" aria-label={t('上传图片')}
          title={t('选择、拖放或粘贴图片，最多 4 张')} disabled={managed || !!active || readingImages}
          onClick={() => imageInput.current?.click()}>
          <OpsIcon name="image" size={18} /><span>{t(readingImages ? '处理中…' : '上传图片')}</span>
        </button>
        {!managed && <AIModelPicker key={thread.id} models={availableModels} selected={selectedModel} modelId={thread.modelId} modelName={thread.modelName}
          catalogStatus={policy?.automatic ? catalogStatus : undefined}
          refreshCatalog={policy?.automatic ? () => void refreshCatalog(savedModels) : undefined}
          effort={effort} disabled={!!active} onSettings={onSettings}
          change={(modelId, modelName, effort) => patch({ modelId, modelName, effort })} />}
        <button className="btn btn-sm btn-ghost ai-plan-toggle" type="button" aria-pressed={thread.mode === 'plan'}
          disabled={!!active} onClick={togglePlan} title={t('只生成计划，暂不执行')}>
          <OpsIcon name="list" />{t('计划')}</button>
        <div className="ai-field ai-access" data-access={thread.mode}>
          <Dropdown aria-label={t('工具权限')} value={thread.mode === 'plan' ? 'ask' : thread.mode}
            popupWidth={258} disabled={!!active || thread.mode === 'plan'}
            onValueChange={value => changeAccess(value as WorkspaceAIMode)}>
            {accessOptions.map(([value, hint]) => <option key={value} value={value}>
              <span>{t(modes[value])}</span><small>{t(hint)}</small>
            </option>)}
          </Dropdown>
        </div>
        {active || otherRun
          ? <button type="button" className="btn btn-sm" disabled={!!(active ?? otherRun)?.stopping}
              onClick={event => {
                // A fast cancellation can turn this same button into Submit before the click finishes.
                event.preventDefault();
                onStop();
              }}>
            {t(otherRun ? '停止另一会话' : '停止')}</button>
          : <button type="submit" className="btn btn-sm btn-primary ai-submit" data-icon-only={!ruleIntent} disabled={!canSend}
              aria-label={sendLabel}
              title={t('{0} + Enter 发送', navigator.platform.includes('Mac') ? '⌘' : 'Ctrl')}>
              <OpsIcon name="send" size={18} /><span>{sendLabel}</span>
            </button>}
      </footer>
      {managed && <CodexOptions settings={thread} change={patch} disabled={!!active} />}
      <div className="ai-data-preview" aria-label={t('模型与数据去向')}>
        {enginePicker}
        <label><input type="checkbox" checked={localOnly} disabled={!!active || restricted}
          onChange={event => patch({ localOnly: event.target.checked, modelId: '', modelName: undefined, effort: undefined })} />{t('仅本机')}</label>
        {thread.mode === 'diagnose' && hasGrant && <label><input type="checkbox" disabled={!!active} checked={thread.collect !== false}
          onChange={event => patch({ collect: event.target.checked })} />{t('预采集诊断证据')}</label>}
        <details>
          <summary>{managed ? t('Codex 账号 · 外部计费') : destination(selectedModel, !!backup)}{!managed && backup && ' → ' + destination(backup)}</summary>
          {!managed && selectedModel && !backup && <small>{t('模型')} · {selectedModel.model}</small>}
          <small>{t('问题、引用、图片、已选记忆与上方历史摘要将发送给模型。')}</small>
          <small>{requiresTools && hasGrant ? t(thread.mode === 'agent' ? '工具结果会发送给模型，操作受本次授权限制。' : '仅允许只读工具，采集结果会发送给模型。') : t('不授予工具访问权限。')}</small>
          {!managed && !thread.modelId && !localOnly && <small>{t('敏感数据（仅本机）')} · {destination(models.find(item => item.id === sensitiveRoute?.primary))}
            {sensitiveRoute?.backup && ' → ' + destination(models.find(item => item.id === sensitiveRoute.backup))}</small>}
          {thread.mode === 'diagnose' && hasGrant && thread.collect !== false &&
            <small>{t('将读取所选主机、容器状态和有效时间段的日志与趋势。已引用的数据库可读取当前账号的慢查询与执行计划。')}</small>}
          {!managed && policy && !policy.automatic && <small>{t('单任务预算')} ${policy.perTask} · {t('每日预算')} ${policy.daily}</small>}
        </details>
        <details className="ai-task-options" key={thread.id}>
          <summary>{t('任务设置')}{thread.constraints?.trim() || thread.extended ? ' · ●' : ''}</summary>
          {!managed && <label><input type="checkbox" disabled={!!active} checked={!!thread.extended}
            onChange={event => patch({ extended: event.target.checked })} />{t('长任务 · 最多 64 轮 / 30 分钟')}</label>}
          <label>{t('固定任务约束')}</label>
          <textarea className="input" aria-label={t('固定任务约束')} disabled={!!active} maxLength={2048}
            placeholder={t('每轮发送，例如禁止停机、不修改表结构')} value={thread.constraints ?? ''}
            onChange={event => patch({ constraints: event.target.value })} />
          <small>{t('约束随会话加密保存，用于指导模型，不替代权限控制。')}</small>
        </details>
      </div>
    </form>
    {empty && <div className="ai-suggestions">
      <div className="ai-prompts">{prompts.map((prompt, index) => <button type="button" key={prompt}
        className="btn btn-ghost" onClick={() => {
          if (!thread.goal && !thread.manualAccess && !thread.references.length && thread.mode === 'ask' && host &&
              (prompt === '检查服务器状态' || prompt === '排查磁盘占用') && checks.length) {
            setShowChecks(true);
            return;
          }
          const goal = thread.goal ? thread.goal + '\n' + t(prompt) : t(prompt);
          if (!thread.goal && thread.mode === 'ask' && prompt.includes('方案')) {
            patch({ goal, mode: 'plan', beforePlan: 'ask', drafts: undefined });
          } else if (!thread.goal && thread.mode === 'ask' && !thread.manualAccess && !thread.references.length && !prompt.includes('解释')) {
            patch({ goal, mode: 'diagnose' });
          } else patch({ goal });
          textarea.current?.focus();
        }}><OpsIcon name={prompts.length === 4 && index === 1 ? 'disk' : index === 0 ? 'pulse' : index === prompts.length - 1 ? 'list' : 'log'} />{t(prompt)}</button>)}</div>
    </div>}
    </div>}
  </div>;
}
