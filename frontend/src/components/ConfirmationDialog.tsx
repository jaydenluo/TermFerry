import { createContext, useCallback, useContext, useEffect, useId, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { EventsOn, EventsEmit } from "../../wailsjs/runtime/runtime";
import { t } from '../i18n';
import { WorkspaceAI } from '../api';

interface DialogOptions {
  title: string;
  message: string;
  actionLabel?: string;
  cancelLabel?: string;
  waitForTurn?: boolean;
  danger?: boolean;
  approvalId?: string;
  expiresAt?: string;
  agentTaskId?: string;
}

interface ToolApproval {
  taskId?: string;
  caller: string;
  destination: string;
  tool: string;
  host: string;
  target: { serverId: string; account: string; kind: string; resourceId: string };
  peerHost?: string;
  peer?: ToolApproval['target'];
  version: string;
  command: string;
  difference: string;
  impact: string;
  verification: string;
  recovery: string;
  risk: string;
  protected: boolean;
  expiresAt: string;
}

const approvalReplyTopic = /^tool:approval:reply:[\da-f]{8}(?:-[\da-f]{4}){3}-[\da-f]{12}$/;

function approvalMessage(a: ToolApproval) {
  const databaseSourceIsPeer = a.tool === 'database.sync_rows' || a.tool === 'database.trial_restore';
  return [
    `${t('调用方')} · ${a.destination} / ${a.caller}`,
    `${t(databaseSourceIsPeer ? '目标端' : '主机')} · ${a.host || a.target.serverId} (${a.target.serverId})`,
    `${t('账号')} · ${a.target.account}`,
    `${t('资源')} · ${a.target.kind} / ${a.target.resourceId}`,
    a.peer && `${t(databaseSourceIsPeer ? '源端' : '目标')} · ${a.peerHost || a.peer.serverId} / ${a.peer.account} / ${a.peer.resourceId}`,
    `${t('工具')} · ${a.tool}`,
    `${t('风险')} · ${a.risk}${a.protected ? ' · ' + t('生产环境保护') : ''}`,
    `${t('版本')} · ${a.version}`,
    a.command && `${t('命令')}\n${a.command}`,
    a.difference && `${t('变更差异')}\n${a.difference}`,
    `${t('影响')}\n${a.impact}`,
    `${t('验证方案')}\n${a.verification}`,
    `${t('备份与恢复方案')}\n${a.recovery}`,
    `${t('有效期')} · ${new Date(a.expiresAt).toLocaleString()}`,
  ].filter(Boolean).join('\n\n');
}

type PendingDialog = { options: DialogOptions; resolve: (accepted: boolean) => void };
type RequestDialog = (options: DialogOptions) => Promise<boolean>;
const ConfirmationContext = createContext<RequestDialog | null>(null);

export function ConfirmationProvider({ children }: { children: ReactNode }) {
  const [options, setOptions] = useState<DialogOptions>();
  const pending = useRef<(accepted: boolean) => void>();
  const currentOptions = useRef<DialogOptions>();
  const queued = useRef<PendingDialog>();
  const dialog = useRef<HTMLDialogElement>(null);
  const titleId = useId();
  const messageId = useId();

  const request = useCallback<RequestDialog>((next) => {
    if (pending.current) {
      if (!next.waitForTurn || queued.current) return Promise.resolve(false);
      return new Promise((resolve) => {
        queued.current = { options: next, resolve };
      });
    }
    return new Promise((resolve) => {
      pending.current = resolve;
      currentOptions.current = next;
      setOptions(next);
    });
  }, []);

  const [controlError, setControlError] = useState('');
  const finish = useCallback((accepted: boolean, expected: DialogOptions | undefined) => {
    if (!expected || currentOptions.current !== expected) return;
    setControlError('');
    const resolve = pending.current;
    const next = queued.current;
    queued.current = undefined;
    const current = currentOptions.current;
    pending.current = next?.resolve;
    currentOptions.current = next?.options;
    dialog.current?.close();
    setOptions(next?.options);
    resolve?.(accepted && (!current?.expiresAt || Date.parse(current.expiresAt) > Date.now()));
  }, []);

  useEffect(() => {
    if (!(window as unknown as { runtime?: { EventsOnMultiple?: unknown } }).runtime?.EventsOnMultiple) return;
    const off = EventsOn('tool:approval', (replyEvent: string, approval: ToolApproval) => {
      if (!approvalReplyTopic.test(replyEvent) || currentOptions.current?.approvalId === replyEvent) return;
      if (!(Date.parse(approval.expiresAt) > Date.now())) {
        EventsEmit(replyEvent, false);
        return;
      }
      const elevation = approval.destination === 'mcp' && approval.tool === 'shell.process.elevate';
      void request({
        title: elevation ? t('单独审批提权风险') : t('变更审批'), message: approvalMessage(approval), actionLabel: elevation ? t('批准本次提权风险') : t('批准'),
        cancelLabel: t('拒绝'), danger: true, approvalId: replyEvent, expiresAt: approval.expiresAt, agentTaskId: approval.taskId,
      }).then(accepted => EventsEmit(replyEvent, accepted));
    });
    const offClosed = EventsOn('tool:approval:closed', (replyEvent: string) => {
      if (currentOptions.current?.approvalId === replyEvent) finish(false, currentOptions.current);
    });
    return () => { off(); offClosed(); };
  }, [request, finish]);

  useEffect(() => {
    if (!options?.expiresAt) return;
    const timeout = window.setTimeout(() => {
      finish(false, options);
    }, Math.max(0, Date.parse(options.expiresAt) - Date.now()));
    return () => window.clearTimeout(timeout);
  }, [options, finish]);

  useEffect(() => {
    const element = dialog.current;
    if (element && !element.open) element.showModal();
  }, [options]);

  useEffect(() => () => {
    pending.current?.(false);
    pending.current = undefined;
    currentOptions.current = undefined;
    queued.current?.resolve(false);
    queued.current = undefined;
  }, []);

  return (
    <ConfirmationContext.Provider value={request}>
      {children}
      {options && (
        <dialog ref={dialog} className={`file-action-dialog app-confirmation${options.approvalId ? " tool-approval-dialog" : ""}`}
          aria-labelledby={titleId} aria-describedby={messageId}
          onCancel={(event) => { event.preventDefault(); finish(false, options); }}>
          <header className="modal-head">
            <h2 className="modal-title" id={titleId}>{options.title}</h2>
          </header>
          <div className="modal-body">
            <p id={messageId}>{options.message}</p>
            {controlError && <p role="alert">{controlError}</p>}
            <footer className="modal-footer">
              {options.agentTaskId && ['pause', 'cancel'].map(command => <button key={command} type="button" className="btn btn-ghost"
                onClick={event => {
                  if (!event.nativeEvent.isTrusted) return;
                  void WorkspaceAI.controlTask(options.agentTaskId!, command, '').catch(error => {
                    if (currentOptions.current === options) setControlError(String(error));
                  });
                }}>{t(command === 'pause' ? '暂停' : '取消任务')}</button>)}
              {options.actionLabel && <button type="button" autoFocus className="btn btn-ghost"
                onClick={() => finish(false, options)}>{options.cancelLabel ?? t("取消")}</button>}
              <button type="button" autoFocus={!options.actionLabel}
                className={options.danger ? 'btn btn-danger-ghost' : 'btn btn-primary'}
                onClick={(event) => {
                  if (!options.approvalId || event.nativeEvent.isTrusted) finish(true, options);
                }}>{options.actionLabel ?? t("确定")}</button>
            </footer>
          </div>
        </dialog>
      )}
    </ConfirmationContext.Provider>
  );
}

export function useConfirmation() {
  const request = useContext(ConfirmationContext);
  if (!request) throw new Error('ConfirmationProvider is missing');
  return request;
}
