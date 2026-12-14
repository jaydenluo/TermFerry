import { useEffect, useState } from 'react';
import { BrowserOpenURL } from '../../wailsjs/runtime/runtime';
import bannerEn from '../assets/images/tokenfls-banner-en.webp';
import bannerZh from '../assets/images/tokenfls-banner-zh.webp';
import { currentLanguage, t } from '../i18n';

const sponsorURL = 'https://www.tokenfls.com/register?aff=6C336V8Y23QX';
const lastShownKey = 'termferry.sponsor-last-shown';
const cooldown = 330_000;
const showDelay = 3_000;
const displayTime = 30_000;
let lastShown = 0;

function readLastShown() {
  try {
    return Number(localStorage.getItem(lastShownKey)) || 0;
  } catch {
    return 0;
  }
}

type SponsorPage = 'workspace' | 'servers' | 'sync';

export default function SponsorCard({ page }: { page?: SponsorPage }) {
  const [shownOn, setShownOn] = useState<SponsorPage>();
  const [secondsLeft, setSecondsLeft] = useState(displayTime / 1000);

  useEffect(() => {
    setShownOn(undefined);
    if (!page) return;

    let showTimer: number | undefined;
    let hideTimer: number | undefined;
    const canShow = () => document.visibilityState === 'visible' && document.hasFocus()
      && Date.now() - Math.max(lastShown, readLastShown()) >= cooldown;
    const syncVisibility = () => {
      window.clearTimeout(showTimer);
      window.clearTimeout(hideTimer);
      setShownOn(undefined);
      if (!canShow()) return;
      showTimer = window.setTimeout(() => {
        if (!canShow()) return;
        lastShown = Date.now();
        try {
          localStorage.setItem(lastShownKey, String(lastShown));
        } catch {
          // Keep the cooldown in memory if storage is unavailable.
        }
        setSecondsLeft(displayTime / 1000);
        setShownOn(page);
        hideTimer = window.setTimeout(() => setShownOn(undefined), displayTime);
      }, showDelay);
    };

    syncVisibility();
    document.addEventListener('visibilitychange', syncVisibility);
    window.addEventListener('focus', syncVisibility);
    window.addEventListener('blur', syncVisibility);
    return () => {
      window.clearTimeout(showTimer);
      window.clearTimeout(hideTimer);
      document.removeEventListener('visibilitychange', syncVisibility);
      window.removeEventListener('focus', syncVisibility);
      window.removeEventListener('blur', syncVisibility);
    };
  }, [page]);

  useEffect(() => {
    if (!shownOn || shownOn !== page) return;
    const expiresAt = lastShown + displayTime;
    const timer = window.setInterval(() => {
      setSecondsLeft(Math.max(1, Math.ceil((expiresAt - Date.now()) / 1000)));
    }, 1000);
    return () => window.clearInterval(timer);
  }, [page, shownOn]);

  if (!page || shownOn !== page) return null;

  const close = () => setShownOn(undefined);
  return (
    <aside className="sponsor-card" aria-label={t("赞助广告")}>
      <button type="button" className="sponsor-card-link"
        onClick={() => { close(); BrowserOpenURL(sponsorURL); }}>
        <img src={currentLanguage() === 'en' ? bannerEn : bannerZh} width={640} height={320} draggable={false}
          alt={t("TokenFLS · GPT 等大模型中转站 · 价格实惠 · 服务稳定 · 查看模型与价格")} />
      </button>
      <div className="sponsor-card-controls">
        <span className="sponsor-card-label">{t("广告")}</span>
        <span className="sponsor-card-countdown">{secondsLeft}s</span>
        <button type="button" className="sponsor-card-close"
          aria-label={t("关闭广告")} onClick={close}>{t("关闭")}</button>
      </div>
    </aside>
  );
}
