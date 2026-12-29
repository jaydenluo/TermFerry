const test = require('node:test');
const assert = require('node:assert/strict');
const { build } = require('esbuild');
const { chromium } = require('playwright');

test('Windows terminal separates copy, interrupt and paste at the xterm input boundary', async t => {
  const bundle = await build({
    stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
      import React from 'react';
      import { createRoot } from 'react-dom/client';
      import { Terminal } from '@xterm/xterm';
      import TerminalPanel from '../src/workspace/TerminalPanel';
      Object.defineProperty(navigator, 'platform', {value: 'Win32', configurable: true});
      window.sent = [];
      window.WebSocket = class {
        static OPEN = 1;
        readyState = 1;
        constructor() { queueMicrotask(() => this.onopen()); }
        send(data) { sent.push(data); }
      };
      const open = Terminal.prototype.open;
      Terminal.prototype.open = function(host) { window.term = this; open.call(this, host); };
      createRoot(document.getElementById('root')).render(
        <TerminalPanel workspaceId="test" theme="dark" onStatusChange={() => {}} />
      );
    ` },
    bundle: true, write: false, loader: { '.css': 'empty' },
    plugins: [{ name: 'terminal-fixtures', setup(builder) {
      builder.onResolve({ filter: /\/(AIWorkspace|api|i18n|ContextMenu|Toast|terminalAppearance)$/ },
        () => ({ path: 'fixtures', namespace: 'mock' }));
      builder.onLoad({ filter: /.*/, namespace: 'mock' }, () => ({ contents: `
        export const Workspace = { WSURL: () => 'ws://localhost', StartTerminal: () => 'test', ResizeTerminal() {} };
        export const useAIReferences = () => {}, useAIWorkspace = () => ({}), useContextMenu = () => {};
        export const diagnostic = String, t = String, referenceText = String;
        export const useToast = () => ({error: message => window.failure = message});
        export const copyMenuText = async text => {
          if (window.rejectCopy) throw Error('copy failed');
          window.clip = text;
        };
        export const pasteMenuText = async () => window.clip;
        export const terminalFontSizes = [12], stepTerminalFontSize = () => {}, useTerminalFontSize = () => [12];
      ` }));
    }}],
  });
  const browser = await chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage();
  page.setDefaultTimeout(4000);
  page.on('pageerror', error => t.diagnostic(error.message));
  await page.setContent('<div id="root"></div>');
  await page.addScriptTag({ content: bundle.outputFiles[0].text });
  await page.waitForFunction(() => window.term?.textarea);
  await page.evaluate(() => new Promise(resolve => term.write('hello', () => {
    term.focus();
    term.select(0, 0, 5);
    resolve(true);
  })));
  const state = () => page.evaluate(() => [window.clip, term.getSelection(), sent]);
  await page.keyboard.down('Control');
  await page.keyboard.down('c');
  await page.keyboard.down('c');
  await page.keyboard.up('c');
  await page.keyboard.up('Control');
  assert.deepEqual(await state(), ['hello', '', []]);
  await page.keyboard.press('Control+Shift+c');
  assert.deepEqual(await state(), ['hello', '', []]);
  await page.keyboard.press('Control+c');
  assert.deepEqual(await state(), ['hello', '', ['\x03']]);
  await page.evaluate(() => term.select(0, 0, 3));
  await page.keyboard.press('Control+Shift+c');
  await page.keyboard.press('Control+v');
  await page.keyboard.press('Control+Shift+v');
  assert.deepEqual(await state(), ['hel', '', ['\x03', 'hel', 'hel']]);
  await page.evaluate(() => { window.rejectCopy = true; term.select(0, 0, 5); });
  await page.keyboard.press('Control+c');
  assert.equal(await page.evaluate(() => window.failure), 'Error: copy failed');
  assert.deepEqual(await state(), ['hel', 'hello', ['\x03', 'hel', 'hel']]);
});
