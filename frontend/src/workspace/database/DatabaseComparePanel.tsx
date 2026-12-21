import { useToolActivity } from './DatabaseToolActivity';
import { useEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { CancelDatabaseRequest, CompareDatabaseData, CompareDatabaseStructure } from '../../../wailsjs/go/main/App';
import { service } from '../../../wailsjs/go/models';
import Dropdown from '../../components/Dropdown';
import { copyMenuText } from '../../components/ContextMenu';
import { diagnostic, t } from '../../i18n';
import type { ConnectedDatabaseWorkspace } from './types';
import { DatabaseRowDifferences, DifferenceCounts, differenceKinds } from './DatabaseRowDifferences';
import type { DifferenceExclusions, DifferenceKind } from './DatabaseRowDifferences';
import './DatabaseComparePanel.css';

type Endpoint = service.DatabaseCompareEndpoint;
type Mapping = { source: string; target: string };
type Mode = 'structure' | 'data';
const pageSize = 50;

export type DatabaseCompareHandoff = {
  tables: {
    input: service.DatabaseDataCompareInput;
    fingerprint: string;
    approved: DifferenceExclusions;
    remove?: boolean;
  }[];
  update: boolean;
  remove: boolean;
};
type TableComparison = Omit<DatabaseCompareHandoff['tables'][number], 'remove'> & {
  id: string;
  result?: service.DatabaseDataCompareResult;
  stale?: boolean;
  error?: string;
};

const differenceLabels: Record<string, string> = {
  sourceOnly: '仅源端', targetOnly: '仅目标端', changed: '已变更', equal: '一致',
  duplicateKey: '重复键', nullKey: '空键', collationConflict: '排序规则冲突',
};
const objectLabels: Record<string, string> = { table: '表', column: '字段', index: '索引', constraint: '约束' };

export function makeEndpoint(workspaces: ConnectedDatabaseWorkspace[], workspaceId: string, profileId?: string): Endpoint {
  const workspace = workspaces.find((item) => item.workspaceId === workspaceId);
  const profile = workspace?.endpoints.find((item) => item.profileId === profileId) ?? workspace?.endpoints[0];
  return { workspaceId, connectionId: profile?.profileId ?? '', database: profile?.database ?? '', schema: '', table: '' };
}

function workspaceLabel(workspaces: ConnectedDatabaseWorkspace[], workspace: ConnectedDatabaseWorkspace) {
  return workspaces.some(item => item !== workspace && item.name === workspace.name)
    ? `${workspace.name} · ${workspaces.indexOf(workspace) + 1}` : workspace.name;
}

export function endpointLabel(workspaces: ConnectedDatabaseWorkspace[], endpoint: Endpoint) {
  const workspace = workspaces.find(item => item.workspaceId === endpoint.workspaceId);
  const profile = workspace?.endpoints.find(item => item.profileId === endpoint.connectionId);
  if (!workspace || !profile) return t('选择数据库连接');
  const database = endpoint.database.trim() || profile.database;
  const schema = profile.engine === 'postgres' ? endpoint.schema.trim() : '';
  return [workspaceLabel(workspaces, workspace), profile.name, [database, schema].filter(Boolean).join('.')].filter(Boolean).join(' / ');
}

export function DatabaseDirection({ label, source, target }: { label: string; source: string; target: string }) {
  return <div className="db-compare-flow" role="group" aria-label={label}>
    <span title={source}>{source}</span>
    <span aria-hidden="true">→</span>
    <span title={target}>{target}</span>
  </div>;
}

export function parseMappings(text: string): Mapping[] {
  return text.split('\n').map((line) => line.trim()).filter(Boolean).map((line) => {
    const [source, mappedTarget, ...extra] = line.split('→').map((value) => value.trim());
    const target = mappedTarget ?? source;
    if (!source || !target || extra.length) throw new Error(t('每行填写一个名称或一组「源 → 目标」映射。'));
    return { source, target };
  });
}

export default function DatabaseComparePanel({ workspaces, workspaceId, profileId, onSync, initial }: {
  workspaces: ConnectedDatabaseWorkspace[];
  workspaceId: string;
  profileId: string;
  onSync(handoff: DatabaseCompareHandoff): void;
  initial?: { source: Endpoint; target: Endpoint };
}) {
  const [mode, setMode] = useState<Mode>(initial ? 'data' : 'structure');
  const [source, setSource] = useState(() => initial?.source ?? makeEndpoint(workspaces, workspaceId, profileId));
  const [target, setTarget] = useState(() => initial?.target ?? makeEndpoint(workspaces, workspaces.find((item) => item.workspaceId !== workspaceId)?.workspaceId || workspaceId));
  const [tableMappings, setTableMappings] = useState('');
  const [keyColumns, setKeyColumns] = useState('');
  const [columnMappings, setColumnMappings] = useState('');
  const [ignoreColumns, setIgnoreColumns] = useState('');
  const [filter, setFilter] = useState({ source: '', target: '', value: '', isNull: false });
  const [structure, setStructure] = useState<service.DatabaseStructureCompareResult>();
  const [rows, setRows] = useState<TableComparison[]>([]);
  const [revision, setRevision] = useState(0);
  const [changed, setChanged] = useState(false);
  const [showEqual, setShowEqual] = useState(false);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  useToolActivity('compare', busy, source, target);
  const [canceling, setCanceling] = useState(false);
  const pending = useRef<{ id: string; workspaceId: string; canceled: boolean }>();
  const activeProfile = (endpoint: Endpoint) => workspaces.find((entry) => entry.workspaceId === endpoint.workspaceId)
    ?.endpoints.find((item) => item.profileId === endpoint.connectionId);
  const sourceProfile = activeProfile(source);
  const targetProfile = activeProfile(target);
  const sameEngine = !!sourceProfile && !!targetProfile && sourceProfile.engine === targetProfile.engine;
  const identical = source.workspaceId === target.workspaceId && source.connectionId === target.connectionId &&
    source.database === target.database && source.schema === target.schema && source.table === target.table && !tableMappings.trim();

  useEffect(() => () => {
    const request = pending.current;
    pending.current = undefined;
    if (request) void CancelDatabaseRequest(request.workspaceId, request.id).catch(() => {});
  }, []);

  function clearResult() {
    setError('');
    setStructure(undefined);
    setRows([]);
    setChanged(false);
  }

  async function compare() {
    if (pending.current || !sameEngine || identical) return;
    const request = { id: crypto.randomUUID(), workspaceId: source.workspaceId, canceled: false };
    pending.current = request;
    setBusy(true);
    setRevision((value) => value + 1);
    setCanceling(false);
    setError('');
    try {
      const input = { source, target };
      if (mode === 'structure') {
        const result = await CompareDatabaseStructure(service.DatabaseStructureCompareInput.createFrom({
          ...input, tableMappings: parseMappings(tableMappings),
        }), request.id);
        if (pending.current === request && !request.canceled) setStructure(result);
      } else {
        const pairs = parseMappings(tableMappings);
        if (pairs.length > 50 || new Set(pairs.map((pair) => pair.target)).size !== pairs.length) {
          throw new Error(t('最多比较 50 张表，每张目标表只能出现一次。'));
        }
        const entries = pairs.length ? pairs : [{ source: source.table, target: target.table }];
        const options = {
          keyColumns: parseMappings(keyColumns), columnMappings: parseMappings(columnMappings),
          ignoreColumns: ignoreColumns.split('\n').map((item) => item.trim()).filter(Boolean),
          filter: filter.source ? { ...filter, target: filter.target || filter.source } : undefined,
          offset: 0, limit: pageSize,
        };
        const results: TableComparison[] = [];
        let dataChanged = false;
        for (const pair of entries) {
          if (pending.current !== request || request.canceled) return;
          request.id = crypto.randomUUID();
          const comparison = service.DatabaseDataCompareInput.createFrom({
            ...options, source: { ...source, table: pair.source }, target: { ...target, table: pair.target },
          });
          const id = JSON.stringify(pair);
          try {
            const result = await CompareDatabaseData(comparison, request.id);
            const previous = rows.find((row) => row.id === id);
            const same = previous?.fingerprint === result.fingerprint;
            dataChanged ||= !!previous?.fingerprint && !same;
            results.push({ id, input: comparison, result, fingerprint: result.fingerprint, approved: same ? previous.approved : {} });
          } catch (failure) {
            if (request.canceled) throw failure;
            results.push({ id, input: comparison, fingerprint: '', approved: {}, error: diagnostic(failure) });
          }
        }
        if (pending.current === request && !request.canceled) {
          setRows(results);
          setChanged(dataChanged);
        }
      }
    } catch (failure) {
      if (pending.current === request) setError(request.canceled ? t('已取消比较') : diagnostic(failure));
    } finally {
      if (pending.current === request) {
        if (request.canceled) setError(t('已取消比较'));
        pending.current = undefined;
        setBusy(false);
        setCanceling(false);
      }
    }
  }

  function cancel() {
    const request = pending.current;
    if (!request || canceling) return;
    request.canceled = true;
    setCanceling(true);
    void CancelDatabaseRequest(request.workspaceId, request.id).catch((failure) => {
      if (pending.current !== request) return;
      request.canceled = false;
      setCanceling(false);
      setError(diagnostic(failure));
    });
  }

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (busy || !sameEngine || identical) return;
    void compare();
  }

  const candidates = rows.filter((row) => row.result?.comparisonMode === 'full' && Object.keys(row.approved).length > 0);
  const canTransfer = sameEngine && candidates.length > 0 && !rows.some((row) => row.stale);
  function transfer() {
    if (!canTransfer) return;
    onSync({
      tables: candidates.map(({ input, fingerprint, approved, result }) => ({ input, fingerprint, approved, remove: !!result?.canDelete })),
      update: candidates.some(({ approved }) => Object.values(approved).includes('changed')),
      remove: candidates.some(({ approved }) => Object.values(approved).includes('targetOnly')),
    });
  }

  return <section className="db-compare-panel" aria-label={t('比较数据库')}>
    <form onSubmit={submit}>
      <div className="db-compare-header">
        <div className="db-view-tabs" role="group" aria-label={t('比较类型')}>
          {(['structure', 'data'] as const).map((kind) => <button key={kind} type="button" aria-pressed={mode === kind}
            disabled={busy} onClick={() => { if (mode !== kind) { setMode(kind); clearResult(); } }}>
            {t(kind === 'structure' ? '结构比较' : '数据比较')}</button>)}
        </div>
      </div>
      <div className="db-compare-content">
        <div className="db-compare-endpoints">
          <EndpointPanel title={t('源端')} endpoint={source} workspaces={workspaces} engine={sourceProfile?.engine} mode={mode} busy={busy} hideTable={mode === 'data' && !!tableMappings.trim()}
            onChange={(next) => { setSource(next); clearResult(); }} />
          <EndpointPanel title={t('目标端')} endpoint={target} workspaces={workspaces} engine={targetProfile?.engine} mode={mode} busy={busy} hideTable={mode === 'data' && !!tableMappings.trim()}
            onChange={(next) => { setTarget(next); clearResult(); }} />
        </div>
        {(!sourceProfile || !targetProfile) && <p className="db-message">{t('请先打开要比较的数据库连接。')}</p>}
        {sourceProfile && targetProfile && !sameEngine && <p className="db-message">{t('请选择相同引擎的连接。')}</p>}
        {identical && sameEngine && <p className="db-message">{t('请在源端和目标端选择不同对象。')}</p>}
        <details className="db-compare-options">
          <summary>{t('映射和筛选')}</summary>
          <fieldset className="db-form-grid" disabled={busy}>
            {mode === 'structure' ? <MappingInput label={t('表名映射')} text={tableMappings}
              onChange={(value) => { setTableMappings(value); clearResult(); }} /> : <>
              <MappingInput label={t('表名映射')} text={tableMappings}
                onChange={(value) => { setTableMappings(value); clearResult(); }} />
              <MappingInput label={t('匹配键字段')} text={keyColumns} onChange={(value) => { setKeyColumns(value); clearResult(); }} />
              <MappingInput label={t('数据字段映射')} text={columnMappings} onChange={(value) => { setColumnMappings(value); clearResult(); }} />
              <MappingInput label={t('忽略的源字段')} text={ignoreColumns} onChange={(value) => { setIgnoreColumns(value); clearResult(); }} />
              <label className="field"><span className="field-label">{t('源端筛选字段')}</span><input className="input mono" value={filter.source}
                onChange={(event) => { setFilter({ ...filter, source: event.target.value }); clearResult(); }} /></label>
              <label className="field"><span className="field-label">{t('目标端筛选字段')}</span><input className="input mono" value={filter.target}
                onChange={(event) => { setFilter({ ...filter, target: event.target.value }); clearResult(); }} /></label>
              <label className="field"><span className="field-label">{t('精确匹配值')}</span><input className="input mono" value={filter.value}
                disabled={filter.isNull} onChange={(event) => { setFilter({ ...filter, value: event.target.value }); clearResult(); }} /></label>
              <label className="db-form-check"><input type="checkbox" checked={filter.isNull}
                onChange={(event) => { setFilter({ ...filter, isNull: event.target.checked }); clearResult(); }} />NULL</label>
            </>}
          </fieldset>
        </details>
        <div className="db-compare-actions">
          <button className="btn btn-primary" type="submit" disabled={busy || !sameEngine || identical}>{t('开始比较')}</button>
          {busy && <button className="btn" type="button" disabled={canceling} onClick={cancel}>
            {t(canceling ? '正在取消…' : '取消比较')}</button>}
          {busy && <span role="status">{t('正在比较…')}</span>}
          <DatabaseDirection label={t('比较方向')} source={endpointLabel(workspaces, source)} target={endpointLabel(workspaces, target)} />
        </div>
        {error && <p className="alert alert-error" role="alert">{error}</p>}
        {structure && <StructureDifferences key={JSON.stringify([structure.source, structure.target])} result={structure} showEqual={showEqual} onShowEqual={setShowEqual} />}
        {rows.length > 0 && <section className="db-compare-results">
          <header><h2>{t('数据比较结果')}</h2><button className="btn" type="button" disabled={busy || !canTransfer}
            onClick={transfer}>{t('进入同步预览')}</button></header>
          {changed && <p role="status">{t('差异已变化，受影响表的选择已重置，请重新确认。')}</p>}
          {rows.map((row) => {
            const counts = row.result && selectedCounts(row.approved);
            return <details key={row.id} className="db-compare-difference" open={rows.length === 1 || undefined}>
              <summary>{row.input.source.table} → {row.input.target.table}
                {row.result && <span><DifferenceCounts summary={row.result.summary} /></span>}</summary>
              {row.error && <p className="alert alert-error" role="alert">{row.error}</p>}
              {row.result && counts && <>
                <p>{t('已读取源端 {0} 行、目标端 {1} 行 · {2} 毫秒', row.result.sourceRows, row.result.targetRows, row.result.durationMs)}</p>
                <p>{t('已选新增 {0}、更新 {1}、删除 {2}', counts.sourceOnly, counts.changed,
                  row.result.canDelete ? counts.targetOnly : 0)}</p>
                {!row.result.canDelete && counts.targetOnly > 0 &&
                  <p>{t('镜像删除需要比较目标表的全部列。')}</p>}
                <DatabaseRowDifferences key={revision + row.fingerprint} input={row.input} initial={row.result} fingerprint={row.fingerprint}
                  disabled={busy || row.stale === true || !sameEngine}
                  onStale={() => setRows((current) => current.map((item) => item.id === row.id ? { ...item, stale: true } : item))}
                  selection={(difference) => {
                    const kind = difference.kind as DifferenceKind;
                    if (!(kind in differenceKinds) || kind === 'conflict' || (kind === 'targetOnly' && !row.result?.canDelete)) return undefined;
                    return {
                      checked: !!row.approved[difference.id], editable: true,
                      toggle(checked) {
                        setRows((current) => current.map((item) => {
                          if (item.id !== row.id) return item;
                          const approved = { ...item.approved };
                          if (checked) approved[difference.id] = kind;
                          else delete approved[difference.id];
                          return { ...item, approved };
                        }));
                      },
                    };
                  }} />
              </>}
            </details>;
          })}
        </section>}
      </div>
    </form>
  </section>;
}

export function EndpointPanel({ title, endpoint, workspaces, engine, mode, busy, onChange, hideTable }: {
  title: string; endpoint: Endpoint; workspaces: ConnectedDatabaseWorkspace[];
  engine?: string; mode: Mode; busy: boolean; hideTable?: boolean; onChange(next: Endpoint): void;
}) {
  // A profile may be open in several SSH sessions. Never resolve by display name or profile alone.
  const options = workspaces.flatMap(workspace => {
    const location = workspaceLabel(workspaces, workspace);
    return workspace.endpoints.map(profile => ({
      key: JSON.stringify([workspace.workspaceId, profile.profileId]),
      workspaceId: workspace.workspaceId, profile,
      label: [profile.name, location, profile.engine].filter(Boolean).join(' · '),
    }));
  });
  const selected = options.find(item => item.workspaceId === endpoint.workspaceId && item.profile.profileId === endpoint.connectionId);
  const update = (patch: Partial<Endpoint>) => onChange({ ...endpoint, ...patch });
  return <fieldset className="db-compare-endpoint db-form-grid" disabled={busy}>
    <legend>{title}</legend>
    <label className="field db-form-wide"><span className="field-label">{t('数据库连接')}</span>
      <Dropdown aria-label={t('数据库连接')} disabled={busy} value={selected?.key ?? ''}
        onValueChange={(value) => {
          const next = options.find(item => item.key === value);
          onChange(makeEndpoint(workspaces, next?.workspaceId ?? '', next?.profile.profileId));
        }}>
        <option value="">{t('选择数据库连接')}</option>
        {options.map(item => <option key={item.key} value={item.key}>{item.label}</option>)}
      </Dropdown>
    </label>
    <label className={engine !== 'postgres' && hideTable ? 'field db-form-wide' : 'field'}><span className="field-label">{t('数据库')}</span><input className="input mono" value={endpoint.database}
      onChange={(event) => update({ database: event.target.value })} /></label>
    {engine === 'postgres' && <label className="field"><span className="field-label">Schema</span><input className="input mono"
      placeholder="public" value={endpoint.schema} onChange={(event) => update({ schema: event.target.value })} /></label>}
    {!hideTable && <label className="field"><span className="field-label">{t('表或视图')}</span><input className="input mono" value={endpoint.table}
      placeholder={mode === 'structure' ? t('全部表和视图') : ''} required={mode === 'data'}
      onChange={(event) => update({ table: event.target.value })} /></label>}
  </fieldset>;
}

export function MappingInput({ label, text, onChange }: { label: string; text: string; onChange(value: string): void }) {
  return <label className="field"><span className="field-label">{label}</span>
    <textarea className="input mono" rows={3} value={text} placeholder={t('每行一个，可写「源 → 目标」')}
      onChange={(event) => onChange(event.target.value)} /></label>;
}

function StructureDifferences({ result, showEqual, onShowEqual }: {
  result: service.DatabaseStructureCompareResult; showEqual: boolean; onShowEqual(value: boolean): void;
}) {
  const [group, setGroup] = useState<'kind' | 'object'>('object');
  const [focused, setFocused] = useState<number>();
  const [selected, setSelected] = useState<Set<number>>();
  const [copyError, setCopyError] = useState('');
  const tables = result.tables ?? [];
  const differences = tables.flatMap((table) => table.changes.map((change) => ({ ...change, table })));
  const visible = differences.map((change, index) => ({ change, index }));
  const sectionNames = [...new Set(differences.map((change) => change[group]))];
  const active = differences[focused ?? 0];
  const script = differences.filter((change, index) => change.sql && (selected?.has(index) ?? true))
    .map((change) => change.sql!.replace(/;$/, '') + ';').join('\n');
  const switchSelection = (index: number) => {
    const next = new Set(selected ?? visible.filter(({ change }) => change.sql).map((item) => item.index));
    if (next.has(index)) next.delete(index); else next.add(index);
    setSelected(next);
  };
  return <section className="db-compare-results">
    <header><h2>{t('结构比较结果')}</h2><span>{t('{0} 个对象存在差异', tables.filter(({ kind }) => kind !== 'equal').length)}</span>
      <label className="db-form-check"><input type="checkbox" checked={showEqual} onChange={(event) => onShowEqual(event.target.checked)} />{t('显示一致对象')}</label>
      <div className="db-view-tabs" role="group" aria-label={t('分组方式')}>
        <button type="button" aria-pressed={group === 'object'} onClick={() => setGroup('object')}>{t('按对象类型')}</button>
        <button type="button" aria-pressed={group === 'kind'} onClick={() => setGroup('kind')}>{t('按差异状态')}</button>
      </div>
    </header>
    {showEqual && tables.filter(({ kind }) => kind === 'equal').map((table) => <div key={table.source} className="mono">{table.source} · {t('一致')}</div>)}
    {active && <div className="db-difference-workbench">
      <div className="db-difference-tree" aria-label={t('结构差异')}>
        {sectionNames.map((section) => <details open key={section}>
          <summary>{t((group === 'kind' ? differenceLabels : objectLabels)[section] ?? section)}</summary>
          {visible.filter(({ change }) => change[group] === section).map(({ change, index }) => <div className="db-difference-item" key={index}>
            {change.sql && <input type="checkbox" aria-label={t('部署 {0}', change.table.target + '.' + change.name)}
              checked={selected?.has(index) ?? true} onChange={() => switchSelection(index)} />}
            <button type="button" className="btn btn-sm btn-ghost mono" title={change.name} aria-pressed={active === change}
              onClick={() => setFocused(index)}>{change.table.source || change.table.target} / {change.name}</button>
          </div>)}
        </details>)}
      </div>
      <div className="db-difference-definitions">
        <strong>{active.name} · {t(differenceLabels[active.kind] ?? active.kind)}</strong>
        <div className="db-definition-pair">
          <div><strong>{t('源端')} · {active.table.source || '—'}</strong><pre>{active.source || '—'}</pre></div>
          <div><strong>{t('目标端')} · {active.table.target || '—'}</strong><pre>{active.target || '—'}</pre></div>
        </div>
        {active.sql && <pre>{active.sql}</pre>}
      </div>
    </div>}
    <section className="db-compare-results">
      <header><h3>{t('待执行 SQL')}</h3><button className="btn btn-sm" type="button" disabled={!script}
        onClick={() => void copyMenuText(script).then(() => setCopyError(''), (error) => setCopyError(diagnostic(error)))}>{t('复制 SQL')}</button></header>
      {copyError && <p role="alert">{copyError}</p>}
      <p>{t('部署脚本支持为现有表添加兼容的可空字段。')}</p>
      {script && <textarea aria-label={t('待执行 SQL')} className="input mono db-deployment-script" value={script} readOnly />}
    </section>
  </section>;
}

function selectedCounts(approved: DifferenceExclusions) {
  const counts = { sourceOnly: 0, changed: 0, targetOnly: 0 };
  for (const kind of Object.values(approved)) {
    if (kind !== 'conflict') counts[kind]++;
  }
  return counts;
}
