import { useEffect, useId, useRef, useState } from 'react';
import { OpenFileSyncBrowser } from '../../wailsjs/go/main/App';
import { Workspace } from '../api';
import { diagnostic, t } from '../i18n';
import type { RemoteEntry, ServerWithKeys, WorkspaceInfo } from '../types';
import { ConnectionChallenge, useConnectionChallenge } from './ConnectionChallenge';

export default function FileSyncDirectoryDialog({ server, initialPath, onClose, onSelect }: {
  server: ServerWithKeys;
  initialPath: string;
  onClose(): void;
  onSelect(path: string): void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const titleId = useId();
  const { begin, stop, challenge, answer } = useConnectionChallenge();
  const [connection, setConnection] = useState<WorkspaceInfo>();
  const [attempt, setAttempt] = useState(0);
  const [listing, setListing] = useState<{ path: string; entries: RemoteEntry[] }>();
  const [pending, setPending] = useState(true);
  const [error, setError] = useState('');

  useEffect(() => {
    const element = dialog.current;
    element?.showModal();
    return () => element?.close();
  }, []);

  useEffect(() => {
    let active = true;
    let id: string | undefined;
    let flow: string | undefined;
    void (async () => {
      await Promise.resolve();
      if (!active) return;
      try {
        flow = begin();
        const opened = await OpenFileSyncBrowser(server.id, flow);
        if (!active) {
          await Workspace.Close(opened.workspaceId);
          return;
        }
        id = opened.workspaceId;
        setConnection(opened);
      } catch (failure) {
        if (active) {
          setError(diagnostic(failure));
          setPending(false);
        }
      } finally {
        if (active && flow) stop(flow);
      }
    })();
    return () => {
      active = false;
      if (flow) stop(flow);
      if (id) void Workspace.Close(id).catch(() => {});
    };
  }, [server.id, attempt, begin, stop]);

  const [destination, setDestination] = useState<{ path: string }>();

  useEffect(() => {
    if (!connection) return;
    let active = true;
    const start = connection.homeDir || '/';
    const typed = initialPath.trim();
    const current = destination?.path ?? (typed.startsWith('/') ? typed : start);
    const workspaceId = connection.workspaceId;
    async function list(path: string) {
      const entries = await Workspace.ListDir(workspaceId, path);
      return { path, entries: entries.filter((entry) => entry.isDir) };
    }
    void (async () => {
      try {
        let result;
        try {
          result = await list(current);
        } catch (failure) {
          if (!active || destination !== undefined) throw failure;
          try {
            result = await list(current === start ? '/' : start);
          } catch {
            if (!active || current === start || start === '/') throw failure;
            result = await list('/');
          }
        }
        if (active) setListing(result);
      } catch (failure) {
        if (active) setError(diagnostic(failure));
      } finally {
        if (active) setPending(false);
      }
    })();
    return () => { active = false; };
  }, [connection, destination, initialPath]);

  function navigate(path: string) {
    if (path === listing?.path || pending) return;
    setError('');
    setPending(true);
    setDestination({ path });
  }

  const parent = listing?.path.replace(/\/+$/, '').replace(/\/[^/]*$/, '') || '/';

  return (
    <dialog ref={dialog} className="file-action-dialog sync-directory-dialog" aria-labelledby={titleId}
      onCancel={(event) => { event.preventDefault(); onClose(); }}>
      <header className="modal-head"><h2 className="modal-title" id={titleId}>{t("浏览远程目录")}</h2></header>
      <div className="modal-body">
        <p className="hint sync-directory-host">{server.alias} · {server.host}</p>
        {challenge ? <ConnectionChallenge key={challenge.id} challenge={challenge} answer={answer} /> : (
          <>
            {connection && (
              <div className="sync-directory-location">
                <code>{listing?.path ?? destination?.path ?? (initialPath.trim() || connection.homeDir)}</code>
                <button type="button" className="btn btn-ghost btn-sm" disabled={pending || !listing || listing.path === '/'}
                  onClick={() => navigate(parent)}>{t("上一级目录")}</button>
                <button type="button" className="btn btn-ghost btn-sm" disabled={pending || listing?.path === '/'}
                  onClick={() => navigate('/')}>{t("根目录")}</button>
              </div>
            )}
            {error && <p className="alert alert-error" role="alert">{error}</p>}
            {pending && <p className="hint" role="status">{t("加载中…")}</p>}
            {listing && (
              <ul className="sync-directory-list">
                {listing.entries.length === 0 && <li className="hint">{t("没有子目录")}</li>}
                {listing.entries.map((entry) => (
                  <li key={entry.path}><button type="button" disabled={pending} title={entry.name}
                    onClick={() => navigate(entry.path)}>{entry.name}<span aria-hidden="true">›</span></button></li>
                ))}
              </ul>
            )}
          </>
        )}
        <footer className="modal-footer">
          <button type="button" className="btn btn-ghost" onClick={onClose}>{t("取消")}</button>
          {!connection && !pending && <button type="button" className="btn btn-primary" onClick={() => {
            setError('');
            setPending(true);
            setAttempt((value) => value + 1);
          }}>{t("重试连接")}</button>}
          {connection && <button type="button" className="btn btn-primary" disabled={pending || !listing}
            onClick={() => { if (listing) onSelect(listing.path); }}>{t("选择当前目录")}</button>}
        </footer>
      </div>
    </dialog>
  );
}
