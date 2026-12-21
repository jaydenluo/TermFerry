import type { service } from '../../wailsjs/go/models';
import type { WorkspaceAIGrant } from '../api';
import type { ResourcePoint } from './ResourceTrend';

export type EvidenceView = {
  workspaceId: string;
  peerWorkspaceId?: string;
  peerSource?: service.ToolResource;
  arguments?: string;
  snapshot?: string;
  snapshotOmitted?: boolean;
};
export type DiagnosticEvidence = service.AgentEvidence & { view?: EvidenceView };
export type Window = { from: string; until: string };
export type Section = {
  source: string;
  time: string;
  zone: string;
  window?: Window;
  missing: string[];
  truncated: boolean;
  data?: unknown;
  observedFrom?: string;
  observedUntil?: string;
};
export type Endpoint = {
  workspaceId: string;
  connectionId: string;
  database: string;
  schema: string;
  table: string;
};
export type DiagnosticAction =
  | { kind: 'monitor'; workspaceId: string; serverId: string; section: Section }
  | { kind: 'file'; workspaceId: string; serverId: string; directory: string; path?: string }
  | { kind: 'logs' | 'trend'; workspaceId: string; serverId: string; containerId: string; containerName: string; section: Section }
  | { kind: 'database'; endpoint: Endpoint; query?: { columns: string[]; limit: number; explain: boolean }; structure?: boolean }
  | { kind: 'compare'; source: Endpoint; target: Endpoint };

export function object(value: unknown): Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, unknown> : {};
}
export function parse(value?: string): Record<string, unknown> {
  try { return object(JSON.parse(value || '')); } catch { return {}; }
}
export function sections(evidence: DiagnosticEvidence): [string, Section][] {
  const snapshot = parse(evidence.view?.snapshot ?? evidence.content);
  const candidates = evidence.tool === 'ssh.diagnose' ? Object.entries(snapshot)
    : evidence.tool === 'disk.scan' ? [['disk', snapshot] as const] : [];
  return candidates.flatMap(([key, item]) => {
    const value = object(item);
    if (typeof value.source !== 'string' || typeof value.time !== 'string') return [];
    return [[key, {
      ...value, missing: Array.isArray(value.missing) ? value.missing.filter((x): x is string => typeof x === 'string') : [],
      truncated: value.truncated === true,
    } as Section]];
  });
}
function absolute(path: unknown): path is string {
  return typeof path === 'string' && path.startsWith('/') && path.length <= 4096 &&
    !/[\x00-\x1f\\]/.test(path) && !path.includes('[redacted]') &&
    (path === '/' || path.slice(1).split('/').every(part => part && part !== '.' && part !== '..'));
}
function within(root: string, path: unknown): path is string {
  return absolute(root) && absolute(path) && (path === root || path.startsWith(root === '/' ? '/' : root + '/'));
}
function relative(root: string, path: unknown) {
  if (typeof path !== 'string') return undefined;
  if (path === '' || path === '.') return absolute(root) ? root : undefined;
  const joined = (root === '/' ? '' : root) + '/' + path;
  return within(root, joined) ? joined : undefined;
}
export function parent(path: string) { return path.slice(0, path.lastIndexOf('/')) || '/'; }
const identifier = /^[A-Za-z_][A-Za-z0-9_]{0,62}$/;
const isIdentifier = (value: unknown): value is string => typeof value === 'string' && identifier.test(value);
function matches(resource: service.ToolResource | undefined, workspace: string, grant: WorkspaceAIGrant) {
  if (!resource || !workspace || workspace !== grant.workspaceId || resource.kind !== grant.kind) return false;
  if (grant.kind === 'database') return resource.resourceId === [grant.connectionId, grant.database, grant.schema].join('/');
  return resource.serverId === grant.serverId && resource.account === grant.account && resource.resourceId === grant.resourceId;
}
function endpoint(resource: service.ToolResource | undefined, workspace: string, grants: WorkspaceAIGrant[], table: unknown): Endpoint | undefined {
  const grant = grants.find(item => item.kind === 'database' && matches(resource, workspace, item));
  if (!grant || !isIdentifier(grant.database) || !isIdentifier(grant.schema) || !isIdentifier(table)) return undefined;
  return { workspaceId: workspace, connectionId: grant.connectionId, database: grant.database, schema: grant.schema, table };
}

export function containerIdentity(evidence: DiagnosticEvidence) {
  const args = parse(evidence.view?.arguments);
  const id = typeof args.containerId === 'string' ? args.containerId : '';
  const inventory = sections(evidence).find(([key]) => key === 'containers')?.[1].data;
  const containers = object(inventory).containers;
  const container = Array.isArray(containers) ? containers.map(object).find(item => item.id === id) : undefined;
  const name = typeof container?.name === 'string' ? container.name : id.slice(0, 12);
  return { id, name, label: [container?.name, container?.service, container?.image].filter(x => typeof x === 'string').join(' ') };
}

// Every link is derived from an executed read and its original, user-reviewed grant.
// Neither the answer nor arbitrary URLs, commands or model-supplied navigation is used.
export function evidenceAction(evidence: DiagnosticEvidence, grants: WorkspaceAIGrant[], key?: string, file?: string): DiagnosticAction | undefined {
  const view = evidence.view;
  if (!view?.workspaceId || !view.arguments || evidence.status !== 'succeeded') return undefined;
  const grant = grants.find(item => matches(evidence.source, view.workspaceId, item));
  if (!grant) return undefined;
  const args = parse(view.arguments);
  const workspaceId = view.workspaceId;
  const serverId = evidence.source.serverId;
  switch (evidence.tool) {
    case 'ssh.diagnose': {
      if (grant.kind !== 'workspace') return undefined;
      if (key === 'host') {
        const section = sections(evidence).find(([name]) => name === key)?.[1];
        return section && { kind: 'monitor', workspaceId, serverId, section };
      }
      if (key !== 'logs' && key !== 'trend') return undefined;
      const section = sections(evidence).find(([name]) => name === key)?.[1];
      const container = containerIdentity(evidence);
      if (!section || !/^[a-f0-9]{64}$/.test(container.id) || !section.window) return undefined;
      return { kind: key, workspaceId, serverId, containerId: container.id, containerName: container.name, section };
    }
    case 'disk.scan':
    case 'files.search':
    case 'files.read_lines':
    case 'files.compare': {
      if (grant.kind !== 'remote_directory' || !absolute(grant.resourceId)) return undefined;
      const root = grant.resourceId;
      const snapshot = parse(view.snapshot);
      let path: string | undefined;
      let directory = root;
      if (evidence.tool === 'disk.scan' && file) {
        const ranked = object(snapshot.data).largestFiles;
        if (!Array.isArray(ranked) || !ranked.some(item => object(item).path === file) || !within(root, file) || file === root) return undefined;
        path = file;
      } else if (evidence.tool === 'files.read_lines') {
        path = relative(root, args.path);
        if (!path || path === root || snapshot.path !== args.path) return undefined;
      } else if (evidence.tool === 'files.search' && file) {
        if (!Array.isArray(snapshot.paths) || !snapshot.paths.includes(file)) return undefined;
        const base = relative(root, args.path ?? '.');
        if (!base || snapshot.path !== (args.path || '.')) return undefined;
        path = relative(base, file);
        if (!path || path === base) return undefined;
      } else if (evidence.tool === 'files.search' || evidence.tool === 'files.compare') {
        const base = relative(root, (evidence.tool === 'files.search' ? args.path : args.remotePath) ?? '.');
        if (!base) return undefined;
        directory = base;
      }
      return { kind: 'file', workspaceId, serverId, directory: path ? parent(path) : directory, path };
    }
    case 'database.compare': {
      const source = endpoint(evidence.source, workspaceId, grants, args.sourceTable);
      const target = endpoint(view.peerSource, view.peerWorkspaceId ?? '', grants, args.targetTable);
      if (!source || !target) return undefined;
      return { kind: 'compare', source, target };
    }
    case 'database.query':
    case 'database.explain':
    case 'database.structure': {
      const target = endpoint(evidence.source, workspaceId, grants, args.table);
      if (!target) return undefined;
      if (evidence.tool === 'database.structure') return { kind: 'database', endpoint: target, structure: true };
      if (!Array.isArray(args.columns) || !args.columns.length || args.columns.length > 64 || !args.columns.every(isIdentifier)) return undefined;
      const limit = args.limit === undefined || args.limit === 0 ? 100 : args.limit;
      if (typeof limit !== 'number' || !Number.isInteger(limit) || limit < 1 || limit > 1000) return undefined;
      return { kind: 'database', endpoint: target, query: { columns: args.columns, limit, explain: evidence.tool === 'database.explain' } };
    }
    default: return undefined;
  }
}

export function utc(time: unknown): number | undefined {
  // Explicit offset or milliseconds since epoch only. Never apply the desktop's timezone to a remote local time.
  if (typeof time === 'number' && Number.isFinite(time) && time > 0 && time <= 8.64e15) return time;
  if (typeof time !== 'string' || !/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/.test(time)) return undefined;
  const result = Date.parse(time);
  return Number.isFinite(result) && result > 0 ? result : undefined;
}
export function clockEstimate(host?: Section) {
  if (!host || !object(host.data).collectedAt) return undefined;
  const remote = utc(object(host.data).collectedAt);
  const start = utc(host.observedFrom), end = utc(host.observedUntil);
  if (remote === undefined || start === undefined || end === undefined || end < start) return undefined;
  // Remote clock is reported at second resolution. Include timestamp quantization and probe duration.
  return { offset: remote + 500 - (start + end) / 2, uncertainty: (end - start) / 2 + 500 };
}

export function logEvents(text: unknown) {
  if (typeof text !== 'string') return [];
  return text.split('\n').filter(Boolean).map(line => {
    const stamp = /^(\S+)\s/.exec(line)?.[1];
    return { time: utc(stamp), original: stamp, text: line };
  });
}

export function trendPoints(section: Section, field: 'cpu' | 'memory'): ResourcePoint[] {
  if (!Array.isArray(section.data)) return [];
  const start = utc(section.window?.from), end = utc(section.window?.until);
  if (start === undefined || end === undefined || end <= start) return [];
  const points = section.data.map(object).flatMap(sample => {
    const time = utc(sample.time), value = sample[field];
    return time !== undefined && time >= start && time <= end &&
      typeof value === 'number' && Number.isFinite(value) && value >= 0 ? [{ time, value, breakBefore: true }] : [];
  }).sort((a, b) => a.time - b.time);
  // As collector cadence is not part of this snapshot, display its discrete observations.
  // A missing interval cannot acquire a fabricated line or zero sample.
  return points;
}
