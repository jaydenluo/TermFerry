import { useCallback, useEffect, useRef, useState } from 'react';
import { CheckForUpdate, InstallUpdate, OpenUpdateDownloads } from '../../wailsjs/go/main/App';
import { diagnostic, t } from '../i18n';
import { useConfirmation } from './ConfirmationDialog';

const preferenceKey = 'termferry.auto-check-updates';
const checkInterval = 12 * 60 * 60 * 1000;

function readPreference() {
  try {
    return localStorage.getItem(preferenceKey) !== 'false';
  } catch {
    return true;
  }
}

export function useAppUpdate(platform: string | undefined, notify: (message: string) => void) {
  const requestConfirmation = useConfirmation();
  const supported = platform?.startsWith('darwin/') === true || platform === 'windows/amd64';
  const [automatic, setAutomatic] = useState(readPreference);
  const [version, setVersion] = useState('');
  const [status, setStatus] = useState<'idle' | 'checking' | 'current' | 'installing'>('idle');
  const [error, setError] = useState('');
  const busy = useRef(false);
  const announced = useRef('');

  const check = useCallback(async (manual: boolean) => {
    if (!supported || busy.current) return;
    busy.current = true;
    setStatus('checking');
    if (manual) setError('');
    try {
      const release = await CheckForUpdate();
      setVersion(release.version);
      setStatus(manual && !release.version ? 'current' : 'idle');
      setError('');
      if (release.version && announced.current !== release.version) {
        announced.current = release.version;
        if (!manual) notify(t('发现新版本 {0}，可在设置中安装。', release.version));
      }
    } catch (failure) {
      setStatus('idle');
      if (manual) {
        setError(t('检查更新失败。{0}', diagnostic(failure)));
      }
    } finally {
      busy.current = false;
    }
  }, [notify, supported]);

  useEffect(() => {
    if (!automatic || !supported) return;
    const startup = window.setTimeout(() => void check(false), 2500);
    const timer = window.setInterval(() => void check(false), checkInterval);
    return () => {
      window.clearTimeout(startup);
      window.clearInterval(timer);
    };
  }, [automatic, check, supported]);

  function changeAutomatic(enabled: boolean) {
    try {
      localStorage.setItem(preferenceKey, String(enabled));
      setAutomatic(enabled);
      setError('');
    } catch (failure) {
      setError(t('无法保存更新设置。{0}', diagnostic(failure)));
    }
  }

  async function install() {
    if (!version || busy.current) return;
    busy.current = true;
    const accepted = await requestConfirmation({
      title: t('软件更新'),
      message: t('安装 TermFerry {0} 并重启？SSH 会话将断开，请先保存远程编辑内容。', version),
      actionLabel: t('安装 {0} 并重启', version),
    });
    if (!accepted) {
      busy.current = false;
      return;
    }
    setError('');
    setStatus('installing');
    try {
      await InstallUpdate(version);
    } catch (failure) {
      setError(t('安装更新失败。{0}', diagnostic(failure)));
      setStatus('idle');
      busy.current = false;
    }
  }

  return { supported, automatic, changeAutomatic, version, status, error, check, install, openDownloads: OpenUpdateDownloads };
}
