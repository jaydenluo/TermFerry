const el = id => document.getElementById(id);
const zh = navigator.language.toLowerCase().startsWith('zh');
const t = (cn, en) => zh ? cn : en;
document.documentElement.lang = t('zh-CN', 'en');
const labels = {
  open: t('打开目标目录', 'Open folder'), cancel: t('取消', 'Cancel'),
  skip: t('跳过', 'Skip'), newer: t('仅较新时覆盖', 'If newer'),
  replace: t('覆盖', 'Replace'), close: t('关闭', 'Close'), retry: t('重试', 'Retry'),
  allLabel: t('应用到后续所有同名文件', 'Apply to all remaining conflicts'),
  fromLabel: t('源文件', 'Source'), oldLabel: t('目标文件', 'Destination'),
};
const titles = {
  waiting: t('排队中', 'Waiting for earlier copies'), scanning: t('正在统计文件', 'Scanning files'),
  copying: t('正在复制', 'Copying'), stopping: t('正在取消', 'Cancelling'),
  complete: t('复制完成', 'Copy complete'), cancelled: t('已取消', 'Cancelled'),
  failed: t('未能完成复制', 'Copy incomplete'),
};
function text(id, value) {
  const node = el(id);
  if (node.textContent !== value) node.textContent = value;
  if (node.classList.contains('path')) node.title = value;
}
function size(bytes) {
  const index = Math.min(4, Math.floor(Math.log2(Math.max(bytes, 1)) / 10));
  return (bytes / 1024 ** index).toFixed(index ? 1 : 0) + ' ' + ['B','KB','MB','GB','TB'][index];
}
function version(bytes, when) {
  return size(bytes) + '  ·  ' + new Date(when).toLocaleString();
}

let state, closeTimer, sample, speed = '', busy = false;
function render(next) {
  const { Progress: p, Phase: phase, Conflict: c, Paused: paused } = next;
  const ended = ['complete','cancelled','failed'].includes(phase);
  const waiting = phase === 'waiting' || phase === 'scanning';
  const percent = phase === 'complete' ? 100 : Math.min(99, Math.floor(p.Bytes * 100 / (p.Total || 1)));
  text('title', c ? t('目标已有同名文件', 'File already exists') : paused ? t('已暂停','Paused') : titles[phase]);
  text('percent', c || waiting || phase === 'failed' ? '' : percent + '%');
  const extra = next.Count > 1 ? t(' 等 ' + next.Count + ' 项', ' + ' + (next.Count - 1)) : '';
  text('source', c ? c.Name : next.Source + extra);
  text('to', t('目标  ', 'To  ') + next.Destination);
  el('normal').hidden = !!c || (!p.Files && ended && phase === 'failed');
  el('question').hidden = !c;
  if (c) {
    if (next.Question !== state?.Question) el('all').checked = false;
    text('incoming', version(c.SourceSize, c.SourceTime));
    text('existing', version(c.TargetSize, c.TargetTime));
  }
  if (waiting && !paused) el('bar').removeAttribute('value');
  else el('bar').value = percent;
  const skipped = p.Skipped ? t(' · 跳过 ', ' · Skipped ') + p.Skipped : '';
  text('count', t('文件 ', 'Files ') + p.Done + ' / ' + p.Files + skipped);
  text('sizes', size(p.Bytes) + ' / ' + size(p.Total));
  text('current', ended ? '' : p.Current);
  const now = performance.now();
  if (phase !== 'copying' || paused || c) {
    speed = '';
    sample = null;
  } else if (!sample || now - sample.time > 800) {
    if (sample) {
      const bps = (p.Bytes - sample.bytes) * 1000 / (now - sample.time);
      const seconds = Math.ceil((p.Total - p.Bytes) / bps);
      speed = bps > 0 ? size(bps) + '/s' + (seconds > 0 ? t(' · 剩余约 ' + seconds + ' 秒', ' · ~' + seconds + 's left') : '') : '';
    }
    sample = { bytes: p.Bytes, time: now };
  }
  text('speed', speed);
  text('errors', [next.Error, ...(p.Errors || [])].filter(Boolean).join('\n'));
  text('pause', paused ? t('继续', 'Resume') : t('暂停', 'Pause'));
  for (const id of ['skip','newer','replace']) el(id).hidden = !c;
  el('open').hidden = !!c;
  el('cancel').hidden = ended || phase === 'stopping';
  el('pause').hidden = ended || !!c || phase === 'stopping';
  el('retry').hidden = !next.Retryable;
  el('close').hidden = !ended;
  if (phase === 'complete' && next.AutoClose && !closeTimer) closeTimer = setTimeout(() => window.runtime.Quit(), 1300);
  el('controls').hidden = false;
  state = next;
}

async function update(action) {
  if (busy && !action) return;
  const request = busy = Symbol();
  try {
    const api = window.go.paste.Window;
    if (action) await action(api);
    const snapshot = await api.Snapshot();
    if (busy === request) render(snapshot);
  } catch (err) {
    text('errors', String(err));
  } finally {
    if (busy === request) busy = false;
  }
}

window.addEventListener('DOMContentLoaded', () => {
  for (const [id, label] of Object.entries(labels)) text(id, label);
  for (const id of ['skip','newer','replace']) {
    el(id).onclick = () => update(api => api.Choose(state.Question, id, el('all').checked));
  }
  el('cancel').onclick = () => update(api => api.Cancel());
  el('pause').onclick = () => update(api => api.Pause(!state.Paused));
  el('retry').onclick = () => update(api => api.Retry());
  el('open').onclick = () => update(api => api.OpenDestination());
  el('close').onclick = () => window.runtime.Quit();
  update();
  setInterval(() => update(), 200);
});
