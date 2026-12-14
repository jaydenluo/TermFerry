// 用 Node 原生 http 模块做 WebSocket 握手，观察原始响应
// 用法: node scripts/ws-raw-handshake.mjs <wsURL> <termId>
import http from 'http';
import crypto from 'crypto';

const [wsURL, termId] = process.argv.slice(2);
const endpoint = new URL(wsURL);
const key = crypto.randomBytes(16).toString('base64');

const req = http.request({
  hostname: endpoint.hostname,
  port: endpoint.port,
  path: `${endpoint.pathname}/terminal/${termId}`,
  headers: {
    Connection: 'Upgrade',
    Upgrade: 'websocket',
    'Sec-WebSocket-Version': '13',
    'Sec-WebSocket-Key': key,
  },
});

req.on('upgrade', (res, socket, head) => {
  console.log('✅ 收到 upgrade 事件');
  console.log('状态码:', res.statusCode);
  console.log('响应头:', JSON.stringify(res.headers, null, 2));
  socket.destroy();
  process.exit(0);
});

req.on('response', (res) => {
  console.log('❌ 服务端返回普通响应:', res.statusCode);
  console.log('响应头:', JSON.stringify(res.headers));
  let body = '';
  res.on('data', (c) => (body += c));
  res.on('end', () => {
    console.log('响应体:', body.slice(0, 200));
    process.exit(1);
  });
});

req.on('error', (e) => {
  console.log('❌ 请求错误:', e.message);
  process.exit(1);
});

req.end();
setTimeout(() => {
  console.log('❌ 握手超时');
  process.exit(1);
}, 8000);
