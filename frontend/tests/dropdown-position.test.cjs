const test = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { chromium, webkit } = require('playwright');
const { assertAnchoredPopup } = require('./anchored-popup.cjs');

const files = buildSync({
  stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
    import { createRoot } from 'react-dom/client';
    import { useState } from 'react';
    import Dropdown from '../src/components/Dropdown';
    import ActionMenu from '../src/components/ActionMenu';
    import { ContextMenuProvider, useContextMenu } from '../src/components/ContextMenu';
    import { ToastProvider } from '../src/components/Toast';
    import '../src/style.css';

    const choices = Array.from({length: 40}, (_, index) => 'Option ' + index);
    function Fields() {
      const [value, setValue] = useState(choices[0]);
      const menu = useContextMenu();
      return <div style={{display:'grid', gap:4}}>
        <Dropdown value={value} onValueChange={setValue} aria-label="Choice">
          {choices.map(choice => <option key={choice} value={choice}>{choice}</option>)}
        </Dropdown>
        <ActionMenu label="Actions"><button type="button">Do action</button></ActionMenu>
        <button type="button" onClick={event =>
          menu(event, 'Row actions', [choices.map(label => ({ label, run() {} }))], event.currentTarget)}>
          Row menu
        </button>
        <span id="following">Following field</span>
      </div>;
    }
    createRoot(document.getElementById('root')).render(<ToastProvider><ContextMenuProvider><Fields /></ContextMenuProvider></ToastProvider>);
  ` },
  bundle: true, jsx: 'automatic', write: false, outdir: 'out',
}).outputFiles;

for (const engine of [chromium, webkit]) {
  test(engine.name() + ' anchored controls open upward and scroll inside a short dialog', async t => {
    const browser = await engine.launch();
    t.after(() => browser.close());
    const page = await browser.newPage({ viewport: { width: 350, height: 380 } });
    await page.setContent('<dialog style="position:fixed;inset:auto 16px 8px;margin:0;width:auto;height:148px;overflow:auto"><div id="root"></div><div style="height:240px"></div></dialog>');
    await page.evaluate(() => document.querySelector('dialog').showModal());
    await page.addStyleTag({ content: files.find(file => file.path.endsWith('.css')).text });
    await page.addScriptTag({ content: files.find(file => file.path.endsWith('.js')).text });

    const following = page.locator('#following');
    const trigger = page.getByRole('combobox', { name: 'Choice' });
    const before = await following.boundingBox();
    await trigger.click();
    const list = page.getByRole('listbox');
    await assertAnchoredPopup(trigger, list, following, before);
    assert.ok((await list.boundingBox()).y < (await trigger.boundingBox()).y);
    assert.ok(await list.evaluate(el => el.scrollHeight > el.clientHeight));
    await page.locator('dialog').evaluate(dialog => { dialog.scrollTop = 170; });
    await list.waitFor({state:'hidden'});
    await page.locator('dialog').evaluate(dialog => { dialog.scrollTop = 0; });
    await list.waitFor({state:'visible'});
    await assertAnchoredPopup(trigger, list, following, before);
    await list.getByRole('option', { name: 'Option 39', exact: true }).click();
    assert.match(await trigger.textContent(), /Option 39/);
    await list.waitFor({state:'hidden'});

    const actions = page.getByLabel('Actions', { exact: true });
    await actions.click();
    const panel = page.locator('.action-menu-items');
    await assertAnchoredPopup(actions, panel, following, before);
    await page.getByRole('button', { name: 'Do action' }).click();
    await panel.waitFor({state:'hidden'});

    const row = page.getByRole('button', { name: 'Row menu' });
    await row.click();
    const rowMenu = page.getByRole('menu', { name: 'Row actions' });
    await assertAnchoredPopup(row, rowMenu, following, before);
    await rowMenu.getByRole('menuitem', { name: 'Option 39', exact: true }).click();
    await rowMenu.waitFor({state:'hidden'});
  });
}
