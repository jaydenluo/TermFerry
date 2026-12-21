import React, { useState } from 'react';
import { diagnostic, t } from '../i18n';
import AppAPI from '../api';
import type { service } from '../../wailsjs/go/models';
import { Field, Modal } from './ServerDialog';
import './ImportDialog.css';

interface Props {
  onClose(): void;
  onImported(): void | Promise<void>;
}

const SAMPLE = 'host=192.168.1.10 port=22 user=root password="example" title="Web 01"\n'
  + 'host=192.168.1.11 port=2222 user=deploy title=Web-02';

type Row = service.ServerImportRow;
type Decision = service.ServerImportDecision;

function isDuplicate(row: Row) {
  return row.matches.length > 0 || row.previousLine > 0;
}


type ProfilePreview = Pick<Row, 'alias' | 'user' | 'group' | 'hasPassword'>;

function ServerDetails({ profile, password, compare }: {
  profile: ProfilePreview;
  password: string;
  compare?: ProfilePreview;
}) {
  return <div className="server-import-details">
    <strong className={compare && profile.alias !== compare.alias ? 'server-import-changed' : undefined}>{profile.alias}</strong>
    <div className="server-import-meta">
      <span className={compare && profile.user !== compare.user ? 'server-import-changed' : undefined}>{profile.user}</span>
      <span aria-hidden="true">·</span>
      <span className={compare && profile.group !== compare.group ? 'server-import-changed' : undefined}>{profile.group || t("未分组")}</span>
    </div>
    <span className="server-import-password">{password}</span>
  </div>;
}

export default function ImportDialog(p: Props) {
  const [text, setText] = useState('');
  const [group, setGroup] = useState('');
  const [busy, setBusy] = useState(false);
  const [rows, setRows] = useState<Row[] | null>(null);
  const [decisions, setDecisions] = useState<Record<number, Decision>>({});
  const [result, setResult] = useState<service.ServerTextImportResult | null>(null);
  const [error, setError] = useState('');

  const preview = async () => {
    setError('');
    if (!text.trim()) {
      setError(t("请粘贴服务器连接文本"));
      return;
    }
    setBusy(true);
    try {
      const items = await AppAPI.PreviewServerImport(text, group);
      if (!items.length) {
        setError(t("没有可导入的服务器"));
        return;
      }
      setRows(items);
      setDecisions(Object.fromEntries(items.filter(row => !row.error).map(row => [row.line, {
        line: row.line, action: isDuplicate(row) ? 'skip' : 'add',
        targetId: row.matches.length === 1 ? row.matches[0].id : '',
      }])));
    } catch (e) {
      setError(diagnostic(e));
    } finally {
      setBusy(false);
    }
  };

  const changeAction = (row: Row, action: string) => {
    setDecisions(current => ({ ...current, [row.line]: { ...current[row.line], action } }));
  };

  const changeAll = (action: string) => {
    setDecisions(current => {
      const next = { ...current };
      for (const row of duplicateRows) {
        next[row.line] = { ...next[row.line], action };
      }
      return next;
    });
  };

  const submit = async () => {
    setBusy(true);
    setError('');
    try {
      const res = await AppAPI.ImportServerText({
        text, defaultGroup: group, rememberPassword: true,
        decisions: Object.values(decisions),
      });
      setResult(res);
      setText('');
      if (res.added || res.overwritten) await p.onImported();
    } catch (e) {
      setError(diagnostic(e));
    } finally {
      setBusy(false);
    }
  };

  const validRows = rows?.filter(row => !row.error) ?? [];
  const duplicateRows = validRows.filter(isDuplicate);
  const invalidRows = rows?.filter(row => row.error) ?? [];
  const rowsByLine = new Map(validRows.map(row => [row.line, row]));
  const count = (action: string) => validRows.filter(row => decisions[row.line]?.action === action).length;
  const missingTarget = duplicateRows.some(row => decisions[row.line]?.action === 'overwrite'
    && row.matches.length > 1 && !decisions[row.line]?.targetId);

  return (
    <Modal title={t("批量导入服务器")} onClose={() => { if (!busy) p.onClose(); }} width={duplicateRows.length > 0 && !result ? 1000 : 800}>
      <div className="server-import">
        {error && <div className="alert alert-error" role="alert">{error}</div>}
        {result ? (
          <div className={`alert ${result.failed ? 'alert-warn' : 'alert-ok'}`}>
            <strong>{t("导入完成")}</strong>
            <div>{t("新增 {0} 台，覆盖 {1} 台，跳过 {2} 台，失败 {3} 台", result.added, result.overwritten, result.skipped, result.failed)}</div>
            {result.errors.length > 0 && <ul className="error-list">{result.errors.map((message, i) => <li key={i}>{diagnostic(message)}</li>)}</ul>}
          </div>
        ) : rows ? (
          <>
            <div className="server-import-summary">
              <div>{t("新增 {0} 台，覆盖 {1} 台，跳过 {2} 台，格式错误 {3} 行", count('add'), count('overwrite'), count('skip'), invalidRows.length)}</div>
              {duplicateRows.length > 0 && <div className="server-import-actions">
                <button className="btn btn-sm btn-ghost" disabled={busy} onClick={() => changeAll('overwrite')}>{t("全部覆盖")}</button>
                <button className="btn btn-sm btn-ghost" disabled={busy} onClick={() => changeAll('skip')}>{t("全部跳过")}</button>
              </div>}
            </div>
            {duplicateRows.length > 0 && <div className="server-import-rows" role="table" aria-label={t("服务器导入对比")}>
              <div className="server-import-header" role="row">
                <span role="columnheader">{t("地址 / 端口")}</span>
                <span role="columnheader">{t("现有服务器")}</span>
                <span role="columnheader">{t("待导入服务器")}</span>
                <span role="columnheader">{t("操作")}</span>
              </div>
              {duplicateRows.map(row => {
                const decision = decisions[row.line];
                const previous = rowsByLine.get(row.previousLine);
                const reference = row.matches.find(match => match.id === decision?.targetId)
                  ?? (row.matches.length === 0 ? previous : undefined);
                const incoming: ProfilePreview = {
                  alias: !row.aliasProvided ? reference?.alias ?? t("保留原名称") : row.alias,
                  user: row.user,
                  group: !row.groupProvided ? reference?.group ?? t("保留原分组") : row.group,
                  hasPassword: row.hasPassword,
                };
                return <div className="server-import-row" role="row" key={row.line}>
                  <div className="server-import-endpoint" role="cell">
                    <code>{row.host}:{row.port}</code>
                    <span>{t("第 {0} 行", row.line)}</span>
                  </div>
                  <div className="server-import-current" role="cell">
                    <span className="server-import-mobile-label">{t("现有服务器")}</span>
                    {row.matches.length > 0 ? row.matches.map(match => (
                      <label key={match.id} className="server-import-match">
                        {row.matches.length > 1 && <input type="radio" name={`import-target-${row.line}`}
                          aria-label={`${match.alias} · ${match.user}`}
                          checked={decision.targetId === match.id} disabled={busy || decision.action !== 'overwrite'}
                          onChange={() => setDecisions(current => ({
                            ...current, [row.line]: { ...current[row.line], targetId: match.id },
                          }))} />}
                        <ServerDetails profile={match} password={match.hasPassword ? t("已保存密码") : t("未保存密码")} />
                      </label>
                    )) : previous ? (
                      <>
                        <ServerDetails profile={previous} password={previous.hasPassword ? t("包含密码") : t("未提供密码")} />
                        <span className="server-import-previous">{t("本次导入第 {0} 行", previous.line)}</span>
                      </>
                    ) : <span className="server-import-empty">—</span>}
                  </div>
                  <div className="server-import-incoming" role="cell">
                    <span className="server-import-mobile-label">{t("待导入服务器")}</span>
                    <ServerDetails profile={incoming} compare={reference}
                      password={row.hasPassword ? t("将保存密码") : t("保留原密码")} />
                  </div>
                  <div className="server-import-choice" role="cell" aria-label={t("第 {0} 行", row.line)}>
                    <button className={`btn btn-sm ${decision.action === 'overwrite' ? 'btn-primary' : 'btn-ghost'}`} type="button" aria-pressed={decision.action === 'overwrite'} disabled={busy} onClick={() => changeAction(row, 'overwrite')}>{t("覆盖")}</button>
                    <button className={`btn btn-sm ${decision.action === 'skip' ? 'btn-primary' : 'btn-ghost'}`} type="button" aria-pressed={decision.action === 'skip'} disabled={busy} onClick={() => changeAction(row, 'skip')}>{t("跳过")}</button>
                  </div>
                </div>;
              })}
            </div>}
            {invalidRows.length > 0 && <ul className="error-list server-import-errors">
              {invalidRows.map(row => (
                <li key={row.line}>{t("第 {0} 行", row.line)} · {diagnostic(row.error)}</li>
              ))}
            </ul>}
            {missingTarget && <div className="hint">{t("请选择每条重复记录要覆盖的现有服务器")}</div>}
          </>
        ) : (
          <>
            <div className="hint hint-block">
              {t("每行一台服务器，支持键值对和 CSV 格式。相同地址和端口会在预览中标记为重复。")}
              <div className="server-import-example"><code>host=IP port=22 user=root password=... title="Web 01"</code></div>
              <div className="server-import-example"><code>{t("CSV：IP, 端口, 用户, 密码, 别名, 分组")}</code></div>
            </div>
            <Field label={t("服务器连接文本")}>
              <textarea className="input textarea server-import-text" rows={8} value={text} disabled={busy}
                spellCheck={false} autoComplete="off" onChange={e => setText(e.target.value)} placeholder={SAMPLE} />
            </Field>
            <div className="form-grid server-import-settings">
              <Field label={t("默认分组")} hint={t("当行内未指定分组时使用")}>
                <input className="input" disabled={busy} value={group} onChange={e => setGroup(e.target.value)} />
              </Field>
            </div>
          </>
        )}
        <div className="modal-footer">
          {rows && !result && <button className="btn btn-ghost" disabled={busy} onClick={() => { setRows(null); setError(''); }}>{t("返回编辑")}</button>}
          <button className="btn btn-ghost" disabled={busy} onClick={p.onClose}>{t("关闭")}</button>
          {!result && <button className="btn btn-primary" disabled={busy || (rows !== null && (!validRows.length || missingTarget))} onClick={rows ? submit : preview}>
            {busy ? t(rows ? "导入中…" : "解析中…") : t(rows ? "确认导入" : "解析并预览")}
          </button>}
        </div>
      </div>
    </Modal>
  );
}
