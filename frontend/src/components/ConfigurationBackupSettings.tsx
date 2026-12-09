import React, { useRef, useState } from 'react';
import {
  GetConfigurationBackup, ImportConfigurationBackup, PickLocalFile, PickSavePath,
  ReadConfigurationBackup, SaveConfigurationBackup,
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
  contents: string;
  servers: number;
  groups: number;
  tasks: number;
  local: LocalConfiguration;
}

const favoritesKey = 'termferry.file-tree-favorites.';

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
  const shortcutGroups = value.shortcutGroups.filter((group: unknown): group is string => typeof group === 'string');
  const shortcuts = value.shortcuts.filter((shortcut: Partial<PortableShortcut> | null): shortcut is PortableShortcut =>
    typeof shortcut?.name === 'string' && typeof shortcut.command === 'string' &&
    Boolean(shortcut.command.trim()) && typeof shortcut.group === 'string');
  const favorites = Object.fromEntries(Object.entries(value.favorites).map(([id, paths]) => [id, pathsFrom(paths)]));
  return {
    contents, servers: value.servers.length, groups: value.groups.length, tasks: value.tasks.length,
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

function mergeFavorites(serverIds: Record<string, string>, favorites: LocalConfiguration['favorites']) {
  for (const [oldId, paths] of Object.entries(favorites)) {
    const id = Object.prototype.hasOwnProperty.call(serverIds, oldId) ? serverIds[oldId] : undefined;
    if (!id || !paths.length) continue;
    const existing = readFavorites([id])[id] ?? [];
    const merged = [...new Set([...existing, ...paths])];
    const key = favoritesKey + id;
    localStorage.setItem(key, JSON.stringify(merged));
    window.dispatchEvent(new CustomEvent('termferry:directory-favorites', { detail: { key, paths: merged } }));
  }
}

export default function ConfigurationBackupSettings({ commandLibrary, onCommandLibraryChange, onImported }: Props) {
  const dialog = useRef<HTMLDialogElement>(null);
  const inFlight = useRef(false);
  const [busy, setBusy] = useState(false);
  const [preview, setPreview] = useState<Preview>();
  const [error, setError] = useState('');
  const [status, setStatus] = useState('');

  React.useEffect(() => {
    if (preview && dialog.current && !dialog.current.open) dialog.current.showModal();
  }, [preview]);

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
    await SaveConfigurationBackup(path, JSON.stringify({ ...backup, ...local }, null, 2));
    setStatus(t("配置备份已导出"));
  }

  async function selectBackup() {
    const path = await PickLocalFile(t("选择配置备份"));
    if (!path) return;
    setPreview(parseBackup(await ReadConfigurationBackup(path)));
  }

  async function importBackup(backup: Preview) {
    const result = await ImportConfigurationBackup(backup.contents);
    onCommandLibraryChange((current) => mergeShortcuts(current, backup.local));
    setPreview(undefined);
    try {
      mergeFavorites(result.serverIds, backup.local.favorites);
    } catch (err) {
      setError(diagnostic(err));
    }
    await onImported();
    setStatus(t("已新增 {0} 台服务器、{1} 个同步任务，跳过 {2} 条服务器或任务记录。", result.servers, result.tasks, result.skipped));
  }

  return (
    <section className="settings-card" aria-labelledby="configuration-backup-title">
      <div className="settings-heading configuration-backup-heading">
        <div>
          <h2 id="configuration-backup-title">{t("配置备份与迁移")}</h2>
          <p>{t("迁移服务器、分组、收藏目录、快捷命令和同步任务。密码、私钥及 API 密钥需要重新配置。")}</p>
        </div>
        <div className="configuration-backup-actions">
          <button type="button" className="btn btn-ghost" disabled={busy} onClick={() => void run(exportBackup)}>{t("导出配置备份")}</button>
          <button type="button" className="btn btn-ghost" disabled={busy} onClick={() => void run(selectBackup)}>{t("导入配置备份")}</button>
        </div>
      </div>
      {!preview && error && <p className="settings-save-error" role="alert">{error}</p>}
      {status && <p className="tone-ok" role="status">{status}</p>}
      {preview && (
        <dialog ref={dialog} className="file-action-dialog configuration-backup-dialog" aria-labelledby="configuration-preview-title"
          onCancel={(event) => { event.preventDefault(); if (!busy) setPreview(undefined); }}>
          <header className="modal-head"><h2 id="configuration-preview-title">{t("预览配置备份")}</h2></header>
          <div className="modal-body">
            <p>{t("导入将合并配置，保留已有条目。")}</p>
            <dl className="configuration-backup-summary">
              {[
                [t("服务器"), preview.servers], [t("服务器分组"), preview.groups],
                [t("快捷命令"), preview.local.shortcuts.length], [t("收藏目录"), Object.values(preview.local.favorites).flat().length],
                [t("同步任务"), preview.tasks],
              ].map(([label, count]) => <div key={label}><dt>{label}</dt><dd>{count}</dd></div>)}
            </dl>
            {error && <p className="settings-save-error" role="alert">{error}</p>}
            <footer className="modal-footer">
              <button type="button" className="btn btn-ghost" disabled={busy} onClick={() => setPreview(undefined)}>{t("取消")}</button>
              <button type="button" className="btn btn-primary" disabled={busy} onClick={() => void run(() => importBackup(preview))}>{t("确认导入")}</button>
            </footer>
          </div>
        </dialog>
      )}
    </section>
  );
}
