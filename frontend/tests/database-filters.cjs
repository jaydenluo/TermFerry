// Started by TestAdvancedFiltersLocal with -filter-playwright. RPC via stdio to the temporary database.
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { chromium } = require(process.argv[2]);
const replies = require('node:readline').createInterface({ input: process.stdin })[Symbol.asyncIterator]();
const fs = require('node:fs');
const path = require('node:path');

(async () => {
  const browser = await chromium.launch();
  try {
    const page = await browser.newPage();
    page.setDefaultTimeout(4000);
    page.on('pageerror', console.error);
    await page.route('https://localhost/', route => route.fulfill({ contentType: 'text/html', body: '<main></main>' }));
    await page.goto('https://localhost/');
    await page.exposeFunction('query', async (input, isExport) => {
      console.log(JSON.stringify({ input, export: isExport }));
      return JSON.parse((await replies.next()).value);
    });
    await page.evaluate(engine => {
      window.engine = engine;
      localStorage.setItem('termferry.language', 'zh-CN');
      window.runtime = {};
      window.go = { main: { App: {
        CancelDatabaseRequest: async () => {},
        ListDatabaseCatalog: async () => ({}),
        GetDatabaseTableStructure: async () => ({}),
        PreviewDatabaseTable: async (_, input) => {
          const result = await window.query(input, false);
          window.firstID = result.rows[0]?.[0];
          return result;
        },
        ExportDatabaseData: async (_, input) => {
          window.exportCount = await window.query(input.preview, true);
          return { count: window.exportCount, path: 'filtered.json' };
        },
      } } };
    }, process.argv[3]);
    for (const file of ['style.css', 'workspace/database/DatabaseWorkspace.css']) {
      await page.addStyleTag({ content: fs.readFileSync(path.join(__dirname, '../src', file), 'utf8') });
    }
    await page.addStyleTag({content:'main {display:flex;height:100vh} .db-explorer {width:100%}'});
    await page.addScriptTag({ content: buildSync({ stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
      import { createRoot } from 'react-dom/client';
      import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
      import { ContextMenuProvider } from '../src/components/ContextMenu';
      import { ToastProvider } from '../src/components/Toast';
      import Explorer from '../src/workspace/database/DatabaseExplorer';
      createRoot(document.querySelector('main')).render(<ToastProvider><ConfirmationProvider><ContextMenuProvider>
        <Explorer workspaceId="w" connection={{database:'db'}} profileId="p" engine={window.engine} visible shown drafts={[]}
          activeTab="t" tabs={[{id:'t',kind:'table',view:'data',connectionId:'p',database:'db',schema:'public',table:'items'}]} />
      </ContextMenuProvider></ConfirmationProvider></ToastProvider>);
    ` }, bundle:true, write:false, jsx:'automatic', loader: {'.css':'empty'} }).outputFiles[0].text });
    const button = name => page.getByRole('button', {name,exact:true}).first();
    const choose = async (control, name) => {
      await control.click();
      const list = page.locator('.db-query-options .dropdown-options-inline');
      assert.ok(await list.evaluate(el => {
        const rect = el.getBoundingClientRect();
        return rect.top >= el.previousElementSibling.getBoundingClientRect().bottom && rect.height > 0 &&
          [...el.closest('form').querySelectorAll('button,input,textarea')].every(node => {
            const b = node.getBoundingClientRect();
            return b.right <= rect.left || b.left >= rect.right || b.top >= rect.bottom || b.bottom <= rect.top;
          });
      }));
      await list.getByRole('option',{name,exact:true}).click();
    };
    await page.waitForFunction(() => window.firstID === '1');
    await button('筛选与排序').click();
    const row = page.locator('.db-filter-row').first();
    await choose(row.getByLabel('筛选字段'), 'id');
    await page.setViewportSize({width:360,height:580});
    for (const op of ['包含','≥','<','≤','≠','IS NULL','IS NOT NULL','IN','日期范围','精确匹配','>']) {
      await choose(row.getByLabel('运算符'), op);
      if (op === 'IN') {
        const input = row.locator('textarea');
        await input.fill('1\n'.repeat(101));
        assert.ok(await button('应用筛选与排序').isDisabled());
        assert.equal(await input.getAttribute('aria-invalid'), 'true');
        await input.fill('1\n'.repeat(100));
        assert.ok(await button('应用筛选与排序').isEnabled());
      }
      if (op === '日期范围') for (const input of await row.locator('input').all()) await input.fill('2026-01-01');
    }
    await row.getByLabel('筛选值').fill('5');
    await button('添加筛选条件').click();
    await button('OR').click();
    await button('添加条件组').click();
    await choose(page.locator('.db-filter-row').last().getByLabel('筛选字段'), 'label');
    await page.getByLabel('精确匹配值').last().fill('row');
    assert.ok(await page.locator('.db-query-options').evaluate(el => el.scrollWidth <= el.clientWidth));
    await button('应用筛选与排序').click();
    await page.waitForFunction(() => window.firstID === '6');
    await button('下一页').click();
    await page.waitForFunction(() => window.firstID === '56');
    await page.locator('.db-data-toolbar button').first().click();
    await row.getByLabel('筛选值').fill('61');
    await button('导出').click();
    await button('保存导出文件').click();
    await page.waitForFunction(() => window.exportCount === 60);
    await button('清除筛选').click();
    await page.waitForFunction(() => window.firstID === '1');
    assert.ok(await button('上一页').isDisabled());
    // Also exercise the same inline controls at the bottom of a short dialog.
    await page.evaluate(() => {
      const dialog = document.createElement('dialog');
      dialog.style.cssText = 'width:320px;height:390px;padding:0;margin:auto auto 2px';
      document.body.append(dialog);
      dialog.append(document.querySelector('main'));
      dialog.showModal();
      document.querySelector('main').style.height = '390px';
    });
    await choose(row.getByLabel('运算符'), 'IS NOT NULL');
    await row.getByRole('button',{name:'移除'}).click();
    console.error('Chromium: normal + 360x580, all operators, IDs 1 → 6 → 56, export 60, clear → 1');
  } finally { await browser.close(); }
})().then(() => process.exit(0), error => { console.error(error); process.exit(1); });
