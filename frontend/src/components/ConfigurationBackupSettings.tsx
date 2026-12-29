import PageDialog from './PageDialog';
import React, { useRef, useState } from 'react';
import {
  GetConfigurationBackup, ImportConfigurationSections, PickLocalFile, PickSavePath,
  ReadConfigurationBackup, SaveConfigurationBackup,
  SaveEncryptedConfiguration, PreviewEncryptedConfiguration, ImportEncryptedConfiguration,
} from '../../wailsjs/go/main/App';
import { diagnostic, t } from '../i18n';
import { commandText, defaultGroup } from '../workspace/commandLibrary';
import type { CommandLibrary } from '../workspace/commandLibrary';
import './configurationBackup.css';

interface Props {
  commandLibrary: CommandLibrary;
  onCommandLibraryChange(update: (current: CommandLibrary) => CommandLibrary): void;
  onImported(): Promise<unknown>;
}

interface PortableShortcut {
  name: string;
  command: string;
  group: string;
}

interface LocalConfiguration {
  shortcutGroups: string[];
  shortcuts: PortableShortcut[];
  favorites: Record<string, string[]>;
}

interface Preview {
  passwordCount?: number;
  proxies: number;
  needsProxyLogin: boolean;
  jumpChains: number;
  routes: { alias: string; proxy: string; disabled: boolean; hops: string[]; credential: string }[];
  scripts: { alias: string; script: string }[];
  contents: string;
  servers: number;
  groups: number;
  tasks: number;
  local: LocalConfiguration;
  validShortcuts: boolean;
  validFavorites: boolean;
}

const favoritesKey = 'termferry.file-tree-favorites.';
const allSections = { servers: true, groups: true, shortcuts: true, favorites: true, tasks: true };

function pathsFrom(value: unknown): string[] {
  return Array.isArray(value) ? value.filter((path): path is string =>
    typeof path === 'string' && Boolean(path.trim()) && !path.includes('\0')) : [];
}

function readFavorites(serverIds: string[]) {
  const favorites: Record<string, string[]> = Object.create(null);
  for (const id of serverIds) {
    try {
      const paths = pathsFrom(JSON.parse(localStorage.getItem(favoritesKey + id) ?? '[]'));
      if (paths.length) favorites[id] = paths;
    } catch {
      // Corrupt or unavailable local data does not prevent export of the remaining settings.
    }
  }
  return favorites;
}

function parseBackup(contents: string): Preview {
  const value = JSON.parse(contents);
  if (value?.version !== 1) throw new Error(t("不支持此配置备份版本"));
  if (!Array.isArray(value.servers) || !Array.isArray(value.groups) || !Array.isArray(value.tasks) ||
      !Array.isArray(value.shortcutGroups) || !Array.isArray(value.shortcuts) ||
      !value.favorites || typeof value.favorites !== 'object' || Array.isArray(value.favorites)) {
    throw new Error(t("无效的配置备份文件"));
  }
  const servers: Record<string, unknown>[] = value.servers;
  if (servers.some(server => !server || typeof server !== 'object')) throw new Error(t("无效的配置备份文件"));
  const shortcutGroups = value.shortcutGroups.filter((group: unknown): group is string => typeof group === 'string');
  const shortcuts = value.shortcuts.filter((shortcut: Partial<PortableShortcut> | null): shortcut is PortableShortcut =>
    typeof shortcut?.name === 'string' && typeof shortcut.command === 'string' &&
    Boolean(shortcut.command.trim()) && typeof shortcut.group === 'string');
  const favorites = Object.fromEntries(Object.entries(value.favorites).map(([id, paths]) => [id, pathsFrom(paths)]));
  const aliases = new Map(servers.map(server => [server.id, String(server.alias)]));
  const routes = servers.flatMap(server => {
    const proxy = typeof server.proxyUrl === 'string' ? server.proxyUrl : '';
    if (proxy.includes('@')) throw new Error(t("备份包含无效的代理设置"));
    const hops = Array.isArray(server.jumpIds) ? server.jumpIds.map(id => aliases.get(id) ?? '?') : [];
    const credential = server.authMode === 'credential' ? aliases.get(server.credentialServerId) ?? '?' : '';
    return proxy || hops.length || credential
      ? [{ alias: String(server.alias), proxy, disabled: server.proxyDisabled === true, hops, credential }] : [];
  });
  const validShortcuts = shortcutGroups.length === value.shortcutGroups.length && shortcuts.length === value.shortcuts.length;
  const validFavorites = Object.entries(value.favorites).every(([id, paths]) =>
      aliases.has(id) && Array.isArray(paths) && paths.length === favorites[id].length);
  return {
    routes, proxies: routes.filter(route => route.proxy).length,
    needsProxyLogin: servers.some(server => server.proxyAuth === true),
    jumpChains: routes.filter(route => route.hops.length).length,
    scripts: servers.flatMap(server => typeof server.startupScript === 'string' && server.startupScript.trim()
      ? [{ alias: String(server.alias), script: server.startupScript }] : []),
    validShortcuts, validFavorites, contents, servers: value.servers.length, groups: value.groups.length, tasks: value.tasks.length,
    local: { shortcutGroups, shortcuts, favorites },
  };
}

function mergeShortcuts(current: CommandLibrary, imported: LocalConfiguration): CommandLibrary {
  const seen = new Set(current.shortcuts.map((shortcut) => commandText(shortcut.command)));
  const added = imported.shortcuts.flatMap(({ name, command, group }) => {
    const key = commandText(command);
    if (seen.has(key)) return [];
    seen.add(key);
    return [{ name, command, group: group.trim() || defaultGroup, id: crypto.randomUUID() }];
  });
  const groups = [...new Set([...current.groups, ...imported.shortcutGroups, ...added.map(({ group }) => group)]
    .map((group) => group.trim()).filter((group) => group && group !== defaultGroup))];
  return { ...current, shortcuts: [...current.shortcuts, ...added], groups };
}

function mergeFavorites(serverIds: Record<string, string>, favorites: LocalConfiguration['favorites'], replace: boolean) {
  const updated = new Map<string, string[]>();
  if (replace) {
    for (const key of Object.keys(localStorage)) {
      if (key.startsWith(favoritesKey)) updated.set(key, []);
    }
  }
  for (const [oldId, paths] of Object.entries(favorites)) {
    const id = Object.prototype.hasOwnProperty.call(serverIds, oldId) ? serverIds[oldId] : undefined;
    if (!id || !paths.length) continue;
    const key = favoritesKey + id;
    const existing = updated.get(key) ?? (replace ? [] : readFavorites([id])[id] ?? []);
    updated.set(key, [...new Set([...existing, ...paths])]);
  }
  for (const [key, paths] of updated) {
    if (paths.length) localStorage.setItem(key, JSON.stringify(paths));
    else localStorage.removeItem(key);
    window.dispatchEvent(new CustomEvent('termferry:directory-favorites', { detail: { key, paths } }));
  }
}

export default function ConfigurationBackupSettings({ commandLibrary, onCommandLibraryChange, onImported }: Props) {
  const inFlight = useRef(false);
  const [busy, setBusy] = useState(false);
  const [preview, setPreview] = useState<Preview>();
  const [replace, setReplace] = useState(false);
  const [sections, setSections] = useState(allSections);
  const [error, setError] = useState('');
  const [status, setStatus] = useState('');

  const [mode, setMode] = useState<'export' | 'unlock'>();
  const [encrypted, setEncrypted] = useState('');
  const [includePasswords, setIncludePasswords] = useState(true);
  const [passphrase, setPassphrase] = useState('');
  const [repeat, setRepeat] = useState('');

  function resetDialog() {
    setMode(undefined);
    setPreview(undefined);
    setEncrypted('');
    setPassphrase('');
    setRepeat('');
    setError('');
    setIncludePasswords(true);
  }

  async function run(action: () => Promise<void>) {
    if (inFlight.current) return;
    inFlight.current = true;
    setBusy(true);
    setError('');
    setStatus('');
    try {
      await action();
    } catch (err) {
      setError(diagnostic(err));
    } finally {
      inFlight.current = false;
      setBusy(false);
    }
  }

  async function exportBackup() {
    const path = await PickSavePath('termferry-configuration.json', t("导出配置备份"));
    if (!path) return;
    const backup = await GetConfigurationBackup();
    const local: LocalConfiguration = {
      shortcutGroups: commandLibrary.groups,
      shortcuts: commandLibrary.shortcuts.map(({ name, command, group }) => ({ name, command, group })),
      favorites: readFavorites(backup.servers.map(({ id }) => id)),
    };
    if (includePasswords) await SaveEncryptedConfiguration(path, JSON.stringify(local), passphrase);
    else await SaveConfigurationBackup(path, JSON.stringify({ ...backup, ...local }, null, 2));
    resetDialog();
    setStatus(t("配置备份已导出"));
  }

  async function selectBackup() {
    const path = await PickLocalFile(t("选择配置备份"));
    if (!path) return;
    setReplace(false);
    setSections(allSections);
    const contents = await ReadConfigurationBackup(path);
    if (JSON.parse(contents)?.version === 2) {
      setEncrypted(contents);
      setMode('unlock');
    } else setPreview(parseBackup(contents));
  }

  async function unlockBackup() {
    const contents = await PreviewEncryptedConfiguration(encrypted, passphrase);
    setPreview({ ...parseBackup(contents), passwordCount: JSON.parse(contents).passwordCount });
    setMode(undefined);
  }

  async function importBackup(backup: Preview) {
    if (replace && (sections.shortcuts && !backup.validShortcuts || sections.favorites && !backup.validFavorites)) {
      throw new Error(t("无效的配置备份文件"));
    }
    const { servers, groups, tasks } = sections;
    const selection = { servers, groups, tasks };
    const result = encrypted
      ? await ImportEncryptedConfiguration(encrypted, passphrase, selection, replace, includePasswords && servers)
      : await ImportConfigurationSections(backup.contents, selection, replace);
    resetDialog();
    if (sections.shortcuts) {
      onCommandLibraryChange((current) => mergeShortcuts(
        replace ? { ...current, shortcuts: [], groups: [], collapsedGroups: [] } : current, backup.local));
    }
    const warnings: string[] = [];
    try {
      if (sections.favorites) mergeFavorites(result.serverIds, backup.local.favorites, replace);
    } catch (err) {
      warnings.push(t("配置已导入，但保存收藏目录失败。") + ' ' + diagnostic(err));
    }
    if (result.credentialCleanupFailures) {
      warnings.push(t("配置已替换，但有 {0} 台旧服务器的本地凭据未能移除。", result.credentialCleanupFailures));
    }
    setError(warnings.join(' '));
    const summary = [
      t("所选配置已导入。"),
      sections.servers && t("导入 {0} 台服务器。", result.servers),
      result.passwords > 0 && t("恢复 {0} 个密码。", result.passwords),
      sections.tasks && t("导入 {0} 个同步任务。", result.tasks),
      result.skipped > 0 && t("跳过 {0} 条服务器或同步任务记录。", result.skipped),
    ].filter(Boolean).join(' ');
    setStatus(result.tasksNeedingLocalPath
      ? summary + ' ' + t("请在同步任务中为 {0} 个任务重新指定本机目录。", result.tasksNeedingLocalPath)
      : summary);
    await onImported();
  }

  return (
    <section className="settings-card" aria-labelledby="configuration-backup-title">
      <div className="settings-heading configuration-backup-heading">
        <div>
          <h2 id="configuration-backup-title">{t("配置备份与迁移")}</h2>
          <p>{t("服务器备份包含连接设置、初始化脚本、跳板机和代理。也可迁移分组、收藏目录、快捷命令和同步任务。私钥及 API 密钥需另行配置。")}</p>
        </div>
        <div className="configuration-backup-actions">
          <button type="button" className="btn btn-ghost" disabled={busy} onClick={() => { resetDialog(); setStatus(''); setMode('export'); }}>{t("导出配置备份")}</button>
          <button type="button" className="btn btn-ghost" disabled={busy} onClick={() => void run(selectBackup)}>{t("导入配置备份")}</button>
        </div>
      </div>
      {!preview && !mode && error && <p className="settings-save-error" role="alert">{error}</p>}
      {status && <p className="tone-ok" role="status">{status}</p>}
      {mode && (
        <PageDialog className="file-action-dialog configuration-backup-dialog" aria-labelledby="backup-title"
          onCancel={(event) => { event.preventDefault(); if (!busy) resetDialog(); }}>
          <header className="modal-head"><h2 id="backup-title">{mode === 'export' ? t("导出配置备份") : t("解锁配置备份")}</h2></header>
          <form className="modal-body backup-passphrase" onSubmit={(event) => {
            event.preventDefault();
            void run(mode === 'export' ? exportBackup : unlockBackup);
          }}>
            {mode === 'export' && <label className="checkbox-inline">
              <input type="checkbox" checked={includePasswords} disabled={busy} onChange={event => {
                setIncludePasswords(event.target.checked);
                setError('');
              }} />
              {t("加密备份，包含主机备注、登录密码、代理凭据和数据库密码")}
            </label>}
            {includePasswords ? <>
              <p>{mode === 'export' ? t("整个备份将加密。口令至少 8 个字符，遗忘后无法恢复。") : t("输入导出时设置的备份口令以预览内容。")}</p>
              <label>{t("备份口令")}
                <input type="password" autoFocus autoComplete="off" value={passphrase} disabled={busy} onChange={event => setPassphrase(event.target.value)} />
              </label>
              {mode === 'export' && <>
                <label>{t("确认备份口令")}
                  <input type="password" autoComplete="off" value={repeat} disabled={busy} onChange={event => setRepeat(event.target.value)} />
                </label>
                {repeat && repeat !== passphrase && <p className="settings-save-error">{t("两次输入的口令不一致")}</p>}
              </>}
            </> : <p>{t("明文 JSON 不含主机备注和已保存的凭据，但会包含初始化脚本。若脚本含敏感信息，请使用加密备份。")}</p>}
            {error && <p className="settings-save-error" role="alert">{error}</p>}
            <footer className="modal-footer">
              <button type="button" className="btn btn-ghost" disabled={busy} onClick={resetDialog}>{t("取消")}</button>
              <button type="submit" className="btn btn-primary" disabled={busy || (includePasswords && (!passphrase ||
                (mode === 'export' && (Array.from(passphrase.trim()).length < 8 || repeat !== passphrase))))}>
                {mode === 'export' ? t("导出配置备份") : t("解锁配置备份")}
              </button>
            </footer>
          </form>
        </PageDialog>
      )}
      {preview && (
        <PageDialog className="file-action-dialog configuration-backup-dialog" aria-labelledby="configuration-preview-title"
          onCancel={(event) => { event.preventDefault(); if (!busy) resetDialog(); }}>
          <header className="modal-head"><h2 id="configuration-preview-title">{t("预览配置备份")}</h2></header>
          <div className="modal-body">
            <label className="checkbox-inline">
              <input type="checkbox" checked={replace} disabled={busy} onChange={(event) => {
                setReplace(event.target.checked);
                setError('');
              }} />
              {t("替换本机配置")}
            </label>
            <p className={replace ? 'settings-save-error' : undefined}>{replace
              ? t("将用备份替换勾选类别的本机配置。") + (sections.servers ? ' ' +
                t("旧服务器的密码和密钥绑定将移除，已管理的私钥仍可重新绑定。") : '')
              : t("导入将合并配置，保留已有条目。")}</p>
            {sections.servers && preview.servers > 0 && <>
              <p>{t("代理 {0} 台 · 跳板机链路 {1} 条 · 初始化脚本 {2} 个", preview.proxies, preview.jumpChains, preview.scripts.length)}</p>
              {preview.routes.length > 0 && <details className="backup-details">
                <summary>{t("核对代理、跳板机顺序和登录凭证来源")}</summary>
                {preview.routes.map(({alias, proxy, disabled, hops, credential}, index) => <div key={index}>
                  <strong>{alias}</strong>
                  {proxy && <div>{t("代理设置")} · {proxy} {disabled && t("（已禁用）")}</div>}
                  {hops.length > 0 && <div>{t("跳板机")} · {hops.join(' → ')}</div>}
                  {credential && <div>{t("登录凭证")} · {credential}</div>}
                </div>)}
              </details>}
              {preview.needsProxyLogin && (!encrypted || !includePasswords) &&
                <p>{t("未恢复代理凭据时，请在代理设置中重新填写账号和密码。")}</p>}
              {preview.scripts.length > 0 && <details className="backup-details">
                <summary>{t("初始化脚本会在新建终端时自动执行。请核对脚本，仅导入可信备份。")}</summary>
                {preview.scripts.map(({alias, script}, index) => <div key={index}>
                  <strong>{alias}</strong><pre>{script}</pre>
                </div>)}
              </details>}
            </>}
            <div className="configuration-backup-summary">
              {([
                ['servers', t("服务器"), preview.servers], ['groups', t("服务器分组"), preview.groups],
                ['shortcuts', t("快捷命令"), preview.local.shortcuts.length], ['favorites', t("收藏目录"), Object.values(preview.local.favorites).flat().length],
                ['tasks', t("同步任务"), preview.tasks],
              ] as const).map(([key, label, count]) => (
                <label key={key} className="checkbox-inline">
                  <input type="checkbox" checked={sections[key]} disabled={busy} onChange={(event) => {
                    setSections({ ...sections, [key]: event.target.checked });
                    setError('');
                  }} />
                  {label}
                  <span className="configuration-backup-count">{count}</span>
                </label>
              ))}
              {encrypted && <label className="checkbox-inline">
                <input type="checkbox" disabled={busy || !sections.servers} checked={sections.servers && includePasswords}
                  onChange={event => setIncludePasswords(event.target.checked)} />
                {t("随服务器恢复登录密码、代理凭据和数据库密码")}
                <span className="configuration-backup-count">{preview.passwordCount}</span>
              </label>}
            </div>
            {error && <p className="settings-save-error" role="alert">{error}</p>}
            <footer className="modal-footer">
              <button type="button" className="btn btn-ghost" disabled={busy} onClick={resetDialog}>{t("取消")}</button>
              <button type="button" className={replace ? "btn btn-danger" : "btn btn-primary"} disabled={busy || !Object.values(sections).some(Boolean)} onClick={() => void run(() => importBackup(preview))}>{replace ? t("确认替换并导入") : t("确认导入")}</button>
            </footer>
          </div>
        </PageDialog>
      )}
    </section>
  );
}
