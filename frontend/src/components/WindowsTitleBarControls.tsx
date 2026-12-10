import React, { useEffect, useState } from 'react';
import { Quit, WindowIsMaximised, WindowMinimise, WindowToggleMaximise } from '../../wailsjs/runtime/runtime';
import { t } from '../i18n';

export default function WindowsTitleBarControls() {
  const [maximised, setMaximised] = useState(false);
  useEffect(() => {
    let active = true;
    let revision = 0;
    const syncWindowState = () => {
      const request = ++revision;
      void WindowIsMaximised().then((value) => {
        if (active && request === revision) setMaximised(value);
      }).catch(() => {});
    };
    syncWindowState();
    window.addEventListener('resize', syncWindowState);
    window.addEventListener('focus', syncWindowState);
    return () => {
      active = false;
      window.removeEventListener('resize', syncWindowState);
      window.removeEventListener('focus', syncWindowState);
    };
  }, []);

  const controls = [
    { label: t("最小化窗口"), icon: '\uE921', action: WindowMinimise },
    { label: maximised ? t("还原窗口") : t("最大化窗口"), icon: maximised ? '\uE923' : '\uE922', action: WindowToggleMaximise },
    { label: t("关闭窗口"), icon: '\uE8BB', action: Quit, close: true },
  ];
  return (
    <div className="workspace-window-controls">
      {controls.map(({ label, icon, action, close }) => (
        <button key={action.name} type="button" className={close ? "workspace-window-control workspace-window-control-close" : "workspace-window-control"}
          title={label} aria-label={label} onClick={action}>
          <span aria-hidden="true">{icon}</span>
        </button>
      ))}
    </div>
  );
}
