import english from './locales/en.json';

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

const diagnosticPrefixes = Object.keys(messages).filter((message) => message.endsWith(': '));

/** Translate known application diagnostics and retain the underlying error details. */
export function diagnostic(error: unknown): string {
  const text = String(error);
  if (language !== 'en') return text;
  const exact = t(text);
  if (exact !== text) return exact;
  const prefix = diagnosticPrefixes.find((message) => text.startsWith(message));
  return prefix ? t(prefix) + diagnostic(text.slice(prefix.length)) : text;
}
