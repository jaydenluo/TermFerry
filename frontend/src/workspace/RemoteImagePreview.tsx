import { useEffect, useRef, useState } from 'react';
import type { PointerEvent } from 'react';
import { Workspace } from '../api';
import { currentLanguage, diagnostic, t } from '../i18n';
import type { RemoteEntry } from '../types';

const imageTypes = new Map([
  ['png', 'image/png'],
  ['jpg', 'image/jpeg'],
  ['jpeg', 'image/jpeg'],
  ['gif', 'image/gif'],
  ['webp', 'image/webp'],
  ['svg', 'image/svg+xml'],
  ['bmp', 'image/bmp'],
  ['ico', 'image/x-icon'],
  ['avif', 'image/avif'],
]);

function imageType(path: string) {
  const extension = path.match(/\.([^./]+)$/)?.[1].toLowerCase();
  return extension && imageTypes.get(extension);
}

export async function readImagePreview(workspaceId: string, path: string) {
  const type = imageType(path);
  if (!type) return undefined;
  return `data:${type};base64,${await Workspace.ReadImage(workspaceId, path)}`;
}

const icons = {
  previous: 'm15 5-7 7 7 7',
  next: 'm9 5 7 7-7 7',
  zoomOut: 'M5 12h14',
  zoomIn: 'M5 12h14M12 5v14',
  close: 'm6 6 12 12M18 6 6 18',
};

function Icon({ name }: { name: keyof typeof icons }) {
  return <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor"
    strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><path d={icons[name]} /></svg>;
}

const zoomLevels = [25, 50, 75, 100, 125, 150, 200, 300, 400, 600, 800];
const fitLevel = zoomLevels.indexOf(100);

interface PreviewProps {
  src: string;
  name: string;
  path: string;
  workspaceId: string;
  connected: boolean;
  onNavigate(path: string, name: string): Promise<void>;
  onClose(): void;
}

export function RemoteImagePreview({ src, name, path, workspaceId, connected, onNavigate, onClose }: PreviewProps) {
  const [failed, setFailed] = useState(false);
  const [level, setLevel] = useState(fitLevel);
  const [offset, setOffset] = useState({ x: 0, y: 0 });
  const [dragging, setDragging] = useState(false);
  const drag = useRef<{ id: number; x: number; y: number }>();
  const [siblings, setSiblings] = useState<RemoteEntry[]>([]);
  const [directoryError, setDirectoryError] = useState('');
  const [navigating, setNavigating] = useState(false);
  const directory = path.slice(0, path.lastIndexOf('/')) || '/';

  useEffect(() => {
    if (!connected) return;
    let active = true;
    setDirectoryError('');
    void Workspace.ListDir(workspaceId, directory).then((entries) => {
      if (!active) return;
      setSiblings(entries.filter((entry) => !entry.isDir && imageType(entry.name))
        .sort((a, b) => a.name.localeCompare(b.name, currentLanguage(), { numeric: true })));
    }).catch((error) => {
      if (active) setDirectoryError(diagnostic(error));
    });
    return () => { active = false; };
  }, [connected, directory, workspaceId]);

  const index = siblings.findIndex((entry) => entry.path === path);
  const previous = index > 0 ? siblings[index - 1] : undefined;
  const next = index >= 0 ? siblings[index + 1] : undefined;

  async function navigate(entry?: RemoteEntry) {
    if (!entry || navigating || !connected) return;
    setNavigating(true);
    try {
      await onNavigate(entry.path, entry.name);
    } finally {
      setNavigating(false);
    }
  }

  function stopDrag(event: PointerEvent) {
    if (drag.current?.id !== event.pointerId) return;
    drag.current = undefined;
    setDragging(false);
  }

  return (
    <div className="remote-image-preview" aria-busy={navigating}>
      <div className="remote-image-canvas" data-draggable={!failed} data-dragging={dragging}
        onPointerDown={(event) => {
          if (failed || event.button !== 0 || drag.current) return;
          event.currentTarget.setPointerCapture(event.pointerId);
          drag.current = { id: event.pointerId, x: event.clientX - offset.x, y: event.clientY - offset.y };
          setDragging(true);
        }}
        onPointerMove={(event) => {
          const start = drag.current;
          if (start?.id === event.pointerId) setOffset({ x: event.clientX - start.x, y: event.clientY - start.y });
        }}
        onPointerUp={stopDrag} onPointerCancel={stopDrag} onLostPointerCapture={stopDrag}>
        {failed ? <p role="status">{t("无法显示这张图片，请下载后打开。")}</p>
          : <img src={src} alt={name} draggable={false} onError={() => setFailed(true)}
            style={{ transform: `translate(${offset.x}px, ${offset.y}px) scale(${zoomLevels[level] / 100})` }} />}
      </div>
      <button className="image-preview-nav image-preview-previous" type="button" aria-label={t("上一张")}
        title={directoryError || t("上一张")} disabled={!connected || !previous || navigating} onClick={() => void navigate(previous)}>
        <Icon name="previous" />
      </button>
      <button className="image-preview-nav image-preview-next" type="button" aria-label={t("下一张")}
        title={directoryError || t("下一张")} disabled={!connected || !next || navigating} onClick={() => void navigate(next)}>
        <Icon name="next" />
      </button>
      <div className="image-preview-tools" role="group" aria-label={t("图片预览工具")}>
        <button type="button" title={t("缩小")} aria-label={t("缩小")} disabled={failed || level === 0}
          onClick={() => setLevel(level - 1)}><Icon name="zoomOut" /></button>
        <button type="button" title={t("适应窗口")} aria-label={t("适应窗口")} disabled={failed}
          onClick={() => { setLevel(fitLevel); setOffset({ x: 0, y: 0 }); }}>{zoomLevels[level]}%</button>
        <button type="button" title={t("放大")} aria-label={t("放大")} disabled={failed || level === zoomLevels.length - 1}
          onClick={() => setLevel(level + 1)}><Icon name="zoomIn" /></button>
        <button type="button" title={t("关闭预览")} aria-label={t("关闭预览")} onClick={onClose}><Icon name="close" /></button>
      </div>
    </div>
  );
}
