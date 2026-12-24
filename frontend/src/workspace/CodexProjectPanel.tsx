import { useEffect, useRef, useState } from 'react';
import { CodexAI } from '../api';
import { diagnostic, t } from '../i18n';
import Dropdown from '../components/Dropdown';
import { OpsIcon } from '../components/OpsIcon';

export type Engine = 'builtin' | 'codex' | 'local' | 'remote';
export type ProjectTurn = { goal: string; answer?: string; error?: string; diff?: string; plan?: string; log: string[] };
export type ProjectState = {
  cwd: string;
  resume?: string;
  writable?: boolean;
  run?: string;
  stopping?: boolean;
  turns: ProjectTurn[];
};
export type CodexSettings = { codexModel?: string; codexEffort?: string };
export function EnginePicker({ engine, remote, disabled, change }: {
  engine: Engine; remote: boolean; disabled?: boolean; change(e: Engine): void;
}) {
  return <div className="ai-engine">
    <Dropdown aria-label={t('助手引擎')} value={engine} disabled={disabled} popupWidth={252} onValueChange={e => change(e as Engine)}>
      <option value="builtin">{t('内置助手')}</option>
      <option value="codex">{t('Codex 运维')}</option>
      <option value="local">{t('Codex 本机项目')}</option>
      <option value="remote" disabled={!remote}>{t('Codex 远程项目')}</option>
    </Dropdown>
  </div>;
}

export function CodexOptions({ settings, change, disabled, workspace = '' }: {
  settings: CodexSettings; change(patch: CodexSettings): void; disabled: boolean; workspace?: string;
}) {
  const [version, setVersion] = useState('');
  useEffect(() => {
    let live = true;
    setVersion('');
    CodexAI.check(workspace).then(v => { if (live) setVersion(v); }, error => { if (live) setVersion(diagnostic(error)); });
    return () => { live = false; };
  }, [workspace]);
  return <div className="ai-codex-options">
    <input className="input" aria-label={t('Codex 模型')} placeholder={t('CLI 默认模型')} disabled={disabled}
      maxLength={256} value={settings.codexModel ?? ''} onChange={event => change({ codexModel: event.target.value })} />
    <Dropdown aria-label={t('推理强度')} disabled={disabled} value={settings.codexEffort ?? ''}
      onValueChange={codexEffort => change({ codexEffort })}>
      <option value="">{t('模型默认')}</option>
      <option value="low">{t('低')}</option><option value="medium">{t('中')}</option>
      <option value="high">{t('高')}</option><option value="xhigh">{t('超高')}</option>
    </Dropdown>
    <small role="status">{version}</small>
  </div>;
}

export function CodexProjectPanel({ engine, state, settings, goal, remote, locked, change, patch, send, stop, picker }: {
  engine: Engine; state: ProjectState; settings: CodexSettings; goal: string; remote?: string; locked: boolean;
  change(fields: CodexSettings & {goal?: string}): void; patch(fields: Partial<ProjectState>): void;
  send(): void; stop(): void; picker: React.ReactNode;
}) {
  const [error, setError] = useState('');
  const [steering, setSteering] = useState('');
  const messages = useRef<HTMLDivElement>(null);
  const busy = !!state.run;
  const isRemote = engine === 'remote';
  const blocked = locked || (isRemote && !remote);
  useEffect(() => {
    const box = messages.current;
    if (box && (box.scrollHeight - box.scrollTop - box.clientHeight < 120 || !busy)) box.scrollTop = box.scrollHeight;
  }, [state.turns, busy]);
  async function chooseDirectory() {
    try {
      const cwd = await CodexAI.folder();
      if (cwd) patch({ cwd });
    } catch (e) { setError(diagnostic(e)); }
  }
  async function submit() {
    setError('');
    if (!state.run) { send(); return; }
    try {
      if (await CodexAI.steer(state.run, steering.trim())) setSteering('');
      else setError(t('未能追加指令，请检查运行状态或移除敏感信息。'));
    } catch (e) { setError(diagnostic(e)); }
  }
  const text = busy ? steering : goal;
  const canSend = !blocked && !!state.cwd.trim() && !!text.trim() && !state.stopping;
  return <div className="ai-conversation ai-project" data-empty={!state.turns.length}>
    {!state.turns.length && <div className="ai-start">
      <h2><OpsIcon name="ai" size={30} />{t(isRemote ? '远程项目' : '本机项目')}</h2>
      <p>{state.resume ? t('已关联 Codex 会话，发送后继续上次任务。') : t('选择可信项目目录，直接描述要解决的问题。')}</p>
    </div>}
    <div className="ai-messages" hidden={!state.turns.length} ref={messages} aria-label={t('会话消息')}>
      {state.turns.map((turn, i) => <article key={i}>
        <p className="ai-user-message">{turn.goal}</p>
        {turn.plan && <pre>{turn.plan}</pre>}
        {!!turn.log.length && <details><summary>{t('运行记录')} · {turn.log.length}</summary>
          <pre>{turn.log.join('\n')}</pre></details>}
        {turn.answer && <div className="ai-answer">{turn.answer}</div>}
        {turn.diff && <details><summary>{t('变更差异')}</summary><pre>{turn.diff}</pre></details>}
        {turn.error && <small role="alert" className="ai-error">{turn.error}</small>}
        {busy && i === state.turns.length - 1 && <p role="status">{state.stopping ? t('正在停止…') : turn.log.at(-1) || t('正在请求模型…')}</p>}
      </article>)}
    </div>
    <form className="ai-composer" onSubmit={e => { e.preventDefault(); if (canSend) void submit(); }}>
      <div className="ai-project-dir">
        <input aria-label={t('项目目录')} className="input" placeholder={t('项目绝对路径')} value={state.cwd} disabled={busy || !!state.resume}
          onChange={e => patch({ cwd: e.target.value })} />
        {!isRemote && !state.resume && <button type="button" className="btn" disabled={busy} onClick={() => void chooseDirectory()}>{t('选择目录')}</button>}
      </div>
      <textarea className="input" aria-label={t(busy ? '追加指令' : '向 AI 提问')} placeholder={t(busy ? '追加指令' : '描述项目任务')}
        value={text} onChange={e => busy ? setSteering(e.target.value) : change({ goal: e.target.value })}
        onKeyDown={event => {
          if (!event.nativeEvent.isComposing && event.key === 'Enter' && (event.ctrlKey || event.metaKey) && canSend) {
            event.preventDefault(); void submit();
          }
        }} />
      {!blocked && <CodexOptions settings={settings} change={change} disabled={busy} workspace={isRemote ? remote : ''} />}
      {blocked && <small role="alert" className="ai-error">{t('请检查主机连接和仅本机限制。')}</small>}
      {error && <small role="alert" className="ai-error">{error}</small>}
      <footer className="ai-actions ai-model-controls">
        <label className="ai-write"><input type="checkbox" disabled={busy} checked={!!state.writable}
          onChange={e => patch({ writable: e.target.checked })} />{t('允许工作区写入')}</label>
        {busy && <button type="button" className="btn btn-danger-ghost" disabled={state.stopping} onClick={stop}>{t('停止')}</button>}
        <button className="btn btn-primary" type="submit" disabled={!canSend}><OpsIcon name="send" />{t(busy ? '追加指令' : '发送')}</button>
      </footer>
      <div className="ai-data-preview">{picker}<span>{t('使用 Codex 账号及计费，项目内容可能外发。')}</span></div>
    </form>
  </div>;
}
