import { t } from '../i18n';

export default function PasswordToggle({ inputId, visible, disabled, onToggle, label: customLabel }: {
  inputId: string;
  visible: boolean;
  disabled?: boolean;
  onToggle(): void;
  label?: string;
}) {
  const label = customLabel ?? t(visible ? '隐藏密码' : '查看密码');
  return <button type="button" className="pw-eye" aria-controls={inputId} aria-label={label} title={label}
    disabled={disabled} onClick={onToggle}>
    <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor"
      strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M2 12s3.6-6 10-6 10 6 10 6-3.6 6-10 6-10-6-10-6Z" />
      <circle cx="12" cy="12" r="2.5" />
      {visible && <path d="m3 3 18 18" />}
    </svg>
  </button>;
}
