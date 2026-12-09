export interface Shortcut {
  id: string;
  name: string;
  command: string;
  group: string;
  note?: string;
}

export interface CommandLibrary {
  groups: string[];
  collapsedGroups: string[];
  shortcuts: Shortcut[];
  history: string[];
  historyCounts: Record<string, number>;
}

export const defaultGroup = '未分组';
const key = 'termferry.commands.v1';
const presetCommands = [
  'codex --yolo',
  'codex resume --yolo',
  'docker compose down',
  'docker compose up -d',
];
const dockerCleanupPresets = [
  {
    command: 'docker system prune -a -f',
    note: '清理已停止的容器、未使用的网络、所有未被容器使用的镜像和未使用的构建缓存。-f 跳过确认，保留数据卷。',
  },
  {
    command: 'docker system prune -f',
    note: '清理已停止的容器、未使用的网络、悬空镜像和未使用的构建缓存。-f 跳过确认，保留数据卷。',
  },
];

export function commandText(command: string): string {
  return command.replace(/[\r\n]+$/, '');
}

function addPresetShortcuts(shortcuts: Shortcut[], includeOriginal = true): Shortcut[] {
  const originals = presetCommands.map((command) => ({ command, note: undefined }));
  const definitions = includeOriginal ? [...originals, ...dockerCleanupPresets] : dockerCleanupPresets;
  const existing = new Set(shortcuts.map(({ command }) => commandText(command)));
  const presets = definitions.filter(({ command }) => !existing.has(command)).map(({ command, note }) => ({
    id: 'preset:' + command,
    name: command,
    command,
    group: defaultGroup,
    note,
  }));
  const updated = shortcuts.map((shortcut) => {
    const preset = dockerCleanupPresets.find(({ command }) => command === commandText(shortcut.command));
    return preset && shortcut.note === undefined ? { ...shortcut, note: preset.note } : shortcut;
  });
  return [...updated, ...presets];
}

export function readCommandLibrary(): CommandLibrary {
  try {
    const value = JSON.parse(localStorage.getItem(key) ?? 'null');
    if (value && Array.isArray(value.shortcuts) && value.history && typeof value.history === 'object') {
      const savedGroups = Array.isArray(value.groups)
        ? value.groups.filter((group: unknown): group is string => typeof group === 'string')
        : [];
      const shortcuts: Shortcut[] = value.shortcuts.map((item: Shortcut) => ({
        ...item, group: item.group?.trim() || defaultGroup,
      }));
      const groups = [...new Set([...savedGroups, ...shortcuts.map(({ group }) => group)])]
        .filter((group) => group && group !== defaultGroup);
      const collapsedGroups = Array.isArray(value.collapsedGroups)
        ? [...groups, defaultGroup].filter((group) => value.collapsedGroups.includes(group))
        : [];
      const entries: unknown[] = Array.isArray(value.history) ? value.history : Object.values(value.history).flat();
      const seen = new Set<string>();
      const historyCounts: Record<string, number> = Object.create(null);
      const history = entries.filter((command): command is string => {
        if (typeof command !== 'string') return false;
        const text = commandText(command);
        const count = value.historyCounts?.[text];
        historyCounts[text] = Number.isSafeInteger(count) && count > 0 ? count : 1;
        if (seen.has(text)) return false;
        seen.add(text);
        return true;
      });
      return {
        groups,
        collapsedGroups,
        shortcuts: value.dockerCleanupPresetsAdded ? shortcuts : addPresetShortcuts(shortcuts, !value.defaultShortcutsAdded),
        history,
        historyCounts,
      };
    }
  } catch {
    // 即使本地存储不可用，也可以在本次运行中使用命令库。
  }
  return { groups: [], collapsedGroups: [], shortcuts: addPresetShortcuts([]), history: [], historyCounts: {} };
}

export function saveCommandLibrary(library: CommandLibrary) {
  localStorage.setItem(key, JSON.stringify({ ...library, defaultShortcutsAdded: true, dockerCleanupPresetsAdded: true }));
}

export function commandRunsOnSend(command: string): boolean {
  return /[\r\n]$/.test(command);
}

export function recordCommand(library: CommandLibrary, command: string): CommandLibrary {
  const text = commandText(command);
  if (!text.trim()) return library;
  return {
    ...library,
    history: [text + '\n', ...library.history.filter((entry) => commandText(entry) !== text)],
    historyCounts: { ...library.historyCounts, [text]: commandUsage(library.historyCounts, text) + 1 },
  };
}

export function commandUsage(counts: CommandLibrary['historyCounts'], command: string): number {
  return Object.prototype.hasOwnProperty.call(counts, command) ? counts[command] : 0;
}

export function addShortcut(library: CommandLibrary, command: string): CommandLibrary {
  if (library.shortcuts.some((item) => item.command === command)) return library;
  return { ...library, shortcuts: [
    ...library.shortcuts,
    { id: crypto.randomUUID(), name: command.trim(), command, group: defaultGroup },
  ] };
}
