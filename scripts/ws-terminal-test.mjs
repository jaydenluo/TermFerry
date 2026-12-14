// 终端 WebSocket 桥接验证（原始 RFC6455 帧实现，避开 undici 的兼容问题）
//
// 用法: node scripts/ws-terminal-test.mjs <wsURL> <termId>
import http from 'http';
import crypto from 'crypto';

const [wsURL, termId] = process.argv.slice(2);
if (!wsURL || !termId) {
  console.error('用法: node scripts/ws-terminal-test.mjs <wsURL> <termId>');
  process.exit(1);
}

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

/** 编码一个客户端文本帧（必须掩码）。 */
function encodeFrame(text) {
  const payload = Buffer.from(text, 'utf8');
  const mask = crypto.randomBytes(4);
  let header;
  if (payload.length < 126) {
    header = Buffer.from([0x81, 0x80 | payload.length]);
  } else if (payload.length < 65536) {
    header = Buffer.alloc(4);
    header[0] = 0x81;
    header[1] = 0x80 | 126;
    header.writeUInt16BE(payload.length, 2);
  } else {
    header = Buffer.alloc(10);
    header[0] = 0x81;
    header[1] = 0x80 | 127;
    header.writeBigUInt64BE(BigInt(payload.length), 2);
  }
  const masked = Buffer.alloc(payload.length);
  for (let i = 0; i < payload.length; i++) masked[i] = payload[i] ^ mask[i % 4];
  return Buffer.concat([header, mask, masked]);
}

const timer = setTimeout(() => {
  console.error(`❌ 超时。已收到: ${JSON.stringify(out.slice(-300))}`);
  process.exit(1);
}, 20000);

let out = '';

req.on('upgrade', (res, socket) => {
  console.log('✅ WebSocket 握手成功（101）');

  socket.on('data', (buf) => {
    // 解析服务端帧（不掩码）
    let offset = 0;
    while (offset + 2 <= buf.length) {
      const opcode = buf[offset] & 0x0f;
      const masked = (buf[offset + 1] & 0x80) !== 0;
      let len = buf[offset + 1] & 0x7f;
      let pos = offset + 2;
      if (len === 126) {
        len = buf.readUInt16BE(pos);
        pos += 2;
      } else if (len === 127) {
        len = Number(buf.readBigUInt64BE(pos));
        pos += 8;
      }
      let maskKey = null;
      if (masked) {
        maskKey = buf.subarray(pos, pos + 4);
        pos += 4;
      }
      if (pos + len > buf.length) break; // 数据不完整，等下一包
      const payload = Buffer.from(buf.subarray(pos, pos + len));
      if (maskKey) {
        for (let i = 0; i < payload.length; i++) payload[i] ^= maskKey[i % 4];
      }
      if (opcode === 0x1 || opcode === 0x2) out += payload.toString('utf8');
      offset = pos + len;
    }

    if (out.includes('ws-ws-ok') && out.includes('/dev/pts')) {
      clearTimeout(timer);
      console.log('✅ 收到远端命令输出');
      console.log('✅ 确认远端分配了 PTY（tty → ' + (out.match(/\/dev\/pts\/\d+/) || ['?'])[0] + '）');
      console.log('输出片段:', JSON.stringify(out.slice(-160)));
      console.log('🎉 终端 WebSocket 桥接验证通过');
      socket.destroy();
      process.exit(0);
    }
  });

  socket.write(encodeFrame('echo ws-ws-ok; tty; exit\n'));
});

req.on('response', (res) => {
  clearTimeout(timer);
  console.error(`❌ 服务端返回普通响应 ${res.statusCode}`);
  process.exit(1);
});

req.on('error', (e) => {
  clearTimeout(timer);
  console.error('❌ 连接错误:', e.message);
  process.exit(1);
});

req.end();
