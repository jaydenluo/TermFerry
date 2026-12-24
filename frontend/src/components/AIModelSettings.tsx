import AIRoutingSettings from './AIRoutingSettings';
import PasswordToggle from './PasswordToggle';
import { useEffect, useId, useRef, useState } from 'react';
import type { aimodel } from '../../wailsjs/go/models';
import { BrowserOpenURL } from '../../wailsjs/runtime/runtime';
import App from '../api';
import { diagnostic, t } from '../i18n';
import { useConfirmation } from './ConfirmationDialog';
import Dropdown from './Dropdown';
import { compareGPTModels } from '../workspace/gptModelOrder';
import './aiModelSettings.css';

type Config = aimodel.Config;

const defaultGPTModel = 'gpt-6.3-astra';
const tokenFlsURL = 'https://www.tokenfls.com';
const providers = [
  { id: 'openai', name: 'TokenFLS GPT', url: 'https://www.tokenfls.com/v1' },
  { id: 'ollama', name: 'Ollama（本机）', url: 'http://127.0.0.1:11434' },
  { id: 'custom', name: '自定义（兼容 OpenAI）', url: '' },
  { id: 'anthropic', name: 'Anthropic', url: 'https://api.anthropic.com/v1', model: '' },
  { id: 'deepseek', name: 'DeepSeek', url: 'https://api.deepseek.com/v1', model: '' },
  { id: 'qwen', name: '通义千问', url: 'https://dashscope.aliyuncs.com/compatible-mode/v1', model: '' },
  { id: 'glm', name: '智谱 GLM', url: 'https://open.bigmodel.cn/api/paas/v4', model: '' },
  { id: 'minimax', name: 'MiniMax', url: 'https://api.minimaxi.com/v1', model: '' },
];

function preset(provider: string) {
  return providers.find(item => item.id === provider)!;
}

function defaults(provider: string): Config {
  const { url } = preset(provider);
  return { id: '', provider, baseUrl: url, model: provider === 'ollama' ? 'qwen2.5:1.5b' : preset(provider).model ?? defaultGPTModel, hasKey: false, tools: false };
}

export default function AIModelSettings() {
  const confirm = useConfirmation();
  const [models, setModels] = useState<Config[]>([]);
  const [editing, setEditing] = useState<Config>();
  const [testing, setTesting] = useState('');
  const [error, setError] = useState('');
  const [status, setStatus] = useState('');
  const active = useRef('');

  useEffect(() => {
    let mounted = true;
    App.ListAIModels().then(items => { if (mounted) setModels(items ?? []); })
      .catch(err => { if (mounted) setError(diagnostic(err)); });
    return () => {
      mounted = false;
      if (active.current) void App.CancelAIModelTest(active.current).catch(() => {});
    };
  }, []);

  function reset() {
    setError('');
    setStatus('');
  }

  async function remove(item: Config) {
    if (!await confirm({ title: t('删除模型配置'), message: t('删除 {0} 及其本地凭据？', item.model),
      actionLabel: t('删除'), danger: true })) return;
    reset();
    try {
      await App.DeleteAIModel(item.id);
      setModels(current => current.filter(model => model.id !== item.id));
    } catch (err) { setError(diagnostic(err)); }
  }

  async function test(item: Config, tools: boolean) {
    if (active.current) return;
    reset();
    active.current = item.id;
    setTesting(item.id);
    try {
      await App.TestAIModel(item.id, tools);
      setStatus(tools ? t('{0} 工具往返成功', item.model) : t('{0} 流式连接成功', item.model));
    } catch (err) { setError(diagnostic(err)); }
    finally {
      try { setModels(await App.ListAIModels()); } catch (err) { setError(diagnostic(err)); }
      active.current = '';
      setTesting('');
    }
  }

  return (
    <section className="settings-card" aria-labelledby="ai-model-title">
      <div className="settings-heading">
        <h2 id="ai-model-title">{t('AI 模型')}</h2>
        <button type="button" className="btn btn-primary" disabled={!!testing}
          onClick={() => { reset(); setEditing(defaults('openai')); }}>{t(models.length ? '添加模型' : '配置 API Key')}</button>
      </div>
      <p>{t('API Key 加密保存在本机。使用诊断和执行前，请先测试工具调用。')}</p>
      {models.map(item => (
        <div key={item.id} className="ai-model-row">
          <div>
            <strong>{t(preset(item.provider).name)} · {item.model}</strong>
            <p>{item.baseUrl}</p>
            <p>{item.hasKey ? t('已设置 API Key') : t('未设置 API Key')} · <span className={item.tools ? 'tone-ok' : ''}>
              {item.tools ? t('已验证工具调用') : t('仅问答')}</span></p>
          </div>
          <div className="ai-model-actions">
            {testing === item.id ?
              <button type="button" className="btn btn-ghost" onClick={() => void App.CancelAIModelTest(item.id)
                .catch(err => setError(diagnostic(err)))}>{t('取消测试')}</button> :
              <>
                <button type="button" className="btn btn-ghost" disabled={!!testing} onClick={() => void test(item, false)}>{t('测试连接')}</button>
                <button type="button" className="btn btn-ghost" disabled={!!testing} onClick={() => void test(item, true)}>{t('测试工具调用')}</button>
                <button type="button" className="btn btn-ghost" disabled={!!testing} onClick={() => { reset(); setEditing(item); }}>{t('编辑')}</button>
                <button type="button" className="btn btn-danger-ghost" disabled={!!testing} onClick={() => void remove(item)}>{t('删除')}</button>
              </>}
          </div>
        </div>
      ))}
      {!!models.length && <AIRoutingSettings key={JSON.stringify(models)} models={models} />}
      {error && <p className="settings-save-error" role="alert">{error}</p>}
      {status && <p role="status">{status}</p>}
      {editing && <ModelEditor initial={editing} close={() => setEditing(undefined)} saved={item => {
        setModels(current => editing.id ? current.map(model => model.id === item.id ? item : model) : [...current, item]);
        setEditing(undefined);
      }} />}
    </section>
  );
}

function ModelEditor({ initial, close, saved }: { initial: Config; close(): void; saved(item: Config): void }) {
  const dialog = useRef<HTMLDialogElement>(null);
  const keyId = useId();
  const catalogStatusId = useId();
  const catalogRequest = useRef(0);
  const fetchingCatalog = useRef(false);
  const [inputKey, setInputKey] = useState('');
  const [savedKey, setSavedKey] = useState('');
  const [showKey, setShowKey] = useState(false);
  const [readingKey, setReadingKey] = useState(false);
  const [draft, setDraft] = useState(initial);
  const [clear, setClear] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [remoteModels, setRemoteModels] = useState<string[]>();
  const [catalogStatus, setCatalogStatus] = useState('');
  const optional = draft.provider === 'custom' || draft.provider === 'ollama';
  const catalogSupported = draft.provider !== 'glm' && draft.provider !== 'minimax';
  const destinationChanged = initial.provider !== draft.provider || initial.baseUrl !== draft.baseUrl.trim().replace(/\/+$/, '');
  const keep = initial.hasKey && !destinationChanged;

  function resetCatalog() {
    catalogRequest.current++;
    fetchingCatalog.current = false;
    setRemoteModels(undefined);
    setCatalogStatus('');
  }

  function resetKey() {
    setInputKey('');
    setSavedKey('');
    setShowKey(false);
    resetCatalog();
  }

  async function loadCatalog() {
    if (fetchingCatalog.current || busy || readingKey) return;
    const useSavedKey = keep && !clear && !inputKey.trim();
    if (!catalogSupported) {
      setCatalogStatus(t('当前接口不提供自动模型列表，可手动输入。'));
      return;
    }
    if (!draft.baseUrl.trim()) {
      setCatalogStatus(t('填写接口地址后即可获取模型列表。'));
      return;
    }
    if (!optional && !useSavedKey && !inputKey.trim()) {
      setCatalogStatus(t('请先填写 API Key'));
      return;
    }
    const request = ++catalogRequest.current;
    fetchingCatalog.current = true;
    setCatalogStatus(t('正在获取模型列表…'));
    try {
      const models = await App.DiscoverGPTModels(draft, inputKey, useSavedKey);
      if (request !== catalogRequest.current) return;
      setRemoteModels([...(models ?? [])].sort(compareGPTModels));
      setCatalogStatus(models?.length ? t('已获取 {0} 个模型', models.length) : t('接口没有返回模型，可手动输入。'));
    } catch (err) {
      if (request === catalogRequest.current) {
        setRemoteModels([]);
        setCatalogStatus(t('获取模型列表失败，可手动输入或重新展开下拉。{0}', diagnostic(err)));
      }
    } finally {
      if (request === catalogRequest.current) fetchingCatalog.current = false;
    }
  }

  async function toggleKey() {
    if (showKey) {
      setSavedKey('');
      setShowKey(false);
      return;
    }
    if (keep && !inputKey) {
      setReadingKey(true);
      try {
        setSavedKey(await App.RevealAIModelKey(initial.id));
      } catch (err) {
        setError(diagnostic(err));
        return;
      } finally {
        setReadingKey(false);
      }
    }
    setShowKey(true);
  }

  useEffect(() => {
    const node = dialog.current!;
    node.showModal();
    return () => {
      catalogRequest.current++;
      fetchingCatalog.current = false;
      node.close();
    };
  }, []);

  return (
    <dialog ref={dialog} className="file-action-dialog ai-model-editor" aria-labelledby="model-editor-title"
      onCancel={event => { event.preventDefault(); if (!busy) close(); }}>
      <header className="modal-head">
        <h2 className="modal-title" id="model-editor-title">{draft.id ? t('编辑模型') : t('添加模型')}</h2>
      </header>
      <form className="modal-body" autoComplete="off" onSubmit={async event => {
        event.preventDefault();
        if (busy || readingKey) return;
        setBusy(true);
        setError('');
        try { saved(await App.SaveAIModel(draft, inputKey, clear)); }
        catch (err) { setError(diagnostic(err)); setBusy(false); }
      }}>
        <div className="field">
          <span className="field-label" id="model-provider">{t('AI 接口')}</span>
          <Dropdown disabled={busy || readingKey} aria-labelledby="model-provider" value={draft.provider} onValueChange={provider => {
            if (provider === draft.provider) return;
            setDraft({ ...defaults(provider), id: initial.id });
            resetKey();
            setClear(false);
          }}>
            {providers.map(item => <option value={item.id} key={item.id}>{t(item.name)}</option>)}
          </Dropdown>
        </div>
        <label className="field">
          <span className="field-label">{t('接口地址')}</span>
          <input className="input mono" type="url" required disabled={busy || readingKey} spellCheck={false} value={draft.baseUrl}
            placeholder="https://example.com/v1" onChange={e => {
              resetKey();
              setDraft({ ...draft, baseUrl: e.target.value });
            }} />
        </label>
        <div className="field">
          <label htmlFor={keyId} className="field-label">API Key{optional && t('（可选）')}</label>
          <div className="pw-field">
            <input id={keyId} className="input" type={showKey ? 'text' : 'password'} autoComplete="new-password" autoFocus={!initial.id}
              disabled={busy || clear || readingKey} value={savedKey || inputKey}
              onChange={event => { setSavedKey(''); setInputKey(event.target.value); resetCatalog(); }}
              placeholder={keep && !clear ? '**********' : ''} required={!clear && !keep && (!optional || initial.hasKey)} />
            <PasswordToggle inputId={keyId} visible={showKey} disabled={busy || clear || readingKey}
              label={t(showKey ? '隐藏 API Key' : '显示 API Key')} onToggle={() => void toggleKey()} />
          </div>
          {draft.provider === 'openai' && draft.baseUrl === preset('openai').url && <button type="button" className="btn btn-ghost ai-key-link" disabled={busy || readingKey}
            onClick={() => BrowserOpenURL(tokenFlsURL)}>{t('获取 API Key')}</button>}
        </div>
        {initial.hasKey && destinationChanged && <p>{t('更换供应商或地址后，请重新输入 API Key。')}</p>}
        {initial.hasKey && optional && <label className="settings-toggle">
          <input type="checkbox" checked={clear} disabled={busy || readingKey} onChange={e => {
            resetKey();
            setClear(e.target.checked);
          }} />{t('移除已保存的 API Key')}
        </label>}
        <div className="field">
          <span className="field-label" id="model-name">{t('模型名称')}</span>
          <Dropdown required disabled={busy || readingKey} aria-labelledby="model-name" aria-describedby={catalogStatusId} value={draft.model}
            placeholder={t('输入模型名称')} suggestions={remoteModels ?? []}
            emptyMessage={catalogStatus || t('展开下拉可从当前接口获取模型，也可手动输入。')}
            onOpen={() => void loadCatalog()}
            onValueChange={model => setDraft({ ...draft, model })} />
          <small id={catalogStatusId} className="hint" role="status">
            {catalogStatus || t('展开下拉可从当前接口获取模型，也可手动输入。')}
          </small>
        </div>
        <p>{t('保存后仅允许问答，工具调用需通过测试。')}</p>
        {error && <p className="settings-save-error" role="alert">{error}</p>}
        <footer className="modal-footer">
          <button type="button" className="btn btn-ghost" disabled={busy} onClick={close}>{t('取消')}</button>
          <button type="submit" className="btn btn-primary" disabled={busy || readingKey}>{t('保存')}</button>
        </footer>
      </form>
    </dialog>
  );
}
