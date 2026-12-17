import { keywordCompletionSource, MariaSQL, MSSQL, MySQL, PostgreSQL, SQLite, StandardSQL } from '@codemirror/lang-sql';
import type { SQLDialect } from '@codemirror/lang-sql';
import { CompletionContext } from '@codemirror/autocomplete';
import { ensureSyntaxTree } from '@codemirror/language';
import type { EditorState } from '@codemirror/state';
import type { SyntaxNode } from '@lezer/common';

export function queryDialect(engine: string) {
  switch (engine) {
    case 'postgres': return PostgreSQL;
    case 'mysql': return MySQL;
    case 'mariadb': return MariaSQL;
    case 'sqlserver': return MSSQL;
    case 'sqlite': return SQLite;
    default: return StandardSQL;
  }
}

const clauses = /^(select|from|where|join|left|right|inner|outer|cross|full|group|order|having|limit|offset|union|intersect|except|returning)$/i;
const joinPrefix = /^(left|right|inner|outer|cross|full|natural)$/i;

// Work on the full syntax tree so a selection inside a literal or comment
// cannot be mistaken for a standalone SQL statement.
export function sqlFormatting(state: EditorState, dialect: SQLDialect, from: number, to: number) {
  const changes: { from: number; to: number; insert: string }[] = [];
  const tree = dialect.language.parser.parse(state.doc.toString());
  for (let statement = tree.topNode.firstChild; statement; statement = statement.nextSibling) {
    if (statement.name !== 'Statement' || statement.to <= from || statement.from >= to) continue;
    for (let node = statement.firstChild?.nextSibling; node; node = node.nextSibling) {
      if (node.name !== 'Keyword' || node.to > to) continue;
      const word = state.sliceDoc(node.from, node.to);
      if (!clauses.test(word)) continue;
      const previous = node.prevSibling!;
      const previousWord = state.sliceDoc(previous.from, previous.to);
      if (joinPrefix.test(previousWord) || (word.toLowerCase() === 'select' && /^(union|intersect|except|all)$/i.test(previousWord))) continue;
      if (/^(left|right|full)$/i.test(word) && state.doc.sliceString(node.to, node.to + 1) === '(') continue;
      if (previous.name.endsWith('Comment')) continue;
      if (previous.to < from || !/^[ \t]+$/.test(state.sliceDoc(previous.to, node.from))) continue;
      // MySQL also accepts whitespace other than a space after the comment marker.
      if (dialect.spec.spaceAfterDashes && /--[\t\v\f]/.test(state.doc.lineAt(node.from).text)) continue;
      changes.push({ from: previous.to, to: node.from, insert: '\n' });
    }
  }
  return changes;
}

export type SQLTable = { schema: string; name: string };
export const sqlTableKey = (table: SQLTable) => JSON.stringify([table.schema, table.name]);
type SQLReference = { table: SQLTable; alias?: string };
export type SQLSuggestion = { label: string; apply: string; detail?: string };

function identifier(node: SyntaxNode, state: EditorState, dialect: SQLDialect) {
  const text = state.sliceDoc(node.from, node.to);
  if (node.name !== 'QuotedIdentifier') return dialect === PostgreSQL ? text.toLowerCase() : text;
  const closing = text[0] === '[' ? ']' : text[0];
  return text.slice(1, -1).split(closing + closing).join(closing);
}

const isName = (node: SyntaxNode | null): node is SyntaxNode =>
  !!node && /^(Identifier|QuotedIdentifier|CompositeIdentifier)$/.test(node.name);

function identifierPath(node: SyntaxNode, state: EditorState, dialect: SQLDialect) {
  if (node.name !== 'CompositeIdentifier') return [identifier(node, state, dialect)];
  const parts: string[] = [];
  for (let part = node.firstChild; part; part = part.nextSibling) {
    if (isName(part)) parts.push(identifier(part, state, dialect));
  }
  return parts;
}

const sourceStart = /^(from|join)$/i;
const sourceEnd = /^(where|group|having|order|limit|offset|union|intersect|except|returning)$/i;
function references(scope: SyntaxNode, state: EditorState, dialect: SQLDialect, tables: readonly SQLTable[], schema: string) {
  const result: SQLReference[] = [];
  let inFrom = false;
  const equals = (left: string, right: string) =>
    dialect.spec.caseInsensitiveIdentifiers ? left.toLowerCase() === right.toLowerCase() : left === right;
  for (let node = scope.firstChild; node; node = node.nextSibling) {
    if (node.name !== 'Keyword' && node.name !== 'Punctuation') continue;
    const text = state.sliceDoc(node.from, node.to);
    if (sourceEnd.test(text)) inFrom = false;
    if (!sourceStart.test(text) && !(inFrom && text === ',')) continue;
    inFrom = true;
    const relation = node.nextSibling;
    if (!isName(relation)) continue;
    const path = identifierPath(relation, state, dialect);
    if (path.length < 1 || path.length > 2) continue;
    const [owner, name] = path.length === 2 ? path : [schema, path[0]];
    const table = tables.find((table) => equals(table.name, name) && equals(table.schema, owner));
    let alias = relation.nextSibling;
    if (alias?.name === 'Keyword' && /^as$/i.test(state.sliceDoc(alias.from, alias.to))) alias = alias.nextSibling;
    if (table) result.push({ table, alias: isName(alias) ? identifier(alias, state, dialect) : undefined });
  }
  return result;
}

export function sqlCompletionContext(state: EditorState, dialect: SQLDialect, tables: readonly SQLTable[], schema: string, explicit: boolean) {
  const selection = state.selection.main;
  if (!selection.empty) return;
  const pos = selection.head;
  const tree = ensureSyntaxTree(state, pos, 20);
  if (!tree) return;
  const token = tree.resolveInner(pos, -1);
  if (/^(String|LineComment|BlockComment|Bits|Bytes)$/.test(token.name)) return;
  let from = pos;
  let to = pos;
  let qualifier: string[] = [];
  let prefix = '';
  if (isName(token) && token.name !== 'CompositeIdentifier' || token.name === 'Keyword') {
    from = token.from;
    to = token.to;
    prefix = state.sliceDoc(from, pos);
    if (token.parent?.name === 'CompositeIdentifier') {
      qualifier = identifierPath(token.parent, state, dialect).slice(0, -1);
    }
  } else if (token.name === '.' && token.parent?.name === 'CompositeIdentifier') {
    qualifier = identifierPath(token.parent, state, dialect);
  } else if (!explicit) {
    return;
  }

  const opening = /^["`\[]/.test(prefix) ? prefix[0] : '';
  if (opening) prefix = prefix.slice(1);
  let scope: SyntaxNode | null = token;
  while (scope && scope.name !== 'Statement' && !(scope.name === 'Parens' && scope.getChild('Keyword'))) {
    scope = scope.parent;
  }
  const refs = scope ? references(scope, state, dialect, tables, schema) : [];
  return { from, to, qualifier, prefix, opening, refs, pos, explicit };
}

const keywordSources = new WeakMap<SQLDialect, ReturnType<typeof keywordCompletionSource>>();

export function sqlSuggestions(state: EditorState, dialect: SQLDialect, context: NonNullable<ReturnType<typeof sqlCompletionContext>>,
  catalog: { database: string; schema: string; schemas?: string[]; tables: readonly SQLTable[] },
  columns: ReadonlyMap<string, readonly string[]>): SQLSuggestion[] {
  const { opening, prefix, qualifier, refs, pos, explicit, from, to } = context;
  const { database, schema, tables } = catalog;
  const quote = (name: string, forced = '') => {
    const unquoted = dialect.spec.caseInsensitiveIdentifiers ? /^[a-z_]\w*$/i : /^[a-z_]\w*$/;
    const token = dialect.language.parser.parse(name).topNode.firstChild?.firstChild;
    if (!forced && unquoted.test(name) && token?.name === 'Identifier' && token.to === name.length) return name;
    const start = forced || dialect.spec.identifierQuotes?.[0] || '"';
    const end = start === '[' ? ']' : start;
    return start + name.split(end).join(end + end) + end;
  };
  const options: SQLSuggestion[] = [];
  const current = state.sliceDoc(from, to);
  const matches = (name: string) => name.toLowerCase().startsWith(prefix.toLowerCase());
  const add = (label: string, detail?: string, apply?: string) => {
    if (!matches(label)) return;
    const replacement = apply ?? quote(label, opening);
    if (replacement !== current || explicit) options.push({ label, detail, apply: replacement });
  };
  const tableSource = (table: SQLTable) => [...new Set([database, table.schema, table.name].filter(Boolean).slice(0, -1))].concat(table.name).join('.');
  const matchesName = (name: string, value: string) => dialect.spec.caseInsensitiveIdentifiers
    ? name.toLowerCase() === value.toLowerCase() : name === value;
  const qualified = qualifier.length > 0;
  const targets = qualifier.length === 1 ? refs.filter(({ table, alias }) => matchesName(alias ?? table.name, qualifier[0]))
    : qualifier.length === 2 ? refs.filter(({ table, alias }) => !alias && matchesName(table.schema, qualifier[0]) && matchesName(table.name, qualifier[1])) : [];
  if (!qualified) {
    for (const { table, alias } of refs) {
      if (alias) add(alias, tableSource(table));
    }
  }
  const fieldRefs = qualified ? targets : refs;
  const fieldCounts = new Map<string, number>();
  if (!qualified) {
    for (const { table } of fieldRefs) {
      for (const name of columns.get(sqlTableKey(table)) ?? []) fieldCounts.set(name, (fieldCounts.get(name) ?? 0) + 1);
    }
  }
  for (const { table, alias } of fieldRefs) {
    for (const name of columns.get(sqlTableKey(table)) ?? []) {
      if (!matches(name)) continue;
      const detail = alias ? `${tableSource(table)} · ${alias}` : tableSource(table);
      const owner = !alias && table.schema && refs.some((ref) => ref.table.name === table.name && ref.table.schema !== table.schema)
        ? `${quote(table.schema)}.${quote(table.name)}` : quote(alias ?? table.name);
      const apply = !qualified && (fieldCounts.get(name) ?? 0) > 1
        ? `${owner}.${quote(name, opening)}` : undefined;
      add(name, detail, apply);
    }
  }
  if (qualified) {
    if (!targets.length && qualifier.length === 1) {
      for (const table of tables) if (matchesName(table.schema, qualifier[0])) add(table.name, tableSource(table));
    }
  } else {
    if (!opening) {
      let source = keywordSources.get(dialect);
      if (!source) {
        source = keywordCompletionSource(dialect, true);
        keywordSources.set(dialect, source);
      }
      const keywords = source(new CompletionContext(state, pos, explicit));
      if (keywords && 'options' in keywords) {
        for (const { label } of keywords.options) add(label, undefined, label);
      }
    }
    for (const owner of catalog.schemas ?? []) add(owner);
    for (const table of tables) {
      if (!matches(table.name)) continue;
      const owner = table.schema && (table.schema !== schema || dialect === PostgreSQL || dialect === MSSQL)
        ? `${quote(table.schema)}.` : '';
      add(table.name, tableSource(table), owner + quote(table.name, opening));
    }
  }
  return options.slice(0, 100);
}
