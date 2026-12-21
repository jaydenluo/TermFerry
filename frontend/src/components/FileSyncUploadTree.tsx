import React, { useEffect, useState } from 'react';
import { diagnostic, t } from '../i18n';
import { ListFileSyncGitChanges, ListFileSyncUploadEntries } from '../../wailsjs/go/main/App';
import type { filesync } from '../../wailsjs/go/models';
import { useContextMenu } from './ContextMenu';
import { FileIcon, FolderIcon } from './FileIcons';

type UploadTreeProps = {
  task: filesync.Task;
  disabled: boolean;
  onUpload(directory: string): void;
  onUploadFiles(paths: string[]): void;
};

type TreeRowProps = UploadTreeProps & {
  directory: string;
  name: string;
  selected: Set<string>;
  onSelect(path: string, checked: boolean): void;
};

function DirectoryRow({ directory, name, task, disabled, onUpload, onUploadFiles, selected, onSelect }: TreeRowProps) {
  const [open, setOpen] = useState(directory === '.');
  const [children, setChildren] = useState<filesync.UploadEntry[]>();
  const [error, setError] = useState('');
  const openContextMenu = useContextMenu();

  useEffect(() => {
    if (!open) return;
    let active = true;
    setError('');
    void ListFileSyncUploadEntries(task, directory).then(
      (entries) => { if (active) setChildren(entries ?? []); },
      (failure) => {
        if (active) {
          setChildren(undefined);
          setError(diagnostic(failure));
        }
      },
    );
    return () => { active = false; };
  }, [open, task, directory]);

  function showMenu(event: React.MouseEvent, anchor?: HTMLElement) {
    if (disabled) return;
    openContextMenu(event, name, [[{ label: t('同步更新'), run: () => onUpload(directory) }]], anchor);
  }

  return (
    <li>
      <div className="sync-upload-directory-row" onContextMenu={(event) => showMenu(event)}>
        <button type="button" className="btn btn-ghost sync-upload-directory-name" aria-expanded={open}
          title={name} onClick={() => setOpen(!open)}>
          <span aria-hidden="true">{open ? '▾' : '▸'}</span>
          <FolderIcon />
          <span className="mono">{name}</span>
        </button>
        <button type="button" className="btn btn-ghost sync-upload-directory-menu" aria-haspopup="menu"
          title={t('目录操作')} aria-label={t('目录操作：{0}', name)} disabled={disabled}
          onClick={(event) => showMenu(event, event.currentTarget)}>⋯</button>
      </div>
      {open && (error
        ? <div className="sync-quiet" role="alert">{error}</div>
        : children
          ? children.length > 0 && (
            <ul>
              {children.map(({ name, directory: isDirectory }) => {
                const childPath = directory === '.' ? name : directory + '/' + name;
                return isDirectory
                  ? <DirectoryRow key={childPath} directory={childPath} name={name} task={task} disabled={disabled}
                    onUpload={onUpload} onUploadFiles={onUploadFiles} selected={selected} onSelect={onSelect} />
                  : <li key={childPath} className="sync-upload-directory-row" onContextMenu={(event) => {
                    if (disabled) return;
                    const paths = selected.has(childPath) ? [...selected] : [childPath];
                    event.currentTarget.querySelector('input')?.focus({ preventScroll: true });
                    openContextMenu(event, name, [[{ label: t('同步更新'), run: () => onUploadFiles(paths) }]], event.currentTarget);
                  }}>
                    <label className="sync-upload-file" title={childPath}>
                      <input type="checkbox" checked={selected.has(childPath)} disabled={disabled}
                        onChange={(event) => onSelect(childPath, event.target.checked)} />
                      <FileIcon />
                      <span className="mono">{name}</span>
                    </label>
                  </li>;
              })}
            </ul>
          )
          : <div className="sync-quiet" role="status">{t('正在读取本机目录…')}</div>)}
    </li>
  );
}

export default function FileSyncUploadTree(props: UploadTreeProps) {
  const { task, disabled, onUploadFiles } = props;
  const root = task.direction === 'right' ? task.left.path : task.right.path;
  const [selected, setSelected] = useState(new Set<string>());
  const [gitOpen, setGitOpen] = useState(false);
  const [gitFiles, setGitFiles] = useState<filesync.GitUploadFile[]>();
  const [gitError, setGitError] = useState('');
  const [gitPending, setGitPending] = useState(false);
  const [gitSelected, setGitSelected] = useState(new Set<string>());

  function selectFile(setter: React.Dispatch<React.SetStateAction<Set<string>>>, path: string, checked: boolean) {
    setter((current) => {
      const next = new Set(current);
      if (checked) next.add(path);
      else next.delete(path);
      return next;
    });
  }

  async function loadGitChanges() {
    setGitOpen(true);
    setGitPending(true);
    setGitError('');
    try {
      setGitFiles(await ListFileSyncGitChanges(task) ?? []);
      setGitSelected(new Set());
    } catch (failure) {
      setGitFiles(undefined);
      setGitError(diagnostic(failure));
    } finally {
      setGitPending(false);
    }
  }

  return (
    <section className="sync-preview" aria-labelledby="sync-upload-title">
      <div className="sync-overview-heading">
        <h2 id="sync-upload-title">{t('本机目录')}</h2>
        <div className="btn-row sync-controls">
          <button type="button" className="btn btn-ghost" disabled={disabled || gitPending}
            aria-expanded={gitOpen} onClick={() => gitOpen ? setGitOpen(false) : void loadGitChanges()}>{t('Git 改动')}</button>
          <button type="button" className="btn btn-primary" disabled={disabled || !selected.size}
            onClick={() => onUploadFiles([...selected])}>{t('上传所选文件（{0}）', selected.size)}</button>
        </div>
      </div>
      <div className="sync-quiet">{t('右击文件或目录，选择「同步更新」。同名文件会被覆盖，远程独有文件会保留。')}</div>
      <div className="sync-upload-directories">
        <ul><DirectoryRow directory="." name={root} {...props} selected={selected}
          onSelect={(name, checked) => selectFile(setSelected, name, checked)} /></ul>
      </div>
      {gitOpen && <div className="sync-git-changes">
        <div className="sync-preview-tools">
          <button type="button" className="btn btn-ghost" disabled={disabled || gitPending}
            onClick={() => void loadGitChanges()}>{t('刷新 Git 改动')}</button>
          {!!gitFiles?.length && <button type="button" className="btn btn-ghost" disabled={disabled || gitPending}
            onClick={() => setGitSelected(new Set(gitSelected.size === gitFiles.length ? [] : gitFiles.map(({ path }) => path)))}>
            {t(gitSelected.size === gitFiles.length ? '取消全选' : '全选')}</button>}
          <button type="button" className="btn btn-primary" disabled={disabled || gitPending || !gitSelected.size}
            onClick={() => onUploadFiles([...gitSelected])}>{t('上传所选 Git 改动（{0}）', gitSelected.size)}</button>
        </div>
        {gitPending ? <div role="status">{t('正在读取 Git 改动…')}</div>
          : gitError ? <div role="alert">{gitError}</div>
            : gitFiles?.length ? <ul className="sync-git-files">
              {gitFiles.map(({ path, status }) => <li key={path}>
                <label className="sync-upload-file" title={path}>
                  <input type="checkbox" checked={gitSelected.has(path)} disabled={disabled}
                    onChange={(event) => selectFile(setGitSelected, path, event.target.checked)} />
                  <code aria-hidden="true">{status}</code>
                  <span className="mono">{path}</span>
                </label>
              </li>)}</ul>
              : <div className="sync-quiet">{t('没有可上传的 Git 改动。')}</div>}
      </div>}
    </section>
  );
}
