import { t } from '../i18n';
import type { ContextMenuItem, MenuShortcut } from '../components/ContextMenu';

const actions = [
  [
    { id: 'cd', label: '在当前终端进入此目录' },
    { id: 'newTerminal', label: '在此目录新建终端' },
  ],
  [
    { id: 'enterDirectory', label: '进入此目录' },
    { id: 'refresh', label: '刷新' },
    { id: 'createFile', label: '新建文件…' },
    { id: 'createFolder', label: '新建文件夹…' },
    { id: 'rename', label: '重命名…' },
    { id: 'chmod', label: '修改权限…' },
  ],
  [
    { id: 'copy', label: '复制' },
    { id: 'paste', label: '粘贴' },
    { id: 'copyName', label: '复制文件名' },
    { id: 'copyPath', label: '复制绝对路径' },
  ],
  [
    { id: 'uploadFile', label: '上传文件…' },
    { id: 'uploadFolder', label: '上传文件夹…' },
    { id: 'createSyncTask', label: '创建同步任务…' },
    { id: 'download', label: '下载到本机…' },
  ],
  [{ id: 'delete', label: '删除…' }],
] as const;

export type MenuAction = (typeof actions)[number][number]['id'];

const isMac = /Mac/.test(navigator.platform);
const modifier = isMac ? 'Meta' : 'Control';
const shortcuts: Partial<Record<MenuAction, MenuShortcut>> = {
  cd: { key: 'Enter', modifier },
  newTerminal: { key: 'Enter', modifier, shift: true },
  createFolder: { key: 'N', modifier, shift: true },
  rename: { key: 'F2' },
  refresh: { key: 'F5' },
  copy: { key: 'C', modifier },
  paste: { key: 'V', modifier },
  delete: isMac ? { key: 'Backspace', modifier } : { key: 'Delete' },
};

export function fileTreeMenuItems(
  { canPaste, hasTerminal, directory, entry, canCreateSyncTask }: {
    canPaste: boolean;
    hasTerminal: boolean;
    directory: boolean;
    entry: boolean;
    canCreateSyncTask?: boolean;
  },
  onAction: (action: MenuAction) => void,
): ContextMenuItem[][] {
  return actions.map((group) => group.flatMap(({ id, label }) => {
    if (!entry && (id === 'rename' || id === 'chmod' || id === 'copy' || id === 'copyName' || id === 'download' || id === 'delete')) return [];
    if (id === 'enterDirectory' && (!entry || !directory)) return [];
    if (id === 'createSyncTask' && (!directory || !canCreateSyncTask)) return [];
    return [{
      label: t(label),
      shortcut: shortcuts[id],
      danger: id === 'delete',
      disabled: (id === 'paste' && !canPaste) || (id === 'cd' && !hasTerminal),
      run: () => onAction(id),
    }];
  }));
}
