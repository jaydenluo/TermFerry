import { createContext, useCallback, useContext, useEffect, useId, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { t } from '../i18n';

interface DialogOptions {
  title: string;
  message: string;
  actionLabel?: string;
  cancelLabel?: string;
  waitForTurn?: boolean;
  danger?: boolean;
}

type PendingDialog = { options: DialogOptions; resolve: (accepted: boolean) => void };
type RequestDialog = (options: DialogOptions) => Promise<boolean>;
const ConfirmationContext = createContext<RequestDialog | null>(null);

export function ConfirmationProvider({ children }: { children: ReactNode }) {
  const [options, setOptions] = useState<DialogOptions>();
  const pending = useRef<(accepted: boolean) => void>();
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
      setOptions(next);
    });
  }, []);

  function finish(accepted: boolean) {
    const resolve = pending.current;
    const next = queued.current;
    queued.current = undefined;
    pending.current = next?.resolve;
    dialog.current?.close();
    setOptions(next?.options);
    resolve?.(accepted);
  }

  useEffect(() => {
    const element = dialog.current;
    if (element && !element.open) element.showModal();
  }, [options]);

  useEffect(() => () => {
    pending.current?.(false);
    pending.current = undefined;
    queued.current?.resolve(false);
    queued.current = undefined;
  }, []);

  return (
    <ConfirmationContext.Provider value={request}>
      {children}
      {options && (
        <dialog ref={dialog} className="file-action-dialog app-confirmation"
          aria-labelledby={titleId} aria-describedby={messageId}
          onCancel={(event) => { event.preventDefault(); finish(false); }}>
          <header className="modal-head">
            <h2 className="modal-title" id={titleId}>{options.title}</h2>
          </header>
          <div className="modal-body">
            <p id={messageId}>{options.message}</p>
            <footer className="modal-footer">
              {options.actionLabel && <button type="button" autoFocus className="btn btn-ghost"
                onClick={() => finish(false)}>{options.cancelLabel ?? t("取消")}</button>}
              <button type="button" autoFocus={!options.actionLabel}
                className={options.danger ? 'btn btn-danger-ghost' : 'btn btn-primary'}
                onClick={() => finish(true)}>{options.actionLabel ?? t("确定")}</button>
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
