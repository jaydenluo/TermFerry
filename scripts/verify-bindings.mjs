// 验证前端调用后端的绑定路径是否正确。
//
// 背景：曾出现 "TypeError: O().AddServer is not a function"，
// 根因是手写 window.go 访问路径时漏掉了"包名 → 结构体名 → 方法名"三层中的一层。
//
// 本脚本按 Wails 的真实结构构造 window.go.main.App.*，
// 然后逐个调用 api.ts 导出的方法，确认都能正确命中后端绑定。
import { chromium } from 'playwright';

const CHROME =
  '/Users/szys/Library/Caches/ms-playwright/chromium_headless_shell-1243/chrome-headless-shell-mac-arm64/chrome-headless-shell';

const base = process.env.PREVIEW_URL || 'http://localhost:5173';
const browser = await chromium.launch({ executablePath: CHROME });
const page = await browser.newPage({ viewport: { width: 1360, height: 880 } });

// 按 Wails 真实结构构造绑定：window.go.main.App.<Method>
await page.addInitScript(`
  window.__calls = [];
  const make = (name, ret) => (...args) => {
    window.__calls.push(name);
    return Promise.resolve(typeof ret === 'function' ? ret(...args) : ret);
  };

  const server = {
    id: 's1', alias: 'web-01', host: '10.0.0.1', port: 22, user: 'root', group: 'prod',
    passwordLoginDisabled: true, passwordAuthState: 'disabled',
    lastVerifiedAt: null, lastCheckAt: null, lastCheckStatus: 'ok', lastCheckMessage: '',
    hostKeyFingerprint: 'SHA256:abc', note: '', createdAt: null, updatedAt: null,
  };
  const key = {
    id: 'k1', name: 'ops', algorithm: 'ed25519', privateKeyPath: '/tmp/k',
    publicKey: 'ssh-ed25519 AAAA', fingerprint: 'SHA256:xyz', hasPassphrase: false,
    note: '', createdAt: null, managed: true,
  };

  const App = {
    ListKeys: make('ListKeys', [key]),
    CreateKey: make('CreateKey', key),
    ImportKey: make('ImportKey', key),
    DeleteKey: make('DeleteKey', undefined),
    GetKeyUsage: make('GetKeyUsage', { key, serverCount: 1, servers: [server] }),
    UpdateKeyNote: make('UpdateKeyNote', undefined),
    ListServers: make('ListServers', [{ ...server, keys: [key], primaryKeyId: 'k1', primaryFingerprint: 'SHA256:xyz' }]),
    GetServer: make('GetServer', { ...server, keys: [key], primaryKeyId: 'k1', primaryFingerprint: 'SHA256:xyz' }),
    AddServer: make('AddServer', server),
    UpdateServer: make('UpdateServer', undefined),
    DeleteServer: make('DeleteServer', undefined),
    ImportServers: make('ImportServers', { success: 2, failed: 0, errors: [] }),
    ListAuthorizedKeys: make('ListAuthorizedKeys', ['SHA256:xyz']),
    Provision: make('Provision', { success: true, message: 'ok', steps: [], passwordAuthState: 'disabled', rolledBack: false }),
    EnablePasswordLogin: make('EnablePasswordLogin', { success: true, message: 'ok', steps: [], passwordAuthState: 'enabled', rolledBack: false }),
    Rotate: make('Rotate', { results: [], success: 1, failed: 0 }),
    CheckAll: make('CheckAll', { results: [], success: 1, failed: 0, alerts: [] }),
    StartBatch: make('StartBatch', { id: 't1', kind: 'provision', state: 'running', total: 1, completed: 0, failed: 0, startedAt: null, endedAt: null, summary: '' }),
    CancelTask: make('CancelTask', undefined),
    ListTasks: make('ListTasks', []),
    GetTask: make('GetTask', { id: 't1', kind: 'provision', state: 'running', total: 1, completed: 0, failed: 0, startedAt: null, endedAt: null, summary: '' }),
    ExportSSHCfg: make('ExportSSHCfg', 'Host web-01'),
    GetSchedule: make('GetSchedule', { enabled: false, cron: '0 3 * * *' }),
    SetSchedule: make('SetSchedule', undefined),
    RecentLogs: make('RecentLogs', []),
    RecentAudit: make('RecentAudit', []),
    VaultAvailable: make('VaultAvailable', true),
    SavePassword: make('SavePassword', undefined),
    ForgetPassword: make('ForgetPassword', undefined),
    HasPassword: make('HasPassword', true),
    GetAppInfo: make('GetAppInfo', { version: '1.0.0', dataDir: '/tmp', keyDir: '/tmp/keys', vaultOk: true, platform: 'darwin/arm64', buildTime: '2026-12-07' }),
    OpenDataDir: make('OpenDataDir', undefined),
    OpenKeyDir: make('OpenKeyDir', undefined),
  };

  // Wails 真实结构：window.go[包名][结构体名][方法名]
  window.go = { main: { App } };
  window.runtime = {
    WindowGetPosition: async () => ({ x: 100, y: 200 }),
    WindowSetPosition: (x, y) => {},
    EventsOn: () => () => {},
  };
`);

await page.goto(base, { waitUntil: 'networkidle' });
await page.waitForTimeout(600);

// 逐个调用 api.ts 导出的方法
const methodNames = [
  'ListKeys', 'CreateKey', 'ImportKey', 'DeleteKey', 'GetKeyUsage', 'UpdateKeyNote',
  'ListServers', 'GetServer', 'AddServer', 'UpdateServer', 'DeleteServer',
  'ImportServers', 'ListAuthorizedKeys', 'Provision', 'EnablePasswordLogin',
  'Rotate', 'CheckAll', 'StartBatch', 'CancelTask', 'ListTasks', 'GetTask',
  'ExportSSHCfg', 'GetSchedule', 'SetSchedule', 'RecentLogs', 'RecentAudit',
  'VaultAvailable', 'SavePassword', 'ForgetPassword', 'HasPassword',
  'GetAppInfo', 'OpenDataDir', 'OpenKeyDir',
];

const results = await page.evaluate(async (names) => {
  const mod = await import('/src/api.ts');
  const out = [];
  for (const n of names) {
    try {
      const fn = mod.App[n];
      if (typeof fn !== 'function') {
        out.push({ n, ok: false, err: '导出中不存在该方法' });
        continue;
      }
      // 按方法签名准备参数
      const args = {
        CreateKey: [{ name: 'x', comment: '', passphrase: '', note: '', algorithm: 'ed25519' }],
        ImportKey: [{ privateKeyPath: '/tmp/k', name: 'x', passphrase: '', note: '' }],
        DeleteKey: ['k1'],
        GetKeyUsage: ['k1'],
        UpdateKeyNote: ['k1', 'note'],
        GetServer: ['s1'],
        AddServer: [{ alias: 'a', host: 'h', port: 22, user: 'u', group: '', note: '', password: '', rememberPassword: false }],
        UpdateServer: [{ id: 's1', alias: 'a', host: 'h', port: 22, user: 'u', group: '', note: '', password: '', rememberPassword: false }],
        DeleteServer: ['s1'],
        ImportServers: [{ csv: '', defaultGroup: '', rememberPassword: false }],
        ListAuthorizedKeys: ['s1'],
        Provision: [{ serverId: 's1', keyId: 'k1', password: '', disablePasswordLogin: false, setPrimary: true }],
        EnablePasswordLogin: [{ serverId: 's1' }],
        Rotate: [{ serverIds: ['s1'], newKeyId: 'k1', passwords: {} }],
        CheckAll: [['s1']],
        StartBatch: [{ kind: 'check', serverIds: ['s1'], keyId: 'k1', passwords: {}, disablePasswordLogin: false }],
        CancelTask: ['t1'],
        GetTask: ['t1'],
        ExportSSHCfg: [{ serverIds: [] }],
        SetSchedule: [{ enabled: false, cron: '0 3 * * *' }],
        RecentLogs: [10],
        RecentAudit: [10],
        SavePassword: ['s1', 'p'],
        ForgetPassword: ['s1'],
        HasPassword: ['s1'],
      }[n] || [];
      await fn(...args);
      out.push({ n, ok: true });
    } catch (e) {
      out.push({ n, ok: false, err: String(e && e.message ? e.message : e) });
    }
  }
  return out;
}, methodNames);

const failed = results.filter((r) => !r.ok);
console.log(`\n绑定调用测试：共 ${results.length} 个方法，成功 ${results.length - failed.length}，失败 ${failed.length}`);
if (failed.length) {
  console.log('\n失败明细：');
  failed.forEach((f) => console.log(`  ❌ ${f.n}: ${f.err}`));
} else {
  console.log('✅ 全部方法均正确命中后端绑定');
}

await browser.close();
process.exit(failed.length ? 1 : 0);
