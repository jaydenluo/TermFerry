import React, { useEffect, useRef } from 'react';
import { diagnostic, t } from '../i18n';
import type { service } from '../../wailsjs/go/models';
import CopyButton from './CopyButton';

export default function RsyncInstallHelp({ dependency, onClose }: {
  dependency: service.RsyncDependency;
  onClose(): void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    const element = dialog.current;
    element?.showModal();
    return () => element?.close();
  }, []);
  return (
    <dialog ref={dialog} className="modal rsync-help-dialog" aria-labelledby="rsync-help-title"
      onCancel={(event) => { event.preventDefault(); onClose(); }}>
      <header className="modal-head">
        <h2 className="modal-title" id="rsync-help-title">{t('手动安装 rsync')}</h2>
        <button type="button" className="server-close" aria-label={t('关闭')} onClick={onClose}>×</button>
      </header>
      <div className="modal-body">
        <p>{dependency.serverId ? dependency.label : t('本机')}{' · '}{dependency.system}</p>
        {dependency.error && <p className="alert alert-error rsync-install-error" role="alert">{diagnostic(dependency.error)}</p>}
        {dependency.command.startsWith('https://') ? (
          <p><a href={dependency.command} target="_blank" rel="noreferrer">{t('查看 rsync 安装说明')}</a></p>
        ) : <>
          <p>{t('在此机器的终端执行以下命令，安装 rsync 3.x 后重新点击同步。')}</p>
          <pre className="rsync-install-command">{dependency.command}</pre>
          <CopyButton text={dependency.command} label={t('复制命令')} />
        </>}
        <p className="hint">{t('如果使用 sudo，请在终端中按提示输入该机器的管理员密码。')}</p>
        <footer className="modal-footer"><button type="button" autoFocus className="btn btn-primary" onClick={onClose}>{t('确定')}</button></footer>
      </div>
    </dialog>
  );
}
