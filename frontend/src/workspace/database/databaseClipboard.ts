const nullCell = '\\N';
export const maxPasteRows = 1000;
export const maxPasteCells = 2000;
export const maxPasteBytes = 2 * 1024 * 1024;

export function formatDatabaseClipboard(rows: (string | null)[][]) {
  return rows.map((row) => row.map((value) => {
    if (value === null) return nullCell;
    if (value === '' || value === nullCell || /[\t\r\n"]/.test(value)) {
      return '"' + value.replace(/"/g, '""') + '"';
    }
    return value;
  }).join('\t')).join('\n');
}

export function parseDatabaseClipboard(text: string): (string | null)[][] | undefined {
  const rows: (string | null)[][] = [];
  let row: (string | null)[] = [];
  let totalCells = 0;
  let cursor = 0;

  while (cursor < text.length) {
    const quoted = text[cursor] === '"';
    let value = '';
    if (quoted) {
      cursor++;
      for (;;) {
        const end = text.indexOf('"', cursor);
        if (end === -1) return undefined;
        value += text.slice(cursor, end);
        cursor = end + 1;
        if (text[cursor] !== '"') break;
        value += '"';
        cursor++;
      }
    } else {
      const start = cursor;
      while (cursor < text.length && !/[\t\r\n]/.test(text[cursor])) cursor++;
      value = text.slice(start, cursor);
    }
    row.push(!quoted && value === nullCell ? null : value);
    if (++totalCells > maxPasteCells) return undefined;
    const separator = text[cursor++];
    if (separator === '\t') {
      if (cursor === text.length) {
        if (++totalCells > maxPasteCells) return undefined;
        row.push('');
      }
      continue;
    }
    if (separator !== undefined && separator !== '\n' && separator !== '\r') return undefined;
    if (separator === '\r' && text[cursor] === '\n') cursor++;
    rows.push(row);
    row = [];
    if (rows.length > maxPasteRows) return undefined;
  }
  if (row.length) rows.push(row);
  return rows.length > 0 && rows.length <= maxPasteRows &&
    rows.every((entry) => entry.length === rows[0].length) ? rows : undefined;
}
