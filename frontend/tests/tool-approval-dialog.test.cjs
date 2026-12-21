const { test } = require('node:test');
const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');
const { buildSync } = require('esbuild');
const { chromium } = require('playwright');

test('desktop approval displays the exact proposal and only replies to its own interaction', async t => {
  const assets = buildSync({
    stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
      import { createRoot } from 'react-dom/client';
      import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
      import { applyLanguage } from '../src/i18n';
      import '../src/style.css';
      applyLanguage('zh-CN');
      createRoot(document.getElementById('root')).render(<ConfirmationProvider><main>workspace</main></ConfirmationProvider>);
    ` },
    bundle: true, write: false, outdir: 'out', jsx: 'automatic', loader: { '.svg': 'dataurl' },
  }).outputFiles;
  const browser = await chromium.launch();
  t.after(() => browser.close());
  for (const viewport of [{width: 1100, height: 740}, {width: 420, height: 420}]) {
    const page = await browser.newPage({ viewport });
    await page.setContent('<div id="root"></div>');
    await page.evaluate(() => {
      window.listeners = {};
      window.replies = [];
      window.runtime = {
        EventsOnMultiple(name, cb) { window.listeners[name] = cb; return () => delete window.listeners[name]; },
        EventsEmit(...args) { window.replies.push(args); },
      };
    });
    await page.addStyleTag({ content: assets.find(file => file.path.endsWith('.css')).text });
    await page.addScriptTag({ content: assets.find(file => file.path.endsWith('.js')).text });
    await page.waitForFunction(() => !!window.listeners['tool:approval']);
    const proposal = {
      caller: 'client-a', destination: 'mcp', tool: 'fixture.change', host: 'isolated.example',
      target: {serverId: 'host1', account: 'alice', kind: 'file', resourceId: '/tmp/config'},
      version: 'v1', command: 'replace config', difference: '-before\n+after\n' + 'line\n'.repeat(100),
      impact: 'config impact', verification: 'read new version', recovery: 'restore backup', risk: 'high', protected: true,
      expiresAt: new Date(Date.now() + 20000).toISOString(),
    };
    const show = (id, data) => page.evaluate(([id, data]) => window.listeners['tool:approval'](id, data), [id,data]);
    const [first, second, expired, closed] = Array.from({length: 4}, () => 'tool:approval:reply:' + randomUUID());
    await show(first, proposal);
    const dialog = page.getByRole('dialog');
    await dialog.waitFor();
    for (const value of ['isolated.example', 'alice', 'replace config', '+after', 'config impact', 'read new version', 'restore backup', 'v1', '生产环境保护']) {
      assert.ok((await dialog.textContent()).includes(value), value);
    }
    const approve = dialog.getByRole('button', {name: '批准'});
    const reject = dialog.getByRole('button', {name: '拒绝'});
    await approve.click({trial: true});
    await reject.click({trial: true});
    assert.equal(await dialog.locator('p').evaluate(p => p.scrollHeight > p.clientHeight), true);
    const box = await approve.boundingBox();
    assert.ok(box.y + box.height <= viewport.height);
    await reject.click();
    await dialog.waitFor({state: 'hidden'});
    await show(second, proposal);
    await approve.click();
    await dialog.waitFor({state: 'hidden'});
    const elevation = 'tool:approval:reply:' + randomUUID();
    await show(elevation, {...proposal, tool: 'shell.process.elevate'});
    await dialog.getByRole('heading', { name: '单独审批提权风险' }).waitFor();
    await dialog.getByRole('button', { name: '批准本次提权风险' }).click();
    await dialog.waitFor({state: 'hidden'});
    await show(expired, {...proposal, expiresAt: new Date(Date.now() - 1000).toISOString()});
    await show(closed, proposal);
    await dialog.waitFor();
    await page.evaluate(id => window.listeners['tool:approval:closed'](id), closed);
    await dialog.waitFor({state: 'hidden'});
    assert.deepEqual(await page.evaluate(() => window.replies), [[first, false], [second, true], [elevation, true], [expired, false], [closed, false]]);
    await page.close();
  }
});
