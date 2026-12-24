import { useState } from 'react';
import { service, type aimodel } from '../../wailsjs/go/models';
import { AIUsage, GetAIPolicy, SaveAIPolicy } from '../../wailsjs/go/main/App';
import { diagnostic, t } from '../i18n';
import Dropdown from './Dropdown';

const purposes: Record<string, string> = { qa: '问答', complex: '诊断、规划与执行', logs: '日志', sensitive: '敏感数据（仅本机）' };

export default function AIRoutingSettings({ models }: { models: aimodel.Config[] }) {
  const [draft, setDraft] = useState<service.AIPolicy>();
  const [total, setTotal] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [saved, setSaved] = useState(false);

  async function load(save = false) {
    setBusy(true);
    setError('');
    setSaved(false);
    try {
      if (save && draft) {
        await SaveAIPolicy(draft.automatic ? new service.AIPolicy({ automatic: true, daily: '', perTask: '' }) : draft);
        setSaved(true);
      }
      const [current, usage] = await Promise.all([GetAIPolicy(), AIUsage()]);
      setDraft(current);
      const day = usage?.[0];
      if (day) setTotal(((day.measured.micros + day.estimated.micros + day.reserved.micros) / 1e6).toFixed(6));
    } catch (err) { setError(diagnostic(err)); }
    finally { setBusy(false); }
  }

  function change(patch: Partial<service.AIPolicy>) {
    setSaved(false);
    setDraft(new service.AIPolicy({ ...draft, ...patch }));
  }
  return <div className="ai-policy">
    <button className="btn btn-ghost" type="button" aria-expanded={!!draft} disabled={busy}
      onClick={() => draft ? setDraft(undefined) : void load()}>{t('费用与备用模型')}</button>
    {error && <p role="alert">{error}</p>}
    {draft && <form onSubmit={event => { event.preventDefault(); void load(true); }}>
      <fieldset disabled={busy}>
        <label className="settings-toggle"><input type="checkbox" checked={!draft.automatic}
          onChange={e => change({ automatic: !e.target.checked })} />{t('启用预算和自定义路由')}</label>
        {draft.automatic ? <p>{t('自动模式使用供应商计费，不限制费用，不自动切换到其他接口。')}</p> : <>
          <p>{t('金额单位为美元，按每百万 Token 设置单价。预算含测试和重试，未返回用量时按预留量估算。仅本机允许零单价。')}</p>
          <div className="ai-policy-row">
            {(['daily', 'perTask'] as const).map(key => <label key={key}>{t(key === 'daily' ? '每日预算' : '单任务预算')}
              <input className="input" inputMode="decimal" required value={draft[key]} onChange={e => change({ [key]: e.target.value })} /></label>)}
          </div>
          {draft.rates.map(rate => {
            const model = models.find(m => m.id === rate.id);
            return <div key={rate.id} className="ai-policy-row">
              <span>{model?.model} · {model?.baseUrl}</span>
              {(['input','output'] as const).map(key => <label key={key}>{t(key === 'input' ? '输入单价' : '输出单价')}
                <input className="input" inputMode="decimal" value={rate[key]} onChange={e => change({
                  rates: draft.rates.map(r => r.id === rate.id ? { ...r, [key]: e.target.value } : r),
                })} /></label>)}
            </div>;
          })}
          {Object.entries(purposes).map(([purpose, label]) => {
            const route = draft.routes.find(r => r.purpose === purpose) ?? { purpose, primary: '', backup: '' };
            return <div key={purpose} className="ai-policy-row">
              <span>{t(label)}</span>
              {(['primary','backup'] as const).map(key => {
                const title = t(key === 'primary' ? '主模型' : '备用模型');
                return <div key={key}>{title}
                  <Dropdown aria-label={t(label) + ' · ' + title} value={route[key]} disabled={busy || (key === 'backup' && !route.primary)}
                    onValueChange={id => change({ routes: [...draft.routes.filter(r => r.purpose !== purpose),
                      { ...route, [key]: id, ...(key === 'primary' && (!id || route.backup === id) ? { backup: '' } : {}) }] })}>
                    <option value="">{t('未配置')}</option>
                    {models.filter(m => (purpose !== 'sensitive' || draft.rates.find(r => r.id === m.id)?.local)
                      && (key === 'primary' || m.id !== route.primary)).map(m =>
                      <option key={m.id} value={m.id}>{m.model} · {m.baseUrl}</option>)}
                  </Dropdown>
                </div>;
              })}
            </div>;
          })}
          <p>{t('手动指定模型时不回退。敏感数据仅允许本机模型。')}</p>
        </>}
        {total && <p>{t('今日预算用量（含估算与预留）') + ' $' + total}</p>}
        <button type="submit" className="btn btn-primary">{t('保存费用设置')}</button>
        {saved && <span role="status">{t('已保存')}</span>}
      </fieldset>
    </form>}
  </div>;
}
