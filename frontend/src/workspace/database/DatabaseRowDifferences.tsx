import { useEffect, useRef, useState } from 'react';
import { CancelDatabaseRequest, CompareDatabaseData } from '../../../wailsjs/go/main/App';
import { service } from '../../../wailsjs/go/models';
import { diagnostic, t } from '../../i18n';

export const differenceKinds = {
  sourceOnly: '新增', changed: '更新', targetOnly: '删除', conflict: '冲突',
};
export type DifferenceKind = keyof typeof differenceKinds;
type Filter = '' | DifferenceKind;
export type DifferenceExclusions = Record<string, DifferenceKind>;

export function differenceCounts(summary: service.DatabaseDataDiffSummary) {
  return {
    sourceOnly: summary.sourceOnly, changed: summary.changed, targetOnly: summary.targetOnly,
    conflict: summary.duplicateKey + summary.nullKey + summary.collationConflict,
  };
}

export function DifferenceCounts({ summary }: { summary: service.DatabaseDataDiffSummary }) {
  const counts = differenceCounts(summary);
  return <>{t('新增 {0}、更新 {1}、删除 {2}、冲突 {3}', counts.sourceOnly, counts.changed, counts.targetOnly, counts.conflict)}</>;
}

const conflictLabels: Record<string, string> = {
  duplicateKey: '重复键', nullKey: '空键', collationConflict: '排序规则冲突',
};
const pageSize = 50;
export const differenceChangedMessage = '源表或目标表的差异已变化，请重新查询并确认选择。';

export function DatabaseRowDifferences({ input, initial, fingerprint, disabled, onStale, selection }: {
  input: service.DatabaseDataCompareInput;
  initial?: service.DatabaseDataCompareResult;
  fingerprint?: string;
  disabled: boolean;
  onStale(): void;
  selection?(row: service.DatabaseRowDifference): { checked: boolean; editable: boolean; toggle(checked: boolean): void } | undefined;
}) {
  const [page, setPage] = useState(initial);
  const [filter, setFilter] = useState<Filter>('');
  const [offsets, setOffsets] = useState([0]);
  const [focus, setFocus] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [stale, setStale] = useState(false);
  const pending = useRef<{ id: string; canceled: boolean }>();
  const workspaceId = input.source.workspaceId;

  useEffect(() => () => {
    const request = pending.current;
    pending.current = undefined;
    if (request) void CancelDatabaseRequest(workspaceId, request.id).catch(() => {});
  }, [workspaceId]);

  async function read(kind: Filter, nextOffsets: number[]) {
    if (pending.current || stale) return;
    const request = { id: crypto.randomUUID(), canceled: false };
    pending.current = request;
    setBusy(true);
    setError('');
    try {
      const next = await CompareDatabaseData(service.DatabaseDataCompareInput.createFrom({
        ...input, kind, offset: nextOffsets[nextOffsets.length - 1], limit: pageSize,
      }), request.id);
      if (pending.current !== request || request.canceled) return;
      if (fingerprint && fingerprint !== next.fingerprint) {
        setStale(true);
        setPage(undefined);
        onStale();
        return;
      }
      setPage(next);
      setFilter(kind);
      setOffsets(nextOffsets);
      setFocus('');
    } catch (failure) {
      if (pending.current === request && !request.canceled) setError(diagnostic(failure));
    } finally {
      if (pending.current === request) {
        pending.current = undefined;
        setBusy(false);
        if (request.canceled) setError(t('已取消比较'));
      }
    }
  }

  function cancel() {
    const request = pending.current;
    if (!request || request.canceled) return;
    request.canceled = true;
    void CancelDatabaseRequest(workspaceId, request.id).catch((failure) => {
      if (pending.current !== request) return;
      request.canceled = false;
      setError(diagnostic(failure));
    });
  }

  const differences = page?.differences ?? [];
  const active = differences.find(({ id }) => id === focus) ?? differences[0];
  const offset = offsets[offsets.length - 1];
  const locked = disabled || busy || stale;
  return <div className="db-row-differences">
    {stale && <p role="alert" className="alert alert-error">{t(differenceChangedMessage)}</p>}
    {error && <p role="alert" className="alert alert-error">{error}</p>}
    {!page && !stale && <button className="btn btn-sm" type="button" disabled={locked} onClick={() => void read('', [0])}>
      {t('读取差异详情')}
    </button>}
    {page && <>
      <div className="db-view-tabs db-difference-filters" role="group" aria-label={t('筛选差异')}>
        {([['', '全部'], ...Object.entries(differenceKinds)] as [Filter, string][]).map(([kind, label]) =>
          <button key={kind} type="button" aria-pressed={filter === kind} disabled={locked}
            onClick={() => { if (filter !== kind) void read(kind, [0]); }}>{t(label)}</button>)}
      </div>
      {page.warnings?.length > 0 && <ul>{page.warnings.map((warning, i) => <li key={i}>{diagnostic(warning)}</li>)}</ul>}
      {differences.length === 0 ? <>
        <p>{t('没有符合筛选条件的差异。')}</p>
        {!!page.sourceOnlyColumns?.length && <p>{t('目标端缺列')} · {page.sourceOnlyColumns.join(', ')}</p>}
        {!!page.targetOnlyColumns?.length && <p>{t('源端缺列')} · {page.targetOnlyColumns.join(', ')}</p>}
      </> :
        <div className="db-difference-workbench">
          <div className="db-difference-tree" aria-label={t('行差异')}>
            {differences.map((row, index) => {
              const check = selection?.(row);
              const label = t(differenceKinds[row.kind as DifferenceKind] ?? conflictLabels[row.kind] ?? row.kind);
              const key = row.key?.length ? JSON.stringify(row.key) : row.columns?.join(', ');
              return <div className="db-difference-item" key={row.id}>
                {check && <input type="checkbox" aria-label={t('选择操作 {0}', offset + index + 1)} checked={check.checked}
                  disabled={locked || !check.editable} onChange={(event) => check.toggle(event.target.checked)} />}
                <button type="button" className="btn btn-sm btn-ghost mono" title={key} aria-pressed={active === row}
                  onClick={() => setFocus(row.id)}>{label} · {key}</button>
              </div>;
            })}
          </div>
          {active && <FieldDifferences result={page} row={active} />}
        </div>}
      {(offsets.length > 1 || page.hasMore) && <div className="db-grid-footer">
        <button type="button" className="btn btn-sm" disabled={locked || offsets.length === 1}
          onClick={() => void read(filter, offsets.slice(0, -1))}>{t('上一页')}</button>
        <span>{offset + 1}–{offset + differences.length}</span>
        <button type="button" className="btn btn-sm" disabled={locked || !page.hasMore || !differences.length}
          onClick={() => void read(filter, [...offsets, offset + differences.length])}>{t('下一页')}</button>
      </div>}
    </>}
    {busy && <div className="db-compare-actions">
      <span role="status">{t('正在比较…')}</span>
      <button type="button" className="btn btn-sm" onClick={cancel}>{t('取消比较')}</button>
    </div>}
  </div>;
}

function FieldDifferences({ result, row }: { result: service.DatabaseDataCompareResult; row: service.DatabaseRowDifference }) {
  if (row.kind === 'collationConflict' && !row.sourceCount && !row.targetCount) {
    return <p>{t('排序规则冲突阻止了逐行比较。')}</p>;
  }
  const cell = (name: string | undefined, count: number, value: string | null | undefined, truncated?: boolean) => {
    if (!name) return <span>{t('缺列')}</span>;
    if (!count) return <span>{t('缺行')}</span>;
    return <><code data-value-kind={value === null ? 'null' : value === '' ? 'empty' : undefined}>
      {value === null ? 'NULL' : value === '' ? '""' : value}</code>
      {truncated && <small className="db-difference-truncated">{t('已截断')}</small>}</>;
  };
  return <div className="db-difference-definitions">
    {(row.sourceCount > 1 || row.targetCount > 1) &&
      <p>{t('该匹配键在源端有 {0} 行、目标端有 {1} 行。以下显示每端的一条记录。', row.sourceCount, row.targetCount)}</p>}
    <table className="db-field-differences">
      <thead><tr><th scope="col">{t('字段')}</th><th scope="col">{t('源端')}</th><th scope="col">{t('目标端')}</th></tr></thead>
      <tbody>
        {result.columnMappings?.map(({ source, target }, index) =>
          <tr key={source} data-changed={row.kind === 'sourceOnly' || row.kind === 'targetOnly' || row.columns?.includes(source)}>
            <th scope="row">{source === target ? source : source + ' → ' + target}</th>
            <td>{cell(source, row.sourceCount, row.source?.[index], row.sourceTruncated?.[index])}</td>
            <td>{cell(target, row.targetCount, row.target?.[index], row.targetTruncated?.[index])}</td>
          </tr>)}
        {result.sourceOnlyColumns?.map((name, index) => <tr key={'source:' + name} data-changed="true">
          <th scope="row">{name}</th><td>{cell(name, row.sourceCount, row.sourceExtra?.[index], row.sourceExtraTruncated?.[index])}</td>
          <td>{cell(undefined, row.targetCount, undefined)}</td>
        </tr>)}
        {result.targetOnlyColumns?.map((name, index) => <tr key={'target:' + name} data-changed="true">
          <th scope="row">{name}</th><td>{cell(undefined, row.sourceCount, undefined)}</td>
          <td>{cell(name, row.targetCount, row.targetExtra?.[index], row.targetExtraTruncated?.[index])}</td>
        </tr>)}
      </tbody>
    </table>
  </div>;
}
