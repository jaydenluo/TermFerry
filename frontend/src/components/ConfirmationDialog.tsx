import { createContext, useCallback, useContext, useEffect, useId, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { t } from '../i18n';

interface DialogOptions {
  title: string;
  message: string;
  actionLabel?: string;
  danger?: boolean;
}

type RequestDialog = (options: DialogOptions) => Promise<boolean>;
const ConfirmationContext = createContext<RequestDialog | null>(null);

export function ConfirmationProvider({ children }: { children: ReactNode }) {
  const [options, setOptions] = useState<DialogOptions>();
  const pending = useRef<(accepted: boolean) => void>();
  const dialog = useRef<HTMLDialogElement>(null);
  const titleId = useId();
  const messageId = useId();

  const request = useCallback<RequestDialog>((next) => {
    if (pending.current) return Promise.resolve(false);
    return new Promise((resolve) => {
      pending.current = resolve;
      setOptions(next);
    });
  }, []);

  function finish(accepted: boolean) {
    const resolve = pending.current;
    pending.current = undefined;
    dialog.current?.close();
    setOptions(undefined);
    resolve?.(accepted);
  }

  const visible = !!options;
  useEffect(() => {
    const element = dialog.current;
    if (element && !element.open) element.showModal();
  }, [visible]);

  useEffect(() => () => {
    pending.current?.(false);
    pending.current = undefined;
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
                onClick={() => finish(false)}>{t("取消")}</button>}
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
