import { useCallback, useEffect, useRef, useState } from 'react';
import { CheckForUpdate, OpenUpdateDownloads, PrepareUpdate, RestartForUpdate } from '../../wailsjs/go/main/App';
import { EventsOn } from '../../wailsjs/runtime/runtime';
import { diagnostic, t } from '../i18n';
import { useConfirmation } from './ConfirmationDialog';

const preferenceKey = 'termferry.auto-check-updates';
const lastCheckKey = 'termferry.last-update-check';
const checkInterval = 24 * 60 * 60 * 1000;

type InstallProgress = {
  stage: 'downloading' | 'verifying' | 'staging';
  bytes: number;
  total: number;
  source?: 'website' | 'github';
};

function readPreference() {
  try {
    return localStorage.getItem(preferenceKey) !== 'false';
  } catch {
    return true;
  }
}

function readLastCheck() {
  try {
    const time = Number(localStorage.getItem(lastCheckKey));
    return Number.isFinite(time) && time <= Date.now() ? time : 0;
  } catch {
    return 0;
  }
}

export function useAppUpdate(platform: string | undefined, notifyError: (message: string) => void) {
  const requestConfirmation = useConfirmation();
  const supported = platform?.startsWith('darwin/') === true || platform === 'windows/amd64';
  const [automatic, setAutomatic] = useState(readPreference);
  const [version, setVersion] = useState('');
  const [preparedVersion, setPreparedVersion] = useState('');
  const [status, setStatus] = useState<'idle' | 'checking' | 'current' | 'preparing' | 'restarting'>('idle');
  const [progress, setProgress] = useState<InstallProgress>();
  const [error, setError] = useState('');
  const busy = useRef(false);
  const lastCheck = useRef(0);

  const offerRestart = useCallback(async (nextVersion: string) => {
    try {
      const accepted = await requestConfirmation({
        title: t('更新已就绪'),
        message: t('TermFerry {0} 已准备好安装。重启会断开 SSH 会话，请先保存远程编辑内容。', nextVersion),
        actionLabel: t('现在重启'),
        cancelLabel: t('下次再更新'),
        waitForTurn: true,
      });
      if (!accepted) return false;
      setStatus('restarting');
      await RestartForUpdate(nextVersion);
      return true;
    } catch (failure) {
      const message = t('安装更新失败。{0}', diagnostic(failure));
      setError(message);
      notifyError(message);
      setStatus('idle');
      return false;
    }
  }, [notifyError, requestConfirmation]);

  const check = useCallback(async (manual: boolean) => {
    if (!supported || busy.current) return;
    busy.current = true;
    lastCheck.current = Date.now();
    try {
      localStorage.setItem(lastCheckKey, String(lastCheck.current));
    } catch {
      // Keep the check interval in memory when preferences cannot be written.
    }
    setStatus('checking');
    if (manual) setError('');
    let preparing = false;
    let restarting = false;
    try {
      const { version: nextVersion } = await CheckForUpdate();
      setVersion(nextVersion);
      setError('');
      if (!nextVersion || nextVersion === preparedVersion) {
        setStatus(manual && !nextVersion ? 'current' : 'idle');
        return;
      }
      preparing = true;
      setProgress(undefined);
      setStatus('preparing');
      const stopProgress = EventsOn('update:progress', (next: InstallProgress) => setProgress(next));
      try {
        await PrepareUpdate(nextVersion);
      } finally {
        stopProgress();
      }
      setPreparedVersion(nextVersion);
      setStatus('idle');
      restarting = await offerRestart(nextVersion);
    } catch (failure) {
      setStatus('idle');
      if (preparing) {
        const message = t('准备更新失败。{0}', diagnostic(failure));
        setError(message);
        notifyError(message);
      } else if (manual) {
        setError(t('检查更新失败。{0}', diagnostic(failure)));
      }
    } finally {
      if (!restarting) busy.current = false;
    }
  }, [notifyError, offerRestart, preparedVersion, supported]);

  useEffect(() => {
    if (!automatic || !supported) return;
    function checkWhenDue() {
      const now = Date.now();
      const previous = Math.max(lastCheck.current <= now ? lastCheck.current : 0, readLastCheck());
      const remaining = previous + checkInterval - now;
      if (remaining > 0) {
        timer = window.setTimeout(checkWhenDue, remaining);
      } else if (busy.current) {
        timer = window.setTimeout(checkWhenDue, 60_000);
      } else {
        void check(false);
        timer = window.setTimeout(checkWhenDue, checkInterval);
      }
    }
    let timer = window.setTimeout(checkWhenDue, 2500);
    return () => window.clearTimeout(timer);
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

  const ready = !!version && version === preparedVersion;

  async function restart() {
    if (!ready || busy.current) return;
    busy.current = true;
    setError('');
    if (!await offerRestart(version)) busy.current = false;
  }

  return { supported, automatic, changeAutomatic, version, ready, status, progress, error, check, restart, openDownloads: OpenUpdateDownloads };
}
