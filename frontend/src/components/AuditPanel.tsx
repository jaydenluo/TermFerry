import { diagnostic, currentLanguage, t } from '../i18n';
import React from 'react';
import type { AuditLog } from '../types';

interface Props {
  logs: AuditLog[];
  onRefresh(): void;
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
};

const RESULT_LABEL: Record<string, string> = {
  success: '成功',
  failure: '失败',
  skipped: '跳过',
};

export default function AuditPanel(p: Props) {
  return (
    <section className="panel full-panel">
      <div className="audit-actions">
        <span>{p.logs.length}{' '}{t("条操作记录")}</span>
        <button className="btn btn-ghost btn-sm" onClick={p.onRefresh}>
          {t("刷新")}
        </button>
      </div>

      {p.logs.length === 0 ? (
        <div className="empty-state">
          <div className="empty-text">{t("暂无操作记录")}</div>
          <div className="empty-hint">{t("所有开通、换钥、体检操作都会在这里留痕")}</div>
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
              {p.logs.map((l) => (
                <tr key={l.id}>
                  <td className="mono small">
                    {new Date(l.time).toLocaleString(currentLanguage(), { hour12: false })}
                  </td>
                  <td>{l.serverName || '—'}</td>
                  <td>{t(ACTION_LABEL[l.action] ?? l.action)}</td>
                  <td>
                    <span className={`result-chip result-${l.result}`}>
                      {t(RESULT_LABEL[l.result] ?? l.result)}
                    </span>
                  </td>
                  <td>
                    {diagnostic(l.message)}
                    {l.detail && <div className="audit-detail mono">{diagnostic(l.detail)}</div>}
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
