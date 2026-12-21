import { useRef, useState } from 'react';
import { t } from '../i18n';

export type AIImage = { name: string; url: string; bytes: number };
export const imageTypes = ['image/png', 'image/jpeg', 'image/webp'];
const MB = 1024 * 1024;

async function prepareImage(file: File): Promise<AIImage> {
  if (!imageTypes.includes(file.type)) throw new Error(t('请选择 PNG、JPEG 或 WebP 图片。'));
  if (file.size > 10 * MB) throw new Error(t('单张图片不能超过 10 MB。'));
  const url = URL.createObjectURL(file);
  try {
    const image = new Image();
    image.src = url;
    await image.decode();
    const scale = Math.min(1, 2048 / Math.max(image.naturalWidth, image.naturalHeight));
    const canvas = document.createElement('canvas');
    canvas.width = Math.max(1, Math.round(image.naturalWidth * scale));
    canvas.height = Math.max(1, Math.round(image.naturalHeight * scale));
    const ctx = canvas.getContext('2d');
    if (!ctx) throw new Error();
    // Re-encode only the visible pixels. Do not forward EXIF or local paths.
    ctx.fillStyle = '#fff';
    ctx.fillRect(0, 0, canvas.width, canvas.height);
    ctx.drawImage(image, 0, 0, canvas.width, canvas.height);
    let data = file.type === 'image/png' ? canvas.toDataURL() : '';
    if (!data || data.length > 1_360_000) data = canvas.toDataURL('image/jpeg', 0.9);
    if (data.length > 1_360_000) data = canvas.toDataURL('image/jpeg', 0.76);
    if (!data.startsWith('data:image/')) throw new Error();
    return { name: file.name, url: data, bytes: Math.ceil(data.split(',')[1].length * 0.75) };
  } catch {
    throw new Error(t('无法读取图片，请重新选择。'));
  } finally {
    URL.revokeObjectURL(url);
  }
}

export async function addImages(current: AIImage[], files: File[]) {
  if (current.length + files.length > 4) throw new Error(t('每次最多添加 4 张图片。'));
  const next = current.slice();
  for (const file of files) next.push(await prepareImage(file));
  if (next.reduce((sum, img) => sum + img.bytes, 0) > 4 * MB) {
    throw new Error(t('处理后的图片总大小不能超过 4 MB，请减少图片。'));
  }
  return next;
}

export function AIImages({ images, remove, disabled }: {
  images: AIImage[]; remove?(index: number): void; disabled?: boolean;
}) {
  const preview = useRef<HTMLDialogElement>(null);
  const [selected, setSelected] = useState<number>();
  return <div className="ai-images">
    {images.map((image, index) => <div className="ai-thumbnail" key={index}>
      <button type="button" title={image.name} aria-label={t('预览图片 {0}', index + 1)}
        onClick={() => { setSelected(index); preview.current?.showModal(); }}>
        <img src={image.url} alt={image.name} />
      </button>
      {remove && <button className="ai-image-remove" type="button" aria-label={t('移除图片 {0}', index + 1)}
        disabled={disabled} onClick={() => remove(index)}>×</button>}
    </div>)}
    <dialog className="ai-image-preview" aria-label={t('图片预览')} ref={preview} onClose={() => setSelected(undefined)}>
      <button type="button" className="btn btn-ghost" onClick={() => preview.current?.close()}>{t('关闭')}</button>
      {selected != null && images[selected] && <img src={images[selected].url} alt={images[selected].name} />}
    </dialog>
  </div>;
}
