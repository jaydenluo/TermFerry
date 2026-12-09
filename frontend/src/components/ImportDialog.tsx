import { diagnostic, t } from '../i18n';
import React, { useState } from 'react';
import AppAPI from '../api';
import { Field, Modal } from './ServerDialog';

interface Props {
  vaultOk: boolean;
  onClose(): void;
  onImported(): void;
}

const SAMPLE = `192.168.1.10,22,root,Passw0rd!,web-01,生产环境
192.168.1.11,22,root,Passw0rd!,web-02,生产环境
10.0.0.5,2222,deploy,,db-01,数据库`;

export default function ImportDialog(p: Props) {
  const [csv, setCsv] = useState('');
  const [group, setGroup] = useState('');
  const [remember, setRemember] = useState(false);
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<{ success: number; failed: number; errors: string[] } | null>(null);
  const [error, setError] = useState('');

  const submit = async () => {
    setError('');
    setResult(null);
    if (!csv.trim()) {
      setError(t("请粘贴 CSV 内容"));
      return;
    }
    setBusy(true);
    try {
      const res = await AppAPI.ImportServers({
        csv,
        defaultGroup: group,
        rememberPassword: remember,
      });
      setResult(res);
      if (res.failed === 0) {
        p.onImported();
      }
    } catch (e) {
      setError(diagnostic(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal title={t("批量导入服务器")} onClose={p.onClose} width={640}>
      {error && <div className="alert alert-error">{error}</div>}

      {result && (
        <div className={`alert ${result.failed === 0 ? 'alert-ok' : 'alert-warn'}`}>
          {t("成功")}{' '}{result.success}{' '}{t("台，失败")}{' '}{result.failed}{' '}{t("台")}
          {result.errors.length > 0 && (
            <ul className="error-list">
              {result.errors.map((e, i) => (
                <li key={i}>{diagnostic(e)}</li>
              ))}
            </ul>
          )}
        </div>
      )}

      <div className="hint hint-block">
        {t("每行一台，逗号分隔：")}<code>{t("IP, 端口, 用户, 密码, 别名(可选), 分组(可选)")}</code>{t("。\n        别名留空时自动生成「IP-端口」。密码列留空表示不保存密码。")}
      </div>

      <Field label={t("CSV 内容")}>
        <textarea
          className="input textarea"
          rows={9}
          value={csv}
          onChange={(e) => setCsv(e.target.value)}
          placeholder={t(SAMPLE)}
        />
      </Field>

      <div className="form-grid">
        <Field label={t("默认分组")} hint={t("当行内未指定分组时使用")}>
          <input className="input" value={group} onChange={(e) => setGroup(e.target.value)} />
        </Field>
      </div>

      <label className="checkbox-inline">
        <input type="checkbox" checked={remember} onChange={(e) => setRemember(e.target.checked)} />
        {p.vaultOk ? t("把密码存入系统钥匙串") : t("系统钥匙串不可用，密码将不保存")}
      </label>

      <div className="modal-footer">
        <button className="btn btn-ghost" onClick={p.onClose}>
          {t("关闭")}
        </button>
        <button className="btn btn-primary" onClick={submit} disabled={busy}>
          {busy ? t("导入中…") : t("开始导入")}
        </button>
      </div>
    </Modal>
  );
}
