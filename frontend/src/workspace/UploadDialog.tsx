import PageDialog from '../components/PageDialog';
import React, { useEffect, useState } from 'react';
import { diagnostic, t } from '../i18n';
import { ListLocalUploadItems, PickLocalFolder } from '../../wailsjs/go/main/App';
import { FileIcon, FolderIcon } from '../components/FileIcons';
import type { native } from '../../wailsjs/go/models';

export default function UploadDialog({ directory, onClose, onUpload }: {
  directory: string;
  onClose(): void;
  onUpload(items: { path: string; folder: boolean }[]): void;
}) {
  const [listing, setListing] = useState<native.LocalUploadListing>();
  const [selected, setSelected] = useState(() => new Map<string, boolean>());
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');

  const navigate = async (path: string) => {
    setLoading(true);
    setError('');
    try {
      setListing(await ListLocalUploadItems(path));
    } catch (err) {
      setError(diagnostic(err));
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    void navigate('');
  }, []);

  const toggle = (path: string, folder: boolean, checked: boolean) => {
    setSelected(current => {
      const next = new Map(current);
      if (checked) next.set(path, folder);
      else next.delete(path);
      return next;
    });
  };

  const browse = async () => {
    setLoading(true);
    try {
      const path = await PickLocalFolder(t('浏览本机目录'));
      if (path) await navigate(path);
    } catch (err) {
      setError(diagnostic(err));
    } finally {
      setLoading(false);
    }
  };

  return <PageDialog className="file-action-dialog upload-folder-dialog"
    aria-label={t('选择要上传的文件和文件夹')} onCancel={event => { event.preventDefault(); onClose(); }}>
    <div className="modal-head modal-title">{t('选择要上传的文件和文件夹')}</div>
    <div className="modal-body">
      <div className="file-action-path">{t('上传文件和文件夹到 {0}', directory)}</div>
      <div className="upload-folder-navigation">
        <span className="field-label">{t('本机目录')}</span>
        <button type="button" className="btn btn-ghost btn-sm" disabled={loading || !listing || listing.parent === listing.path}
          onClick={() => listing && void navigate(listing.parent)}>{t('上一级目录')}</button>
        <button type="button" className="btn btn-ghost btn-sm" disabled={loading} onClick={() => void browse()}>{t('浏览本机目录')}</button>
      </div>
      {listing && <div className="file-action-path">{listing.path}</div>}
      {listing && listing.path !== listing.parent && <label className="upload-folder-choice">
        <input type="checkbox" checked={selected.has(listing.path)} disabled={loading}
          onChange={event => toggle(listing.path, true, event.target.checked)} />{t('选择当前目录')}
      </label>}
      <div className="upload-folder-list" aria-busy={loading}>
        {loading && <div>{t('加载中…')}</div>}
        {!loading && listing?.items.length === 0 && <div>{t('（空目录）')}</div>}
        {!loading && listing?.items.map(({ path, name, folder }) => (
          <div className="upload-folder-row" key={path}>
            <label className="upload-folder-choice">
              <input type="checkbox" checked={selected.has(path)} onChange={event => toggle(path, folder, event.target.checked)} />
              {folder ? <FolderIcon /> : <FileIcon />}
              <span title={path}>{name}</span>
            </label>
            {folder && <button type="button" className="btn btn-ghost btn-sm" onClick={() => void navigate(path)}>{t('打开')}</button>}
          </div>
        ))}
      </div>
      {error && <p className="alert alert-error" role="alert">{error}</p>}
      {selected.size > 0 && <div className="upload-folder-selected">
        {Array.from(selected, ([path, folder]) => <label className="upload-folder-choice" key={path}>
          <input type="checkbox" checked onChange={() => toggle(path, folder, false)} />{folder ? <FolderIcon /> : <FileIcon />}<span title={path}>{path}</span>
        </label>)}
      </div>}
      <div className="modal-footer">
        <button type="button" className="btn btn-ghost" onClick={onClose}>{t('取消')}</button>
        <button type="button" className="btn btn-primary" disabled={loading || !selected.size}
          onClick={() => onUpload(Array.from(selected, ([path, folder]) => ({ path, folder })))}>{t('上传')} ({selected.size})</button>
      </div>
    </div>
  </PageDialog>;
}
