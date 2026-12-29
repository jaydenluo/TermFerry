import PageDialog from '../../components/PageDialog';
import { DatabaseTunnel } from './DatabaseTunnel';
import { profileHasActivity } from './DatabaseActivity';
import { Fragment, useEffect, useId, useRef, useState } from 'react';
import type { ChangeEvent, FormEvent } from 'react';
import { CreateDatabaseProfile, DatabaseDockerNetworks, GetSavedDatabaseProfilePassword, ListDockerContainers, PickLocalFile, SaveDatabaseProfile, TestDatabaseConnection, UpdateSavedDatabaseProfile } from '../../../wailsjs/go/main/App';
import { service } from '../../../wailsjs/go/models';
import Dropdown from '../../components/Dropdown';
import { useAnchoredPopup } from '../../components/useAnchoredPopup';
import { OpsIcon } from '../../components/OpsIcon';
import PasswordToggle from '../../components/PasswordToggle';
import { diagnostic, t } from '../../i18n';
import { allowsDatabaseSocket, databaseEngines, defaultDatabasePort, directDatabaseWorkspaceId, isLocalDatabase } from './types';
import type { DatabaseConnectionServer, DatabaseContainer } from './types';
import { databaseEnvironments } from './DatabaseEnvironment';
import DatabaseEngineIcon from './DatabaseEngineIcon';
import './DatabaseWorkspace.css';
import './DatabaseProfileSafety.css';

type Profile = service.DatabaseProfile;

export function newDatabaseProfile(container?: DatabaseContainer, direct = false): Profile {
  const image = container?.image ?? '';
  const engine = /(?:^|[/_-])(?:postgres(?:ql)?|postgis|timescaledb)(?:[:@/_-]|$)/i.test(image) ? 'postgres'
    : /(?:^|[/_-])doris(?:[:@/_-]|$)/i.test(image) ? 'doris'
    : /(?:^|[/_-])mariadb(?:[:@/_-]|$)/i.test(image) ? 'mariadb'
    : /(?:^|[/_-])mssql(?:[:@/_-]|$)/i.test(image) ? 'sqlserver'
    : /(?:^|[/_-])starrocks(?:[:@/_-]|$)/i.test(image) ? 'starrocks'
    : /(?:^|[/_-])clickhouse(?:[:@/_-]|$)/i.test(image) ? 'clickhouse' : 'mysql';
  return {
    id: '', serverId: '', name: container?.name ?? '', engine, transport: container ? 'docker' : direct ? 'direct' : 'tcp',
    host: '127.0.0.1', port: defaultDatabasePort(engine), socketPath: '',
    containerId: container?.id ?? '', containerName: container?.name ?? '',
    composeProject: container?.project ?? '', composeService: container?.service ?? '', dockerNetwork: '',
    username: engine === 'clickhouse' ? 'default' : '', database: '', tlsMode: engine === 'sqlserver' ? 'verify-full' : 'disabled', tlsServerName: '', tlsRootCA: '', hasPassword: false,
    dorisHttpUrl: '', dorisBackendUrls: '', localPath: '',
  };
}

function locatorFor(profile: Profile) {
  if (profile.composeProject && profile.composeService) return 'compose';
  return profile.containerName ? 'name' : 'instance';
}

export default function DatabaseProfileForm({ workspaceId, initial, servers, onShowServers, onCancel, onSaved }: {
  workspaceId?: string;
  initial: Profile;
  servers?: DatabaseConnectionServer[];
  onShowServers?(): void;
  onCancel(): void;
  onSaved(profile: Profile, password: string, open: boolean): void;
}) {
  const [profile, setProfile] = useState(initial);
  const [showTransportHelp, setShowTransportHelp] = useState(false);
  const [serverId, setServerId] = useState(initial.serverId || (servers?.length === 1 ? servers[0].id : ''));
  const [locator, setLocator] = useState(() => locatorFor(initial));
  const [password, setPassword] = useState('');
  const [passwordEdited, setPasswordEdited] = useState(false);
  const [showPassword, setShowPassword] = useState(false);
  const [savedPassword, setSavedPassword] = useState('');
  const [containers, setContainers] = useState<DatabaseContainer[]>([]);
  const [networks, setNetworks] = useState<service.DatabaseDockerNetwork[]>([]);
  const [discovering, setDiscovering] = useState(false);
  const [dockerError, setDockerError] = useState('');
  const [networkError, setNetworkError] = useState('');
  const [busy, setBusy] = useState<'test' | 'save' | 'import' | 'reveal' | ''>('');
  const [error, setError] = useState('');
  const [result, setResult] = useState<service.DatabaseConnectionInfo>();
  const form = useRef<HTMLFormElement>(null);
  const feedback = useRef<HTMLParagraphElement>(null);
  useEffect(() => {
    feedback.current?.scrollIntoView?.({ block: 'nearest' });
  }, [error, result]);
  const nameInput = useRef<HTMLInputElement>(null);
  const transportHelpButton = useRef<HTMLButtonElement>(null);
  const transportHelpPanel = useRef<HTMLDivElement>(null);
  useAnchoredPopup(showTransportHelp, transportHelpButton, transportHelpPanel, { minWidth: 360 });
  const titleID = useId();
  const transportLabelID = useId();
  const transportHelpID = useId();
  const passwordInputID = useId();
  const credentialsFile = useRef<HTMLInputElement>(null);
  const currentContainer = containers.find(({ id }) => id === profile.containerId);
  const local = isLocalDatabase(profile.engine);
  const needsServer = !local && profile.transport !== 'direct';
  const editingSavedProfile = !!initial.id;
  const allowsDirect = editingSavedProfile || !workspaceId || workspaceId === directDatabaseWorkspaceId;
  const allowsSSH = editingSavedProfile || workspaceId !== directDatabaseWorkspaceId;
  const transportOptions = [
    { value: 'direct', icon: 'arrow' as const, label: t('普通直连'), available: allowsDirect,
      description: t('从本机访问数据库地址和端口，适用于本机或本机网络能访问的数据库。') },
    { value: 'tcp', icon: 'transfer' as const, label: t('SSH 转发'), available: allowsSSH,
      description: t('填写 SSH 服务器能访问的数据库地址和端口。数据库和 SSH 在同一台服务器时，地址通常填 127.0.0.1。') },
    { value: 'unix', icon: 'disk' as const, label: 'Unix Socket', available: allowsSSH && allowsDatabaseSocket(profile.engine),
      description: t('填写服务器上数据库 Socket 文件的绝对路径，无需填写端口。支持 MySQL、MariaDB 和 PostgreSQL。') },
    { value: 'docker', icon: 'container' as const, label: t('Docker 容器'), available: allowsSSH,
      description: t('选择数据库所在的容器，填写数据库在容器内监听的端口。容器接入多个网络时，需指定网络。') },
  ].filter(({ available }) => available);
  const targetServerId = needsServer ? serverId : local && editingSavedProfile ? initial.serverId : '';
  const server = servers?.find(({ id }) => id === targetServerId);
  const useCurrentWorkspace = workspaceId && (!editingSavedProfile || targetServerId === initial.serverId);
  const [testServer, setTestServer] = useState('');
  const [testTunnel, setTestTunnel] = useState<{ server: string; id: string }>();
  const temporary = server && testServer === server.id && !server.workspaceId && !useCurrentWorkspace;
  const liveWorkspaceId = temporary && testTunnel?.server === testServer ? testTunnel.id : useCurrentWorkspace ? workspaceId
    : needsServer || targetServerId ? server?.workspaceId : directDatabaseWorkspaceId;
  const hasSelectedContainer = !!profile.containerId || locator === 'compose' && !!profile.composeService;

  useEffect(() => {
    nameInput.current?.focus({ preventScroll: true });
  }, []);

  useEffect(() => {
    if (!showTransportHelp) return;

    function dismissTransportHelp(event: PointerEvent) {
      const target = event.target;
      if (target instanceof Node && !transportHelpButton.current?.contains(target) && !transportHelpPanel.current?.contains(target)) {
        setShowTransportHelp(false);
      }
    }

    document.addEventListener('pointerdown', dismissTransportHelp);
    return () => document.removeEventListener('pointerdown', dismissTransportHelp);
  }, [showTransportHelp]);

  useEffect(() => {
    setContainers([]);
    setDockerError('');
    setDiscovering(false);
    if (!liveWorkspaceId || profile.transport !== 'docker') return;
    let alive = true;
    setDiscovering(true);
    void ListDockerContainers(liveWorkspaceId).then((list) => {
      if (alive) setContainers((list ?? []).filter(({ state }) => state === 'running'));
    }, (failure) => {
      if (alive) setDockerError(diagnostic(failure));
    }).finally(() => { if (alive) setDiscovering(false); });
    return () => { alive = false; };
  }, [liveWorkspaceId, profile.transport]);

  useEffect(() => {
    setNetworks([]);
    setNetworkError('');
    if (!liveWorkspaceId || profile.transport !== 'docker' || !profile.containerId) return;
    let alive = true;
    void DatabaseDockerNetworks(liveWorkspaceId, profile.containerId).then((list) => {
      if (!alive) return;
      setNetworks(list ?? []);
      if (list?.length === 1) {
        setProfile((current) => ({ ...current, dockerNetwork: current.dockerNetwork || list[0].name }));
      }
    }, (failure) => {
      if (alive) setNetworkError(diagnostic(failure));
    });
    return () => { alive = false; };
  }, [liveWorkspaceId, profile.transport, profile.containerId]);

  function update(patch: Partial<Profile>) {
    setProfile((current) => ({ ...current, ...patch }));
    setResult(undefined);
    setError('');
  }

  function changeEngine(engine: string) {
    let transport = profile.transport;
    if (isLocalDatabase(engine)) transport = 'local';
    else if (transport === 'local') transport = allowsDirect ? 'direct' : 'tcp';
    else if (transport === 'unix' && !allowsDatabaseSocket(engine)) transport = 'tcp';
    const isDefaultPort = profile.port === defaultDatabasePort(profile.engine) || profile.engine === 'clickhouse' && profile.port === 8443;
    update({ engine, port: isDefaultPort ? defaultDatabasePort(engine) : profile.port, transport,
      username: engine === 'clickhouse' && !profile.username ? 'default' : profile.username,
      tlsMode: engine === 'sqlserver' ? 'verify-full' : engine === 'clickhouse' ? 'disabled' : profile.tlsMode });
  }

  const engineOptionLabel = (engine: string, label: string) => <span className="db-engine-option">
    <DatabaseEngineIcon engine={engine} /><span>{label}</span>
  </span>;

  function selectContainer(id: string) {
    const container = containers.find((item) => item.id === id);
    if (!container) {
      update({ containerId: '', containerName: '', composeProject: '', composeService: '', dockerNetwork: '' });
      return;
    }
    const suggested = newDatabaseProfile(container);
    setLocator(container.project && container.service ? 'compose' : 'name');
    update({
      containerId: id, containerName: container.name, composeProject: container.project,
      composeService: container.service, dockerNetwork: '', name: profile.name || container.name,
      engine: suggested.engine, port: suggested.port,
    });
  }

  async function importCredentials(event: ChangeEvent<HTMLInputElement>) {
    const file = event.currentTarget.files?.[0];
    event.currentTarget.value = '';
    if (!file || busy) return;
    setBusy('import');
    try {
      if (file.size > 64 * 1024) throw new Error();
      const config: unknown = JSON.parse(await file.text());
      if (!config || typeof config !== 'object' || Array.isArray(config)) throw new Error();
      const { username, password: secret, database } = config as Record<string, unknown>;
      if (typeof username !== 'string' || !username.trim() || typeof secret !== 'string' ||
        (database !== undefined && typeof database !== 'string')) throw new Error();
      update({ username, ...(typeof database === 'string' ? { database } : {}) });
      setPassword(secret);
      setPasswordEdited(true);
      setSavedPassword('');
      setShowPassword(false);
    } catch {
      setError(t('凭据文件须为 JSON，包含 username、password，可选 database。'));
    } finally {
      setBusy('');
    }
  }

  async function togglePassword() {
    if (showPassword) {
      setShowPassword(false);
      setSavedPassword('');
      return;
    }
    if (!passwordEdited && initial.hasPassword && editingSavedProfile) {
      setBusy('reveal');
      setError('');
      try {
        const saved = await GetSavedDatabaseProfilePassword(initial.serverId, initial.id);
        setSavedPassword(saved);
      } catch (failure) {
        setError(diagnostic(failure));
        return;
      } finally {
        setBusy('');
      }
    }
    setShowPassword(true);
  }

  async function perform(action: 'test' | 'save', open = false) {
    if (busy || !form.current?.reportValidity()) return;
    if (action === 'save' && editingSavedProfile && profileHasActivity(initial.id)) {
      setError(t('请先处理此连接未提交的修改并等待传输结束，再保存连接设置。'));
      return;
    }
    const target = { ...profile, serverId: targetServerId };
    if (target.transport === 'docker') {
      if (!hasSelectedContainer || locator !== 'compose') {
        target.composeProject = '';
        target.composeService = '';
      }
      if (hasSelectedContainer && locator !== 'name') target.containerName = '';
      target.containerName = target.containerName.trim();
    }
    if (target.transport === 'unix') target.tlsMode = 'disabled';
    const input = service.DatabaseConnectionInput.createFrom({
      profile: target,
      password: local ? '' : password,
      rememberPassword: !local && (!!password || (!passwordEdited && !!initial.hasPassword)),
    });
    setBusy(action);
    setError('');
    setResult(undefined);
    try {
      if (action === 'test') {
        if (passwordEdited && !password) input.profile.id = '';
        if (liveWorkspaceId) setResult(await TestDatabaseConnection(liveWorkspaceId, input));
        return;
      }
      const saved = editingSavedProfile ? await UpdateSavedDatabaseProfile(initial.serverId, input)
        : workspaceId ? await SaveDatabaseProfile(workspaceId, input)
        : await CreateDatabaseProfile(targetServerId, input);
      setPassword('');
      onSaved(saved, password, open);
    } catch (failure) {
      setError(diagnostic(failure));
    } finally {
      setBusy('');
    }
  }

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    void perform('save');
  }

  return <PageDialog className="modal db-profile-dialog" aria-labelledby={titleID} onCancel={(event) => {
    event.preventDefault();
    if (showTransportHelp) {
      setShowTransportHelp(false);
      transportHelpButton.current?.focus({ preventScroll: true });
      return;
    }
    if (!busy) onCancel();
  }}>
    <form ref={form} className="db-profile-form" onSubmit={submit}>
      <header className="modal-head">
        <h2 className="modal-title" id={titleID}>{initial.id ? t('编辑数据库连接') : t('新建数据库连接')}</h2>
        {!local && <div className="db-import-credentials">
          <input ref={credentialsFile} type="file" accept=".json,application/json" hidden onChange={(event) => void importCredentials(event)} />
          <button className="btn btn-ghost btn-sm" type="button" disabled={!!busy} onClick={() => credentialsFile.current?.click()}>{t('导入本机凭据文件')}</button>
        </div>}
      </header>
      <div className="modal-body">
      <fieldset disabled={!!busy} className="db-form-grid">
        {!local && <div className="field db-form-wide">
          <div className="db-transport-heading">
            <span className="field-label" id={transportLabelID}>{t('连接方式')}</span>
            <button ref={transportHelpButton} type="button" className="db-transport-help-toggle" aria-label={t('比较连接方式')} title={t('比较连接方式')}
              aria-expanded={showTransportHelp} aria-controls={transportHelpID} onClick={() => setShowTransportHelp((open) => !open)}>
              <span aria-hidden="true">?</span>
            </button>
          </div>
          <div ref={transportHelpPanel} className="db-transport-help anchored-popup" id={transportHelpID} hidden={!showTransportHelp}
            role="region" aria-label={t('比较连接方式')} tabIndex={0}>
            <dl>
              {transportOptions.map(({ value, label, description }) => <Fragment key={value}>
                <dt aria-current={profile.transport === value || undefined}>{label}</dt>
                <dd>{description}</dd>
              </Fragment>)}
            </dl>
            {allowsSSH && <p>{t('通过 SSH 连接时，数据库端口可保持私有。')}</p>}
          </div>
          <div className="db-transport-options" role="radiogroup" aria-labelledby={transportLabelID}>
            {transportOptions.map(({ value, label, icon }) => <label className="db-transport-option" key={value}>
              <input type="radio" name="database-transport" value={value} checked={profile.transport === value}
                onChange={() => update({ transport: value })} />
              <span><OpsIcon name={icon} size={15} /><span className="db-transport-caption">{label}</span></span>
            </label>)}
          </div>
        </div>}
        <div className="field db-form-wide db-database-type"><span className="field-label" id={titleID + '-engine'}>{t('数据库类型')}</span>
          <Dropdown popupClassName="db-engine-picker" popupWidth={480} className="input db-engine-trigger" aria-labelledby={titleID + '-engine'} value={profile.engine} onValueChange={changeEngine}>{Object.entries(databaseEngines).map(([value, label]) =>
            <option key={value} value={value}>{engineOptionLabel(value, label)}</option>)}
          </Dropdown>
        </div>
        <label className="field db-form-wide">
          <span className="field-label">{t('连接名称')}</span>
          <input ref={nameInput} className="input" required value={profile.name} onChange={(event) => update({ name: event.target.value })} />
        </label>
        {local ? <div className="field db-form-wide">
          <label className="field-label" htmlFor={titleID + '-local-path'}>{t('本机 {0} 文件', databaseEngines[profile.engine])}</label>
          <div className="db-backup-path">
            <input id={titleID + '-local-path'} className="input mono" required value={profile.localPath} onChange={(event) => update({ localPath: event.target.value })} />
            <button type="button" className="btn" onClick={() => void PickLocalFile(t('选择本机 {0} 文件', databaseEngines[profile.engine])).then((path) => {
              if (path) update({ localPath: path });
            }).catch((failure) => setError(diagnostic(failure)))}>{t('浏览')}</button>
          </div>
        </div> : <>
        {servers && needsServer && <label className="field db-form-wide"><span className="field-label">{t('SSH 服务器')}</span>
          <Dropdown aria-label={t('SSH 服务器')} required value={serverId} onValueChange={(id) => {
            setServerId(id);
            update({ containerId: '', containerName: '', composeProject: '', composeService: '', dockerNetwork: '' });
          }}>
            <option value="">{t(servers.length ? '选择服务器' : '还没有保存的服务器')}</option>
            {servers.map((server) => <option key={server.id} value={server.id}>{server.alias}</option>)}
          </Dropdown>
        </label>}
        {server && needsServer && !useCurrentWorkspace && !server.workspaceId && <div className="db-form-wide">
          {!temporary ? <button type="button" className="btn btn-sm" onClick={() => setTestServer(server.id)}>{t('连接 SSH')}</button>
            : <DatabaseTunnel key={server.id} serverId={server.id} name={server.alias}
              onChange={id => setTestTunnel(id ? { server: server.id, id } : undefined)}>
              {() => <span className="db-status-ok">{t('SSH 已连接')}</span>}
            </DatabaseTunnel>}
        </div>}
        {needsServer && servers?.length === 0 && onShowServers && <button className="btn db-form-wide db-add-server" type="button"
          onClick={onShowServers}>{t('打开服务器列表')}</button>}
        {(profile.transport === 'tcp' || profile.transport === 'direct') && <label className="field"><span className="field-label">{t(profile.transport === 'direct' ? '数据库地址' : '远端数据库地址')}</span>
          <input className="input mono" required value={profile.host} onChange={(event) => update({ host: event.target.value })} />
        </label>}
        {profile.transport === 'unix' && <label className="field db-form-wide"><span className="field-label">{t('远端 Socket 路径')}</span>
          <input className="input mono" required value={profile.socketPath}
            placeholder={profile.engine === 'postgres' ? '/var/run/postgresql/.s.PGSQL.5432' : '/var/run/mysqld/mysqld.sock'}
            onChange={(event) => update({ socketPath: event.target.value })} />
        </label>}
        {profile.transport === 'docker' && <>
          {liveWorkspaceId && <label className="field"><span className="field-label">{t('运行中的容器')}</span>
            <Dropdown aria-label={t('运行中的容器')} value={profile.containerId} onValueChange={selectContainer}>
              <option value="">{discovering ? t('正在读取 Docker 容器…') : t('选择容器')}</option>
              {profile.containerId && !currentContainer && <option value={profile.containerId}>{profile.containerName || profile.containerId.slice(0, 12)}</option>}
              {containers.map(({ id, name }) => <option key={id} value={id}>{name} · {id.slice(0, 12)}</option>)}
            </Dropdown>
          </label>}
          {!hasSelectedContainer && <label className="field"><span className="field-label">{t('容器名称')}</span>
            <input className="input mono" required value={profile.containerName}
              onChange={(event) => update({ containerName: event.target.value })} />
          </label>}
          {hasSelectedContainer && <label className="field"><span className="field-label">{t('容器定位')}</span>
            <Dropdown aria-label={t('容器定位')} value={locator} onValueChange={setLocator}>
              {profile.containerId && <option value="instance">{t('固定容器实例')}</option>}
              {(currentContainer?.name || profile.containerName) && <option value="name">{t('跟踪同名容器')}</option>}
              {(currentContainer?.project && currentContainer.service || profile.composeProject && profile.composeService) &&
                <option value="compose">{t('跟踪 Compose 服务')}</option>}
            </Dropdown>
          </label>}
          <label className="field"><span className="field-label">{t('容器网络')}</span>
            <Dropdown aria-label={t('容器网络')} required={networks.length > 1} value={profile.dockerNetwork}
              onValueChange={(dockerNetwork) => update({ dockerNetwork })}>
              <option value="">{t('自动选择网络')}</option>
              {profile.dockerNetwork && !networks.some(({ name }) => name === profile.dockerNetwork) &&
                <option value={profile.dockerNetwork}>{profile.dockerNetwork}</option>}
              {networks.map(({ name, address }) => <option key={name} value={name}>{name}{address ? ' · ' + address : ''}</option>)}
            </Dropdown>
          </label>
          {(dockerError || networkError) && <p className="alert alert-error db-form-wide" role="alert">{dockerError || networkError}</p>}
        </>}
        {profile.transport !== 'unix' && <label className="field"><span className="field-label">{t('数据库端口')}</span>
          <input className="input mono" type="number" min={1} max={65535} required value={profile.port || ''}
            onChange={(event) => update({ port: Number(event.target.value) })} />
        </label>}
        <label className="field"><span className="field-label">{t('数据库用户名')}</span>
          <input className="input" required autoComplete="off" value={profile.username} onChange={(event) => update({ username: event.target.value })} />
        </label>
        <div className="field">
          <label className="field-label" htmlFor={passwordInputID}>{t('数据库密码')}</label>
          <div className="pw-field">
            <input id={passwordInputID} className="input" type={showPassword ? 'text' : 'password'} autoComplete="new-password"
              value={showPassword && !passwordEdited ? savedPassword : password}
              placeholder={initial.hasPassword && !passwordEdited ? '**********' : ''}
              onChange={(event) => {
                setPasswordEdited(true);
                setPassword(event.target.value);
                setSavedPassword('');
                setError('');
                setResult(undefined);
              }} />
            <PasswordToggle inputId={passwordInputID} visible={showPassword} onToggle={() => void togglePassword()} />
          </div>
        </div>
        <label className="field"><span className="field-label">{t(profile.engine === 'oracle' ? 'Oracle 服务名' : '初始数据库')}</span>
          <input className="input" value={profile.database} placeholder={profile.engine === 'postgres' ? 'postgres' : ''} required={profile.engine === 'oracle'}
            onChange={(event) => update({ database: event.target.value })} />
        </label>
        {profile.transport !== 'unix' && <>
          <label className="field"><span className="field-label">TLS</span>
            <Dropdown aria-label="TLS" value={profile.tlsMode} onValueChange={(tlsMode) => {
              const port = profile.engine === 'clickhouse' && [8123, 8443].includes(profile.port) ? (tlsMode === 'disabled' ? 8123 : 8443) : profile.port;
              update({ tlsMode, port });
            }}>
              <option value="disabled">{t('关闭')}</option>
              <option value="require">{t('要求加密')}</option>
              <option value="verify-full">{t('校验证书与主机名')}</option>
            </Dropdown>
          </label>
          {profile.tlsMode === 'verify-full' && <>
            <label className="field"><span className="field-label">{t('证书主机名')}</span>
              <input className="input mono" value={profile.tlsServerName} onChange={(event) => update({ tlsServerName: event.target.value })} />
            </label>
            <label className="field db-form-wide"><span className="field-label">{t('自定义根证书（PEM）')}</span>
              <textarea className="input mono" rows={3} value={profile.tlsRootCA} onChange={(event) => update({ tlsRootCA: event.target.value })} />
            </label>
          </>}
        </>}
        {profile.engine === 'doris' && <>
          <label className="field db-form-wide"><span className="field-label">{t('Doris 导入入口')}</span>
            <input className="input mono" value={profile.dorisHttpUrl} placeholder="http://doris-fe:8030"
              onChange={(event) => update({ dorisHttpUrl: event.target.value })} />
          </label>
          <label className="field db-form-wide"><span className="field-label">{t('允许的 Doris 导入节点')}</span>
            <textarea className="input mono" rows={2} value={profile.dorisBackendUrls} placeholder="http://doris-be:8040"
              onChange={(event) => update({ dorisBackendUrls: event.target.value })} />
          </label>
        </>}
        </>}
        <div className="db-form-wide db-profile-safety">
          <span className="field-label">{t('连接环境')}</span>
          <div className="db-environments" role="group" aria-label={t('连接环境')}>
            {[{ id: '', label: '未设置', color: '' }, ...databaseEnvironments].map(({ id, label, color }) =>
              <button key={id} type="button" aria-pressed={(profile.environment ?? '') === id}
                onClick={() => update({ environment: id })}>
                <i aria-hidden="true" style={color ? { color } : undefined} />{t(label)}
              </button>)}
          </div>
          <div className="db-write-options">
            <label><input type="checkbox" checked={!!profile.readOnly}
              onChange={event => update({ readOnly: event.target.checked })} />{t('只读连接')}</label>
          </div>
        </div>
      </fieldset>
      {error && <p ref={feedback} className="alert alert-error" role="alert">{error}</p>}
      {result && <p ref={feedback} className="db-status db-status-ok" role="status">
        {t('连接测试通过')}{result.version ? ` · ${result.version}` : ''}{result.database ? ` · ${result.database}` : ''}
      </p>}
      </div>
      <footer className="modal-footer db-form-actions">
        <button className="btn btn-ghost db-test-connection" type="button" disabled={!!busy || !liveWorkspaceId}
          title={!liveWorkspaceId ? t('连接 SSH 后可测试数据库') : undefined} onClick={() => void perform('test')}>
          {busy === 'test' ? t(profile.engine === 'duckdb' || profile.engine === 'clickhouse'
            ? '正在测试，首次使用时会下载组件…' : '正在测试…') : t('测试连接')}
        </button>
        <button className="btn btn-ghost" type="button" disabled={!!busy} onClick={onCancel}>{t('取消')}</button>
        <button className="btn" type="submit" disabled={!!busy || needsServer && servers?.length === 0}>{t('保存')}</button>
        <button className="btn btn-primary" type="button" disabled={!!busy || needsServer && servers?.length === 0} onClick={() => void perform('save', true)}>
          {busy === 'save' ? t('正在保存…') : t('保存并连接')}
        </button>
      </footer>
    </form>
  </PageDialog>;
}
