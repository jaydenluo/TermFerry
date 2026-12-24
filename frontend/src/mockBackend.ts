// 用于 UI 视觉验证的 mock 后端注入脚本。
// 在页面加载前注入 window.go，模拟 Wails 运行时提供的接口。
export const MOCK_BACKEND = `
(function () {
  const now = new Date().toISOString();
  let pastePreferences = { enabled: true, autoClose: true, verify: false };
  const keys = [
    { id: 'k1', name: 'ops-2026', algorithm: 'ed25519', privateKeyPath: '/Users/szys/.ssh/id_ed25519',
      publicKey: 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA... ops@company.com', fingerprint: 'SHA256:8kZ2mNpQxV7rLbWc3jYhTn5AsDfGkLwPqXcVbNmEjKu',
      hasPassphrase: false, note: '生产环境主力密钥', createdAt: now, managed: true },
    { id: 'k2', name: 'db-cluster', algorithm: 'rsa', privateKeyPath: '/Users/szys/.ssh/id_rsa',
      publicKey: 'ssh-rsa AAAAB3NzaC1yc2EAAAA... db-cluster', fingerprint: 'SHA256:3nBv8CxKpL2mQwErTyU7iOpAsDfGhJ4kLzXcVbNmE',
      hasPassphrase: true, note: '', createdAt: now, managed: false },
  ];
  const servers = [
    { id: 's1', alias: 'web-prod-01', host: '203.0.113.21', port: 22, user: 'deploy', group: '生产环境',
      passwordLoginDisabled: true, passwordAuthState: 'disabled', lastVerifiedAt: now, lastCheckAt: now,
      lastCheckStatus: 'ok', lastCheckMessage: '密钥登录正常，密码登录已关闭。', hostKeyFingerprint: 'SHA256:9pLm2nQwErTyU7iOpAsDfGhJ4kLzXcVbNmEjKu', note: '主站 Web 服务器',
      createdAt: now, updatedAt: now, keys: [keys[0]], primaryKeyId: 'k1', primaryFingerprint: '8kZ2mNpQ' },
    { id: 's2', alias: 'web-prod-02', host: '203.0.113.22', port: 22, user: 'deploy', group: '生产环境',
      passwordLoginDisabled: false, passwordAuthState: 'enabled', lastVerifiedAt: now, lastCheckAt: now,
      lastCheckStatus: 'ok', lastCheckMessage: '密钥登录正常。', hostKeyFingerprint: 'SHA256:8kLq3mNwErTyU7iOpAsDfGhJ4kLzXcVbNmEjKu',
      note: '', createdAt: now, updatedAt: now, keys: [keys[0]], primaryKeyId: 'k1', primaryFingerprint: '8kZ2mNpQ' },
    { id: 's3', alias: 'db-master-01', host: '10.20.30.41', port: 2222, user: 'postgres', group: '数据库',
      passwordLoginDisabled: true, passwordAuthState: 'disabled', lastVerifiedAt: null, lastCheckAt: now,
      lastCheckStatus: 'password_reopened', lastCheckMessage: '⚠ 密码登录已被重新开启（此前已关闭），请确认是否为预期变更。',
      hostKeyFingerprint: 'SHA256:7mLq3nOwErTyU7iOpAsDfGhJ4kLzXcVbNmEjKu', note: '',
      createdAt: now, updatedAt: now, keys: [keys[1]], primaryKeyId: 'k2', primaryFingerprint: '3nBv8CxK' },
    { id: 's4', alias: 'cache-01', host: '10.20.30.52', port: 22, user: 'root', group: '数据库',
      passwordLoginDisabled: false, passwordAuthState: 'unknown', lastVerifiedAt: null, lastCheckAt: null,
      lastCheckStatus: 'unknown', lastCheckMessage: '', hostKeyFingerprint: '', note: '尚未开通',
      createdAt: now, updatedAt: now, keys: [], primaryKeyId: '', primaryFingerprint: '' },
  ];
  const logs = [
    { id: 1, time: now, taskId: '', serverId: 's1', server: 'web-prod-01', level: 'step', message: '[6/9] 纯密钥登录验证' },
    { id: 2, time: now, taskId: '', serverId: 's1', server: 'web-prod-01', level: 'success', message: '纯密钥登录验证通过' },
    { id: 3, time: now, taskId: '', serverId: 's1', server: 'web-prod-01', level: 'step', message: '[7/9] 关闭密码登录' },
    { id: 4, time: now, taskId: '', serverId: 's1', server: 'web-prod-01', level: 'success', message: '关闭密码登录后密钥登录正常' },
    { id: 5, time: now, taskId: '', serverId: 's3', server: 'db-master-01', level: 'error', message: '⚠ 密码登录已被重新开启（此前已关闭），请确认是否为预期变更。' },
    { id: 6, time: now, taskId: '', serverId: 's2', server: 'web-prod-02', level: 'warn', message: '密码认证仍开启: passwordauthentication=yes' },
  ];
  const audit = [
    { id: 1, time: now, serverId: 's1', serverName: 'web-prod-01', action: 'provision', result: 'success', message: '密钥登录已开通，密码登录已关闭', detail: 'SHA256:8kZ2mNpQ' },
    { id: 2, time: now, serverId: 's2', serverName: 'web-prod-02', action: 'health_check', result: 'failure', message: '告警: 密码登录被重新打开', detail: '' },
    { id: 3, time: now, serverId: '', serverName: '', action: 'create_key', result: 'success', message: '创建密钥 ops-2026', detail: 'SHA256:8kZ2mNpQ' },
  ];
  const tasks = [{ id: 't1', kind: 'provision', state: 'running', total: 12, completed: 7, failed: 1, startedAt: now, endedAt: null, summary: '' }];

  const groups = [];
  let mcpEnabled = false;
  const api = {
    GetMCPStatus: async () => ({enabled:mcpEnabled, sessions:[], workspaces:[], audit:[]}),
    SetMCPEnabled: async (enabled) => { mcpEnabled = enabled; },
    GetServerMonitors: async (ids) => ids.map(serverId => ({ serverId, error: '暂无指标' })),
    ProbeServerLatency: async (ids) => ids.map((serverId, index) => ({ serverId, millis: 29 + index * 10 })),
    SetWindowAppearance: async () => {},
    ListServerGroups: async () => groups,
    MoveServerToGroup: async (id, group) => {
      const server = servers.find((item) => item.id === id);
      if (!server) throw new Error('服务器不存在');
      if (server.group && !groups.includes(server.group)) groups.push(server.group);
      server.group = group;
    },
    CreateServerGroup: async (name) => {
      if (groups.includes(name) || servers.some((server) => server.group === name)) {
        throw new Error('分组已存在');
      }
      groups.push(name);
    },
    RenameServerGroup: async (oldName, newName) => {
      const index = groups.indexOf(oldName);
      const members = servers.filter((server) => server.group === oldName);
      if (!oldName || (index < 0 && !members.length)) throw new Error('分组不存在');
      if (oldName === newName) return;
      if (groups.includes(newName) || servers.some((server) => server.group === newName)) {
        throw new Error('分组已存在');
      }
      if (index < 0) groups.push(newName);
      else groups[index] = newName;
      for (const server of members) server.group = newName;
    },
    ListKeys: async () => keys,
    CreateKey: async () => keys[0],
    ImportKey: async () => keys[1],
    DeleteKey: async () => {},
    GetKeyUsage: async (id) => ({ key: keys.find(k => k.id === id) || keys[0], serverCount: 2, servers: servers.slice(0, 2) }),
    UpdateKeyNote: async () => {},
    ListServers: async () => servers,
    GetServer: async (id) => servers.find(s => s.id === id) || servers[0],
    AddServer: async () => servers[0],
    UpdateServer: async () => {},
    DeleteServer: async () => {},
    ImportServers: async () => ({ success: 3, failed: 0, errors: [] }),
    ListAuthorizedKeys: async () => ['SHA256:8kZ2mNpQ'],
    TestKeyLogin: async (inp) => ({
      success: true,
      message: '登录成功：deploy@web-prod-01',
      detail: '以 deploy 身份登录 203.0.113.21:22，命令退出码 0',
      authMethod: 'publickey',
      hostKeyFingerprint: 'SHA256:9pLm2nQwErTyU7iOpAsDfGhJ4kLzXcVbNmEjKu',
      elapsedMs: 812,
    }),
    Provision: async () => ({ success: true, message: '密钥登录已开通', steps: [], passwordAuthState: 'disabled', rolledBack: false }),
    EnablePasswordLogin: async () => ({ success: true, message: '密码登录已重新开启', steps: [], passwordAuthState: 'enabled', rolledBack: false }),
    Rotate: async () => ({ results: [], success: 1, failed: 0 }),
    CheckAll: async () => ({ results: [], success: 3, failed: 1, alerts: [] }),
    StartBatch: async () => tasks[0],
    CancelTask: async () => {},
    ListTasks: async () => tasks,
    GetTask: async () => tasks[0],
    ExportSSHCfg: async () => '# ssh config',
    GetSchedule: async () => ({ enabled: true, cron: '0 3 * * *' }),
    SetSchedule: async () => {},
    RecentLogs: async () => logs,
    RecentAudit: async () => audit,
    ClearHistory: async () => { audit.splice(0); logs.splice(0); },
    GetAIPolicy: async () => ({daily: '', perTask: '', rates: [], routes: []}),
    AIUsage: async () => [],
    LoadAIHistory: async () => '{}',
    SaveAIHistory: async () => {},
    ListAIModels: async () => [],
    RevealAIModelKey: async () => "",
    RevealProxyPassword: async () => "",
    SearchOpsMemories: async () => [],
    ProjectLocalOnly: async () => false,
    SetProjectLocalOnly: async () => { throw new Error('项目外发限制仅在桌面应用中可用'); },
    GetOpsReleaseBackupRule: async () => null,
    SaveOpsMemory: async () => { throw new Error('运维记忆仅在桌面应用中可用'); },
    PreviewOpsReleaseBackupRule: async () => { throw new Error('生产发布规则仅在桌面应用中可用'); },
    SaveAIModel: async () => { throw new Error('模型设置仅在桌面应用中可用'); },
    DiscoverGPTModels: async () => { throw new Error('模型设置仅在桌面应用中可用'); },
    ConversationModelCatalog: async () => [],
    VaultAvailable: async () => true,
    SavePassword: async () => {},
    ForgetPassword: async () => {},
    HasPassword: async () => true,
    GetPastePreferences: async () => pastePreferences,
    SetPastePreferences: async (value) => { pastePreferences = value; },
    GetAppInfo: async () => ({ version: '1.0.0', dataDir: '/Users/szys/Library/Application Support/ServerKeyManager', keyDir: '/Users/szys/Library/Application Support/ServerKeyManager/keys', vaultOk: true, platform: 'darwin/arm64', buildTime: '2026-12-07' }),
    OpenDataDir: async () => {},
    OpenKeyDir: async () => {},
  };
  // 与 Wails 真实结构保持一致：window.go[包名][结构体名][方法名]
  window.go = { main: { App: api } };
  window.runtime = { EventsOn: () => () => {}, EventsEmit: () => {} };
})();
`;
