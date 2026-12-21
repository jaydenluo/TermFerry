import { currentLanguage, t } from '../i18n';
import Dropdown from '../components/Dropdown';
import { copyMenuText, useContextMenu } from '../components/ContextMenu';
import React, { useEffect, useId, useRef, useState } from 'react';
import { commandRunsOnSend, commandText, commandUsage, defaultGroup } from './commandLibrary';
import type { CommandLibrary, Shortcut } from './commandLibrary';

const compactHistoryCount = new Intl.NumberFormat('en', { notation: 'compact', maximumFractionDigits: 1 });

function formatHistoryCount(count: number) {
  if (count < 100) return String(count);
  if (count < 1000) return `${Math.round(count / 100) / 10}K`;
  return compactHistoryCount.format(count);
}

interface Props {
  shortcuts: Shortcut[];
  groups: string[];
  collapsedGroups: string[];
  history: string[];
  historyCounts: CommandLibrary['historyCounts'];
  canSend: boolean;
  onSelect(command: string): void;
  onPasteToInput(command: string): void;
  onSave(shortcut: Shortcut): void;
  onDelete(id: string): void;
  onAddHistory(command: string): void;
  onDeleteHistory(command: string): void;
  onClearHistory(): void;
  onChange(update: (current: CommandLibrary) => CommandLibrary): void;
  view: 'shortcuts' | 'history';
}

const commandIcons = {
  chevron: 'm9 6 6 6-6 6',
  add: 'M12 5v14M5 12h14',
  check: 'm5 12 4 4L19 6',
  close: 'm6 6 12 12M18 6 6 18',
  folder: 'M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2Z',
  run: 'M12 22a10 10 0 1 0 0-20 10 10 0 0 0 0 20ZM10 8l6 4-6 4Z',
  terminal: 'M3 5h18v14H3zM7 9l3 3-3 3m6 0h4',
  copy: 'M8 4h12v15M4 7h12v14H4z',
  input: 'M3 5h18v14H3zM8 9v6m3 0h6',
  edit: 'm4 16-1 5 5-1L20 8l-4-4ZM14 6l4 4',
  delete: 'M4 6h16M9 6V3h6v3M6 6l1 15h10l1-15M10 10v7m4-7v7',
};

function commandIcon(icon: keyof typeof commandIcons) {
  return <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" aria-hidden="true"
    strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round"><path d={commandIcons[icon]} /></svg>;
}

function CommandDialog({ title, groupDialog = false, onClose, children }: {
  title: string;
  groupDialog?: boolean;
  onClose(): void;
  children: React.ReactNode;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const titleId = useId();

  useEffect(() => {
    const element = dialog.current;
    element?.showModal();
    return () => element?.close();
  }, []);

  return (
    <dialog ref={dialog} className={`modal command-dialog${groupDialog ? ' command-group-dialog' : ''}`} aria-labelledby={titleId}
      onCancel={(event) => { event.preventDefault(); onClose(); }}>
      <header className="modal-head">
        <div className="command-dialog-heading">
          {groupDialog && <span className="command-group-heading-icon">{commandIcon('folder')}</span>}
          <h2 className="modal-title" id={titleId}>{title}</h2>
        </div>
        {groupDialog && (
          <button type="button" className="icon-btn command-group-close" aria-label={t("关闭")} title={t("关闭")} onClick={onClose}>
            {commandIcon('close')}
          </button>
        )}
      </header>
      <div className="modal-body">{children}</div>
    </dialog>
  );
}

export default function CommandLibraryPanel(p: Props) {
  const openContextMenu = useContextMenu();
  const { view } = p;
  const [filter, setFilter] = useState('');
  const [editing, setEditing] = useState<Shortcut>();
  const [managing, setManaging] = useState(false);
  const [renaming, setRenaming] = useState<string>();
  const [groupName, setGroupName] = useState('');
  const [groupError, setGroupError] = useState('');
  const groupInputId = useId();
  const [draggedCommandId, setDraggedCommandId] = useState<string>();
  const [dropTarget, setDropTarget] = useState<{ id: string; position: 'before' | 'after' | 'inside' }>();
  const query = filter.trim().toLowerCase();
  const namedGroups = [...p.groups].sort((left, right) => left.localeCompare(right, currentLanguage(), { numeric: true }));
  const groups = [...namedGroups, defaultGroup];
  const groupLabel = (group: string) => group === defaultGroup ? t(defaultGroup) : group;
  const history = p.history.filter((command) => command.toLowerCase().includes(query));
  const shortcuts = p.shortcuts.filter((item) =>
    [item.name, item.command, item.group, t(item.note ?? '')].some((value) => value.toLowerCase().includes(query)));

  const editGroup = (group?: string) => {
    setRenaming(group);
    setGroupName(group ?? '');
    setGroupError('');
  };

  const changeGroup = (previous: string, next?: string) => {
    p.onChange((current) => {
      if (!current.groups.includes(previous) || (next && current.groups.includes(next))) return current;
      return {
        ...current,
        groups: next ? current.groups.map((group) => group === previous ? next : group)
          : current.groups.filter((group) => group !== previous),
        collapsedGroups: next
          ? current.collapsedGroups.map((group) => group === previous ? next : group)
          : current.collapsedGroups.filter((group) => group !== previous),
        shortcuts: current.shortcuts.map((item) => item.group === previous ? { ...item, group: next ?? defaultGroup } : item),
      };
    });
    editGroup();
  };

  const saveGroup = (event: React.FormEvent) => {
    event.preventDefault();
    const name = groupName.trim();
    if (!name) return;
    if (name === renaming) {
      editGroup();
      return;
    }
    if (groups.includes(name)) {
      setGroupError(t("分组名称已存在"));
      return;
    }
    if (renaming) changeGroup(renaming, name);
    else {
      p.onChange((current) => current.groups.includes(name) ? current : { ...current, groups: [...current.groups, name] });
      editGroup();
    }
  };

  const stopDragging = () => {
    setDraggedCommandId(undefined);
    setDropTarget(undefined);
  };

  const startDragging = (event: React.DragEvent<HTMLLIElement>, id: string) => {
    const row = event.currentTarget;
    const bounds = row.getBoundingClientRect();
    event.dataTransfer.effectAllowed = 'move';
    event.dataTransfer.setData('application/x-termferry-shortcut', id);
    event.dataTransfer.setDragImage(row, event.clientX - bounds.left, event.clientY - bounds.top);
    setDraggedCommandId(id);
  };

  const dragPosition = (event: React.DragEvent) => {
    const bounds = event.currentTarget.getBoundingClientRect();
    return event.clientY < bounds.top + bounds.height / 2 ? 'before' : 'after';
  };

  const showDropTarget = (event: React.DragEvent, id: string, position: 'before' | 'after' | 'inside') => {
    if (!draggedCommandId) return;
    event.preventDefault();
    event.dataTransfer.dropEffect = 'move';
    setDropTarget((current) => current?.id === id && current.position === position ? current : { id, position });
  };

  const clearDropTarget = (event: React.DragEvent) => {
    if (event.relatedTarget instanceof Node && event.currentTarget.contains(event.relatedTarget)) return;
    setDropTarget(undefined);
  };

  const moveShortcut = (event: React.DragEvent, group: string, targetId?: string) => {
    const sourceId = draggedCommandId;
    if (!sourceId || sourceId === targetId) return;
    event.preventDefault();
    const after = dragPosition(event) === 'after';
    p.onChange((current) => {
      if (group !== defaultGroup && !current.groups.includes(group)) return current;
      const item = current.shortcuts.find(({ id }) => id === sourceId);
      if (!item) return current;
      const shortcuts = current.shortcuts.filter(({ id }) => id !== sourceId);
      const index = targetId ? shortcuts.findIndex(({ id, group: itemGroup }) => id === targetId && itemGroup === group) : -1;
      shortcuts.splice(index < 0 ? shortcuts.length : index + Number(after), 0, { ...item, group });
      return { ...current, shortcuts, collapsedGroups: current.collapsedGroups.filter((name) => name !== group) };
    });
    stopDragging();
  };

  const sendTarget = (command: string, name?: string, note?: string) => {
    const runs = commandRunsOnSend(command);
    const actionHint = p.canSend ? (runs ? t("双击发送并执行") : t("双击填入终端")) : t("等待终端连接");
    return (
      <button type="button" className="command-library-text" aria-disabled={!p.canSend}
        title={[name, note && t(note), actionHint].filter(Boolean).join('\n')}
        onDoubleClick={() => { if (p.canSend) p.onSelect(command); }}
        onClick={(event) => { if (p.canSend && event.detail === 0) p.onSelect(command); }}>
        {name
          ? <span className="command-library-label">{name}</span>
          : <code className="command-library-label">{command.trimEnd()}</code>}
        {runs && <span className="command-library-enter" aria-label={t("发送并执行")}>↵</span>}
      </button>
    );
  };

  const commandActions = (text: string) => [
    { label: t("立即执行"), icon: commandIcon('run'), disabled: !p.canSend, run: () => p.onSelect(text + '\r') },
    { label: t("粘贴到终端"), icon: commandIcon('terminal'), disabled: !p.canSend, run: () => p.onSelect(text) },
    { label: t("复制命令"), icon: commandIcon('copy'), run: () => copyMenuText(text) },
  ];

  const openCommandMenu = (event: React.MouseEvent, item: Shortcut, anchor?: HTMLElement) => {
    const text = item.command.replace(/[\r\n]+$/, '');
    openContextMenu(event, t("快捷命令操作"), [[
      ...commandActions(text),
      { label: t("粘贴到快捷输入框"), icon: commandIcon('input'), run: () => p.onPasteToInput(text) },
      { label: t("编辑"), icon: commandIcon('edit'), run: () => setEditing(item) },
      { label: t("删除"), icon: commandIcon('delete'), danger: true, run: () => p.onDelete(item.id) },
    ]], anchor);
  };

  return (
    <section className="command-library" aria-label={t("命令库")}>
      <div className="command-library-content">
        <div className="command-library-search">
          <input className="input" type="search" aria-label={t("搜索命令")} placeholder={t("搜索命令")} value={filter}
            onChange={(event) => setFilter(event.target.value)} />
          {view === 'shortcuts' ? (
            <>
              <button type="button" className="btn btn-ghost command-library-icon" aria-haspopup="dialog" aria-label={t("新增命令")} title={t("新增命令")} onClick={() => {
                setManaging(false);
                setEditing({ id: crypto.randomUUID(), group: '', name: '', command: '' });
              }}>{commandIcon('add')}</button>
              <button type="button" className="btn btn-ghost command-library-icon" aria-haspopup="dialog"
                aria-label={t("管理分组")} title={t("管理分组")} onClick={() => {
                setEditing(undefined);
                editGroup();
                setManaging(true);
              }}>{commandIcon('folder')}</button>
            </>
          ) : (
            <button type="button" className="btn btn-ghost command-library-icon"
              aria-label={t("清除所有历史")} title={t("清除所有历史")} disabled={!p.history.length}
              onClick={p.onClearHistory}>{commandIcon('delete')}</button>
          )}
        </div>
        {view === 'shortcuts' ? (
          <>
            {!shortcuts.length && <p className="hint">{t("没有匹配的快捷命令")}</p>}
            {groups.map((group) => {
              const items = shortcuts.filter((item) => item.group === group);
              if (query && !draggedCommandId && !items.length && !groupLabel(group).toLowerCase().includes(query)) return null;
              const expanded = !!query || !p.collapsedGroups.includes(group);
              const groupTarget = 'group:' + group;
              const editFromMenu = (event: React.MouseEvent, anchor?: HTMLElement) => {
                if (group === defaultGroup) return;
                openContextMenu(event, t("分组操作"), [[
                  { label: t("编辑"), icon: commandIcon('edit'), run: () => editGroup(group) },
                ]], anchor);
              };
              return (
                <section key={group} className="command-library-group">
                  <div className="command-tree-directory" data-drop={dropTarget?.id === groupTarget ? dropTarget.position : undefined}
                    onContextMenu={editFromMenu}
                    onDragOver={(event) => showDropTarget(event, groupTarget, 'inside')}
                    onDragLeave={clearDropTarget} onDrop={(event) => moveShortcut(event, group)}>
                    <button type="button" className="command-tree-toggle" aria-expanded={expanded} title={groupLabel(group)}
                      aria-disabled={!!query}
                      onClick={() => {
                        if (query) return;
                        p.onChange((current) => ({
                          ...current,
                          collapsedGroups: current.collapsedGroups.includes(group)
                            ? current.collapsedGroups.filter((name) => name !== group)
                            : [...current.collapsedGroups, group],
                        }));
                      }}>
                      {commandIcon('chevron')}{commandIcon('folder')}<span>{groupLabel(group)}</span>
                    </button>
                    {group !== defaultGroup && (
                      <button type="button" className="btn btn-ghost btn-sm command-row-menu" aria-haspopup="menu"
                        aria-label={t("打开「{0}」的分组菜单", group)} onClick={event => editFromMenu(event, event.currentTarget)}>⋯</button>
                    )}
                  </div>
                  {expanded && items.length > 0 && (
                    <ul className="command-tree-children" aria-label={groupLabel(group)}>
                      {items.map((item) => (
                        <li className="command-library-row" key={item.id} draggable
                          onDragStart={(event) => startDragging(event, item.id)} onDragEnd={stopDragging}
                          onContextMenu={(event) => openCommandMenu(event, item)}
                          data-drop={dropTarget?.id === item.id ? dropTarget.position : undefined}
                          onDragOver={(event) => {
                            if (draggedCommandId !== item.id) {
                              showDropTarget(event, item.id, dragPosition(event));
                            }
                          }}
                          onDragLeave={clearDropTarget} onDrop={(event) => moveShortcut(event, group, item.id)}>
                          {sendTarget(item.command, item.name, item.note)}
                          <button type="button" className="btn btn-ghost btn-sm command-row-menu" aria-haspopup="menu"
                            aria-label={t("打开「{0}」的操作菜单", item.name)}
                            onClick={(event) => openCommandMenu(event, item, event.currentTarget)}>⋯</button>
                        </li>
                      ))}
                    </ul>
                  )}
                </section>
              );
            })}
          </>
        ) : (
          <>
            {!history.length && <p className="hint">{t("没有匹配的历史命令")}</p>}
            {history.map((command) => {
              const saved = p.shortcuts.some((item) => item.command === command);
              const saveLabel = saved ? t("已加入") : t("加入快捷命令");
              const count = commandUsage(p.historyCounts, commandText(command));
              return (
                <div className="command-library-row" key={command}
                  onContextMenu={(event) => openContextMenu(event, t("历史命令操作"), [
                    commandActions(command.replace(/[\r\n]+$/, '')),
                    [{ label: t("增加到快捷命令"), icon: commandIcon('add'), disabled: saved, run: () => p.onAddHistory(command) }],
                  ])}>
                  {sendTarget(command)}
                  <span className="command-history-count" title={t("使用次数 {0}", count.toLocaleString(currentLanguage()))}>
                    {t("{0} 次", formatHistoryCount(count))}
                  </span>
                  <button type="button" className="btn command-history-action command-history-save"
                    aria-label={saveLabel} title={saveLabel} disabled={saved} onClick={() => p.onAddHistory(command)}>
                    {commandIcon(saved ? 'check' : 'add')}
                  </button>
                  <button type="button" className="btn btn-danger-ghost command-history-action"
                    aria-label={t("删除此条历史命令")} title={t("删除此条历史命令")} onClick={() => p.onDeleteHistory(command)}>
                    {commandIcon('delete')}
                  </button>
                </div>
              );
            })}
          </>
        )}
      </div>
      {(managing || renaming) && (
        <CommandDialog groupDialog title={managing ? t("管理分组") : t("编辑分组")}
          onClose={() => { setManaging(false); editGroup(); }}>
          <form className="command-group-actions" onSubmit={saveGroup}>
            <label htmlFor={groupInputId}>{renaming ? t("修改分组名称") : t("新分组名称")}</label>
            <div className="command-group-fields">
              <input id={groupInputId} key={renaming ?? ''} className="input" autoFocus value={groupName}
                aria-invalid={!!groupError} aria-describedby={groupError ? groupInputId + '-error' : undefined}
                onChange={(event) => { setGroupName(event.target.value); setGroupError(''); }} />
              <button type="submit" className="btn btn-primary" disabled={!groupName.trim()}>
                {!renaming && commandIcon('add')}{renaming ? t("保存") : t("新建分组")}
              </button>
              {renaming && <button type="button" className="btn btn-ghost" onClick={() => editGroup()}>{t("取消")}</button>}
            </div>
            {groupError && <p className="command-group-error" id={groupInputId + '-error'} role="alert">{groupError}</p>}
          </form>
          {managing && (
            <>
              {namedGroups.length ? (
                <ul className="command-group-list" aria-label={t("分组")}>
                  {namedGroups.map((group) => (
                    <li className="command-group-row" key={group}>
                      {commandIcon('folder')}
                      <strong className="command-group-name" title={group}>{group}</strong>
                      <button type="button" className="btn btn-ghost btn-sm" onClick={() => editGroup(group)}>{t("重命名")}</button>
                      <button type="button" className="btn btn-danger-ghost btn-sm" onClick={() => changeGroup(group)}>{t("删除分组")}</button>
                    </li>
                  ))}
                </ul>
              ) : <p className="command-group-empty">{t("还没有自定义分组")}</p>}
              <footer className="modal-footer command-group-footer">
                {namedGroups.length > 0 && <p>{t("删除分组后，组内命令移到「未分组」。")}</p>}
                <button className="btn btn-ghost" type="button" onClick={() => { setManaging(false); editGroup(); }}>{t("完成")}</button>
              </footer>
            </>
          )}
        </CommandDialog>
      )}
      {editing && (
        <CommandDialog title={p.shortcuts.some(({ id }) => id === editing.id) ? t("编辑命令") : t("新增命令")}
          onClose={() => setEditing(undefined)}>
          <form className="command-library-form" onSubmit={(event) => {
            event.preventDefault();
            const command = editing.command;
            if (!command.trim()) return;
            p.onSave({ ...editing, command, name: editing.name.trim() || command.trim(), group: editing.group.trim() || defaultGroup });
            setEditing(undefined);
          }}>
            <label className="field">{t("名称")}<input className="input" autoFocus value={editing.name}
              onChange={(event) => setEditing({ ...editing, name: event.target.value })} /></label>
            <label className="field">{t("分组")}<Dropdown aria-label={t("分组")} suggestions={namedGroups} placeholder={t(defaultGroup)} value={editing.group}
              onValueChange={(group) => setEditing({ ...editing, group })} /></label>
            <label className="field command-library-command">{t("命令")}
              <textarea className="input mono" rows={3} required value={editing.command}
                onChange={(event) => setEditing({ ...editing, command: event.target.value })} />
              <span className="field-hint">{t("命令末尾留一个回车，双击发送时直接执行。")}</span>
            </label>
            <label className="field command-library-command">{t("备注")}
              <textarea className="input" rows={2} value={t(editing.note ?? '')}
                onChange={(event) => setEditing({ ...editing, note: event.target.value })} />
            </label>
            <footer className="modal-footer">
              <button className="btn btn-ghost" type="button" onClick={() => setEditing(undefined)}>{t("取消")}</button>
              <button className="btn btn-primary" type="submit">{t("保存")}</button>
            </footer>
          </form>
        </CommandDialog>
      )}
    </section>
  );
}
