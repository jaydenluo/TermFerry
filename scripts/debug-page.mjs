// 用 Chrome DevTools Protocol 打开 dev server 页面，采集控制台报错与渲染结果。
// 用法: node scripts/debug-page.mjs [url]
import { spawn } from 'child_process';
import { mkdtempSync, rmSync } from 'fs';
import { tmpdir } from 'os';
import { join } from 'path';

const URL_ = process.argv[2] || 'http://localhost:34115';
const CHROME = '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome';
const PORT = 9333;

const profile = mkdtempSync(join(tmpdir(), 'cdp-'));
const chrome = spawn(CHROME, [
  '--headless=new',
  `--remote-debugging-port=${PORT}`,
  `--user-data-dir=${profile}`,
  '--no-first-run',
  '--no-default-browser-check',
  '--disable-gpu',
  'about:blank',
], { stdio: 'ignore' });

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function getTarget() {
  for (let i = 0; i < 40; i++) {
    try {
      const res = await fetch(`http://127.0.0.1:${PORT}/json/list`);
      const list = await res.json();
      const page = list.find((t) => t.type === 'page');
      if (page?.webSocketDebuggerUrl) return page.webSocketDebuggerUrl;
    } catch {
      /* 等待 Chrome 启动 */
    }
    await sleep(250);
  }
  throw new Error('Chrome 调试端口未就绪');
}

const wsUrl = await getTarget();
const ws = new WebSocket(wsUrl);
let msgId = 0;
const pending = new Map();
const consoleMsgs = [];
const exceptions = [];

ws.addEventListener('message', (ev) => {
  const msg = JSON.parse(ev.data);
  if (msg.id && pending.has(msg.id)) {
    pending.get(msg.id)(msg);
    pending.delete(msg.id);
    return;
  }
  if (msg.method === 'Runtime.consoleAPICalled') {
    const text = (msg.params.args || [])
      .map((a) => a.value ?? a.description ?? a.type)
      .join(' ');
    consoleMsgs.push(`[${msg.params.type}] ${text}`);
  }
  if (msg.method === 'Runtime.exceptionThrown') {
    const d = msg.params.exceptionDetails;
    exceptions.push(
      `${d.text} ${d.exception?.description || ''} @ ${d.url || ''}:${d.lineNumber ?? ''}`,
    );
  }
  if (msg.method === 'Log.entryAdded') {
    const e = msg.params.entry;
    if (e.level === 'error' || e.level === 'warning') {
      consoleMsgs.push(`[${e.level}:${e.source}] ${e.text} ${e.url || ''}`);
    }
  }
});

const send = (method, params = {}) =>
  new Promise((resolve) => {
    const id = ++msgId;
    pending.set(id, resolve);
    ws.send(JSON.stringify({ id, method, params }));
  });

await new Promise((resolve, reject) => {
  if (ws.readyState === 1) return resolve();
  ws.addEventListener('open', resolve);
  ws.addEventListener('error', (e) =>
    reject(new Error(`WebSocket 连接失败: ${e?.message || e?.type || 'unknown'}`)),
  );
  setTimeout(() => reject(new Error(`WebSocket 连接超时, readyState=${ws.readyState}`)), 10000);
});

await send('Runtime.enable');
await send('Log.enable');
await send('Page.enable');
await send('Page.navigate', { url: URL_ });
await sleep(4000);

// 观察 4 秒内页面是否被清空（“闪一下就没”的典型特征）
const sample = async () => {
  const r = await send('Runtime.evaluate', {
    expression: `JSON.stringify({
      rootLen: (document.getElementById('root')||{}).innerHTML?.length ?? -1,
      bodyLen: document.body.innerHTML.length,
      text: (document.body.innerText||'').slice(0,200),
      hasGo: typeof window.go,
      hasRuntime: typeof window.runtime
    })`,
    returnByValue: true,
  });
  return r.result?.result?.value;
};

console.log('=== T+4s ===');
console.log(await sample());
await sleep(4000);
console.log('=== T+8s ===');
console.log(await sample());

console.log('\n=== 未捕获异常 ===');
console.log(exceptions.length ? exceptions.join('\n') : '(无)');
console.log('\n=== 控制台输出 ===');
console.log(consoleMsgs.length ? consoleMsgs.join('\n') : '(无)');

ws.close();
chrome.kill();
rmSync(profile, { recursive: true, force: true });
process.exit(0);
