import { useEffect, useRef, useState } from 'react';
import type { KeyboardEvent } from 'react';

export type DirectoryGrouping = 'server' | 'custom' | 'engine';
export type GroupSettings = { names: string[]; assignments: Record<string, string> };
export const groupKey = 'termferry.database-groups.v1';
const recentKey = 'termferry.database-recent.v1';
export const sortNames = (a: string, b: string) => a.localeCompare(b, undefined, { numeric: true });

export function readGroups(): GroupSettings {
  try {
    const saved: unknown = JSON.parse(localStorage.getItem(groupKey) ?? 'null');
    if (saved && typeof saved === 'object' && 'names' in saved && 'assignments' in saved &&
      Array.isArray(saved.names) && saved.assignments && typeof saved.assignments === 'object') {
      const names = [...new Set(saved.names.filter((name): name is string => typeof name === 'string' && !!name.trim()))];
      return { names, assignments: Object.fromEntries(Object.entries(saved.assignments).filter(([, name]) => names.includes(name))) };
    }
  } catch {
    // The directory remains usable when local storage is unavailable.
  }
  return { names: [], assignments: {} };
}

export function readGrouping(): DirectoryGrouping {
  try {
    const value = localStorage.getItem('termferry.database-grouping');
    if (value === 'custom' || value === 'engine') return value;
  } catch { /* Use default grouping. */ }
  return 'server';
}

function readRecent(): string[] {
  try {
    const ids: unknown = JSON.parse(localStorage.getItem(recentKey) ?? '[]');
    if (Array.isArray(ids)) return [...new Set(ids.filter((id): id is string => typeof id === 'string'))].slice(0, 10);
  } catch { /* History is optional. */ }
  return [];
}

// Only keep IDs of successful connections. Selecting a disconnected profile
// may just prompt for a password or open an SSH login dialog.
export function useRecentProfiles(connectedIds: Set<string>, selectedId?: string) {
  const [recent, setRecent] = useState(readRecent);
  const previous = useRef<{ ids: Set<string>; selected?: string }>({ ids: new Set() });
  useEffect(() => {
    const opened = [...connectedIds].filter(id => !previous.current.ids.has(id));
    if (selectedId && selectedId !== previous.current.selected && connectedIds.has(selectedId)) opened.push(selectedId);
    previous.current = { ids: connectedIds, selected: selectedId };
    if (opened.length) setRecent(old => [...new Set([...opened.reverse(), ...old])].slice(0, 10));
  }, [connectedIds, selectedId]);
  useEffect(() => {
    try { localStorage.setItem(recentKey, JSON.stringify(recent)); }
    catch { /* In-memory history still works. */ }
  }, [recent]);
  return { recent, forget: (id: string) => setRecent(old => old.filter(value => value !== id)) };
}

export function navigateDirectory(event: KeyboardEvent<HTMLDivElement>) {
  const target = event.target;
  if (!(target instanceof HTMLElement) || !target.matches('[data-directory-node]') || event.nativeEvent.isComposing) return;
  const details = target.closest('details');
  if (!details) return;
  const nodes = Array.from(event.currentTarget.querySelectorAll<HTMLElement>('[data-directory-node]:not(:disabled)'))
    .filter(node => !node.closest('[hidden]') && (node.tagName === 'SUMMARY' || node.closest('details')?.open));
  const index = nodes.indexOf(target);
  const summary = details.querySelector('summary');
  let next: HTMLElement | null | undefined;
  switch (event.key) {
    case 'ArrowDown': next = nodes[index + 1]; break;
    case 'ArrowUp': next = nodes[index - 1]; break;
    case 'Home': next = nodes[0]; break;
    case 'End': next = nodes[nodes.length - 1]; break;
    case 'ArrowLeft':
      if (target !== summary) next = summary;
      else if (details.open) summary.click();
      break;
    case 'ArrowRight':
      if (target !== summary) return;
      if (!details.open) summary.click();
      else if (details.contains(nodes[index + 1])) next = nodes[index + 1];
      break;
    case 'F10':
      if (!event.shiftKey) return;
      target.dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true }));
      break;
    default: return;
  }
  event.preventDefault();
  next?.focus();
}
