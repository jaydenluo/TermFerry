// Run with Playwright on NODE_PATH and the frontend dependencies installed.
const test = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('../node_modules/esbuild');
const { chromium } = require('playwright');

test('table designer keeps field choices and DDL actions accessible at both window widths', async (t) => {
  const assets = buildSync({
    stdin: {
      resolveDir: __dirname,
      loader: 'tsx',
      contents: `
        import { createRoot } from 'react-dom/client';
        import '../src/style.css';
        import '../src/workspace/database/DatabaseWorkspace.css';
        import Design from '../src/workspace/database/DatabaseDesign';
        const structure = { columns: ['group_id', 'name', ...Array.from({length: 12}, (_, i) => 'extra_column_' + i)].map(name => ({ name, type: 'integer' })), indexes: [], constraints: [] };
        window.calls = [];
        window.go = { main: { App: {
          CancelDatabaseRequest: async () => {},
          PreviewDatabaseDesign: async (workspace, input) => {
            window.calls.push(input);
            return { original: structure, token: 'preview-token', steps: [{ sql: 'CREATE INDEX demo ON items(group_id, name)', before: '—', after: 'demo (group_id, name)', status: 'pending' }] };
          },
          ApplyDatabaseDesign: async (workspace, input) => {
            window.calls.push(input);
            return { original: structure, actual: structure, steps: [{ sql: 'CREATE INDEX demo ON items(group_id, name)', before: '—', after: 'demo (group_id, name)', status: 'committed' }] };
          }
        } } };
        const root = createRoot(document.getElementById('root'));
        root.render(<div className="db-structure" style={{height: '100vh'}}><Design visible workspaceId="fixture"
          target={{connectionId:'fixture',database:'test',schema:'public',table:'items'}} structure={structure} refresh={() => {}} /></div>);
      `,
    },
    bundle: true, write: false, outdir: 'out', jsx: 'automatic',
  }).outputFiles;
  const browser = await chromium.launch();
  t.after(() => browser.close());
  for (const viewport of [{ width: 1050, height: 720 }, { width: 375, height: 430 }]) {
    const page = await browser.newPage({ viewport });
    await page.route('http://localhost/', route => route.fulfill({
      contentType: 'text/html', body: '<!doctype html><div id="root"></div>',
    }));
    await page.goto('http://localhost/');
    await page.addStyleTag({ content: assets.find(asset => asset.path.endsWith('.css')).text });
    await page.addScriptTag({ content: assets.find(asset => asset.path.endsWith('.js')).text });
    await page.getByRole('button', { name: 'Design table', exact: true }).click();
    await page.getByRole('button', { name: 'Add index', exact: true }).click();
    await page.getByRole('textbox', { name: 'Name' }).fill('demo');
    await page.getByRole('button', { name: 'group_id', exact: true }).click();
    await page.getByRole('button', { name: 'name', exact: true }).click();
    const lastChoice = page.getByRole('button', { name: 'extra_column_11', exact: true });
    await lastChoice.click({ trial: true });
    const queue = page.getByRole('button', { name: 'Queue step' });
    const [lastBounds, queueBounds] = await Promise.all([lastChoice.boundingBox(), queue.boundingBox()]);
    assert.ok(lastBounds.y + lastBounds.height <= queueBounds.y);
    await queue.click();
    await page.getByRole('button', { name: 'Preview DDL' }).click();
    await page.getByText('Current definition', { exact: true }).waitFor();
    await page.getByText('Proposed definition', { exact: true }).waitFor();
    await page.getByText('CREATE INDEX demo ON items(group_id, name)', { exact: true }).waitFor();
    assert.deepEqual(await page.evaluate(() => window.calls[0].changes[0].columns), ['group_id', 'name']);
    await page.getByRole('button', { name: 'Apply DDL' }).click();
    await page.getByText('Actual structure after execution', { exact: true }).waitFor();
    assert.equal(await page.evaluate(() => window.calls[1].token), 'preview-token');
    await page.close();
  }
});
