import type { ReactNode } from 'react';
import type { service } from '../../../wailsjs/go/models';
import Dropdown from '../../components/Dropdown';
import { t } from '../../i18n';

type Filter = service.DatabasePreviewFilter;
type Group = { or: boolean; rows: Filter[] };
export type FilterDraft = { orGroups: boolean; groups: Group[] };

const emptyRow = (): Filter => ({ column: '', value: '', null: false });
const emptyGroup = (): Group => ({ or: false, rows: [emptyRow()] });
const inValues = (value: string) => value.split(/\r?\n/).filter(Boolean);
const maxInValues = 100;

export function hasOversizedList({ groups }: FilterDraft) {
  return groups.some(group => group.rows.some(row =>
    row.column && row.operator === 'in' && inValues(row.value).length > maxInValues));
}

export function editFilters(filters: Filter[], orGroups = false): FilterDraft {
  const groups: Group[] = [];
  for (const filter of filters) {
    if (!groups.length || filter.newGroup) groups.push({ or: !!filter.or, rows: [] });
    groups[groups.length - 1].rows.push(filter);
  }
  return { orGroups, groups: groups.length ? groups : [emptyGroup()] };
}

export function applyFilters({ groups, orGroups }: FilterDraft) {
  const filters = groups.flatMap(group => group.rows.filter(row => row.column).map((row, index) => ({
    ...row, or: group.or, newGroup: index === 0,
    values: row.operator === 'in' ? inValues(row.value) : undefined,
  })));
  return { filters, orGroups };
}

function Join({ label, or, change }: { label: string; or: boolean; change(value: boolean): void }) {
  return <div className="db-query-option">{label}
    {[false, true].map(value => <button type="button" key={String(value)} aria-pressed={or === value}
      className={'btn btn-sm ' + (or === value ? 'btn-primary' : 'btn-ghost')}
      onClick={() => change(value)}>{value ? 'OR' : 'AND'}</button>)}
  </div>;
}

export default function DatabaseFilters({ draft, change, columns }: {
  draft: FilterDraft; change(value: FilterDraft): void; columns: ReactNode;
}) {
  const { groups } = draft;
  const full = groups.reduce((n, group) => n + group.rows.length, 0) >= 16;
  const operators = [
    ['eq', t('精确匹配')], ['ne', '≠'], ['contains', t('包含')], ['gt', '>'], ['gte', '≥'], ['lt', '<'], ['lte', '≤'],
    ['dates', t('日期范围')], ['in', 'IN'], ['null', 'IS NULL'], ['notNull', 'IS NOT NULL'],
  ];
  return <fieldset><legend>{t('筛选条件')}</legend>
    {groups.length > 1 && <Join label={t('组间关系')} or={draft.orGroups} change={orGroups => change({ ...draft, orGroups })} />}
    {groups.map((group, g) => {
      const update = (rows: Filter[], or = group.or) => change({ ...draft,
        groups: groups.map((item, i) => i === g ? { rows, or } : item).filter(item => item.rows.length),
      });
      return <fieldset key={g}><legend>{t('条件组 {0}', g + 1)}</legend>
        {group.rows.length > 1 && <Join label={t('组内关系')} or={group.or} change={or => update(group.rows, or)} />}
        {group.rows.map((row, index) => {
          const patch = (fields: Partial<Filter>) => update(group.rows.map((item, i) => i === index ? { ...item, ...fields } : item));
          const op = row.null ? 'null' : row.operator || 'eq';
          const count = op === 'in' ? inValues(row.value).length : 0;
          const oversized = !!row.column && count > maxInValues;
          const label = op === 'eq' ? t('精确匹配值') : t('筛选值');
          return <div className="db-query-option db-filter-row" key={index}>
            <Dropdown inline aria-label={t('筛选字段')} value={row.column} onValueChange={column => patch({ column })}>{columns}</Dropdown>
            <Dropdown inline aria-label={t('运算符')} value={op} onValueChange={operator => {
              if (op !== operator) patch({ operator: operator === 'null' ? undefined : operator, null: operator === 'null', value: '', end: undefined });
            }}>{operators.map(([key, title]) => <option key={key} value={key}>{title}</option>)}</Dropdown>
            {op === 'dates' ? <>
              <input className="input" type="date" aria-label={t('开始日期')} required={!!row.column} value={row.value}
                onChange={event => patch({ value: event.target.value })} />
              <input className="input" type="date" aria-label={t('结束日期')} required={!!row.column} min={row.value} value={row.end ?? ''}
                onChange={event => patch({ end: event.target.value })} />
              <small>{t('按数据库会话时区，含结束日')}</small>
            </> : op === 'in' ? <label>{t('每行一个值，最多 100 个，空列表不匹配')}
              <textarea className="input" rows={3} aria-invalid={oversized} value={row.value} onChange={event => patch({ value: event.target.value })} />
              {oversized && <strong role="alert" className="text-error">{count} / {maxInValues}</strong>}
            </label> : !row.null && op !== 'notNull' && <input className="input" aria-label={label} placeholder={label} value={row.value}
              required={!!row.column && op !== 'eq'} onChange={event => patch({ value: event.target.value })} />}
            <button className="btn btn-sm btn-ghost" type="button" onClick={() => update(group.rows.filter((_, i) => i !== index))}>{t('移除')}</button>
          </div>;
        })}
        <button className="btn btn-sm" type="button" disabled={full} onClick={() => update([...group.rows, emptyRow()])}>{t('添加筛选条件')}</button>
      </fieldset>;
    })}
    <button className="btn btn-sm" type="button" disabled={full} onClick={() => change({ ...draft, groups: [...groups, emptyGroup()] })}>
      {t(groups.length ? '添加条件组' : '添加筛选条件')}
    </button>
  </fieldset>;
}
