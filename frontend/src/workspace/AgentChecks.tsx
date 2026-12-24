import type { service } from '../../wailsjs/go/models';
import type { WorkspaceAIUpdate } from '../api';
import { OpsIcon } from '../components/OpsIcon';
import { t } from '../i18n';
import type { AIReference } from './AIWorkspace';

export type Check = {
  kind: 'host' | 'disk' | 'container' | 'directory' | 'slow';
  title: string;
  targets: AIReference[];
};

export function quickChecks(selected: AIReference[], host?: AIReference) {
  const checks: Check[] = [];
  const hosts = selected.filter(item => item.kind === 'host' && item.grant?.kind === 'workspace');
  if (!selected.length && host) hosts.push(host);
  if (hosts.length) {
    checks.push({ kind: 'host', title: t(hosts.length > 1 ? '比较主机负载' : '主机概况'), targets: hosts },
      { kind: 'disk', title: t('磁盘与 inode'), targets: hosts });
  }
  const seen = new Set<string>();
  for (const item of selected) {
    const grant = item.grant;
    if (!grant) continue;
    const key = JSON.stringify([grant, item.containerId]);
    if (seen.has(key)) continue;
    seen.add(key);
    if (grant.kind === 'workspace' && item.containerId) {
      checks.push({ kind: 'container', title: t('容器状态与近 15 分钟日志'), targets: [item] });
    } else if (grant.kind === 'database') {
      checks.push({ kind: 'slow', title: t('当前账号慢查询'), targets: [item] });
    } else if (grant.kind === 'remote_directory') {
      checks.push({ kind: 'directory', title: t('目录空间扫描'), targets: [item] });
    }
  }
  return checks;
}

export function checkScope(check: Check) {
  return check.targets.map(item => [item.source, item.grant?.kind === 'database'
    ? [item.grant.database, item.grant.schema].filter(Boolean).join('/')
    : check.kind === 'directory' ? item.grant?.resourceId : item.name].filter(Boolean).join(' · ')).join('、');
}

export function CheckPanel({ checks, run }: { checks: Check[]; run(check: Check): void }) {
  return <section className="ai-checks" aria-label={t('快速检查')}>
    <small>{t('点击即运行只读检查。结果在本机汇总，不发送给模型。')}</small>
    {checks.map(check => <button type="button" key={check.kind + check.targets[0].id} onClick={() => run(check)}>
      <OpsIcon name={check.kind === 'container' ? 'container' : check.kind === 'host' ? 'pulse' : check.kind === 'slow' ? 'backup' : 'disk'} />
      <strong>{check.title}</strong><span>{checkScope(check)}</span><OpsIcon name="arrow" />
    </button>)}
  </section>;
}

const phases: Record<string,string> = {
  preparing: '等待执行', inspecting: '检查现状和版本', building: '准备构建', approval: '等待审批',
  rechecking: '重新核对授权和版本', backing_up: '创建并校验备份', applying: '正在执行变更', verifying: '正在复核结果',
  restoring: '正在恢复并复核', process: '正在处理远程进程', receiving: '正在接收回复…', connecting: '正在请求模型…',
  verified: '变更已验证', restored: '已恢复并验证', recovery_required: '需要人工恢复', applied: '已执行，待核对',
};

export function runProgress(stopping: boolean, update?: WorkspaceAIUpdate, quick = false) {
  if (stopping && update?.phase !== 'restoring') return t('正在停止…');
  if (update?.phase === 'reading') {
    if (update.total) return t('正在读取 {0} · {1}/{2}', update.resource, update.turn, update.total);
    return update.tool ? t('正在调用 {0}', update.tool) : t('正在读取引用资源…');
  }
  if (!update) return t(quick ? '正在读取引用资源…' : '正在请求模型…');
  return [t(phases[update.phase] ?? '正在处理…'), update.tool].filter(Boolean).join(' · ');
}

const advice: Record<string,string> = {
  access_denied: '请核对目标与权限。再次操作需要重新授权。',
  verification_required: '先只读核对目标状态，再决定是否继续。请勿重复执行。',
  repeated_tool: '已阻止重复调用。请检查上一步证据。',
  manual_recovery_required: '请暂停后续变更，按恢复记录检查备份和当前版本。',
  recovery_required: '先只读核对目标状态，再决定是否继续。请勿重复执行。',
  budget_exhausted: '请检查模型预算或选择可用的本机模型。',
  step_limit: '已达到本轮上限。请先检查已有结果，再缩小任务范围。',
};

export function RunOutcome({ result, quick }: {
  result: Partial<service.AgentRunResult>; quick?: boolean;
}) {
  const evidence = result.evidence ?? [];
  const success = evidence.filter(e => e.status === 'succeeded').length;
  const changes = evidence.filter(e => e.changeState);
  const uncertain = changes.some(e => ['applying','verifying','restoring','applied','recovery_required'].includes(e.changeState!));
  const hint = advice[result.status ?? ''] ?? (uncertain ? advice.verification_required : '');
  if (!changes.length && !hint && !quick && !evidence.length) return null;
  return <div className="ai-outcome">
    {!!evidence.length && <small>{t('工具成功 {0}/{1}', success, evidence.length)}{quick && ' · ' + t('本机汇总')}</small>}
    {changes.map(e => {
      const state = e.changeState!;
      const label = ['verified','restored','recovery_required','applied'].includes(state)
        ? t(phases[state]) : t('停在「{0}」', t(phases[state] ?? '正在处理…'));
      return <div key={e.id} data-state={state}>{e.id} · {e.tool} · <strong>{label}</strong></div>;
    })}
    {hint && <small>{t(hint)}</small>}
  </div>;
}
