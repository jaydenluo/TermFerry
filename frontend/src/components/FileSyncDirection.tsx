import { t } from '../i18n';

const options = [
  { value: 'left', arrow: '←', label: '向左' },
  { value: 'right', arrow: '→', label: '向右' },
  { value: 'both', arrow: '↔', label: '双向' },
] as const;

export type SyncDirection = typeof options[number]['value'];

type DirectionSettings = { direction: string; policy: string };

export function getSyncDirection(task: DirectionSettings): SyncDirection {
  return task.policy === 'two-way' ? 'both' : task.direction === 'left' ? 'left' : 'right';
}

export function syncDirectionSettings(task: DirectionSettings, direction: SyncDirection): DirectionSettings {
  if (direction === 'both') return { direction: task.direction, policy: 'two-way' };
  return { direction, policy: task.policy === 'two-way' ? 'update' : task.policy };
}

export default function FileSyncDirection({ value, disabled, onChange }: {
  value: SyncDirection;
  disabled: boolean;
  onChange(value: SyncDirection): void;
}) {
  const index = options.findIndex((option) => option.value === value);
  const current = options[index];
  const next = options[(index + 1) % options.length];
  const label = t("同步方向为{0}，点击切换到{1}", t(current.label), t(next.label));
  return (
    <button type="button" className="sync-direction-picker" aria-label={label} title={label}
      disabled={disabled} onClick={() => onChange(next.value)}>
      <span aria-hidden="true">{current.arrow}</span>
      {t(current.label)}
    </button>
  );
}
