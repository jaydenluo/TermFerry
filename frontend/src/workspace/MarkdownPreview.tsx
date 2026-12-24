import React from 'react';
import { t } from '../i18n';
import './markdownPreview.css';

function escape(value: string) {
  return value.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
}
function inline(value: string) {
  let result = escape(value);
  result = result.replace(/`([^`]+)`/g, '<code>$1</code>');
  result = result.replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>').replace(/__([^_]+)__/g, '<strong>$1</strong>');
  result = result.replace(/\*([^*]+)\*/g, '<em>$1</em>').replace(/_([^_]+)_/g, '<em>$1</em>');
  result = result.replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g, '<a href="$2" target="_blank" rel="noreferrer">$1</a>');
  return result;
}
export function markdownToHtml(markdown: string) {
  const lines = markdown.replace(/\r\n?/g, '\n').split('\n');
  const out: string[] = [];
  let code: string[] | undefined;
  let list: 'ul' | 'ol' | undefined;
  const closeList = () => { if (list) { out.push(`</${list}>`); list = undefined; } };
  for (const line of lines) {
    if (/^\s*```/.test(line)) { if (code) { out.push(`<pre><code>${escape(code.join('\n'))}</code></pre>`); code = undefined; } else { closeList(); code = []; } continue; }
    if (code) { code.push(line); continue; }
    const heading = line.match(/^\s*(#{1,6})\s+(.+?)\s*#*$/);
    if (heading) { closeList(); const level = heading[1].length; out.push(`<h${level}>${inline(heading[2])}</h${level}>`); continue; }
    const item = line.match(/^\s*[-*+]\s+(.+)$/) ?? line.match(/^\s*\d+\.\s+(.+)$/);
    if (item) { const next: 'ul' | 'ol' = /^\s*\d+\./.test(line) ? 'ol' : 'ul'; if (list !== next) { closeList(); out.push(`<${next}>`); list = next; } out.push(`<li>${inline(item[1])}</li>`); continue; }
    if (!line.trim()) { closeList(); continue; }
    closeList(); out.push(`<p>${inline(line)}</p>`);
  }
  if (code) out.push(`<pre><code>${escape(code.join('\n'))}</code></pre>`);
  closeList();
  return out.join('');
}
export default function MarkdownPreview({ content }: { content: string }) {
  return <article className="markdown-preview" aria-label={t('Markdown 预览')} dangerouslySetInnerHTML={{ __html: markdownToHtml(content) }} />;
}
