import React, { createContext, useCallback, useContext, useEffect, useId, useLayoutEffect, useRef, useState } from 'react';
import type { service } from '../../wailsjs/go/models';
import { pickLocalFolder, WorkspaceAI } from '../api';
import type { WorkspaceAIGrant, WorkspaceAIMode, WorkspaceAIUpdate } from '../api';
import { diagnostic, t } from '../i18n';
import { useToast } from '../components/Toast';
import { useAnchoredPopup } from '../components/useAnchoredPopup';
import Dropdown from '../components/Dropdown';
import { AgentAuthorization, authorize } from './AgentAuthorization';
import type { GrantDrafts } from './AgentAuthorization';
import { DiagnosticCards } from './DiagnosticCards';
import { isBackupRuleRequest, OpsMemoryPanel } from './OpsMemoryPanel';
import type { DiagnosticAction } from './diagnosticEvidence';
import { copyMenuText } from '../components/ContextMenu';
import type { InspectionRequest } from '../components/InspectionCenter';
import { OpsIcon } from '../components/OpsIcon';
import { duration, OperationTime } from '../components/OperationTime';
import { addImages, AIImages, imageTypes } from './AIImages';
import type { AIImage } from './AIImages';
import { AIModelPicker, effectiveEffort, type Effort } from './AIModelPicker';
import './AIWorkspace.css';

const kinds = {
  host: '主机', terminal: '终端', file: '文件', directory: '目录', container: '容器',
  log: '选中日志', table: '表', sql: 'SQL', database: '数据库', metric: '指标',
};
const modes = { ask: '问答', diagnose: '只读诊断', plan: '规划', agent: '执行（逐次审批）' };
const maxReferences = 16;
const encoder = new TextEncoder();

export type AIReference = {
  id: string;
  kind: keyof typeof kinds;
  name: string;
  source: string;
  workspaceId?: string;
  detail?: string;
  text?: string;
  window?: { from: string; until: string };
  grant?: WorkspaceAIGrant;
};

type Turn = {
  images?: AIImage[];
  taskId?: string;
  mode: WorkspaceAIMode;
  goal: string;
  references: AIReference[];
  result?: service.AgentRunResult;
  error?: string;
  usesMemory?: boolean;
};
type Conversation = {
  images?: AIImage[];
  title?: string;
  inspection?: InspectionRequest;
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
type ActiveRun = { started: number; label: string; goal: string; mode: WorkspaceAIMode; scope: string; thread: string; id: string; update?: WorkspaceAIUpdate; stopping?: boolean };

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

function referenceKind(item: AIReference) {
  return item.kind === 'terminal' && item.text ? t('终端选区') : t(kinds[item.kind]);
}

function selectedGrants(references: AIReference[]) {
  return Array.from(new Map(references.flatMap(({ grant }) => grant ? [[JSON.stringify(grant), grant] as const] : [])).values());
}

function referenceLabel(item: AIReference) {
  return [referenceKind(item), item.name, item.source].filter(Boolean).join(' · ');
}

type ConversationContext = { workspaceId?: string; id: string; label: string; host?: { id: string; alias: string } };

export function AIWorkspace({ source, contexts, hosts, children, active: pageActive, onOpen, onNavigate, taskPage,
  inspectionRequest, pendingChecks, onInspect, onSettings, onTask, onCommand, onReview, reviews }: {
  inspectionRequest?: InspectionRequest;
  pendingChecks?: InspectionRequest[];
  onInspect?(request: InspectionRequest): void;
  onSettings?(): void;
  onTask?(id: string): void;
  onCommand?(workspaceId: string, text: string): void;
  onReview?(id: string, request: InspectionRequest): void;
  reviews?: Record<string, string>;
  source?: string;
  contexts: ConversationContext[];
  hosts: AIReference[];
  children: React.ReactNode;
  active: boolean;
  onOpen(): void;
  onNavigate?(action: DiagnosticAction): boolean;
  taskPage?(grants: WorkspaceAIGrant[]): React.ReactNode;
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
  const [running, setRunning] = useState<ActiveRun>();
  const activeRun = useRef<ActiveRun>();
  const activeContext = contexts.find(item => item.id === contextId);
  useEffect(() => {
    if (!pageActive && source) setContextId(source);
  }, [pageActive, source]);
  const memoryHost = activeContext?.host;
  const projectKey = memoryHost && ('termferry.ops-project.' + memoryHost.id);
  const project = projectKey ? projects[projectKey] ?? localStorage.getItem(projectKey) ?? 'default' : '';
  const memoryScope = memoryHost && { project, serverId: memoryHost.id };
  const scope = memoryScope ? JSON.stringify([activeContext?.id, memoryScope.serverId, project]) : activeContext?.id ?? 'general';
  const attachmentScope = useRef({ source, contexts, projects });
  attachmentScope.current = { source, contexts, projects };
  const latestSessions = useRef(sessions);
  latestSessions.current = sessions;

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
    const currentScope = host && key
      ? JSON.stringify([context?.id, host.id, origin.projects[key] ?? localStorage.getItem(key) ?? 'default'])
      : context?.id ?? 'general';
    const session = latestSessions.current[currentScope] ?? initialSession;
    const thread = session.threads.find(thread => thread.id === session.selected)!;
    if (activeRun.current?.scope === currentScope && activeRun.current.thread === thread.id) {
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

      return {
        ...thread,
        references: [...references, item], drafts: undefined,
        goal: explain && !thread.goal.trim() ? t('请解释选中的内容') : thread.goal,
      };
    });
  }, [onOpen, updateThread]);
  const context = React.useMemo(() => ({ register, attach }), [register, attach]);

  useEffect(() => WorkspaceAI.subscribe((id, update) => {
    if (activeRun.current?.id !== id || activeRun.current.stopping) return;
    const next = { ...activeRun.current, update };
    activeRun.current = next;
    setRunning(next);
  }), []);

  async function stop() {
    const current = activeRun.current;
    if (!current || current.stopping) return;
    activeRun.current = { ...current, stopping: true };
    setRunning(activeRun.current);
    try {
      if (await WorkspaceAI.stop(current.id)) return;
    } catch {
      // The current run remains active if the stop request failed.
    }
    if (activeRun.current?.id === current.id) {
      activeRun.current = current;
      setRunning(current);
    }
  }

  const session = scope ? sessions[scope] ?? initialSession : initialSession;
  const thread = session.threads.find(({ id }) => id === session.selected)!;
  const registered = Object.values(catalog).flat();
  const connectedHosts = new Set(registered.filter(item => item.kind === 'host').map(item => item.grant?.serverId));
  const referencesByID = new Map<string, AIReference>();
  for (const item of [...hosts.filter(item => !connectedHosts.has(item.id.slice('host:'.length))), ...registered]) {
    const previous = referencesByID.get(item.id);
    referencesByID.set(item.id, { ...previous, ...item, text: item.text ?? previous?.text });
  }
  const references = [...referencesByID.values()];
  const handledInspection = useRef<InspectionRequest>();
  useEffect(() => {
    if (!inspectionRequest || handledInspection.current === inspectionRequest) return;
    handledInspection.current = inspectionRequest;
    const { rule, target, evidence } = inspectionRequest;
    const database = rule.kind === 'database' || rule.kind === 'backup';
    const candidates = references.filter(item => database
      ? item.kind === 'database' && item.grant?.connectionId === rule.target
      : !!rule.serverId && item.kind === 'host' && item.grant?.serverId === rule.serverId);
    const resource = candidates.length === 1 ? candidates[0] : undefined;
    const origin = !database && resource ? contexts.find(context => context.workspaceId === resource.workspaceId) : undefined;
    const host = origin?.host;
    const key = 'termferry.ops-project.' + host?.id;
    const nextScope = host ? JSON.stringify([origin.id, host.id, projects[key] ?? localStorage.getItem(key) ?? 'default']) : 'general';
    const next = emptyConversation(crypto.randomUUID());
    next.mode = 'diagnose';
    next.inspection = inspectionRequest;
    next.goal = t('请分析 {0} 的巡检结果，说明可能原因和处理建议。', target);
    next.references = [{ id: 'inspection:' + rule.id, kind: 'metric', name: t('巡检记录'), source: target, text: evidence }];
    if (resource) next.references.push(resource);
    setContextId(origin?.id ?? '');
    setShowMemory(false);
    setRuleRequest('');
    updateSession(nextScope, session => ({ threads: [...session.threads, next], selected: next.id }));
    setFocusRequest(value => value + 1);
  }, [inspectionRequest, references, contexts, projects, updateSession]);
  const active = running?.scope === scope && running?.thread === thread.id ? running : undefined;
  const history = thread.turns.filter(turn => turn.result?.status === 'completed' && !turn.usesMemory).slice(-4);
  const historyReferences = history.flatMap(turn => turn.references);
  const sources = [...historyReferences, ...thread.references];
  const sourceWorkspaces = Array.from(new Set(sources.flatMap(item => item.workspaceId ? [item.workspaceId] : [])));
  const sourceServers = Array.from(new Set([
    ...(memoryHost ? [memoryHost.id] : []),
    ...sources.flatMap(item => item.grant?.serverId ? [item.grant.serverId]
      : item.kind === 'host' && item.id.startsWith('host:') ? [item.id.slice('host:'.length)] : []),
  ]));

  async function send(effort: Effort) {
    if (!scope || activeRun.current || (!thread.goal.trim() && !thread.images?.length)) return;
    if (memoryScope && isBackupRuleRequest(thread.goal)) {
      setRuleRequest(scope);
      setShowMemory(true);
      return;
    }
    const opsMemory = memoryScope && thread.mode !== 'agent' && thread.memoryIDs?.length
      ? { scope: memoryScope, ids: thread.memoryIDs } : undefined;
    const turn: Turn = {
      mode: thread.mode, goal: thread.goal.trim() || t('请分析图片中的内容。'),
      images: thread.images, references: thread.references, usesMemory: !!opsMemory,
    };
    const selected = JSON.stringify({
      references: turn.references.map(({ kind, name, source, detail, text, window }) => ({ kind, name, source, detail, text, window })),
      history: history.map(({ goal, result }) => ({ goal: referenceText(goal, 1000), answer: referenceText(result?.answer ?? '', 1000) })),
    });
    if (encoder.encode(selected).length > 32768 || sourceWorkspaces.length > 32 || sourceServers.length > 32) {
      updateThread(scope, current => ({ ...current, turns: [...current.turns, { ...turn, error: t('引用范围过大，请减少引用或新建会话。') }] }));
      return;
    }
    const run = { scope, thread: thread.id, id: crypto.randomUUID(), started: Date.now(), mode: thread.mode,
      goal: turn.goal, label: activeContext?.label || t('通用会话') };
    if (thread.mode === 'agent') turn.taskId = run.id;
    activeRun.current = run;
    setRunning(run);
    const finish = (fields: Pick<Turn, 'result' | 'error'>) => updateThread(scope, current => ({
      ...current,
      drafts: undefined,
      images: fields.result?.status === 'completed' ? undefined : current.images,
      goal: fields.result?.status === 'completed' ? '' : current.goal,
      turns: [...current.turns, { ...turn, ...fields }],
    }), thread.id);

    try {
      const grants = thread.mode === 'diagnose' || thread.mode === 'agent'
        ? selectedGrants(turn.references)
        : [];
      const result = await WorkspaceAI.run(run.id, {
        mode: thread.mode, modelId: thread.modelId, modelName: thread.modelName, reasoningEffort: effort || undefined, sourceWorkspaces, sourceServers,
        goal: turn.goal, images: turn.images?.map(image => image.url), selected, sensitive: false, maxTurns: 0, opsMemory,
      }, thread.mode === 'agent' ? authorize(grants, thread.drafts ?? {}) : grants);
      finish({ result });
      if (turn.taskId && thread.inspection && result.status === 'completed' &&
        thread.references.some(item => item.id === 'inspection:' + thread.inspection?.rule.id)) {
        onReview?.(turn.taskId, thread.inspection);
      }
    } catch (error) {
      finish({ error: diagnostic(error) });
    } finally {
      activeRun.current = undefined;
      setRunning(undefined);
    }
  }

  const navigate = (action: DiagnosticAction) => { onNavigate?.(action); };
  const section = showMemory && memoryScope ? 'memory' : 'conversation';

  return <channel.Provider value={context}>
    {children}
    {taskPage?.(selectedGrants(references))}
    {pageActive && <div className="ai-page ops-page">
      <header className="ops-page-heading ai-page-heading">
        <h1>{t('AI 助手')}</h1>
        <div className="ai-page-tools">
          {onSettings && <button type="button" className="btn btn-primary" onClick={onSettings}>{t('配置 GPT')}</button>}
          {memoryScope && <button type="button" className="btn btn-ghost" aria-pressed={section === 'memory'} onClick={() => {
            setShowMemory(value => !value);
            setRuleRequest('');
          }}>{t(section === 'memory' ? '返回对话' : '运维记忆')}</button>}
          <div className="ai-context">
            <Dropdown aria-label={t('会话上下文')} value={activeContext?.id ?? ''} onValueChange={id => {
              setContextId(id);
              setRuleRequest('');
              setShowMemory(false);
            }}>
              <option value="">{t('通用会话')}</option>
              {contexts.map(item => <option key={item.id} value={item.id}>{item.label}</option>)}
            </Dropdown>
          </div>
        </div>
      </header>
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
          : <AIConversation key={scope} thread={thread} session={session}
            pending={memoryHost ? pendingChecks?.filter(item => item.rule.serverId === memoryHost.id) : undefined}
            onInspect={onInspect} context={activeContext} onSettings={onSettings} onTask={onTask} onCommand={onCommand} reviews={reviews}
            onDelete={id => updateSession(scope, current => {
              const threads = current.threads.filter(item => item.id !== id);
              if (!threads.length) return { threads: [emptyConversation('initial')], selected: 'initial' };
              return { threads, selected: current.selected === id ? threads[threads.length - 1].id : current.selected };
            })}
            patch={change => updateThread(scope, current => ({ ...current, ...change }))}
            onSelect={id => updateSession(scope, current => ({ ...current, selected: id }))}
            onNew={() => {
              const next = emptyConversation(crypto.randomUUID());
              updateSession(scope, current => ({ threads: [...current.threads, next], selected: next.id }));
              setFocusRequest(value => value + 1);
            }}
            references={references} history={history} active={active} otherRun={active ? undefined : running}
            onSend={send} onStop={stop} focusRequest={focusRequest} onNavigate={navigate}
            onMemory={memoryScope ? () => setShowMemory(true) : undefined} />}
      </div>
    </div>}
  </channel.Provider>;
}

function AIConversation({ thread, session, patch, onSelect, onNew, references, history, active, otherRun,
  onSend, onStop, focusRequest, onNavigate, onMemory, context, pending, onInspect, onSettings, onTask, onCommand, onDelete, reviews }: {
  context?: ConversationContext;
  pending?: InspectionRequest[];
  onInspect?(request: InspectionRequest): void;
  onSettings?(): void;
  onTask?(id: string): void;
  onCommand?(workspaceId: string, text: string): void;
  onDelete(id: string): void;
  reviews?: Record<string, string>;
  onMemory?(): void;
  thread: Conversation;
  session: Session;
  patch(change: Partial<Conversation>): void;
  onSelect(id: string): void;
  onNew(): void;
  references: AIReference[];
  history: Turn[];
  active?: ActiveRun;
  otherRun?: ActiveRun;
  onSend(effort: Effort): void;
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
  const [expandedHistory, setExpandedHistory] = useState(false);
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
  const label = (item: Conversation) => item.title || item.turns[0]?.goal.slice(0, 72) || item.goal.slice(0, 72) || t('新会话');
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
  const historyId = useId();
  const routePurposes = [thread.mode === 'ask' ? 'qa' : 'complex', 'sensitive'];
  const approved = new Set(policy?.routes?.filter(route => routePurposes.includes(route.purpose))
    .flatMap(({ primary, backup }) => [primary, backup]));
  const savedModels = policy?.automatic ? models : models.filter(({ id }) => approved.has(id));
  const availableModels = [...savedModels, ...remoteCatalog.filter(item =>
    savedModels.some(saved => saved.id === item.id && saved.baseUrl === item.baseUrl && saved.provider === item.provider) &&
    !savedModels.some(saved => saved.id === item.id && saved.model === item.model))];
  const primary = policy?.routes?.find(route => route.purpose === routePurposes[0])?.primary;
  const selectedModel = availableModels.find(item => item.id === (thread.modelId || primary) &&
    (!thread.modelName || item.model === thread.modelName));
  const effort = effectiveEffort(selectedModel, thread.effort);

  async function refreshCatalog(configurations = models) {
    if (catalogLoading.current || !configurations.length) return;
    catalogLoading.current = true;
    const generation = ++catalogGeneration.current;
    setCatalogStatus(t('正在获取模型列表…'));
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
      : remote.length ? t('已获取 {0} 个 GPT 模型', remote.length) : t('接口没有返回 GPT 模型'));
    catalogLoading.current = false;
  }

  useEffect(() => {
    let alive = true;
    Promise.all([WorkspaceAI.models(), WorkspaceAI.policy()]).then(([models, policy]) => {
      if (alive) {
        setModels(models ?? []);
        setPolicy(policy);
        if (policy?.automatic) void refreshCatalog(models ?? []);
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
  const noModel = Boolean(policy && !availableModels.length);
  const ruleIntent = !!onMemory && isBackupRuleRequest(thread.goal);
  const remaining = 4096 - encoder.encode(thread.goal.trim()).length;
  const host = references.find(item => item.kind === 'host' && item.grant && item.workspaceId === context?.workspaceId);
  const hasGrant = thread.references.some(item => !!item.grant);
  const prompts = context?.id.startsWith('database:') || thread.references.some(item => ['database', 'sql', 'table'].includes(item.kind))
    ? ['分析慢查询', '检查数据库连接', '生成优化方案']
    : thread.references.some(item => item.text) ? ['解释选中内容', '分析错误原因', '给出修复步骤']
      : ['检查服务器状态', '排查磁盘占用', '分析错误日志', '生成运维方案'];
  const canSend = !active && !otherRun && !readingImages && (!!thread.goal.trim() || !!thread.images?.length) && remaining >= 0
    && (ruleIntent || (!!policy && !noModel && !modelError && (!thread.modelId || !!selectedModel)));
  const empty = !thread.turns.length && !active;
  const emptyScope = !thread.references.length && !thread.memoryIDs?.length && !history.length;
  const [expandedScope, setExpandedScope] = useState<Turn>();
  const last = thread.turns.at(-1);
  const canFoldScope = last?.result?.status === 'completed' && last.mode === thread.mode && last.references === thread.references &&
    !thread.memoryIDs?.length && thread.mode !== 'agent' && !picking && !emptyScope;
  const folded = canFoldScope && expandedScope !== last;
  const resourceNames = thread.references.filter(item => item.grant).map(item => item.name);

  function toggleReference(item: AIReference) {
    if (selectedIds.has(item.id)) {
      if (item.id === previewReferenceId) setPreviewReferenceId(undefined);
      patch({ drafts: undefined, references: thread.references.filter(reference => reference.id !== item.id) });
    } else if (thread.references.length < maxReferences) {
      patch({ references: [...thread.references, item] });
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
        patch({ references: [...thread.references, {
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
      <div className="ai-thread-list">
        {session.threads.slice().reverse().filter(item => label(item).toLowerCase().includes(historyQuery.trim().toLowerCase()))
          .map(item => <button type="button" key={item.id} aria-pressed={thread.id === item.id}
            title={label(item)} onClick={() => onSelect(item.id)}>{label(item)}</button>)}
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
        <button type="button" className="btn btn-danger-ghost btn-sm" disabled={!!active} onClick={() => { onDelete(thread.id); setDeleting(undefined); }}>{t('确认删除')}</button>
        <button type="button" className="btn btn-sm btn-ghost" onClick={() => setDeleting(undefined)}>{t('取消')}</button>
      </div> : <div className="ai-actions">
        <button type="button" className="btn btn-sm btn-ghost" onClick={() => setRename(label(thread))}>{t('重命名')}</button>
        <button type="button" className="btn btn-sm btn-ghost" disabled={!!active} onClick={() => setDeleting(thread.id)}>{t('删除会话')}</button>
      </div>}
    </aside>}
    <div className="ai-conversation"  data-empty={empty} onKeyDown={event => {
    if (picking && event.key === 'Escape' && !event.nativeEvent.isComposing && !event.defaultPrevented) {
      event.preventDefault();
      setPicking(false);
      textarea.current?.focus({ preventScroll: true });
    }
  }}>
    <header className="ai-heading">
      {run && <span className="ai-run">{run.label} · {t(modes[run.mode])} · {duration(elapsed)} · {run.goal.slice(0, 60)}
        {run.mode === 'agent' && onTask && <button type="button" className="btn btn-sm btn-ghost" onClick={() => onTask(run.id)}>{t('查看执行进度')}</button>}
      </span>}
      <button type="button" className="btn btn-sm btn-ghost" onClick={onNew}><OpsIcon name="plus" />{t('新会话')}</button>
      <button type="button" className="btn btn-sm btn-ghost" aria-expanded={expandedHistory} aria-controls={historyId}
        onClick={() => setExpandedHistory(value => !value)}><OpsIcon name="history" />{t('会话历史')}</button>
    </header>
    {empty && <div className="ai-start">
      <h2><OpsIcon name="ai" size={32} />{t(thread.inspection ? '分析巡检结果' : '你想排查什么？')}</h2>
      {thread.inspection && <p>{thread.inspection.target} · {thread.inspection.before}</p>}
    </div>}
    <div className="ai-messages"  ref={messages} hidden={empty} tabIndex={0} aria-label={t('会话消息')}>
      {thread.turns.map((turn, index) => <article key={index}>
        <p className="ai-user-message">{turn.goal}</p>
        {!!turn.images?.length && <AIImages images={turn.images} />}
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
            <button type="button" className="btn btn-sm btn-ghost" onClick={() => textarea.current?.focus()}>{t('继续追问')}</button>
          </div>
        </>}
        {turn.taskId && onTask && <button type="button" className="btn btn-sm btn-ghost" onClick={() => onTask(turn.taskId!)}>{t('查看执行任务')}</button>}
        {turn.taskId && reviews?.['ai:' + turn.taskId] && <p role="status">{reviews['ai:' + turn.taskId]}</p>}
        {!!turn.result?.opsMemory?.length && <details>
          <summary>{t('引用的运维记忆')}</summary>
          <ul>{turn.result.opsMemory.map(entry => <li key={entry.id}>
            {entry.title} · <time dateTime={entry.observedOn}>{entry.observedOn}</time> · {entry.source}
            {entry.needsReview && <> · {t('待复核')}</>}
          </li>)}</ul>
        </details>}
        {!!turn.result?.steps?.length && <ol>{turn.result.steps.map(({ action, risk }, index) => <li key={index}>{action} · {risk}</li>)}</ol>}
        {!!turn.result?.evidence?.length && <DiagnosticCards evidence={turn.result.evidence}
          grants={turn.references.flatMap(item => item.grant ? [item.grant] : [])}
          remaining={turn.result.remaining} onNavigate={onNavigate} />}
        {(turn.error || turn.result?.reason) && <p className="ai-error" role={turn.result?.status === 'canceled' ? 'status' : 'alert'}>{turn.error || diagnostic(turn.result?.reason)}</p>}
      </article>)}
      {active && <article>
        <p className="ai-user-message">{active.goal}</p>
        {!!thread.images?.length && <AIImages images={thread.images} />}
        {active.update?.preview && <p className="ai-answer">{active.update.preview}</p>}
        <p role="status">{t(active.stopping ? '正在停止…' : active.update?.phase === 'reading' ? '正在读取引用资源…'
          : active.update?.phase === 'receiving' ? '正在接收回复…' : '正在请求模型…')}</p>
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
      onSubmit={event => { event.preventDefault(); if (canSend) onSend(effort); }}>
      <section className="ai-scope" aria-label={t('发送范围')}>
        <div className="ai-composer-top">
          <span>{t('发送范围')}</span>
          {!!thread.references.length && <ul className="ai-references" role="list" aria-label={t('已引用资源')}>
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
          <button type="button" ref={pickerTrigger} className="btn btn-sm ai-mention" disabled={!!active}
            aria-controls={picking ? pickerId : undefined} aria-expanded={picking} onClick={() => picking ? setPicking(false) : beginPicking()}>{t('@ 引用资源')}</button>
        </div>
        {previewReference && <div id={referencePreviewId} className="ai-reference-preview">
          <strong>{referenceLabel(previewReference)}</strong>
          {previewReference.detail && previewReference.detail !== referenceKind(previewReference) && <small>{previewReference.detail}</small>}
          {previewReference.window && <small>{previewReference.window.from} → {previewReference.window.until}</small>}
          {thread.mode === 'diagnose' && previewReference.grant && <small>{t('允许只读诊断')}</small>}
          {previewReference.text && <pre>{previewReference.text}</pre>}
        </div>}
        {modelError && <p role="alert" className="ai-error">{modelError}</p>}
        {noModel && <p role="status">{t('请先在设置中保存 GPT API Key。')}
          {onSettings && <button type="button" className="btn btn-sm" onClick={onSettings}>{t('前往配置')}</button>}</p>}
        {!!thread.images?.length && <span>{t('{0} 张图片', thread.images.length)}</span>}
        {emptyScope && !thread.images?.length && <span className="ai-scope-empty">{t('没有资源引用')}</span>}
        {canFoldScope ? <button className="ai-scope-toggle" type="button" aria-expanded={!folded}
          onClick={() => setExpandedScope(folded ? last : undefined)}>
          <span>{t('{0} 项引用', thread.references.length)} · {t('{0} 轮对话', history.length)}</span>
          {hasGrant && thread.mode === 'diagnose' && <span>{t('只读')} · {resourceNames.join('、')}</span>}
        </button> : null}
        {(thread.mode === 'diagnose' || thread.mode === 'agent') && !hasGrant && !active && <div className="ai-access-note">
          {t('仅分析已提供的内容，尚未授权访问实时资源。')}
          {host && <button type="button" className="btn btn-sm btn-ghost" onClick={() => toggleReference(host)}>{t('引用当前主机')} · {host.name}</button>}
        </div>}
        {thread.mode !== 'agent' && !!thread.memoryIDs?.length && <div className="ai-actions">
          <button type="button" className="btn btn-sm" onClick={onMemory}>{t('运维记忆引用 {0} 条', thread.memoryIDs.length)}</button>
          <button type="button" className="btn btn-sm btn-ghost" disabled={!!active} onClick={() => patch({ memoryIDs: [] })}>{t('清除记忆引用')}</button>
        </div>}
        {!folded && history.length > 0 && <details>
          <summary>{t('前 {0} 轮对话摘要', history.length)}</summary>
          {history.map((turn, index) => <div key={index}><p>{referenceText(turn.goal, 1000)}</p><p className="ai-answer">{referenceText(turn.result?.answer ?? '', 1000)}</p><small>{turn.references.map(referenceLabel).join('、')}</small></div>)}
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
            onSend(effort);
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
          title={t('选择、拖放或粘贴图片，最多 4 张')} disabled={!!active || readingImages}
          onClick={() => imageInput.current?.click()}>
          <OpsIcon name="image" size={18} /><span>{t(readingImages ? '处理中…' : '上传图片')}</span>
        </button>
        <AIModelPicker key={thread.id} models={availableModels} selected={selectedModel} modelId={thread.modelId} modelName={thread.modelName}
          catalogStatus={policy?.automatic ? catalogStatus : undefined}
          refreshCatalog={policy?.automatic ? () => void refreshCatalog() : undefined}
          effort={effort} disabled={!!active} onSettings={onSettings}
          change={(modelId, modelName, effort) => patch({ modelId, modelName, effort })} />
        <div className="ai-field">
          <span>{t('模式')}</span>
          <Dropdown aria-label={t('模式')} value={thread.mode} disabled={!!active}
            onValueChange={mode => patch({ mode: mode as WorkspaceAIMode, modelId: '', modelName: undefined, effort: undefined, drafts: undefined })}>
            {Object.entries(modes).map(([value, label]) => <option key={value} value={value}>{t(label)}</option>)}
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
          : <button type="submit" className="btn btn-sm btn-primary" disabled={!canSend}
              title={t('{0} + Enter 发送', navigator.platform.includes('Mac') ? '⌘' : 'Ctrl')}><OpsIcon name="send" />{t(ruleIntent ? '预览生产发布备份规则' : '发送')}</button>}
      </footer>
    </form>
    {empty && !thread.inspection && <div className="ai-suggestions">
      <div className="ai-prompts">{prompts.map((prompt, index) => <button type="button" key={prompt}
        className="btn btn-ghost" onClick={() => {
          const goal = thread.goal ? thread.goal + '\n' + t(prompt) : t(prompt);
          patch(!thread.goal && thread.mode === 'ask' && !thread.modelId && !thread.references.length
            ? { goal, mode: prompt.includes('方案') ? 'plan' : 'diagnose' } : { goal });
          textarea.current?.focus();
        }}><OpsIcon name={prompts.length === 4 && index === 1 ? 'disk' : index === 0 ? 'pulse' : index === prompts.length - 1 ? 'list' : 'log'} />{t(prompt)}</button>)}</div>
      {!!pending?.length && onInspect && <section className="ai-incidents">
        <h3>{t('待处理巡检')} · {pending.length}</h3>
        {pending.map(item => <button key={item.rule.id} type="button" onClick={() => onInspect(item)}>
          <OpsIcon name="pulse" size={20} />
          <span><strong>{item.target}</strong> · {item.before}
            {item.threshold !== '—' && <small>{t('阈值')} {item.threshold}</small>}</span>
          {item.at && <OperationTime value={item.at} />}
          <b>{t('分析原因')} <OpsIcon name="arrow" /></b>
        </button>)}
      </section>}
    </div>}
    </div>
  </div>;
}
