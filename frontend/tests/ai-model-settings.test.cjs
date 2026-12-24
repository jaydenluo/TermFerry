const { assertAnchoredPopup } = require('./anchored-popup.cjs');
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { chromium, firefox, webkit } = require('playwright');
const layoutBrowser = { chromium, firefox, webkit }[process.env.TERMFERRY_LAYOUT];

const bundle = buildSync({
  stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
    import {act} from 'react';
    window.act = act;
    import {createRoot} from 'react-dom/client';
    import '../src/style.css';
    import {ConfirmationProvider} from '../src/components/ConfirmationDialog';
    import AIModelSettings from '../src/components/AIModelSettings';
    let items = [];
    let cancel;
    window.catalogCalls = [];
    window.go = {main: {App: {
      ListAIModels: async () => items,
      AIUsage: async () => [],
      GetAIPolicy: async () => window.savedPolicy || ({automatic:true, daily:'', perTask:'',
        routes: [{purpose:'qa', primary:'fixture',backup:''}],
        rates: [{id:'fixture', input:'', output:'',fingerprint:'fixture', local:false}]}),
      SaveAIPolicy: async p => { window.savedPolicy=p; },
      DiscoverGPTModels: async (draft, key, useSavedKey) => {
        window.catalogCalls.push({id: draft.id, url: draft.baseUrl, key, useSavedKey});
        return ['gpt-from-endpoint', 'gpt-4.1-mini', 'gpt-5.9', 'gpt-6.2-astra', 'gpt-5.10', 'gpt-6.3-astra', 'gpt-5.4', ...Array.from({ length: 8 }, (_, i) => 'gpt-test-' + i)];
      },
      RevealAIModelKey: async () => 'fixture-key',
      SaveAIModel: async (model, secret, clear) => {
        items = [{...model, id: 'fixture', hasKey: !clear && (!!secret || model.hasKey), tools: false}];
        return items[0];
      },
      TestAIModel: async (id, tools) => {
        if (!tools) return new Promise((resolve, reject) => cancel = () => reject('模型测试已取消'));
        items = [{...items[0], tools: true}];
      },
      CancelAIModelTest: async () => cancel(),
      DeleteAIModel: async () => items = [],
    }}};
    window.mount = () => createRoot(document.getElementById('root')).render(<ConfirmationProvider><AIModelSettings /></ConfirmationProvider>);
    if (!window.IS_REACT_ACT_ENVIRONMENT) window.mount();
  ` },
  bundle: true, write: false, outdir: 'unused', jsx: 'automatic',
  loader: { '.svg': 'dataurl', '.png': 'dataurl', '.webp': 'dataurl' },
}).outputFiles;

test('model settings floating pickers and isolated Wails workflow', {skip: !layoutBrowser}, async t => {
  const browser = await layoutBrowser.launch();
  t.after(() => browser.close());
  for (const [width, height] of [[1050, 760], [340, 540], [410, 350]]) {
    await t.test(width + 'x' + height, async t => {
      const page = await browser.newPage({ viewport: { width, height }, locale: 'zh-CN' });
      t.after(() => page.close());
      page.setDefaultTimeout(3000);
      await page.setContent('<!doctype html><div id="root" class="settings-page"></div>');
      await page.addStyleTag({content: bundle.find(f => f.path.endsWith('.css')).text});
      await page.addScriptTag({content: bundle.find(f => f.path.endsWith('.js')).text});
      const click = name => page.getByRole('button', {name, exact:true}).click();
      await click('配置 API Key');
      const dialog = page.getByRole('dialog');
      const provider = dialog.getByRole('combobox', { name: 'AI 接口' });
      const model = dialog.getByRole('combobox', { name: '模型名称' });
      async function layout(control, next, before) {
        await assertAnchoredPopup(control, dialog.getByRole('listbox'), next, before);
      }
      assert.equal(await model.inputValue(), 'gpt-6.3-astra');
      assert.equal(await dialog.locator('input[type=url]').inputValue(), 'https://www.tokenfls.com/v1');
      await dialog.locator('.dropdown-toggle').click();
      await dialog.getByRole('option', {name: '请先填写 API Key'}).waitFor();
      assert.equal(await dialog.getByRole('option').count(), 1);
      assert.deepEqual(await page.evaluate(() => window.catalogCalls), []);
      await model.press('Escape');
      await provider.scrollIntoViewIfNeeded();
      const url = dialog.locator('input[type=url]');
      const urlBefore = await url.boundingBox();
      await provider.click();
      await layout(provider, url, urlBefore);
      assert.equal(await dialog.getByRole('option').count(), 8);
      await dialog.getByRole('option', {name: '自定义（兼容 OpenAI）'}).click();
      await dialog.locator('input[type=url]').fill('https://gateway.invalid/v1');
      await model.fill('gpt-4.1-mini');
      await dialog.locator('input[type=password]').fill('fixture-key');
      await dialog.locator('.modal-body').evaluate(el => el.scrollTop = el.scrollHeight);
      const toggle = dialog.locator('.dropdown-toggle');
      const footer = dialog.locator('.modal-footer');
      await toggle.scrollIntoViewIfNeeded();
      const footerBefore = await footer.boundingBox();
      await toggle.click();
      await dialog.getByText('已获取 15 个模型').waitFor();
      await layout(model, footer, footerBefore);
      assert.deepEqual((await dialog.locator('[role=option] > span:first-child').allTextContents()).slice(0, 6),
        ['gpt-6.3-astra', 'gpt-6.2-astra', 'gpt-5.10', 'gpt-5.9', 'gpt-5.4', 'gpt-4.1-mini']);
      if (height === 350) assert.ok(await dialog.getByRole('listbox').evaluate(el => el.scrollHeight > el.clientHeight));
      await dialog.getByRole('option', {name: 'gpt-from-endpoint'}).click();
      assert.equal(await model.inputValue(), 'gpt-from-endpoint');
      assert.deepEqual(await page.evaluate(() => window.catalogCalls), [
        {id: '', url: 'https://gateway.invalid/v1', key: 'fixture-key', useSavedKey: false},
      ]);
      await model.fill('gpt-4.1-mini');
      await model.press('Escape');
      assert.equal(await model.inputValue(), 'gpt-4.1-mini');
      await click('保存');
      assert.equal(await page.locator('.ai-model-row').count(), 1);
      for (const label of ['路由与预算', '模型用量', '保存路由与预算']) {
        assert.equal(await page.getByText(label, {exact: true}).count(), 0);
      }
      await click('费用与备用模型');
      await page.getByRole('checkbox', { name:'启用预算和自定义路由' }).check();
      const main = page.getByRole('combobox', { name:'问答 · 主模型' });
      const second = page.getByRole('combobox', { name:'问答 · 备用模型' });
      await main.scrollIntoViewIfNeeded();
      const secondBefore = await second.boundingBox();
      await main.click();
      await assertAnchoredPopup(main, page.getByRole('listbox'), second, secondBefore);
      await page.getByRole('option', {name:/gpt-4.1-mini/}).click();
      await click('费用与备用模型');
      await click('测试工具调用');
      await page.getByText('已验证工具调用').waitFor();
      await click('测试连接');
      await click('取消测试');
      await page.getByText('模型测试已取消').waitFor();
      await click('编辑');
      assert.equal(await dialog.locator('input[type=password]').inputValue(), '');
      const key = dialog.locator('input[autocomplete="new-password"]');
      assert.equal(await key.getAttribute('placeholder'), '**********');
      await model.press('ArrowDown');
      await dialog.getByRole('option', {name: 'gpt-from-endpoint'}).waitFor();
      assert.deepEqual(await page.evaluate(() => window.catalogCalls.at(-1)),
        {id: 'fixture', url: 'https://gateway.invalid/v1', key: '', useSavedKey: true});
      await model.press('Escape');
      await click('显示 API Key');
      assert.equal(await key.inputValue(), 'fixture-key');
      await click('隐藏 API Key');
      assert.equal(await key.inputValue(), '');
      await model.fill('gpt-user-model');
      await click('保存');
      await page.getByText('仅问答').waitFor();
      assert.doesNotMatch(await page.content(), /value="fixture-key"/);
      await click('删除');
      await dialog.getByRole('button', {name:'删除'}).click();
      await page.locator('.ai-model-row').waitFor({state:'detached'});
    });
  }
});

function setup(t) {
  const { JSDOM } = require('jsdom');
  const { window: w } = new JSDOM('<div id="root"></div>', {url:'https://localhost/', runScripts:'outside-only'});
  t.after(() => w.close());
  w.localStorage.setItem('termferry.language','zh-CN');
  w.IS_REACT_ACT_ENVIRONMENT = true;
  w.MessageChannel = class { port1 = {}; port2 = { postMessage: () => setImmediate(this.port1.onmessage) }; };
  w.HTMLDialogElement.prototype.showModal = function () { this.open = true; };
  w.HTMLDialogElement.prototype.close = function () { this.open = false; };
  w.HTMLElement.prototype.scrollIntoView = function () { this.dataset.visible = 'yes'; };
  w.eval(bundle.find(f => f.path.endsWith('.js')).text);
  const act = fn => w.act(async () => { fn(); });
  const find = selector => w.document.querySelector(selector);
  const click = (name, scope = 'body') => act(() => {
    const button = [...find(scope).querySelectorAll('button')].find(el => el.textContent === name);
    assert.ok(button, name);
    button.click();
  });
  const edit = (selector, value) => act(() => {
    const input = find(selector);
    Object.getOwnPropertyDescriptor(w.HTMLInputElement.prototype,'value').set.call(input, value);
    input.dispatchEvent(new w.Event('input', {bubbles: true}));
  });
  return { w, act, find, click, edit };
}

test('model controls in DOM order, secret clearing, testing, cancellation and deletion', async t => {
  const { w, act, find, click, edit } = setup(t);
  await act(w.mount);
  await click('配置 API Key');
  await act(() => find('button[role=combobox]').click());
  const list = find('dialog .dropdown-options');
  assert.equal(list.children.length, 8);
  assert.equal(list.closest('.field').nextElementSibling.querySelector('input').type, 'url');
  await act(() => list.children[2].click());
  await edit('input[type=url]', 'https://gateway.invalid/v1');
  await edit('input[role=combobox]', 'gpt-4.1-mini');
  await edit('input[type=password]', 'fixture-key');
  await edit('input[type=url]', 'http://127.0.0.1:1222');
  assert.equal(find('input[type=password]').value, '');
  await edit('input[type=password]', 'fixture-key');
  await click('保存');
  assert.match(find('.ai-model-row').textContent,/gpt-4.1-mini.*已设置 API Key.*仅问答/);
  await click('测试工具调用');
  assert.match(find('.ai-model-row').textContent,/已验证工具调用/);
  await click('测试连接');
  await click('取消测试');
  assert.match(find('[role=alert]').textContent,/取消/);
  await click('编辑');
  assert.equal(find('input[type=password]').value,'');
  await edit('input[role=combobox]', 'gpt-manual-model');
  await click('保存');
  assert.match(find('.ai-model-row').textContent,/manual-model.*仅问答/);
  await click('删除');
  await click('删除','dialog');
  assert.equal(find('.ai-model-row'), null);
});

test('default GPT setup can be saved by filling only the API key', async t => {
  const { w, act, find, click, edit } = setup(t);
  await act(w.mount);
  await click('配置 API Key');
  await edit('input[type=password]', 'fixture-key');
  await click('保存');
  assert.match(find('.ai-model-row').textContent, /gpt-6.3-astra.*https:\/\/www\.tokenfls\.com\/v1.*已设置 API Key/);
  assert.doesNotMatch(find('.settings-card').textContent, /路由与预算|模型用量/);
});

test('model catalog ignores a response for a previous endpoint and permits manual entry after an error', async t => {
  const { w, act, find, click, edit } = setup(t);
  const app = w.go.main.App;
  let completeFirstCatalog;
  app.DiscoverGPTModels = () => new Promise(resolve => { completeFirstCatalog = resolve; });
  await act(w.mount);
  await click('配置 API Key');
  await edit('input[type=password]', 'fixture-key');
  await act(() => find('.dropdown-toggle').click());
  assert.match(find('dialog [role=status]').textContent, /正在获取/);
  await edit('input[type=url]', 'https://other.invalid/v1');
  await edit('input[type=password]', 'new-fixture-key');
  app.DiscoverGPTModels = async () => { throw '当前接口没有提供模型列表'; };
  await act(() => {
    const model = find('input[role=combobox]');
    model.dispatchEvent(new w.KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
  });
  await act(() => find('.dropdown-toggle').click());
  assert.match(find('dialog [role=status]').textContent, /可手动输入.*当前接口没有提供模型列表/);
  await act(() => completeFirstCatalog(['gpt-from-previous-endpoint']));
  assert.doesNotMatch(find('dialog').textContent, /gpt-from-previous-endpoint/);
  await edit('input[role=combobox]', 'gpt-manual');
  await click('保存');
  assert.match(find('.ai-model-row').textContent, /gpt-manual/);
});

test('Ollama uses the local catalog without a key and allows an explicit budget', async t => {
  const { w, act, find, click, edit } = setup(t);
  const app = w.go.main.App;
  app.DiscoverGPTModels = async (draft, key, saved) => {
    assert.equal(draft.provider, 'ollama');
    assert.equal(draft.baseUrl, 'http://127.0.0.1:11434');
    assert.equal(key, '');
    assert.equal(saved, false);
    return ['qwen2.5:7b'];
  };
  await act(w.mount);
  await click('配置 API Key');
  await act(() => find('button[role=combobox]').click());
  await act(() => find('dialog .dropdown-options').children[1].click());
  assert.equal(find('input[type=password]').required, false);
  await act(() => find('dialog .dropdown-toggle').click());
  await act(() => find('dialog .dropdown-options').children[0].click());
  await click('保存');
  assert.match(find('.ai-model-row').textContent, /Ollama.*qwen2.5:7b/);
  await click('费用与备用模型');
  await act(() => find('.ai-policy input[type=checkbox]').click());
  await edit('.ai-policy-row:first-of-type label:first-child input','5');
  await edit('.ai-policy-row:first-of-type label:last-child input','1');
  await click('保存费用设置');
  assert.equal(w.savedPolicy.automatic, false);
  assert.equal(w.savedPolicy.daily, '5');
  assert.equal(w.savedPolicy.perTask, '1');
});
