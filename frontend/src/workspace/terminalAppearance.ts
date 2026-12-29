import { useEffect, useState } from 'react';

const terminalFontSizeKey = 'termferry.terminal.font-size.v1';
const sizes = [10, 11, 12, 13, 14, 16, 18, 20, 22, 24, 26] as const;
export type TerminalFontSize = typeof sizes[number];
export const terminalFontSizes = sizes;

function valid(value: number): value is TerminalFontSize {
  return sizes.some(size => size === value);
}

export function readTerminalFontSize(): TerminalFontSize {
  try {
    const value = Number(localStorage.getItem(terminalFontSizeKey));
    return valid(value) ? value : 12;
  } catch {
    return 12;
  }
}

export function stepTerminalFontSize(current: TerminalFontSize, direction: -1 | 1): TerminalFontSize {
  const index = sizes.indexOf(current);
  return sizes[Math.max(0, Math.min(sizes.length - 1, index + direction))];
}

export function writeTerminalFontSize(value: TerminalFontSize) {
  try { localStorage.setItem(terminalFontSizeKey, String(value)); } catch { /* unavailable storage */ }
  window.dispatchEvent(new CustomEvent('termferry:terminal-font-size', { detail: value }));
}

export function useTerminalFontSize() {
  const [size, setSize] = useState<TerminalFontSize>(readTerminalFontSize);
  useEffect(() => {
    const onChange = (event: Event) => {
      const value = (event as CustomEvent<number>).detail;
      if (valid(value)) setSize(value);
    };
    const onStorage = (event: StorageEvent) => {
      if (event.key === terminalFontSizeKey) setSize(readTerminalFontSize());
    };
    window.addEventListener('termferry:terminal-font-size', onChange);
    window.addEventListener('storage', onStorage);
    return () => {
      window.removeEventListener('termferry:terminal-font-size', onChange);
      window.removeEventListener('storage', onStorage);
    };
  }, []);
  return [size, writeTerminalFontSize] as const;
}
