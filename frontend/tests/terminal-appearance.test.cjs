const test = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { readFileSync } = require('node:fs');

test('terminal font can be resized from the terminal context menu', () => {
  const source = readFileSync(require.resolve('../src/workspace/TerminalPanel.tsx'), 'utf8');
  assert.match(source, /label: t\("减小终端字体/);
  assert.match(source, /label: t\("增大终端字体/);
  assert.match(source, /label: t\("恢复终端默认字体/);
  assert.doesNotMatch(source, /aria-label=\{t\("终端字体大小"\)\}/);
  const result = buildSync({
    stdin: { resolveDir: __dirname, loader: 'ts', contents: `
      import { stepTerminalFontSize, terminalFontSizes } from '../src/workspace/terminalAppearance';
      window.font = { stepTerminalFontSize, terminalFontSizes };
    ` }, bundle: true, write: false, format: 'iife', platform: 'browser',
  }).outputFiles[0].text;
  const context = { window: {} };
  new Function('window', result)(context.window);
  assert.deepEqual(context.window.font.terminalFontSizes, [10,11,12,13,14,16,18,20,22,24,26]);
  assert.equal(context.window.font.stepTerminalFontSize(12, -1), 11);
  assert.equal(context.window.font.stepTerminalFontSize(12, 1), 13);
  assert.equal(context.window.font.stepTerminalFontSize(10, -1), 10);
  assert.equal(context.window.font.stepTerminalFontSize(26, 1), 26);
});
