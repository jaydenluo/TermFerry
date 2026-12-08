import { diagnostic, t } from '../i18n';
import { useState } from 'react';
import AppAPI from '../api';
import Tooltip from './Tooltip';

type Props = {
  /** 要定位的文件路径（一般是私钥文件） */
  path: string;
  /** 按钮文字 */
  label?: string;
  /** 悬停提示 */
  hint?: string;
};

/**
 * 「浏览」按钮：在系统文件管理器中打开文件所在文件夹，并尽量选中该文件。
 *
 * 平台差异由后端处理（platform.go 的 revealInFolder）：
 *   macOS → open -R（Finder 中定位并选中）
 *   Windows → explorer /select,
 *   Linux → xdg-open 所在目录
 */
export default function RevealButton({ path, label = t("浏览"), hint }: Props) {
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');

  const reveal = async () => {
    if (!path || busy) return;
    setBusy(true);
    setErr('');
    try {
      await AppAPI.RevealInFolder(path);
    } catch (e) {
      setErr(diagnostic(e));
      window.setTimeout(() => setErr(''), 4000);
    } finally {
      setBusy(false);
    }
  };

  const tip = err || hint || t("在文件管理器中打开这把密钥所在文件夹");

  return (
    <Tooltip text={tip}>
      <button className="btn btn-ghost btn-sm copy-btn" onClick={reveal} disabled={!path || busy}>
        {busy ? t("打开中…") : label}
      </button>
    </Tooltip>
  );
}
