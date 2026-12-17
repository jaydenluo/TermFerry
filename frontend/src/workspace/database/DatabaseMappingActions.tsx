import { useLayoutEffect, useRef, useState } from 'react';
import { CancelDatabaseRequest, ConfigureDatabaseMapping } from '../../../wailsjs/go/main/App';
import { service } from '../../../wailsjs/go/models';
import { diagnostic, t } from '../../i18n';

export type MappingRule = service.DatabaseMappingRule;
type MappingAction = 'suggest' | 'save' | 'load';

export function mappingText(fields?: service.DatabaseCompareMapping[]) {
  return (fields ?? []).map(({ source, target }) => source + ' → ' + target).join('\n');
}

export function useDatabaseMapping(source: service.DatabaseCompareEndpoint, target: service.DatabaseCompareEndpoint,
  mode: string, createTarget = false, visible = true) {
  const [busy, setBusy] = useState(false);
  const [notes, setNotes] = useState<string[]>([]);
  const [error, setError] = useState('');
  const [scopeSource, scopeTarget] = [source, target].map((endpoint) => JSON.stringify(endpoint));
  const pending = useRef<{ id: string; workspaceId: string }>();

  function cancel() {
    const active = pending.current;
    pending.current = undefined;
    if (active) void CancelDatabaseRequest(active.workspaceId, active.id).catch(() => {});
  }

  useLayoutEffect(() => {
    setBusy(false);
    setNotes([]);
    setError('');
    return cancel;
  }, [scopeSource, scopeTarget, mode, createTarget, visible]);

  async function run(action: MappingAction, rules: () => Partial<MappingRule>[],
    apply: (rows: MappingRule[]) => void) {
    if (pending.current) return;
    const active = { id: crypto.randomUUID(), workspaceId: source.workspaceId };
    pending.current = active;
    setError('');
    setNotes([]);
    setBusy(true);
    try {
      const result = await ConfigureDatabaseMapping(service.DatabaseMappingInput.createFrom({
        source, target, mode, action, createTarget, rules: rules(),
      }), active.id);
      if (pending.current !== active) return;
      if (result.rules?.length) apply(result.rules);
      setNotes([...(result.notes ?? []), ...(action === 'save' ? [t('已保存映射规则')] : [])]);
    } catch (failure) {
      if (pending.current === active) setError(diagnostic(failure));
    } finally {
      if (pending.current === active) {
        pending.current = undefined;
        setBusy(false);
      }
    }
  }

  return { busy, error, notes, run, cancel: () => { cancel(); setBusy(false); } };
}

export function DatabaseMappingActions({ mapping, disabled, canSave, onAction }: {
  mapping: ReturnType<typeof useDatabaseMapping>; disabled: boolean; canSave: boolean;
  onAction(action: MappingAction): void;
}) {
  return <>
    <div className="db-compare-actions">
      <button className="btn" type="button" disabled={disabled || mapping.busy} onClick={() => onAction('suggest')}>{t('自动匹配')}</button>
      <button className="btn" type="button" disabled={disabled || mapping.busy || !canSave} onClick={() => onAction('save')}>{t('保存映射规则')}</button>
      <button className="btn" type="button" disabled={disabled || mapping.busy} onClick={() => onAction('load')}>{t('读取映射规则')}</button>
      {mapping.busy && <button className="btn" type="button" onClick={mapping.cancel}>{t('取消匹配')}</button>}
    </div>
    {mapping.error && <p className="alert alert-error" role="alert">{mapping.error}</p>}
    <DatabaseMappingNotes notes={mapping.notes} />
  </>;
}

export function DatabaseMappingNotes({ notes }: { notes?: string[] }) {
  return notes?.length ? <ul className="db-form-wide db-mapping-notes" role="status">
    {notes.map((note, index) => <li key={index}>{diagnostic(note)}</li>)}
  </ul> : null;
}
