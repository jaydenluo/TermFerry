import { currentLanguage, t } from '../i18n';

export function duration(seconds: number) {
  if (seconds < 60) return t('{0} 秒', Math.floor(seconds));
  if (seconds < 3600) return t('{0} 分钟', Math.floor(seconds / 60));
  return t('{0} 小时', Math.floor(seconds / 3600));
}

export function OperationTime({ value }: { value: string }) {
  const date = new Date(value);
  const seconds = (date.getTime() - Date.now()) / 1000;
  const absolute = date.toLocaleString(currentLanguage());
  const formatter = new Intl.RelativeTimeFormat(currentLanguage(), { numeric: 'auto' });
  const delta = Math.abs(seconds);
  const relative = delta < 60 ? formatter.format(Math.trunc(seconds), 'second')
    : delta < 3600 ? formatter.format(Math.trunc(seconds / 60), 'minute')
    : delta < 86400 ? formatter.format(Math.trunc(seconds / 3600), 'hour') : absolute;
  return <time dateTime={value} title={absolute}>{relative}</time>;
}
