const test = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');

test('Excel clipboard format round-trips text values and accepts more than 100 append rows', () => {
  const code = buildSync({ stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
    import { formatDatabaseClipboard, parseDatabaseClipboard } from '../src/workspace/database/databaseClipboard';
    window.clipboard = { formatDatabaseClipboard, parseDatabaseClipboard };
  ` }, bundle: true, write: false, jsx: 'automatic' }).outputFiles[0].text;
  global.window = {};
  // eslint-disable-next-line no-eval
  eval(code);
  const values = [['中文', '含"引号"', '第一行\n第二行', 'a\tb', '', null, '\\N']];
  const text = window.clipboard.formatDatabaseClipboard(values);
  assert.deepEqual(window.clipboard.parseDatabaseClipboard(text), values);

  const append = Array.from({ length: 101 }, (_, row) => [`code-${row}`, row === 100 ? '最后一行' : ''] );
  assert.deepEqual(window.clipboard.parseDatabaseClipboard(window.clipboard.formatDatabaseClipboard(append)), append);
  delete global.window;
});
