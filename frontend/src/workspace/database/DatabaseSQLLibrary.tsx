import { useEffect, useId, useLayoutEffect, useRef, useState } from 'react';
import {
  ClearDatabaseSQLHistory, DeleteDatabaseSQLRecord, ListDatabaseSQLRecords, SaveDatabaseSQLFavorite,
} from '../../../wailsjs/go/main/App';
import type { service } from '../../../wailsjs/go/models';
import { diagnostic, t } from '../../i18n';
import type { QueryTab } from './DatabaseTabs';
import './DatabaseSQLLibrary.css';

export const sqlLibraryEvent = 'termferry:database-sql-library';
type Record = service.DatabaseSQLRecord;
type FavoriteDraft = { record: Record; name: string };

const statuses: { [key: string]: string } = {
  success: '成功', error: '错误', cancelled: '已取消', timeout: '超时', interrupted: '未确认完成',
};

function dateKey(ms: number) {
  const date = new Date(ms);
  return [date.getFullYear(), String(date.getMonth() + 1).padStart(2, '0'),
    String(date.getDate()).padStart(2, '0')].join('-');
}

export default function DatabaseSQLLibrary({ profileId, profileName, current, onClose, onOpen }: {
  profileId: string;
  profileName: string;
  current?: QueryTab;
  onClose(): void;
  onOpen(record: Record): void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const titleId = useId();
  const [mode, setMode] = useState<'history' | 'favorite'>('history');
  const [records, setRecords] = useState<Record[]>([]);
  const [revision, setRevision] = useState(0);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [database, setDatabase] = useState('');
  const [search, setSearch] = useState('');
  const [from, setFrom] = useState('');
  const [to, setTo] = useState('');
  const [draft, setDraft] = useState<FavoriteDraft>();
  const [clear, setClear] = useState(false);

  useLayoutEffect(() => {
    const element = dialog.current;
    element?.showModal();
    return () => element?.close();
  }, []);

  useEffect(() => {
    const refresh = (event: Event) => {
      if ((event as CustomEvent).detail === profileId) setRevision((value) => value + 1);
    };
    window.addEventListener(sqlLibraryEvent, refresh);
    return () => window.removeEventListener(sqlLibraryEvent, refresh);
  }, [profileId]);

  useEffect(() => {
    let alive = true;
    setLoading(true);
    void ListDatabaseSQLRecords(profileId).then((items) => {
      if (alive) setRecords(items);
    }, (failure) => {
      if (alive) setError(diagnostic(failure));
    }).finally(() => { if (alive) setLoading(false); });
    return () => { alive = false; };
  }, [profileId, revision]);

  async function mutate(operation: () => Promise<void>) {
    if (busy) return;
    setBusy(true);
    setError('');
    try {
      await operation();
      setDraft(undefined);
      setClear(false);
      window.dispatchEvent(new CustomEvent(sqlLibraryEvent, { detail: profileId }));
    } catch (failure) {
      setError(diagnostic(failure));
    } finally {
      setBusy(false);
    }
  }

  const shown = records.filter((record) => record.kind === mode &&
    record.database.toLowerCase().includes(database.trim().toLowerCase()) &&
    (record.sql + '\n' + record.name).toLowerCase().includes(search.trim().toLowerCase()) &&
    (!from || dateKey(record.createdMs) >= from) && (!to || dateKey(record.createdMs) <= to));

  function makeFavorite(record: Record) {
    setDraft({ record: { ...record, id: '' }, name: '' });
  }

  return <dialog ref={dialog} className="file-action-dialog db-sql-library" aria-labelledby={titleId}
    onCancel={(event) => { event.preventDefault(); onClose(); }}>
    <header className="modal-head">
      <h2 className="modal-title" id={titleId}>{t('SQL 历史与收藏')} · {profileName}</h2>
      <button type="button" className="btn btn-sm" onClick={onClose}>{t('关闭')}</button>
    </header>
    <div className="modal-body db-sql-library-body">
      <div className="db-sql-library-actions">
        <button type="button" className="btn btn-sm" aria-pressed={mode === 'history'}
          onClick={() => { setMode('history'); setDraft(undefined); }}>{t('历史')}</button>
        <button type="button" className="btn btn-sm" aria-pressed={mode === 'favorite'}
          onClick={() => { setMode('favorite'); setDraft(undefined); setClear(false); }}>{t('SQL 收藏')}</button>
        {current?.sql.trim() && <button type="button" className="btn btn-sm" disabled={busy}
          onClick={() => makeFavorite({ id: '', kind: 'favorite', database: current.database, schema: current.schema ?? '',
            name: '', sql: current.sql, createdMs: 0, durationMs: 0, status: '', explain: false })}>{t('收藏当前 SQL')}</button>}
        {mode === 'history' && <button type="button" className="btn btn-sm btn-danger-ghost"
          disabled={busy || !records.some((item) => item.kind === 'history')} onClick={() => setClear(true)}>{t('清空历史')}</button>}
      </div>
      {clear && <div className="db-sql-library-actions">
        <span>{t('清空此连接的全部 SQL 历史？')}</span>
        <button type="button" className="btn btn-sm" onClick={() => setClear(false)}>{t('取消')}</button>
        <button type="button" className="btn btn-sm btn-danger-ghost" disabled={busy}
          onClick={() => void mutate(() => ClearDatabaseSQLHistory(profileId))}>{t('确定')}</button>
      </div>}
      <div className="db-sql-library-filters">
        <label>{t('数据库')}<input className="input" value={database} onChange={(e) => setDatabase(e.target.value)} /></label>
        <label>{t('搜索 SQL 或名称')}<input className="input" value={search} onChange={(e) => setSearch(e.target.value)} /></label>
        <label>{t('开始日期')}<input className="input" type="date" value={from} onChange={(e) => setFrom(e.target.value)} /></label>
        <label>{t('结束日期')}<input className="input" type="date" value={to} onChange={(e) => setTo(e.target.value)} /></label>
      </div>
      {draft && <form className="db-sql-library-actions" onSubmit={(e) => {
        e.preventDefault();
        void mutate(async () => {
          await SaveDatabaseSQLFavorite(profileId, { ...draft.record, name: draft.name });
          setMode('favorite');
        });
      }}>
        <label className="field">{t('收藏名称')}<input autoFocus className="input" value={draft.name} disabled={busy}
          onChange={(e) => setDraft({ ...draft, name: e.target.value })} maxLength={160} required /></label>
        <button className="btn btn-sm btn-primary" type="submit" disabled={busy || !draft.name.trim()}>{t('保存')}</button>
        <button className="btn btn-sm" type="button" onClick={() => setDraft(undefined)}>{t('取消')}</button>
      </form>}
      {error && <p className="alert alert-error" role="alert">{error}</p>}
      {loading && <p role="status">{t('正在读取…')}</p>}
      {!loading && !shown.length && <p className="db-message">{t('没有匹配的 SQL 记录。')}</p>}
      <div className="db-sql-library-list">
        {shown.map((record) => <article key={record.id} className="db-sql-library-record" data-record-id={record.id}>
          <div className="db-sql-library-meta">
            {record.kind === 'favorite' && <strong>{record.name} · {record.id.slice(0, 8)}</strong>}
            <span>{[record.database, record.schema].filter(Boolean).join(' / ') || '—'}</span>
            <span>{new Date(record.createdMs).toLocaleString()}</span>
            {record.kind === 'history' && <span>{t(statuses[record.status] ?? record.status)} · {t('{0} 毫秒', record.durationMs)}
              {record.explain && ' · ' + t('执行计划预览')}</span>}
          </div>
          <pre>{record.sql}</pre>
          <div className="db-sql-library-actions">
            <button type="button" className="btn btn-sm" disabled={busy} onClick={() => onOpen(record)}>{t('重新打开')}</button>
            {record.kind === 'history'
              ? <button type="button" className="btn btn-sm" disabled={busy} onClick={() => makeFavorite(record)}>{t('收藏')}</button>
              : <button type="button" className="btn btn-sm" disabled={busy}
                onClick={() => setDraft({ record, name: record.name })}>{t('重命名')}</button>}
            <button type="button" className="btn btn-sm btn-danger-ghost" disabled={busy}
              onClick={() => void mutate(() => DeleteDatabaseSQLRecord(profileId, record.id))}>{t('删除')}</button>
          </div>
        </article>)}
      </div>
    </div>
  </dialog>;
}
