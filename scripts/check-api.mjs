// 通过 dev server 的 IPC WebSocket 直接调用后端方法，验证返回值（使用 Node 内置 WebSocket）
const URL_ = process.argv[2] || 'ws://localhost:34115/wails/ipc';
const methods = [
  ['main.App.ListKeys', []],
  ['main.App.ListServers', []],
  ['main.App.RecentAudit', [10]],
  ['main.App.RecentLogs', [10]],
  ['main.App.ListTasks', []],
  ['main.App.GetAppInfo', []],
];

const ws = new WebSocket(URL_);
const pending = new Map();
let id = 0;

ws.addEventListener('message', (ev) => {
  const msg = JSON.parse(ev.data);
  if (msg.callbackid && pending.has(msg.callbackid)) {
    pending.get(msg.callbackid)(msg);
    pending.delete(msg.callbackid);
  }
});

const call = (name, args) =>
  new Promise((resolve) => {
    const callbackid = String(++id);
    pending.set(callbackid, resolve);
    ws.send(JSON.stringify({ name, args, callbackid }));
    setTimeout(() => {
      if (pending.has(callbackid)) {
        pending.delete(callbackid);
        resolve({ error: '调用超时' });
      }
    }, 8000);
  });

ws.addEventListener('open', async () => {
  for (const [name, args] of methods) {
    const res = await call(name, args);
    const raw = JSON.stringify(res.result);
    const isNull = raw === 'null';
    console.log(
      `${isNull ? '❌' : '✅'} ${name.padEnd(26)} → ${raw}${isNull ? '   ← null 会让前端渲染崩溃！' : ''}`,
    );
  }
  ws.close();
  process.exit(0);
});

ws.addEventListener('error', (e) => {
  console.log('连接失败:', e?.message || e);
  process.exit(1);
});
