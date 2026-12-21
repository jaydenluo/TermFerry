import { useEffect, useRef, useState, type ReactNode } from 'react';
import { CloseWorkspace, OpenDatabaseTunnel } from '../../../wailsjs/go/main/App';
import { EventsOn } from '../../../wailsjs/runtime/runtime';
import { ConnectionChallenge, useConnectionChallenge } from '../../components/ConnectionChallenge';
import { diagnostic, t } from '../../i18n';

// A terminal tab and the database page can own the same authenticated SSH transport.
// Keep its disconnect subscription alive even after the terminal tab goes away.
type Link = { flow: string; owners: number };
const links = new Map<string, Link>();
export function ownSSH(id: string, flow: string) {
  links.set(id, { flow, owners: 1 });
}
export function releaseSSH(id: string) {
  const link = links.get(id);
  if (!link || --link.owners !== 0) return;
  links.delete(id);
  void CloseWorkspace(id).catch(() => {});
}

export function DatabaseTunnel({ serverId, name, existing, children, onChange, onCancel }: {
  serverId: string; name: string; existing?: string;
  onCancel?(): void;
  children(id: string): ReactNode;
  onChange(id?: string, failed?: boolean): void;
}) {
  const auth = useConnectionChallenge();
  const [id, setId] = useState('');
  const [error, setError] = useState('');
  const [password, setPassword] = useState('');
  const [attempt, setAttempt] = useState(0);
  const secret = useRef('');
  const notify = useRef(onChange);
  notify.current = onChange;
  useEffect(() => {
    let alive = true;
    let failed = false;
    let owned = '';
    let stop: (() => void) | undefined;
    const shared = !attempt && existing ? links.get(existing) : undefined;
    const flow = shared?.flow ?? auth.begin();
    const fail = (message: string) => {
      if (!alive || failed) return;
      failed = true;
      setError(message || t('SSH 已断开'));
      setId('');
      notify.current(undefined, true);
      if (owned) releaseSSH(owned);
      owned = '';
    };
    stop = EventsOn('ssh:disconnected:' + flow, (message: string) => fail(diagnostic(message)));
    function ready(workspaceId: string) {
      owned = workspaceId;
      setId(owned);
      notify.current(owned);
    }
    if (shared && existing) {
      shared.owners++;
      ready(existing);
    } else {
      void (async () => {
        await Promise.resolve();
        if (!alive) return;
        const token = secret.current;
        secret.current = '';
        try {
          const result = await OpenDatabaseTunnel(serverId, token, flow);
          if (!alive || failed) {
            await CloseWorkspace(result.workspaceId);
            return;
          }
          ownSSH(result.workspaceId, flow);
          ready(result.workspaceId);
        } catch (reason) {
          fail(diagnostic(reason));
        } finally {
          auth.stop(flow);
        }
      })();
    }
    return () => {
      alive = false;
      stop?.();
      if (!shared) auth.stop(flow);
      if (owned) releaseSSH(owned);
      notify.current();
    };
    // The initial SSH choice stays fixed until an explicit retry.
  }, [serverId, attempt]);

  if (id) return <>{children(id)}</>;
  return <div className="workspace-empty">
    {onCancel && <button className="btn btn-ghost" type="button" onClick={onCancel}>{t('取消')}</button>}
    {auth.challenge ? <ConnectionChallenge key={auth.challenge.id} challenge={auth.challenge} answer={auth.answer} />
      : error ? <div className="workspace-connection-failure">
        <strong>{name} · SSH</strong>
        <p role="alert">{error}</p>
        <label className="field">{t('登录密码')}<input type="password" className="input" autoComplete="off"
          value={password} onChange={event => setPassword(event.target.value)} /></label>
        <button className="btn btn-primary" type="button" onClick={() => {
          secret.current = password;
          setPassword('');
          setError('');
          setAttempt(value => value + 1);
        }}>{t('重试连接')}</button>
      </div> : <div className="workspace-connecting db-connecting" role="status">
        <span className="workspace-connecting-icon" aria-hidden="true" />
        <span className="workspace-connecting-text">{t('正在连接')} {name} · SSH…</span>
      </div>}
  </div>;
}
