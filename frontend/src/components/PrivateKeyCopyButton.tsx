import { diagnostic, t } from '../i18n';
import { useEffect, useRef, useState } from 'react';
import AppAPI from '../api';

export default function PrivateKeyCopyButton({ keyId, disabled, onError }: {
  keyId: string;
  disabled: boolean;
  onError(message: string): void;
}) {
  const [busy, setBusy] = useState(false);
  const [copied, setCopied] = useState(false);
  const timer = useRef<number>();
  const pending = useRef(false);
  useEffect(() => () => window.clearTimeout(timer.current), []);

  async function copy() {
    if (pending.current) return;
    pending.current = true;
    setBusy(true);
    setCopied(false);
    window.clearTimeout(timer.current);
    onError('');
    try {
      await AppAPI.CopyPrivateKey(keyId);
      setCopied(true);
      timer.current = window.setTimeout(() => setCopied(false), 1600);
    } catch (error) {
      onError(diagnostic(error));
    } finally {
      pending.current = false;
      setBusy(false);
    }
  }

  return (
    <button type="button" className={`btn btn-ghost btn-sm copy-btn ${copied ? 'copied' : ''}`}
      disabled={disabled || busy} onClick={() => void copy()} aria-label={t("复制私钥")}>
      {busy ? t("复制中…") : copied ? t("已复制") : t("复制私钥")}
    </button>
  );
}
