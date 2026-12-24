import { useAnchoredPopup } from '../components/useAnchoredPopup';
import { useEffect, useId, useRef, useState } from 'react';
import type { aimodel } from '../../wailsjs/go/models';
import Dropdown from '../components/Dropdown';
import { t } from '../i18n';
import { compareGPTModels } from './gptModelOrder';

const levels = ['low', 'medium', 'high', 'xhigh', 'max'] as const;
const labels = ['低', '中', '高', '超高', '最高'];
export type Effort = typeof levels[number] | '';

// An empty string explicitly asks for the provider default.
export function effectiveEffort(model?: aimodel.Config, value: Effort = 'high'): Effort {
  const choices = levels.slice(0, model?.effortLevels ?? 0);
  if (!choices.length || !value) return '';
  return choices.includes(value) ? value : 'high';
}

function displayName(name: string) {
  if (!name.startsWith('gpt-')) return name;
  return name.slice(4).replace(/[-_]([a-z])/gi, (_, letter: string) => ' ' + letter.toUpperCase());
}

export function AIModelPicker({ models, selected, modelId, modelName, effort, disabled, change, onSettings, catalogStatus, refreshCatalog }: {
  models: aimodel.Config[];
  selected?: aimodel.Config;
  modelId: string;
  modelName?: string;
  catalogStatus?: string;
  refreshCatalog?(): void;
  effort: Effort;
  disabled: boolean;
  change(modelId: string, modelName?: string, effort?: Effort): void;
  onSettings?(): void;
}) {
  const [expanded, setExpanded] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const panel = useRef<HTMLDivElement>(null);
  const id = useId();
  const count = selected?.effortLevels ?? 0;
  const index = effort ? levels.indexOf(effort) : 2;
  const label = effort ? t(labels[index]) : t('模型默认');
  const name = selected ? displayName(selected.model) : t(modelId ? '模型不可用' : '默认模型');
  const open = expanded && !disabled;
  const choiceKey = (item: aimodel.Config) => JSON.stringify([item.id, item.model]);
  const selectedChoice = modelId && selected ? choiceKey(selected) : '';

  useAnchoredPopup(open, trigger, panel, { minWidth: 300, align: 'end' });
  useEffect(() => {
    if (disabled) setExpanded(false);
    if (!open) return;
    function outside(event: Event) {
      if (!root.current?.contains(event.target as Node)) setExpanded(false);
    }
    document.addEventListener('click', outside);
    return () => document.removeEventListener('click', outside);
  }, [open, disabled]);

  return <div className="ai-model-picker" ref={root} onKeyDown={event => {
    if (open && event.key === 'Escape' && !event.defaultPrevented) {
      event.preventDefault();
      event.stopPropagation();
      setExpanded(false);
      trigger.current?.focus();
    }
  }}>
    <button type="button" className="ai-model-trigger" ref={trigger} aria-label={t('模型设置')}
      aria-expanded={open} aria-controls={open ? id : undefined} disabled={disabled}
      title={[!modelId && t('默认模型'), selected?.model, count > 0 && label].filter(Boolean).join(' · ')}
      onClick={() => !models.length && onSettings ? onSettings() : setExpanded(value => !value)}>
      <span>{models.length ? name : t('配置模型')}</span>
      {count > 0 && <span>{label}</span>}
    </button>
    {open && <div ref={panel} id={id} className="ai-model-card anchored-popup" role="group" aria-label={t('模型设置')}>
        <header>
          <strong>{count ? label : t('模型')}</strong>
          <button type="button" aria-label={t('恢复默认')} title={t('恢复默认模型和推理强度')}
            onClick={() => change('')}>
            <svg width="19" height="19" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <path d="M3 4v6h6M3.5 10a9 9 0 1 1 .6 6" />
            </svg>
          </button>
        </header>
        <Dropdown aria-label={t('模型')} value={selectedChoice} onOpen={refreshCatalog}
          onValueChange={next => {
            if (next === selectedChoice) return;
            const option = models.find(item => choiceKey(item) === next);
            change(option?.id ?? '', option?.model);
          }}>
          <option value=""><span className="ai-model-brief">{name}</span><span className="ai-model-detail">{t('默认模型')}</span></option>
          {[...models].sort((left, right) => compareGPTModels(left.model, right.model)).map(item => <option key={choiceKey(item)} value={choiceKey(item)}>
            <span className="ai-model-brief">{displayName(item.model)}</span>
            <span className="ai-model-detail">{item.model}</span>
          </option>)}
        </Dropdown>
        {count > 1 && <div className="ai-effort">
          <div className="ai-effort-track" data-default={!effort}>
            <div className="ai-effort-ticks" aria-hidden="true">
              <i style={{width: (index / (count - 1) * 100) + '%'}} />
              {levels.slice(0, count).map(level => <span key={level} />)}
            </div>
            <input type="range" min={0} max={count - 1} step={1} value={index}
              aria-label={t('推理强度')} aria-valuetext={label}
              onChange={event => change(modelId, modelName, levels[event.currentTarget.valueAsNumber])}
              onClick={event => { if (!effort) change(modelId, modelName, levels[event.currentTarget.valueAsNumber]); }} />
          </div>
          <button type="button" className="ai-effort-default" aria-label={t('使用模型默认强度')}
            title={t('使用模型默认强度')} aria-pressed={!effort}
            onClick={() => change(modelId, modelName, effort ? '' : 'high')}>
            <svg width="23" height="18" viewBox="0 0 24 18" aria-hidden="true" fill="none" stroke="currentColor" strokeWidth="1.7">
              <path d="M12 9C9 5 7.5 3.7 5.8 3.7a5.3 5.3 0 0 0 0 10.6C10.3 14.3 13.7 3.7 18.2 3.7a5.3 5.3 0 0 1 0 10.6C16.4 14.3 15 13 12 9Z" />
            </svg>
          </button>
        </div>}
        {refreshCatalog && <small role="status" className="ai-catalog-status">{catalogStatus || selected?.model}</small>}
    </div>}
  </div>;
}
