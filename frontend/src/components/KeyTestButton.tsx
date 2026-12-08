import { diagnostic, t } from '../i18n';
import { useState } from 'react';
import AppAPI from '../api';
import type { KeyTestResult } from '../types';
import Tooltip from './Tooltip';

type Props = {
  /** 目标服务器 ID */
  serverId: string;
  /** 要测试的密钥 ID */
  keyId: string;
  /** 按钮文字 */
  label?: string;
};

/**
 * 「测试」按钮：用这把密钥实际登录一次服务器，验证它现在还能不能用。
 *
 * 与「体检」的区别：体检看的是整台机器的综合状态，
 * 这里只看「这一把钥匙 → 这一台机器」这一条链路，
 * 排查「换了密钥后登不上」这类问题时更直接。
 *
 * 后端只做纯密钥认证，失败不会回落到密码，
 * 所以「测试通过」等价于「真的能用这把钥匙登上去」。
 */
export default function KeyTestButton({ serverId, keyId, label = t("测试") }: Props) {
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<KeyTestResult | null>(null);

  const run = async () => {
    if (busy) return;
    setBusy(true);
    setResult(null);
    try {
      const res = await AppAPI.TestKeyLogin({ serverId, keyId });
      setResult(res);
    } catch (e) {
      setResult({
        success: false,
        message: t("测试失败：{0}", diagnostic(e)),
        detail: '',
        authMethod: '',
        hostKeyFingerprint: '',
        elapsedMs: 0,
      });
    } finally {
      setBusy(false);
    }
  };

  const btn = (
    <button
      className="btn btn-ghost btn-sm copy-btn"
      onClick={run}
      disabled={busy}
      aria-label={t("用这把密钥测试登录")}
    >
      {busy ? t("测试中…") : label}
    </button>
  );

  return (
    <>
      <Tooltip text={t("用这把密钥实际登录一次服务器，确认它现在还能用")}>{btn}</Tooltip>
      {result && (
        <div className={`key-test-result ${result.success ? 'is-ok' : 'is-fail'}`}>
          <div className="key-test-msg">
            <span className="key-test-dot" aria-hidden="true" />
            {diagnostic(result.message)}
            {result.elapsedMs > 0 && <span className="key-test-time">（{result.elapsedMs}ms）</span>}
          </div>
          {result.detail && <div className="key-test-detail">{diagnostic(result.detail)}</div>}
        </div>
      )}
    </>
  );
}
