const { test } = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { chromium } = require('playwright');

test('memory editor stays usable on the dedicated AI page', async t => {
  const bundle = buildSync({
    stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
      import { createRoot } from 'react-dom/client';
      import '../src/style.css';
      import { ToastProvider } from '../src/components/Toast';
      import { AIWorkspace } from '../src/workspace/AIWorkspace';
      import { applyLanguage } from '../src/i18n';
      applyLanguage('zh-CN');
      let entries = [];
      window.go = { main: { App: {
        ListAIModels: async () => [],
        GetAIPolicy: async () => ({ routes: [] }),
        SearchOpsMemories: async () => entries,
        SaveOpsMemory: async (_, draft) => {
          const saved = { ...draft, id: 'saved', revision: draft.revision + 1 };
          entries = [saved];
          return saved;
        },
        ProjectLocalOnly: async () => false,
        GetOpsReleaseBackupRule: async () => null,
      } } };
      createRoot(document.getElementById('fixture')).render(<ToastProvider>
        <AIWorkspace active onOpen={() => {}} hosts={[]} contexts={[{id:'east', label:'East fixture', host:{id:'east', alias:'East fixture'}}]}><main /></AIWorkspace>
      </ToastProvider>);
    ` },
    bundle: true, write: false, outdir: 'out', jsx: 'automatic',
  }).outputFiles;
  const browser = await chromium.launch();
  t.after(() => browser.close());
  for (const [width, height] of [[1024, 760], [360, 600], [420, 400]]) {
    const page = await browser.newPage({ viewport: { width, height }, locale: 'zh-CN' });
    try {
      await page.route('http://localhost/', route => route.fulfill({ contentType: 'text/html', body:
        '<!doctype html><div id="fixture" style="display:flex;height:100dvh;width:100%"></div>' }));
      await page.goto('http://localhost/');
      await page.addStyleTag({ content: bundle.find(file => file.path.endsWith('.css')).text });
      await page.addScriptTag({ content: bundle.find(file => file.path.endsWith('.js')).text });
      const button = name => page.getByRole('button', { name, exact: true });
      await page.getByRole('combobox', {name:'会话上下文'}).click();
      await page.getByRole('option', {name:'East fixture'}).click();
      await button('运维记忆').click();
      await button('记住一条').click();
      await page.getByLabel('标题').fill('网关超时');
      await page.getByRole('radio', { name: '服务关系' }).check();
      await page.getByLabel('内容').fill('网关连接到 API 服务');
      await page.getByLabel('出处').fill('OPS-123');
      const body = page.locator('.ops-memory-body');
      const layout = await body.evaluate(element => ({
        scrolls: element.scrollHeight > element.clientHeight,
        overflow: element.scrollWidth - element.clientWidth,
        scrollTop: element.scrollTop,
      }));
      assert.ok(layout.overflow <= 1, `horizontal overflow at ${width}: ${layout.overflow}`);
      if (width < 500) assert.ok(layout.scrolls, JSON.stringify(layout));
      await button('保存').click();
      const record = body.getByRole('article');
      await record.getByText('网关超时').waitFor();
      assert.match(await record.textContent(), /服务关系.*OPS-123/);
      await button('修订').click();
      await page.getByRole('radio', { name: '历史故障' }).check();
      await button('保存').click();
      await record.getByText(/历史故障.*OPS-123/).waitFor();
      console.log(JSON.stringify({ width, height, ...layout }));
    } finally {
      await page.close();
    }
  }
});
