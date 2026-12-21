import type { Terminal } from '@xterm/xterm';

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
