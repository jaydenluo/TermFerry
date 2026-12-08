// 对照测试：逐个 URL 检查渲染进程是否崩溃
import { spawn } from 'child_process';
import { mkdtempSync, rmSync } from 'fs';
import { tmpdir } from 'os';
import { join } from 'path';

const CHROME = '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome';
const PORT = 9336;
const urls = process.argv.slice(2);

const profile = mkdtempSync(join(tmpdir(), 'cdp-cmp-'));
const chrome = spawn(CHROME, [
  '--headless=new',
  `--remote-debugging-port=${PORT}`,
  `--user-data-dir=${profile}`,
  '--no-first-run',
  '--no-default-browser-check',
  'about:blank',
], { stdio: 'ignore' });

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function getTarget() {
  for (let i = 0; i < 40; i++) {
    try {
      const list = await (await fetch(`http://127.0.0.1:${PORT}/json/list`)).json();
      const page = list.find((t) => t.type === 'page');
      if (page?.webSocketDebuggerUrl) return page.webSocketDebuggerUrl;
    } catch { /* wait */ }
    await sleep(250);
  }
  throw new Error('Chrome 未就绪');
}

const ws = new WebSocket(await getTarget());
let msgId = 0;
const pending = new Map();
const events = [];

ws.addEventListener('message', (ev) => {
  const msg = JSON.parse(ev.data);
  if (msg.id && pending.has(msg.id)) {
    pending.get(msg.id)(msg);
    pending.delete(msg.id);
    return;
  }
  if (msg.method) events.push(msg.method);
});

const send = (method, params = {}) =>
  new Promise((resolve, reject) => {
    const id = ++msgId;
    pending.set(id, resolve);
    ws.send(JSON.stringify({ id, method, params }));
    setTimeout(() => {
      if (pending.has(id)) { pending.delete(id); reject(new Error(`${method} 超时`)); }
    }, 8000);
  });

await new Promise((resolve, reject) => {
  if (ws.readyState === 1) return resolve();
  ws.addEventListener('open', resolve);
  ws.addEventListener('error', reject);
  setTimeout(() => reject(new Error('open 超时')), 8000);
});
await send('Runtime.enable');
await send('Page.enable');

for (const url of urls) {
  events.length = 0;
  console.log(`\n=== ${url} ===`);
  try {
    await send('Page.navigate', { url });
  } catch (e) {
    console.log('  导航失败:', e.message);
    continue;
  }
  await sleep(3500);
  const crashed = events.includes('Inspector.targetCrashed');
  let dom = '(无法读取)';
  try {
    const r = await send('Runtime.evaluate', {
      expression: `JSON.stringify({
        rootLen: (document.getElementById('root')||{}).innerHTML?.length ?? -1,
        bodyLen: document.body.innerHTML.length,
        text: (document.body.innerText||'').replace(/\\s+/g,' ').slice(0,160),
        hasGo: typeof window.go
      })`,
      returnByValue: true,
    });
    dom = r.result?.result?.value ?? JSON.stringify(r);
  } catch (e) {
    dom = `读取失败: ${e.message}`;
  }
  console.log('  渲染进程崩溃:', crashed ? '❌ 是' : '✅ 否');
  console.log('  DOM:', dom);
}

ws.close();
chrome.kill();
rmSync(profile, { recursive: true, force: true });
process.exit(0);
