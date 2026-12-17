import { useEffect, useState } from 'react';
import { CancelDatabaseRequest, DiscoverDatabases } from '../../../wailsjs/go/main/App';
import type { service } from '../../../wailsjs/go/models';
import { diagnostic, t } from '../../i18n';
import { databaseEngines } from './types';

function savedConnection(profiles: service.DatabaseProfile[], target: service.DatabaseProfile) {
  const matches = profiles.filter((profile) => {
    if (profile.engine !== target.engine || profile.transport !== target.transport ||
      (target.username && profile.username !== target.username) ||
      (target.database && profile.database !== target.database)) return false;
    if (target.transport === 'unix') return profile.socketPath === target.socketPath;
    if (profile.port !== target.port) return false;
    if (target.transport === 'tcp') return profile.host === target.host;
    return profile.containerId === target.containerId &&
      (!target.dockerNetwork || !profile.dockerNetwork || profile.dockerNetwork === target.dockerNetwork);
  });
  return matches.length === 1 ? matches[0] : undefined;
}

export default function DatabaseDiscovery({ workspaceId, profiles, onSelect }: {
  workspaceId: string;
  profiles: service.DatabaseProfile[];
  onSelect(profile: service.DatabaseProfile): void;
}) {
  const [revision, setRevision] = useState(0);
  const [result, setResult] = useState<service.DatabaseDiscoveryResult>();
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');

  useEffect(() => {
    const requestId = crypto.randomUUID();
    let active = true;
    setLoading(true);
    setError('');
    setResult(undefined);
    void DiscoverDatabases(workspaceId, requestId).then((discovered) => {
      if (active) setResult(discovered);
    }, (failure) => {
      if (active) setError(diagnostic(failure));
    }).finally(() => { if (active) setLoading(false); });
    return () => {
      active = false;
      void CancelDatabaseRequest(workspaceId, requestId).catch(() => {});
    };
  }, [workspaceId, revision]);

  return <section className="db-discovery" aria-labelledby="db-discovery-title">
    <header>
      <h2 id="db-discovery-title">{t('发现数据库')}</h2>
      <button className="btn btn-sm" type="button" disabled={loading}
        onClick={() => setRevision((value) => value + 1)}>{t('重新检查')}</button>
    </header>
    {loading && <p className="db-message" role="status">{t('正在检查宿主机和 Docker 容器…')}</p>}
    {error && <p className="alert alert-error" role="alert">{error}</p>}
    {result?.warnings.map((warning) => <p className="db-message" key={warning} role="status">{diagnostic(warning)}</p>)}
    {result && !result.candidates.length && <p className="db-message">{t('未发现数据库。可以手动新建连接。')}</p>}
    {result?.candidates.length ? <ul className="db-discovery-list">
      {result.candidates.map(({ profile, address, portSuggested }) => {
        const saved = savedConnection(profiles, profile);
        const transport = profile.transport === 'docker' ? t('Docker 容器')
          : profile.transport === 'unix' ? 'Unix Socket' : t('宿主机');
        const details = [databaseEngines[profile.engine], transport, address ||
          (portSuggested ? t('建议端口 {0}', profile.port) : t('端口 {0}', profile.port))];
        if (address && portSuggested) details.push(t('端口待验证'));
        if (saved) details.push(t('已保存的连接'));
        else if (profile.username) details.push(t('建议账号 {0}', profile.username));
        return <li key={JSON.stringify([profile.transport, profile.name, profile.containerId])}>
          <button type="button" className="db-profile" onClick={() => onSelect(saved || profile)}>
            <span className="db-profile-name">{profile.name}</span>
            <span className="db-profile-detail" title={details.join(' · ')}>{details.join(' · ')}</span>
          </button>
        </li>;
      })}
    </ul> : null}
  </section>;
}
