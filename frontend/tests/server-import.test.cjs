const test = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { chromium } = require('playwright');

const bundle = buildSync({
  stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
    import {createRoot} from 'react-dom/client';
    import {applyLanguage} from '../src/i18n';
    import ImportDialog from '../src/components/ImportDialog';
    import '../src/style.css';
    applyLanguage('zh-CN');
    window.calls = [];
    window.go = {main:{App:{
      PreviewServerImport: async (text, group) => {
        window.calls.push({text, group});
        const base = {port:22,user:'root',group,hasPassword:true,aliasProvided:true,groupProvided:true,matches:[],previousLine:0,error:''};
        if (text.includes('only-new')) return [{...base,line:1,host:'192.0.2.4',alias:'Only new'}];
        return [
          {...base,line:1,host:'192.0.2.1',alias:'Existing update',matches:[{id:'existing',alias:'Existing',user:'ops',group:'Production',hasPassword:true}]},
          {...base,line:2,host:'192.0.2.2',alias:'New server'},
          {...base,line:3,host:'192.0.2.2',alias:'Duplicate',previousLine:2},
          {...base,line:4,host:'192.0.2.3',alias:'Multiple',matches:[{id:'a',alias:'A',user:'root',group:'A group',hasPassword:false},{id:'b',alias:'B',user:'deploy',group:'B group',hasPassword:true}]},
          {...base,line:5,error:'端口应在 1 到 65535 之间'},
          {...base,line:6,host:'192.0.2.4',alias:'Only new'},
        ];
      },
      ImportServerText: async input => {
        window.calls.push(input);
        return {added:1,overwritten:2,skipped:1,failed:1,errors:['第 5 行: 端口应在 1 到 65535 之间']};
      },
    }}};
    createRoot(document.getElementById('root')).render(<ImportDialog onClose={()=>{}} onImported={()=>{window.refreshed = true}}/>);
  `},
  bundle: true, write: false, outdir: 'unused', jsx: 'automatic',
  loader: {'.svg':'dataurl','.png':'dataurl','.webp':'dataurl'},
}).outputFiles;

test('preview identifies duplicate actions and refreshes after partial import', async t => {
  const browser = await chromium.launch();
  t.after(() => browser.close());
  for (const [width, height] of [[1100, 760], [420, 540], [410, 350]]) {
    await t.test(width + 'x' + height, async t => {
      const page = await browser.newPage({ viewport: {width,height}, locale:'zh-CN' });
      t.after(() => page.close());
      await page.setContent('<!doctype html><div id="root"></div>');
      await page.addStyleTag({content:bundle.find(f=>f.path.endsWith('.css')).text});
      await page.addScriptTag({content:bundle.find(f=>f.path.endsWith('.js')).text});
      const dialog = page.locator('.server-import');
      assert.equal(await dialog.locator('input[type=checkbox]').count(), 0);
      await dialog.locator('textarea').fill('host=192.0.2.1 user=root password=fixture-secret title=example');
      await dialog.getByRole('button',{name:'解析并预览'}).click();
      const firstRow = dialog.locator('.server-import-row').first();
      await firstRow.locator('.server-import-incoming').getByText('Existing update').waitFor();
      assert.equal(await dialog.locator('.server-import-row').count(), 3);
      assert.equal(await dialog.getByText('Only new').count(), 0);
      assert.equal(await dialog.locator('.server-import-incoming').getByText('New server').count(), 0);
      assert.ok(await dialog.locator('.server-import-current').getByText('New server').isVisible());
      assert.ok(await dialog.locator('.server-import-errors').getByText(/第 5 行/).isVisible());
      assert.ok(await dialog.getByText(/新增 2 台/).isVisible());
      const existing = firstRow.locator('.server-import-current');
      const incoming = firstRow.locator('.server-import-incoming');
      assert.ok((await existing.innerText()).includes('Production'));
      assert.ok((await existing.innerText()).includes('已保存密码'));
      assert.ok((await incoming.innerText()).includes('将保存密码'));
      assert.equal(await incoming.locator('.server-import-changed').count(), 3);
      const [oldBox, newBox] = await Promise.all([existing.boundingBox(), incoming.boundingBox()]);
      assert.ok(oldBox.x + oldBox.width <= newBox.x + 1 && Math.abs(oldBox.y - newBox.y) < 4);
      assert.ok(await dialog.locator('.server-import-rows').evaluate(el => el.scrollWidth <= el.clientWidth + 1));
      if (process.env.TERMFERRY_IMPORT_SCREENSHOT && width === 1100) {
        await page.screenshot({path:process.env.TERMFERRY_IMPORT_SCREENSHOT});
      }
      assert.equal(await dialog.locator('textarea').count(), 0);
      assert.ok(!((await dialog.innerText()).includes('fixture-secret')));
      assert.equal(await dialog.locator('.server-import-choice button[aria-pressed=true]').count(), 3);
      await dialog.getByRole('button',{name:'全部覆盖'}).click();
      assert.ok(await dialog.getByRole('button',{name:'确认导入'}).isDisabled());
      await dialog.getByRole('radio',{name:'B · deploy'}).check();
      assert.ok(await dialog.getByRole('button',{name:'确认导入'}).isEnabled());
      await dialog.getByRole('button',{name:'全部跳过'}).click();
      const duplicate = dialog.locator('.server-import-row').filter({hasText:'Duplicate'});
      await duplicate.getByRole('button',{name:'覆盖',exact:true}).click();
      const first = dialog.locator('.server-import-row').filter({hasText:'Existing update'});
      await first.getByRole('button',{name:'覆盖',exact:true}).click();
      await dialog.getByRole('button',{name:'确认导入'}).click();
      await dialog.getByText('导入完成').waitFor();
      assert.ok(await page.evaluate(()=>window.refreshed));
      const input = await page.evaluate(()=>window.calls[1]);
      assert.deepEqual(input.decisions.map(d=>[d.line,d.action,d.targetId]), [[1,'overwrite','existing'],[2,'add',''],[3,'overwrite',''],[4,'skip','b'],[6,'add','']]);
      assert.ok(input.rememberPassword);
      const footer = await dialog.locator('.modal-footer').boundingBox();
      assert.ok(footer.x >= 0 && footer.x + footer.width <= width);
    });
  }
  await t.test('all-new batch shows only the summary and can be confirmed', async t => {
    const page = await browser.newPage({locale:'zh-CN'});
    t.after(() => page.close());
    await page.setContent('<!doctype html><div id="root"></div>');
    await page.addScriptTag({content:bundle.find(f=>f.path.endsWith('.js')).text});
    const dialog = page.locator('.server-import');
    await dialog.locator('textarea').fill('host=192.0.2.4 user=root title=only-new');
    await dialog.getByRole('button',{name:'解析并预览'}).click();
    await dialog.getByText(/新增 1 台/).waitFor();
    assert.equal(await dialog.getByRole('table').count(), 0);
    assert.equal(await dialog.getByRole('button',{name:'全部覆盖'}).count(), 0);
    await dialog.getByRole('button',{name:'确认导入'}).click();
    await dialog.getByText('导入完成').waitFor();
    const decisions = await page.evaluate(() => window.calls[1].decisions);
    assert.deepEqual(decisions, [{line:1,action:'add',targetId:''}]);
  });
});
