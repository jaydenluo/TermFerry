import { diagnostic, currentLanguage, t } from '../i18n';
import React from 'react';
import type { AuditLog } from '../types';
import { useConfirmation } from './ConfirmationDialog';

interface Props {
  logs: AuditLog[];
  onRefresh(): void;
  onClear?(): Promise<void>;
}

const ACTION_LABEL: Record<string, string> = {
  add_server: '添加服务器',
  delete_server: '删除服务器',
  update_server: '修改服务器',
  provision: '开通密钥登录',
  rotate: '换钥',
  health_check: '健康检查',
  disable_password: '关闭密码登录',
  enable_password: '开启密码登录',
  create_key: '创建密钥',
  delete_key: '删除密钥',
  import_servers: '批量导入',
  export_config: '导出配置',
  batch: '批量任务',
  tool_call: '工具调用',
  tool_result: '工具结果',
  tool_grant: '资源授权',
  tool_approval: '变更审批',
  model_request: '模型请求',
};

const RESULT_LABEL: Record<string, string> = {
  success: '成功',
  failure: '失败',
  skipped: '跳过',
  allowed: '放行',
  denied: '拒绝',
  canceled: '取消',
};

interface ToolAuditDetail {
  taskId?: string;
  caller?: string;
  target?: string;
  destination?: string;
  tool?: string;
  callId?: string;
  grantId?: string;
  actionDigest?: string;
  decision?: string;
  error?: string;
}

const DESTINATION_LABEL: Record<string, string> = {
  agent: '本地 Agent',
  mcp: '外部客户端',
  remote_model: '远程模型',
  local_model: '本机模型',
};

function toolDetail(log: AuditLog): ToolAuditDetail | undefined {
  if (!log.action.startsWith('tool_') && log.action !== 'model_request') return;
  try {
    return JSON.parse(log.detail);
  } catch {
    return undefined;
  }
}

export default function AuditPanel(p: Props) {
  const confirm = useConfirmation();
  const [task, setTask] = React.useState('');
  const [caller, setCaller] = React.useState('');
  const [target, setTarget] = React.useState('');
  const [day, setDay] = React.useState('');
  const [clearing, setClearing] = React.useState(false);
  const matches = (value: string, filter: string) => value.toLowerCase().includes(filter.trim().toLowerCase());
  const rows = p.logs.map(log => ({ log, detail: toolDetail(log) })).filter(({ log, detail }) =>
    matches(detail?.taskId ?? '', task) &&
    matches(`${detail?.caller ?? ''} ${t(DESTINATION_LABEL[detail?.destination ?? ''] ?? '')}`, caller) &&
    matches(`${detail?.target ?? ''} ${log.serverName ?? ''} ${log.serverId ?? ''}`, target) &&
    (!day || new Date(log.time).toLocaleDateString('sv-SE') === day));

  return (
    <section className="panel full-panel">
      <div className="audit-actions">
        <span>{rows.length}{' '}{t("条操作记录")}</span>
        <button className="btn btn-ghost btn-sm" onClick={p.onRefresh}>
          {t("刷新")}
        </button>
        {p.onClear && <button className="btn btn-ghost btn-sm" disabled={clearing} onClick={async () => {
          setClearing(true);
          try {
            if (await confirm({
              title: t("清空历史"),
              message: t("将删除全部操作审计和执行日志。"),
              actionLabel: t("清空"),
              danger: true,
            })) {
              await p.onClear?.();
            }
          } finally {
            setClearing(false);
          }
        }}>{t("清空历史")}</button>}
      </div>
      <div className="audit-filters">
        <label>{t("任务")}<input value={task} onChange={e => setTask(e.target.value)} /></label>
        <label>{t("调用方")}<input value={caller} onChange={e => setCaller(e.target.value)} /></label>
        <label>{t("目标")}<input value={target} onChange={e => setTarget(e.target.value)} /></label>
        <label>{t("日期")}<input type="date" value={day} onChange={e => setDay(e.target.value)} /></label>
      </div>

      {rows.length === 0 ? (
        <div className="empty-state">
          <div className="empty-text">{t("暂无操作记录")}</div>
        </div>
      ) : (
        <div className="table-scroll">
          <table className="data-table">
            <thead>
              <tr>
                <th style={{ width: 150 }}>{t("时间")}</th>
                <th style={{ width: 130 }}>{t("服务器")}</th>
                <th style={{ width: 120 }}>{t("动作")}</th>
                <th style={{ width: 70 }}>{t("结果")}</th>
                <th>{t("说明")}</th>
              </tr>
            </thead>
            <tbody>
              {rows.map(({ log: l, detail }) => (
                <tr key={l.id}>
                  <td className="mono small">
                    {new Date(l.time).toLocaleString(currentLanguage(), { hour12: false })}
                  </td>
                  <td>{l.serverName || '—'}{detail?.target && <div className="audit-detail mono">{detail.target}</div>}</td>
                  <td>{t(ACTION_LABEL[l.action] ?? l.action)}</td>
                  <td>
                    <span className={`result-chip result-${l.result}`}>
                      {t(RESULT_LABEL[l.result] ?? l.result)}
                    </span>
                  </td>
                  <td>
                    {diagnostic(l.message)}
                    {detail ? (
                      <div className="audit-detail mono">
                        {[t(DESTINATION_LABEL[detail.destination ?? ''] ?? detail.destination ?? ''), detail.caller, detail.taskId, detail.tool, detail.callId].filter(Boolean).join(' · ')}
                        {detail.grantId && <div>{detail.grantId}</div>}
                        {detail.actionDigest && <div>{t(detail.decision === 'automatic' ? '自主授权' : '逐次审批')} · SHA-256 {detail.actionDigest}</div>}
                        {detail.error && <div>{diagnostic(detail.error)}</div>}
                      </div>
                    ) : l.detail && <div className="audit-detail mono">{diagnostic(l.detail)}</div>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}
