import english from './locales/en.json';
import englishDiagnostics from './locales/diagnostics.en.json';

export type LanguagePreference = 'system' | 'zh-CN' | 'en';
type Language = Exclude<LanguagePreference, 'system'>;

const key = 'termferry.language';
const messages: Readonly<Record<string, string>> = english;

export function readLanguagePreference(): LanguagePreference {
  try {
    const value = localStorage.getItem(key);
    return value === 'zh-CN' || value === 'en' ? value : 'system';
  } catch {
    return 'system';
  }
}

export function saveLanguagePreference(value: LanguagePreference) {
  localStorage.setItem(key, value);
}

export function resolveLanguage(preference: LanguagePreference, systemLanguage: string): Language {
  if (preference !== 'system') return preference;
  return /^zh(?:[-_]|$)/i.test(systemLanguage) ? 'zh-CN' : 'en';
}

let language = resolveLanguage(readLanguagePreference(), navigator.languages?.[0] || navigator.language);

export function currentLanguage(): Language {
  return language;
}

export function applyLanguage(preference: LanguagePreference) {
  language = resolveLanguage(preference, navigator.languages?.[0] || navigator.language);
  document.documentElement.lang = language;
}

/** Chinese source messages are also the keys. Values are interpolated after translation. */
export function t(source: string, ...values: unknown[]): string {
  const message = language === 'en' && Object.prototype.hasOwnProperty.call(messages, source)
    ? messages[source] : source;
  return values.length ? message.replace(/\{(\d+)\}/g, (_, index) => String(values[Number(index)] ?? '')) : message;
}

const diagnosticMessages: Readonly<Record<string, string>> = englishDiagnostics;
const diagnosticPrefixes = Object.keys({ ...messages, ...diagnosticMessages })
  .filter((message) => message.endsWith(' ')).sort((left, right) => right.length - left.length);
const diagnosticFormats = Object.entries(diagnosticMessages)
  .filter(([source]) => /%[dsqvw]/.test(source))
  .sort(([left], [right]) => right.length - left.length)
  .map(([source, translation]) => {
    const parts = source.split(/(%[dsqvw])/);
    const types = parts.filter((_, index) => index % 2 === 1);
    const pattern = parts.map((part, index) => {
      if (index % 2 === 0) return part.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
      return part === '%d' ? '(-?\\d+)' : '([\\s\\S]*?)';
    }).join('');
    return { pattern: new RegExp('^' + pattern + '$'), translation, types };
  });

/** Translate known application diagnostics and retain the underlying error details. */
export function diagnostic(error: unknown): string {
  const text = String(error);
  return language === 'en' ? translateDiagnostic(text, 0) : text;
}

function translateDiagnostic(text: string, depth: number): string {
  if (depth >= 8 || !/\p{Script=Han}/u.test(text)) return text;
  if (Object.prototype.hasOwnProperty.call(diagnosticMessages, text)) return diagnosticMessages[text];
  const exact = t(text);
  if (exact !== text) return exact;
  for (const { pattern, translation, types } of diagnosticFormats) {
    const match = pattern.exec(text);
    if (!match) continue;
    return translation.replace(/\{(\d+)\}/g, (_, index: string) => {
      const value = match[Number(index) + 1];
      return ['%w', '%v'].includes(types[Number(index)]) ? translateDiagnostic(value, depth + 1) : value;
    });
  }
  const prefix = diagnosticPrefixes.find((message) => text.startsWith(message));
  if (prefix) {
    const detail = text.slice(prefix.length);
    const translated = diagnosticMessages[prefix] ?? t(prefix);
    return translated + (prefix.endsWith(': ') ? translateDiagnostic(detail, depth + 1) : detail);
  }
  const logPrefix = text.match(/^(?:Error: |\[[^\]\r\n]+\] )/);
  return logPrefix ? logPrefix[0] + translateDiagnostic(text.slice(logPrefix[0].length), depth + 1) : text;
}
