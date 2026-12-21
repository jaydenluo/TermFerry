const { assertAnchoredPopup } = require('./anchored-popup.cjs');
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { chromium, webkit } = require('playwright');

const { outputFiles } = buildSync({
  stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
    import { act } from 'react';
    window.act = act;
    import { createRoot } from 'react-dom/client';
    import '../src/style.css';
    import MCPSettings from '../src/components/MCPSettings';
    import { applyLanguage } from '../src/i18n';
    applyLanguage('zh-CN');
    const session = { id: 'session', started: new Date().toISOString(), resources: [] };
    const databases = Array.from({ length: 25 }, (_, i) => ({
      id: 'nonce'+i, workspaceId: 'database-direct', connectionId: 'profile'+i, engine: 'postgres',
      name: '隔离连接'+i, database: 'sample', account: 'fixture', readOnly: i !== 24
    }));
    window.calls = [];
    window.go = { main: { App: {
      GetMCPStatus: async () => ({ enabled: true, sessions: [session], databases, audit: [],
        workspaces: [{ id: 'ws', serverId: 'fixture', alias: 'Loopback', account: 'tester' }] }),
      GrantMCPProcess: async (...args) => { window.calls.push(args); },
      GrantMCPDatabase: async (...args) => { window.calls.push(args); },
      GrantMCPDirectory: async (...args) => {
        window.calls.push(args);
        session.resources.push({ handle: 'remote', kind: 'remote_directory', resourceId: args[2], writable: args[3], release: args[4] });
      },
      PickAndGrantMCPLocalDirectory: async (...args) => { window.calls.push(args); },
      RevokeMCPResource: async (...args) => { window.calls.push(args); session.resources=[]; }
    } } };
    window.mount = () => createRoot(document.getElementById('fixture')).render(<MCPSettings />);
    if (!window.IS_REACT_ACT_ENVIRONMENT) window.mount();
  ` },
  bundle: true, write: false, outdir: 'out', jsx: 'automatic',
});

for (const engine of [chromium, webkit]) {
  test(engine.name() + ' MCP explicit scopes, pairing and revocation', async t => {
    const browser = await engine.launch();
    t.after(() => browser.close());
    for (const [width, height] of [[1050, 780], [360, 620], [420, 355]]) {
      await t.test(width + 'x' + height, async t => {
        const page = await browser.newPage({ viewport: { width, height } });
        t.after(() => page.close());
        page.setDefaultTimeout(5000);
        await page.setContent('<!doctype html><dialog open style="width:96vw;height:94vh;padding:6px;overflow:auto"><div id="fixture"></div></dialog>');
        await page.addStyleTag({ content: outputFiles.find(f => f.path.endsWith('.css')).text });
        await page.addScriptTag({ content: outputFiles.find(f => f.path.endsWith('.js')).text });
        const button = name => page.getByRole('button', { name, exact: true });
        const submit = button('授予权限');
        await button('授权 Shell 与后台作业').click();
        assert.ok(await submit.isDisabled());
        const elevate = page.getByRole('checkbox', { name: /允许申请任意命令/ });
        assert.ok(await elevate.isDisabled());
        await page.getByRole('radio').check();
        assert.equal(await elevate.isChecked(), false);
        await elevate.check();
        const resume = page.getByRole('checkbox', { name: /仅重连指定后台作业/ });
        await resume.check();
        assert.ok(await elevate.isHidden());
        const reconnect = button('授权重连');
        assert.ok(await reconnect.isDisabled());
        await resume.uncheck();
        assert.equal(await elevate.isChecked(), false);
        await submit.click();
        await button('授权 Shell 与后台作业').click();
        await page.getByRole('radio').check();
        await resume.check();
        const job = 'a1234567-1234-4000-8000-123456789012';
        await page.getByPlaceholder('UUID').fill(job);
        await reconnect.click();
        await button('授权数据库').click();
        assert.ok(await submit.isDisabled());
        const menu = page.getByRole('combobox', { name: '数据库连接' });
        await menu.evaluate(el => el.scrollIntoView({ block: 'end' }));
        const next = page.getByRole('textbox', { name: '数据库范围（Schema）' });
        const before = await next.boundingBox();
        await menu.click();
        const options = page.getByRole('listbox');
        await assertAnchoredPopup(menu, options, next, before);
        assert.ok(await options.evaluate(el => el.scrollHeight > el.clientHeight));
        assert.ok(await page.locator('dialog').evaluate(el => el.scrollWidth <= el.clientWidth + 1));
        await options.getByRole('option', { name: /隔离连接24 / }).click();
        const schema = page.getByRole('textbox', { name: '数据库范围（Schema）' });
        await schema.fill('public');
        assert.ok(await submit.isDisabled());
        await page.getByRole('checkbox', { name: /允许申请数据库变更/ }).check();
        await menu.click();
        await options.getByRole('option', { name: /隔离连接0 / }).click();
        assert.equal(await schema.inputValue(), '');
        await schema.fill('sample_schema');
        await submit.click();
        await button('授权服务器').click();
        await page.getByRole('radio').check();
        await page.getByPlaceholder('/var/log').fill('/srv/app');
        const write = page.getByRole('checkbox', { name: /允许申请目录变更/ });
        assert.equal(await write.isChecked(), false);
        await write.check();
        const release = page.getByRole('checkbox', { name: /允许申请受管发布/ });
        assert.equal(await release.isChecked(), false);
        await release.check();
        await submit.click();
        await button('配对本机目录').click();
        const sync = page.getByRole('checkbox', { name: /允许申请双向同步/ });
        assert.equal(await sync.isChecked(), false);
        await sync.check();
        assert.equal(await release.isChecked(), false);
        await release.check();
        await button('选择并授权本机目录').click();
        await button('撤销授权').click();
        await button('配对本机目录').waitFor({ state: 'detached' });
        assert.deepEqual(await page.evaluate(() => window.calls), [
          ['session','ws','',false], ['session','ws',job,false],
          ['session','database-direct','profile0','nonce0','sample','sample_schema',false],
          ['session','ws','/srv/app',true,true], ['session','remote',true,true], ['session','remote'],
        ]);
      });
    }
  });
}

test('MCP DOM grant choices reset on scope change and require explicit confirmation', async t => {
  const { testDOM } = require('./test-dom.cjs');
  const { window: w } = testDOM('<div id="fixture"></div>', { url: 'https://localhost/', runScripts: 'outside-only' });
  t.after(() => w.close());
  w.IS_REACT_ACT_ENVIRONMENT = true;
  w.MessageChannel = class { port1 = {}; port2 = { postMessage: () => setImmediate(this.port1.onmessage) }; };
  w.HTMLElement.prototype.scrollIntoView = function () {};
  w.eval(outputFiles.find(f => f.path.endsWith('.js')).text);
  const act = fn => w.act(async () => { fn(); });
  const byText = (selector, text) => [...w.document.querySelectorAll(selector)].find(el => el.textContent.includes(text));
  const click = text => act(() => byText('button', text).click());
  const get = selector => w.document.querySelector(selector);
  const input = (selector, value) => act(() => {
    const el = get(selector);
    Object.getOwnPropertyDescriptor(w.HTMLInputElement.prototype, 'value').set.call(el, value);
    el.dispatchEvent(new w.Event('input', { bubbles: true }));
  });
  await act(w.mount);
  await click('授权数据库');
  const select = async name => {
    await act(() => get('[role=combobox]').click());
    assert.ok(get('.mcp-grant .dropdown-options'));
    await act(() => byText('[role=option]', name).click());
  };
  await select('隔离连接24');
  await input('.mcp-grant input[required]', 'public');
  assert.ok(get('[type=submit]').disabled);
  await act(() => get('.mcp-grant [type=checkbox]').click());
  assert.ok(!get('[type=submit]').disabled);
  await select('隔离连接0');
  assert.equal(get('.mcp-grant input[required]').value, '');
  assert.ok(!get('.mcp-grant [type=checkbox]'));
  await input('.mcp-grant input[required]', 'public');
  await click('授予权限');
  await click('授权服务器');
  await act(() => get('[type=radio]').click());
  await input('[placeholder="/var/log"]', '/srv/app');
  const enable = async text => {
    const checkbox = byText('.settings-toggle', text).querySelector('input');
    assert.equal(checkbox.checked, false);
    await act(() => checkbox.click());
  };
  await enable('允许申请目录变更');
  await enable('受管发布');
  await click('授予权限');
  await click('配对本机目录');
  await enable('允许申请双向同步');
  await enable('受管发布');
  await click('选择并授权本机目录');
  await click('撤销授权');
  await click('授权 Shell 与后台作业');
  await act(() => get('[type=radio]').click());
  await enable('允许申请任意命令');
  await enable('仅重连指定后台作业');
  assert.ok(get('[type=submit]').disabled);
  assert.ok(!byText('.settings-toggle', '允许申请任意命令'));
  const job = 'a1234567-1234-4000-8000-123456789012';
  await input('[placeholder="UUID"]', '../invalid');
  assert.ok(get('[type=submit]').disabled);
  await input('[placeholder="UUID"]', job);
  await click('授权重连');
  await click('授权 Shell 与后台作业');
  await act(() => get('[type=radio]').click());
  await enable('允许申请任意命令');
  await click('授予权限');
  assert.deepEqual(JSON.parse(JSON.stringify(w.calls)), [
    ['session','database-direct','profile0','nonce0','sample','public',false],
    ['session','ws','/srv/app',true,true], ['session','remote',true,true], ['session','remote'],
    ['session','ws',job,false], ['session','ws','',true],
  ]);
});
