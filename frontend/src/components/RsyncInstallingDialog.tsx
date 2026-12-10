import React, { useEffect, useRef } from 'react';
import type { service } from '../../wailsjs/go/models';
import { t } from '../i18n';

export default function RsyncInstallingDialog({ dependency, cancelling, onCancel }: {
  dependency: service.RsyncDependency;
  cancelling: boolean;
  onCancel(): void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    const element = dialog.current;
    element?.showModal();
    return () => element?.close();
  }, []);
  return (
    <dialog ref={dialog} className="modal rsync-help-dialog" aria-labelledby="rsync-install-title"
      aria-busy="true" onCancel={(event) => { event.preventDefault(); if (!cancelling) onCancel(); }}>
      <header className="modal-head"><h2 id="rsync-install-title" className="modal-title">{t('安装 rsync')}</h2></header>
      <div className="modal-body">
        <p className="workspace-reconnecting-status" role="status"><span className="spinner" aria-hidden="true" />{cancelling ? t('正在取消安装…') : t('正在安装 rsync…')}</p>
        <p>{dependency.serverId ? dependency.label : t('本机')}{' · '}{dependency.system}</p>
        <pre className="rsync-install-command">{dependency.command}</pre>
        <p className="hint">{t('安装完成并验证后将继续同步。取消会停止本次安装，不会卸载已经安装的软件包。')}</p>
        <footer className="modal-footer"><button type="button" autoFocus className="btn btn-ghost" disabled={cancelling} onClick={onCancel}>
          {cancelling ? t('正在取消安装…') : t('取消安装')}
        </button></footer>
      </div>
    </dialog>
  );
}
