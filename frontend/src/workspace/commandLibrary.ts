export interface Shortcut {
  id: string;
  name: string;
  command: string;
  group: string;
}

export interface CommandLibrary {
  groups: string[];
  collapsedGroups: string[];
  shortcuts: Shortcut[];
  history: string[];
}

export const defaultGroup = '未分组';
const key = 'termferry.commands.v1';

function commandText(command: string): string {
  return command.replace(/[\r\n]+$/, '');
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
      const history = entries.filter((command): command is string => {
        if (typeof command !== 'string') return false;
        const text = commandText(command);
        if (seen.has(text)) return false;
        seen.add(text);
        return true;
      });
      return { groups, collapsedGroups, shortcuts, history };
    }
  } catch {
    // 即使本地存储不可用，也可以在本次运行中使用命令库。
  }
  return { groups: [], collapsedGroups: [], shortcuts: [], history: [] };
}

export function saveCommandLibrary(library: CommandLibrary) {
  localStorage.setItem(key, JSON.stringify(library));
}

export function commandRunsOnSend(command: string): boolean {
  return /[\r\n]$/.test(command);
}

export function recordCommand(library: CommandLibrary, command: string): CommandLibrary {
  const text = commandText(command);
  if (!text.trim()) return library;
  return { ...library, history: [text + '\n', ...library.history.filter((entry) => commandText(entry) !== text)] };
}

export function addShortcut(library: CommandLibrary, command: string): CommandLibrary {
  if (library.shortcuts.some((item) => item.command === command)) return library;
  return { ...library, shortcuts: [
    ...library.shortcuts,
    { id: crypto.randomUUID(), name: command.trim(), command, group: defaultGroup },
  ] };
}
