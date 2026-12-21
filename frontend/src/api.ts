// 前端调用后端的统一入口。
//
// 直接复用 Wails 官方生成的绑定（frontend/wailsjs/go/main/App），
// 而不是手写 window.go 的访问路径 —— 手写极易漏掉
// "包名 → 结构体名 → 方法名" 这三层，写错就是
// "TypeError: O().AddServer is not a function"。

import { t } from './i18n';
import * as WailsApp from '../wailsjs/go/main/App';
import { automation, service } from '../wailsjs/go/models';
import type {
  AppInfo,
  RemoteEntry,
  WorkspaceInfo,
  AuditLog,
  BatchInput,
  CheckResult,
  CreateKeyInput,
  EnablePasswordLoginInput,
  ExportSSHCfgInput,
  ImportKeyInput,
  ImportResult,
  ImportServersInput,
  Key,
  KeyTestResult,
  KeyUsage,
  LogEntry,
  ProvisionInput,
  ProvisionResult,
  RotateInput,
  RotateResult,
  ScheduleConfig,
  Server,
  AddServerInput,
  ServerInput,
  ServerWithKeys,
  Task,
  TestKeyLoginInput,
} from './types';

export const App = {
  RevealAIModelKey: WailsApp.RevealAIModelKey,
  RevealProxyPassword: WailsApp.RevealProxyPassword,
  ListAIModels: WailsApp.ListAIModels,
  DiscoverGPTModels: WailsApp.DiscoverGPTModels,
  SaveAIModel: WailsApp.SaveAIModel,
  DeleteAIModel: WailsApp.DeleteAIModel,
  TestAIModel: WailsApp.TestAIModel,
  CancelAIModelTest: WailsApp.CancelAIModelTest,
  GetServerMonitors: WailsApp.GetServerMonitors,
  ProbeServerLatency: WailsApp.ProbeServerLatency,
  SetWindowAppearance: (theme: 'light' | 'dark'): Promise<void> => WailsApp.SetWindowAppearance(theme),
  // --- 密钥 ---
  ListKeys: (): Promise<Key[]> => WailsApp.ListKeys(),
  CreateKey: (inp: CreateKeyInput): Promise<Key> => WailsApp.CreateKey(inp),
  ImportKey: (inp: ImportKeyInput): Promise<Key> => WailsApp.ImportKey(inp),
  DeleteKey: (keyID: string): Promise<void> => WailsApp.DeleteKey(keyID),
  CopyPrivateKey: (keyID: string): Promise<void> => WailsApp.CopyPrivateKey(keyID),
  GetKeyUsage: (keyID: string): Promise<KeyUsage> => WailsApp.GetKeyUsage(keyID),
  UpdateKeyNote: (keyID: string, note: string): Promise<void> => WailsApp.UpdateKeyNote(keyID, note),
  UpdateKeyOptions: (keyID: string, options: string): Promise<void> =>
    WailsApp.UpdateKeyOptions(keyID, options),

  // --- 服务器 ---
  ListServerGroups: WailsApp.ListServerGroups,
  ListServerUsers: WailsApp.ListServerUsers,
  ApplyServerUser: WailsApp.ApplyServerUser,
  ClearDefaultServerUser: WailsApp.ClearDefaultServerUser,
  PickLocalPrivateKey: () => WailsApp.PickLocalPrivateKey(t("选择 SSH 私钥文件")),
  MoveServerToGroup: WailsApp.MoveServerToGroup,
  CreateServerGroup: WailsApp.CreateServerGroup,
  RenameServerGroup: WailsApp.RenameServerGroup,
  RenameServer: WailsApp.RenameServer,
  ListServers: (): Promise<ServerWithKeys[]> => WailsApp.ListServers(),
  GetServer: (id: string): Promise<ServerWithKeys> => WailsApp.GetServer(id),
  // 服务端 ServerInput.id 是必填字段（新增时留空串即可），
  // 前端层允许省略，由这里补齐，避免调用方为了类型而伪造 id。
  AddServer: (inp: AddServerInput): Promise<Server> =>
    WailsApp.AddServer(new service.ServerInput({ ...inp, id: '' })),
  UpdateServer: (inp: ServerInput): Promise<void> =>
    WailsApp.UpdateServer(new service.ServerInput({ ...inp, id: inp.id ?? '' })),
  TestServerConnection: (inp: ServerInput, flow: string) => WailsApp.TestServerConnection(new service.ServerInput(inp), flow),
  CancelServerConnectionTest: WailsApp.CancelServerConnectionTest,
  DeleteServer: (id: string): Promise<void> => WailsApp.DeleteServer(id),
  ImportServers: (inp: ImportServersInput): Promise<ImportResult> => WailsApp.ImportServers(inp),
  PreviewServerImport: WailsApp.PreviewServerImport,
  ImportServerText: (inp: Omit<service.ServerTextImportInput, "convertValues">) => WailsApp.ImportServerText(new service.ServerTextImportInput(inp)),
  ListAuthorizedKeys: (serverID: string): Promise<string[]> => WailsApp.ListAuthorizedKeys(serverID),

  // --- 密钥连通性测试 ---
  // 用指定密钥实际登录一次服务器，验证这把钥匙现在能不能用。
  TestKeyLogin: (inp: TestKeyLoginInput): Promise<KeyTestResult> => WailsApp.TestKeyLogin(inp),

  // --- 操作 ---
  Provision: (inp: ProvisionInput): Promise<ProvisionResult> => WailsApp.Provision(inp),
  SetServerPasswordLogin: WailsApp.SetServerPasswordLogin,
  EnablePasswordLogin: (inp: EnablePasswordLoginInput): Promise<ProvisionResult> =>
    WailsApp.EnablePasswordLogin(inp),
  Rotate: (inp: RotateInput): Promise<RotateResult> => WailsApp.Rotate(inp),
  CheckAll: (serverIDs: string[]): Promise<CheckResult> => WailsApp.CheckAll(serverIDs),
  StartBatch: (inp: BatchInput): Promise<Task> => WailsApp.StartBatch(inp),
  CancelTask: (taskID: string): Promise<void> => WailsApp.CancelTask(taskID),
  ListTasks: (): Promise<Task[]> => WailsApp.ListTasks(),
  GetTask: (taskID: string): Promise<Task> => WailsApp.GetTask(taskID),

  // --- 导出与设置 ---
  ExportSSHCfg: (inp: ExportSSHCfgInput): Promise<string> => WailsApp.ExportSSHCfg(inp),
  GetSchedule: (): Promise<ScheduleConfig> => WailsApp.GetSchedule(),
  SetSchedule: (cfg: ScheduleConfig): Promise<void> => WailsApp.SetSchedule(cfg),
  RecentLogs: (limit: number): Promise<LogEntry[]> => WailsApp.RecentLogs(limit),
  RecentAudit: (limit: number): Promise<AuditLog[]> => WailsApp.RecentAudit(limit),
  ClearHistory: (): Promise<void> => WailsApp.ClearHistory(),
  VaultAvailable: (): Promise<boolean> => WailsApp.VaultAvailable(),
  SavePassword: (serverID: string, password: string): Promise<void> =>
    WailsApp.SavePassword(serverID, password),
  ForgetPassword: (serverID: string): Promise<void> => WailsApp.ForgetPassword(serverID),
  HasPassword: (serverID: string): Promise<boolean> => WailsApp.HasPassword(serverID),
  RevealPassword: (serverID: string): Promise<string> => WailsApp.RevealPassword(serverID),
  GetAppInfo: (): Promise<AppInfo> => WailsApp.GetAppInfo(),
  OpenDataDir: (): Promise<void> => WailsApp.OpenDataDir(),
  OpenKeyDir: (): Promise<void> => WailsApp.OpenKeyDir(),
  RevealInFolder: (path: string): Promise<void> => WailsApp.RevealInFolder(path),
};

/**
 * 订阅后端日志流，返回取消订阅函数。
 *
 * 用法与 Wails runtime 的 EventsOn 一致：
 * window.runtime.EventsOn('log:entry', cb) → 返回取消订阅函数
 */
export function onLog(handler: (entry: LogEntry) => void): () => void {
  const w = window as unknown as {
    runtime?: {
      EventsOn(name: string, cb: (...data: unknown[]) => void): () => void;
    };
  };
  if (!w.runtime?.EventsOn) {
    return () => undefined;
  }
  return w.runtime.EventsOn('log:entry', (...data: unknown[]) => {
    handler(data[0] as LogEntry);
  });
}

/** 弹出系统对话框选择本机文件（上传用）。 */
export function pickLocalFile(): Promise<string> {
  return WailsApp.PickLocalFile(t("选择要上传的文件"));
}

export function pickLocalFolder(): Promise<string> {
  return WailsApp.PickLocalFolder(t("选择要上传的文件夹"));
}

/** 弹出系统对话框选择本机保存位置（下载用）。 */
export function pickSavePath(defaultName: string): Promise<string> {
  return WailsApp.PickSavePath(defaultName, t("保存到本机"));
}

export default App;

// --- 远程工作台 ---

/** 建立与服务器的连接，返回工作台信息。 */
export const Workspace = {
  Monitor: WailsApp.GetWorkspaceMonitor,
  SetDefaultPath: WailsApp.SetServerDefaultPath,
  Open: (serverID: string, password = ''): Promise<WorkspaceInfo> =>
    WailsApp.OpenWorkspaceSession(serverID, password),
  OpenAuthenticated: WailsApp.OpenWorkspaceAuthenticated,
  OpenForUser: WailsApp.OpenWorkspaceForUser,
  Close: (workspaceID: string): Promise<void> => WailsApp.CloseWorkspace(workspaceID),
  ListDir: (workspaceID: string, path: string): Promise<RemoteEntry[]> =>
    WailsApp.ListRemoteDir(workspaceID, path),
  FileAction: (
    workspaceID: string,
    action: 'createFile' | 'createFolder' | 'rename' | 'chmod' | 'delete' | 'forceDelete' | 'copy' | 'uploadFolder' | 'downloadFolder',
    path: string,
    value = '',
  ): Promise<void> => WailsApp.RemoteFileAction(workspaceID, action, path, value),
  ReadFile: (workspaceID: string, path: string): Promise<string> =>
    WailsApp.ReadRemoteFile(workspaceID, path),
  ReadImage: WailsApp.ReadRemoteImage,
  WriteFile: (workspaceID: string, path: string, content: string): Promise<void> =>
    WailsApp.WriteRemoteFile(workspaceID, path, content),
  WriteFileIfUnchanged: WailsApp.WriteRemoteFileIfUnchanged,
  RunCommand: (workspaceID: string, cmd: string): Promise<string> =>
    WailsApp.RunRemoteCommand(workspaceID, cmd),
  Upload: (workspaceID: string, localPath: string, remoteDir: string): Promise<string> =>
    WailsApp.UploadFile(workspaceID, localPath, remoteDir),
  Download: (workspaceID: string, remotePath: string, localPath: string): Promise<void> =>
    WailsApp.DownloadFile(workspaceID, remotePath, localPath),
  StartTerminal: (workspaceID: string, cols: number, rows: number): Promise<string> =>
    WailsApp.StartTerminal(workspaceID, cols, rows),
  StopTerminal: (terminalID: string): Promise<void> => WailsApp.StopTerminal(terminalID),
  ResizeTerminal: (terminalID: string, cols: number, rows: number): Promise<void> =>
    WailsApp.TerminalResize(terminalID, cols, rows),
  WSURL: (): Promise<string> => WailsApp.TerminalWSURL(),
};

export type WorkspaceAIMode = 'ask' | 'diagnose' | 'plan' | 'agent';
export type WorkspaceAIGrant = Pick<automation.AgentResourceSelection,
  'kind' | 'workspaceId' | 'serverId' | 'account' | 'resourceId' | 'connectionId' | 'database' | 'schema'>;
export type WorkspaceAIInput = Pick<service.AgentInput, 'images' | 'mode' | 'goal' | 'selected' | 'sensitive' | 'maxTurns'> & {
  modelId?: string;
  modelName?: string;
  reasoningEffort?: string;
  sourceServers: string[];
  sourceWorkspaces: string[];
  opsMemory?: Pick<service.OpsMemoryReference, 'scope' | 'ids'>;
};
export type WorkspaceAIUpdate = { phase: 'connecting' | 'receiving' | 'reading'; preview?: string; turn: number };

export type WorkspaceAITask = {
  id: string;
  goal: string;
  status: string;
  active: boolean;
  cancelRequested: boolean;
  plan: string[];
  selections: WorkspaceAIGrant[];
  steps: {
    name: string; arguments: string; resource: number; peer: number; status: string;
    remote: boolean; evidence?: import("./workspace/diagnosticEvidence").DiagnosticEvidence;
  }[];
  log: { at: string; status: string; message?: string }[];
  result: service.AgentRunResult;
};

// Preserve optional one-run authorization with both existing and regenerated
// desktop bindings. Task selections contain identity only.
function agentSelections(grants: WorkspaceAIGrant[]) {
  return grants.map(grant => Object.assign(new automation.AgentResourceSelection(), grant));
}

export const WorkspaceAI = {
  models: WailsApp.ListAIModels,
  catalog: WailsApp.ConversationModelCatalog,
  policy: WailsApp.GetAIPolicy,
  run: (id: string, { opsMemory, ...input }: WorkspaceAIInput, grants: WorkspaceAIGrant[]) =>
    WailsApp.RunAgent(id, new service.AgentInput({ ...input, opsMemory }), agentSelections(grants)),
  stop: WailsApp.CancelAgentRun,
  tasks: () => WailsApp.ListAgentTasks() as Promise<WorkspaceAITask[]>,
  controlTask: WailsApp.ControlAgentTask,
  resumeTask: (id: string, grants: WorkspaceAIGrant[]) => WailsApp.ResumeAgentTask(id, agentSelections(grants)),
  subscribe(handler: (id: string, update: WorkspaceAIUpdate) => void): () => void {
    const runtime = (window as unknown as { runtime?: {
      EventsOn?(name: string, cb: (id: string, update: WorkspaceAIUpdate) => void): () => void;
    } }).runtime;
    return runtime?.EventsOn?.('agent:update', handler) ?? (() => {});
  },
};

export const OpsMemory = {
  localOnly: WailsApp.ProjectLocalOnly,
  setLocalOnly: WailsApp.SetProjectLocalOnly,
  search: WailsApp.SearchOpsMemories,
  save: WailsApp.SaveOpsMemory,
  forget: WailsApp.DeleteOpsMemory,
  rule: WailsApp.GetOpsReleaseBackupRule,
  preview: WailsApp.PreviewOpsReleaseBackupRule,
  confirm: WailsApp.ConfirmOpsReleaseBackupRule,
};
