import { diagnostic, t } from '../i18n';
import React, { useEffect, useRef, useState } from 'react';

export default function ServerGroupDialog({ initialName = '', onClose, onSave }: {
  initialName?: string;
  onClose(): void;
  onSave(name: string): Promise<void>;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [name, setName] = useState(initialName);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState('');

  useEffect(() => {
    const element = dialog.current;
    element?.showModal();
    return () => element?.close();
  }, []);

  async function submit(event: React.FormEvent) {
    event.preventDefault();
    const trimmed = name.trim();
    if (!trimmed || trimmed === initialName || pending) return;
    setPending(true);
    try {
      await onSave(trimmed);
      onClose();
    } catch (failure) {
      setError(diagnostic(failure));
      setPending(false);
    }
  }

  return (
    <dialog ref={dialog} className="modal server-group-dialog" aria-labelledby="server-group-title"
      onCancel={(event) => { event.preventDefault(); if (!pending) onClose(); }}>
      <form onSubmit={submit}>
        <header className="modal-head">
          <h2 className="modal-title" id="server-group-title">{initialName ? t("编辑分组") : t("新建分组")}</h2>
        </header>
        <div className="modal-body">
          <label className="field">
            <span className="field-label">{t("分组名称")}</span>
            <input className="input" autoFocus required value={name} disabled={pending}
              onChange={(event) => { setName(event.target.value); setError(''); }} />
          </label>
          {error && <div className="alert alert-error" role="alert">{error}</div>}
          <footer className="modal-footer">
            <button type="button" className="btn btn-ghost" disabled={pending} onClick={onClose}>{t("取消")}</button>
            <button type="submit" className="btn btn-primary" disabled={pending || !name.trim() || name.trim() === initialName}>
              {pending ? t("保存中…") : initialName ? t("保存") : t("创建")}
            </button>
          </footer>
        </div>
      </form>
    </dialog>
  );
}
