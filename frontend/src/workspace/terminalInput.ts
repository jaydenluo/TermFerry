import type { Terminal } from '@xterm/xterm';

export function windowsTerminalClipboardAction(event: KeyboardEvent, hasSelection: boolean, platform: string) {
  if (event.type !== 'keydown' || !event.ctrlKey || event.altKey || event.metaKey
    || event.isComposing || !platform.startsWith('Win')) return;

  const key = event.key.toLowerCase();
  if (key === 'v') return event.repeat ? 'ignore' : 'paste';
  if (key !== 'c') return;
  // 复制完成后选区会消失，长按同一次 Ctrl+C 不能变成中断。
  if (event.repeat) return 'ignore';
  if (hasSelection) return 'copy';
  if (event.shiftKey) return 'ignore';
  // 无选区的 Ctrl+C 交给 xterm 发送中断。
}

export function forwardMacShiftIMEInput(terminal: Terminal) {
  const { element, textarea } = terminal;
  const listeners = new AbortController();
  let shiftKeydownPending = false;
  const capture = { capture: true, signal: listeners.signal };
  const reset = () => { shiftKeydownPending = false; };

  element?.addEventListener('keydown', event => {
    if (event.target !== textarea) return;
    shiftKeydownPending = event.key === 'Shift' && !event.isComposing
      && !event.ctrlKey && !event.altKey && !event.metaKey;
  }, capture);
  element?.addEventListener('keyup', reset, capture);
  element?.addEventListener('blur', reset, capture);
  element?.addEventListener('compositionstart', reset, capture);
  element?.addEventListener('input', event => {
    if (event.target !== textarea || !shiftKeydownPending || terminal.options.screenReaderMode
      || !(event instanceof InputEvent) || !event.composed || event.isComposing
      || event.inputType !== 'insertText' || !event.data) return;

    // WKWebView can commit text from an IME before the character's keydown.
    // xterm ignores that input while it still sees the preceding Shift keydown.
    event.stopPropagation();
    terminal.input(event.data);
  }, capture);

  return () => listeners.abort();
}
