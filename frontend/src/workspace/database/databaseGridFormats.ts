import type { TableTarget } from './DatabaseTabs';
import type { service } from '../../../wailsjs/go/models';
import { t } from '../../i18n';

export type GridTarget = TableTarget & { engine: string };

function dialect(target: GridTarget) {
  const mysql = ['mysql', 'mariadb', 'doris'].includes(target.engine);
  const mark = mysql ? '`' : '"';
  const quote = (name: string) => mark + name.replaceAll(mark, mark + mark) + mark;
  const table = [target.schema || (mysql ? target.database : ''), target.table].filter(Boolean).map(quote).join('.');
  return { mysql, quote, table };
}

export function qualifiedTableName(target: GridTarget) {
  return dialect(target).table;
}

export function referenceDDL(target: GridTarget, structure: service.DatabaseTableStructure) {
  const { table, quote } = dialect(target);
  const definitions = (structure.columns ?? []).map(column =>
    quote(column.name) + ' ' + column.type + (column.nullable ? '' : ' NOT NULL'));
  const primary = structure.indexes?.find(index => index.primary);
  if (primary?.columns?.length) definitions.push('PRIMARY KEY (' + primary.columns.map(quote).join(', ') + ')');
  return 'CREATE TABLE ' + table + ' (\n  ' + definitions.join(',\n  ') + '\n);';
}

type Cells = (string | null)[][];
export function csvText(names: string[], rows: Cells) {
  return [names, ...rows].map(row => row.map(value =>
    value === null ? '\\N' : '"' + value.replaceAll('"', '""') + '"').join(',')).join('\r\n');
}

export function jsonText(names: string[], rows: Cells) {
  // A SELECT can produce duplicate labels. Never overwrite their values.
  return JSON.stringify(new Set(names).size === names.length
    ? rows.map(row => Object.fromEntries(names.map((name, index) => [name, row[index]])))
    : { columns: names, rows }, null, 2);
}

export function insertText(target: GridTarget, fields: service.DatabaseQueryColumn[], rows: Cells) {
  const { mysql, table, quote } = dialect(target);
  function literal(value: string | null, index: number) {
    if (value === null) return 'NULL';
    if (/^(bytea|(?:tiny|medium|long)?blob|varbinary|binary)\b/i.test(fields[index].type)) {
      if (!/^0x(?:[a-f\d]{2})*$/i.test(value)) throw new Error(t('无法识别二进制值，请使用文件导出。'));
      const hex = value.slice(2);
      return target.engine === 'postgres' ? "decode('" + hex + "', 'hex')" : "X'" + hex + "'";
    }
    if (value.includes('\0')) throw new Error(t('无法识别二进制值，请使用文件导出。'));
    // Backslashes depend on sql_mode in MySQL and standard_conforming_strings in PG.
    if (mysql && value.includes('\\')) {
      const hex = Array.from(new TextEncoder().encode(value), byte => byte.toString(16).padStart(2, '0')).join('');
      return "CONVERT(X'" + hex + "' USING utf8mb4)";
    }
    const quoted = value.replaceAll("'", "''");
    return target.engine === 'postgres' && quoted.includes('\\')
      ? "E'" + quoted.replaceAll('\\', '\\\\') + "'" : "'" + quoted + "'";
  }
  const prefix = 'INSERT INTO ' + table + ' (' + fields.map(field => quote(field.name)).join(', ') + ') VALUES (';
  return rows.map(row => prefix + row.map(literal).join(', ') + ');').join('\n');
}
