// 与后端对应的类型定义。
//
// 基础类型直接从 Wails 官方生成的 models 派生（见 wailsjs/go/models.ts），
// 保证与后端结构始终一致 —— 手写一份必然随后端演进而失配。
//
// 需要"字面量联合"的地方（比如 status 收窄成 'ok' | 'error'），
// 用单独的辅助类型表达，不去修改官方返回类型的形状，
// 以免 api 层出现类型不兼容。

import { health, keytest, settings, model, service, sshx } from '../wailsjs/go/models';

/** 健康检查状态。 */
export type CheckStatus =
  | 'ok'
  | 'key_failed'
  | 'password_reopened'
  | 'no_binding'
  | 'error';

/** 日志级别。 */
export type LogLevel = 'info' | 'success' | 'warn' | 'error' | 'step';

/** 任务状态。 */
export type TaskState = 'pending' | 'running' | 'success' | 'failed' | 'cancelled';

// --- 密钥 ---

export type Key = model.Key;
export type Algorithm = 'ed25519' | 'rsa' | 'ecdsa';

// --- 服务器 ---

export type Server = model.Server;
export type ConnectionSettings = model.ConnectionSettings & { proxyAuth?: boolean };

/** 服务器列表项：附带绑定密钥与主密钥信息。 */
export type ServerWithKeys = model.ServerWithKeys;

/** 服务端原生的服务器入参（id 为必填字段，新增时传空串）。 */
export type ServerInput = Omit<service.ServerInput, 'convertValues'>;

/** 新增服务器时的入参（无需提供 id）。 */
export type AddServerInput = Omit<ServerInput, 'id'>;

// --- 审计 ---

export type AuditLog = model.AuditLog;

// --- 日志 ---

export type LogEntry = model.LogEntry;

// --- 任务 ---

export type Task = model.Task;

// --- 服务层入参与出参 ---

export type CreateKeyInput = service.CreateKeyInput;
export type ImportKeyInput = service.ImportKeyInput;
export type ImportServersInput = service.ImportServersInput;
export type ImportResult = service.ImportResult;
export type ProvisionInput = service.ProvisionInput;
export type ProvisionResult = service.ProvisionResult;
export type RotateInput = service.RotateInput;
export type RotateResult = service.RotateResult;
export type BatchInput = service.BatchInput;
export type ScheduleConfig = service.ScheduleConfig;
export type KeyUsage = service.KeyUsage;
export type EnablePasswordLoginInput = service.EnablePasswordLoginInput;
export type ExportSSHCfgInput = service.ExportSSHCfgInput;

// --- 体检结果 ---

export type CheckResult = service.CheckResult;

/** 单台机器的体检结果（后端原始类型）。 */
export type CheckResultItem = health.Result;

/** 密钥登录测试的结果。 */
export type KeyTestResult = keytest.Result;

/** 密钥登录测试的入参。 */
export type TestKeyLoginInput = service.TestKeyLoginInput;

/** 应用信息。 */
export type AppInfo = settings.AppInfo;

// --- 远程工作台 ---

/** 远程文件或目录条目。 */
export type RemoteEntry = sshx.FileEntry;

/** 工作台连接信息。 */
export type WorkspaceInfo = {
  workspaceId: string;
  serverId: string;
  alias: string;
  host: string;
  port: number;
  user: string;
  homeDir: string;
  authMethod: string;
  hostKey: string;
  connectedAt: string;
};
