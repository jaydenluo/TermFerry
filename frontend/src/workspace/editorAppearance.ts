import { useEffect, useState } from 'react';

const key = 'termferry.editor.font-size.v1';
const sizes = [10, 11, 12, 13, 14, 16, 18] as const;
export type EditorFontSize = typeof sizes[number];
export const editorFontSizes = sizes;
function valid(value: number): value is EditorFontSize { return sizes.some(size => size === value); }
export function readEditorFontSize(): EditorFontSize {
  try { const value = Number(localStorage.getItem(key)); return valid(value) ? value : 12; } catch { return 12; }
}
export function writeEditorFontSize(value: EditorFontSize) {
  try { localStorage.setItem(key, String(value)); } catch { /* unavailable storage */ }
  window.dispatchEvent(new CustomEvent('termferry:editor-font-size', { detail: value }));
}
export function useEditorFontSize() {
  const [size, setSize] = useState<EditorFontSize>(readEditorFontSize);
  useEffect(() => {
    const change = (event: Event) => { const value = (event as CustomEvent<number>).detail; if (valid(value)) setSize(value); };
    const storage = (event: StorageEvent) => { if (event.key === key) setSize(readEditorFontSize()); };
    window.addEventListener('termferry:editor-font-size', change);
    window.addEventListener('storage', storage);
    return () => { window.removeEventListener('termferry:editor-font-size', change); window.removeEventListener('storage', storage); };
  }, []);
  return [size, writeEditorFontSize] as const;
}
