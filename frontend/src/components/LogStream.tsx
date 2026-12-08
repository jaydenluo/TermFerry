import { diagnostic, currentLanguage, t } from '../i18n';
import React, { useEffect, useRef } from 'react';
import type { LogEntry, Task } from '../types';

interface Props {
  logs: LogEntry[];
  tasks: Task[];
  onClear(): void;
  onCancelTask(taskId: string): void;
}

const LEVEL_CLASS: Record<string, string> = {
  info: 'log-info',
  success: 'log-success',
  warn: 'log-warn',
  error: 'log-error',
  step: 'log-step',
};

function fmtTime(v: string): string {
  const d = new Date(v);
  if (Number.isNaN(d.getTime())) return '';
  return d.toLocaleTimeString(currentLanguage(), { hour12: false });
}

export default function LogStream(p: Props) {
  const scrollRef = useRef<HTMLDivElement>(null);
  const stickRef = useRef(true);

  useEffect(() => {
    const el = scrollRef.current;
    if (el && stickRef.current) {
      el.scrollTop = el.scrollHeight;
    }
  }, [p.logs]);

  const onScroll = () => {
    const el = scrollRef.current;
    if (!el) return;
    // 用户上滑时暂停自动滚动，回到底部恢复
    stickRef.current = el.scrollHeight - el.scrollTop - el.clientHeight < 40;
  };

  const running = p.tasks.filter((t) => t.state === 'running');

  return (
    <section className="panel full-panel log-panel">
      <div className="log-actions">
        <span>{p.logs.length}{' '}{t("条日志")}{running.length > 0 && t(" · {0} 个任务进行中", running.length)}</span>
        <button className="btn btn-ghost btn-sm" disabled={!p.logs.length} onClick={p.onClear}>
          {t("清空显示")}
        </button>
      </div>

      {running.length > 0 && (
        <div className="task-bar">
          {running.map((task) => (
            <div key={task.id} className="task-chip">
              <span className={`spinner ${task.state === 'running' ? '' : 'paused'}`} aria-hidden="true" />
              <span className="task-kind">{taskKindLabel(task.kind)}</span>
              <div className="task-progress">
                <div
                  className="task-progress-fill"
                  style={{ width: `${task.total ? (task.completed / task.total) * 100 : 0}%` }}
                />
              </div>
              <span className="task-count">
                {task.completed}/{task.total}
                {task.failed > 0 && <span className="task-failed">{' '}{t("失败")}{' '}{task.failed}</span>}
              </span>
              <button className="link-btn" onClick={() => p.onCancelTask(task.id)}>
                {t("取消")}
              </button>
            </div>
          ))}
        </div>
      )}

      <div className="log-scroll" ref={scrollRef} onScroll={onScroll}>
        {p.logs.length === 0 && <div className="log-empty">{t("暂无日志。执行开通、换钥或体检后，过程会实时显示在这里。")}</div>}
        {p.logs.map((l) => (
          <div key={`${l.id}-${l.time}`} className={`log-line ${LEVEL_CLASS[l.level] ?? 'log-info'}`}>
            <span className="log-time">{fmtTime(l.time)}</span>
            {l.server && <span className="log-server">[{l.server}]</span>}
            <span className="log-msg">{diagnostic(l.message)}</span>
          </div>
        ))}
      </div>
    </section>
  );
}

function taskKindLabel(kind: string): string {
  switch (kind) {
    case 'provision':
      return t("批量开通");
    case 'rotate':
      return t("批量换钥");
    case 'check':
      return t("批量体检");
    default:
      return kind;
  }
}
