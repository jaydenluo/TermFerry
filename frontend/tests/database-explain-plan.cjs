// Invoked by TestDatabaseEditorQueryIntegration with the actual database response on stdin.
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { JSDOM } = require('jsdom');
const { buildSync } = require('esbuild');
const { engine, statement, result } = JSON.parse(readFileSync(0, 'utf8'));
const { window } = new JSDOM('<div id="root"></div>', { url: 'https://localhost/', runScripts: 'outside-only' });
window.localStorage.setItem('termferry.language', 'zh-CN');
window.result = result;
window.eval(buildSync({
  stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
    import { createRoot } from 'react-dom/client';
    import { flushSync } from 'react-dom';
    import { DatabaseExplainPlan } from '../src/workspace/database/DatabaseExplainPlan';
    flushSync(() => createRoot(document.getElementById('root')).render(<DatabaseExplainPlan result={window.result} />));
  ` },
  bundle: true, write: false, jsx: 'automatic',
}).outputFiles[0].text);
const doc = window.document;
assert.equal(doc.querySelector('pre').textContent, result.rows[0][0]);
assert.deepEqual([...doc.querySelectorAll('th')].map((th) => th.textContent), ['表', '扫描方式', '估计行数', '索引']);
const rows = [...doc.querySelectorAll('tbody tr')].map(row => [...row.querySelectorAll('td')].map(cell => cell.textContent));
const scan = rows.find(row => row[0] === 'plan_fixture' && row[3] !== '—');
assert.ok(scan, JSON.stringify(rows));
assert.equal(scan[1], engine === 'postgres' ? 'Index Scan' : statement.startsWith('UPDATE') ? 'range' : 'const');
assert.equal(scan[2], '1');
assert.equal(scan[3], engine === 'postgres' ? 'plan_fixture_pkey' : 'PRIMARY');
window.close();
console.log(`${engine}: raw plan, access method, estimated rows and used index rendered`);
