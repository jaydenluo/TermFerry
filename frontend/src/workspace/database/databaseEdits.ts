import { service } from '../../../wailsjs/go/models';
import type { TableTarget } from './DatabaseTabs';

export type DraftRows = Map<string, service.DatabaseRowChange>;

export function rowIdentity(key: Record<string, string>) {
  return JSON.stringify(Object.keys(key).sort().map(name => [name, key[name]]));
}

export function draftIdentity(row: service.DatabaseRowChange & { draftId?: string }) {
  return row.operation === 'insert' ? `insert:${row.draftId}` : rowIdentity(row.key ?? {});
}

export function stageChanges(current: DraftRows, rows: service.DatabaseRowChange[]) {
  const next = new Map(current);
  for (const { key = {}, changes = [] } of rows) {
    const id = rowIdentity(key);
    const cells = new Map((next.get(id)?.changes ?? []).map(cell => [cell.column, cell]));
    for (const change of changes) {
      const prior = cells.get(change.column);
      // Keep the first snapshot, including NULL, even after refreshing the page.
      const before = prior ? prior.before : change.before;
      cells.delete(change.column);
      if (before !== change.value) cells.set(change.column, service.DatabaseCellChange.createFrom({ ...change, before }));
    }
    next.delete(id);
    if (cells.size) next.set(id, service.DatabaseRowChange.createFrom({ key, changes: [...cells.values()] }));

  }
  return next;
}

export function previewUpdate(engine: string, target: TableTarget, row: service.DatabaseRowChange) {
  const pg = engine === 'postgres';
  const mark = pg ? '"' : '`';
  const quote = (name: string) => mark + name.replaceAll(mark, mark + mark) + mark;
  const table = [target.schema || (!pg && target.database), target.table].filter(Boolean).map(name => quote(String(name))).join('.');
  const keys = Object.entries(row.key ?? {});
  const args: (string | null)[] = [];
  function bind(value?: string) {
    args.push(value ?? null);
    return pg ? '$' + args.length : '?';
  }
  if (row.operation === 'insert') {
    const values = Object.entries(row.values ?? {});
    if (!values.length) return 'INSERT INTO ' + table + ' DEFAULT VALUES;';
    return 'INSERT INTO ' + table + ' (' + values.map(([column]) => quote(column)).join(', ') + ') VALUES (' +
      values.map(([, value]) => bind(value.null ? undefined : value.value)).join(', ') + ');\n' + JSON.stringify(args);
  }
  const where = keys.map(([key, value]) => {
    const field = quote(key);
    const predicate = field + ' = ' + bind(value);
    return pg ? predicate : predicate + ' AND CAST(CAST(' + field + ' AS CHAR) AS BINARY) = CAST(' + bind(value) + ' AS BINARY)';
  });
  if (row.operation === 'delete') return 'DELETE FROM ' + table + ' WHERE ' + where.join(' AND ') + ';\n' + JSON.stringify(args);
  const assignments = () => (row.changes ?? []).map(cell => quote(cell.column) + ' = ' + bind(cell.value));
  // MySQL binds in SQL order. PostgreSQL numbers the key arguments first.
  const mysqlSet = pg ? undefined : assignments();
  const set = mysqlSet ?? assignments();
  return 'UPDATE ' + table + ' SET ' + set.join(', ') + ' WHERE ' + where.join(' AND ') + ';\n' + JSON.stringify(args);
}
