const { test } = require('node:test');
const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');
const { buildSync } = require('esbuild');
const { testDOM } = require('./test-dom.cjs');

test('approval preview, denial, synthetic approval rejection and expiration through the desktop event adapter', async () => {
  const dom = testDOM('<div id="root"></div>', {
    url: 'https://fixture.invalid', runScripts: 'outside-only', pretendToBeVisual: true,
  });
  try {
    const w = dom.window;
    w.IS_REACT_ACT_ENVIRONMENT = true;
    w.MessageChannel = class {
      constructor() { this.port1 = {}; this.port2 = { postMessage: () => w.setTimeout(() => this.port1.onmessage?.(), 0) }; }
    };
    w.HTMLDialogElement.prototype.showModal = function() { this.setAttribute('open', ''); };
    w.HTMLDialogElement.prototype.close = function() { this.removeAttribute('open'); };
    const listeners = {}, replies = [];
    w.runtime = {
      EventsOnMultiple(name, cb) { listeners[name] = cb; return () => delete listeners[name]; },
      EventsEmit(...args) { replies.push(args); },
    };
    w.eval(buildSync({
      stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
        import React, { act } from 'react';
        import { createRoot } from 'react-dom/client';
        import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
        import { applyLanguage } from '../src/i18n';
        applyLanguage('zh-CN');
        window.act = act;
        window.mount = () => createRoot(document.getElementById('root')).render(<ConfirmationProvider><main>workspace</main></ConfirmationProvider>);
      ` },
      bundle: true, write: false, outdir: 'out', jsx: 'automatic',
    }).outputFiles[0].text);
    const flush = fn => w.act(async () => { fn(); });
    await flush(w.mount);
    const proposal = {
      caller: 'client-a', destination: 'mcp', tool: 'fixture.change', host: 'isolated.example',
      target: {serverId: 'host1', account: 'alice', kind: 'file', resourceId: '/tmp/config'},
      version: 'v1', command: 'replace config', difference: '-before\n+after', impact: 'config impact',
      verification: 'read new version', recovery: 'restore backup', risk: 'high', protected: true,
      expiresAt: new Date(Date.now() + 20000).toISOString(),
    };
    const send = (id, data = proposal) => flush(() => listeners['tool:approval'](id, data));
    const click = text => flush(() => [...w.document.querySelectorAll('button')].find(b => b.textContent === text).click());
    const [reject, approve, expired, invalid, closed] = Array.from({length: 5}, () => 'tool:approval:reply:' + randomUUID());
    await send('unrelated:event');
    assert.equal(w.document.querySelector('dialog'), null);
    await send(reject);
    const dialog = w.document.querySelector('dialog');
    for (const value of ['client-a', 'isolated.example', 'alice', 'replace config', '+after', 'config impact', 'read new version', 'restore backup', 'v1', '生产环境保护']) {
      assert.ok(dialog.textContent.includes(value), value);
    }
    await click('拒绝');
    await send(approve);
    await send(approve, {...proposal, difference: 'unexpected substitute'});
    assert.ok(w.document.querySelector('dialog').textContent.includes('+after'));
    await click('批准');
    assert.deepEqual(replies, [[reject, false]]);
    assert.ok(w.document.querySelector('dialog'));
    await click('拒绝');
    await send(expired, {...proposal, expiresAt: new Date(Date.now() - 1000).toISOString()});
    await send(invalid, {...proposal, expiresAt: 'invalid'});
    await send(closed, {...proposal, tool: 'shell.process.elevate'});
    assert.equal(w.document.querySelector('dialog h2').textContent, '单独审批提权风险');
    assert.ok(w.document.querySelector('dialog').textContent.includes('批准本次提权风险'));
    await flush(() => listeners['tool:approval:closed'](closed));
    assert.deepEqual(replies, [[reject, false], [approve, false], [expired, false], [invalid, false], [closed, false]]);
    assert.equal(w.document.querySelector('dialog'), null);
  } finally {
    dom.window.close();
  }
});
