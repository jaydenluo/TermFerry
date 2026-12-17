import { useLayoutEffect, useRef, useState } from 'react';
import { CancelDatabaseRequest, PickLocalFile } from '../../../wailsjs/go/main/App';
import type { service } from '../../../wailsjs/go/models';
import Dropdown from '../../components/Dropdown';
import { diagnostic, t } from '../../i18n';
import type { TableTarget } from './DatabaseTabs';
import './DatabaseTransfer.css';

type Format = 'csv' | 'xlsx' | 'json' | 'sql';
type ExportSource = {
  preview?: service.DatabasePreviewInput;
  query?: Pick<service.DatabaseQueryInput, "connectionId" | "database" | "sql">;
  columns?: service.DatabaseQueryColumn[];
  rows?: (string | null)[][];
};
type ImportInput = TableTarget & {
  format: Format; encoding: string; header: boolean; mapping: string[]; sourceColumns?: string[];
  reviewOffset: number; reviewDigest: string;
};
type ImportResult = {
  source: string[] | null; target: service.DatabaseColumn[] | null; rows: (string | null)[][] | null;
  statements: { line: number; sql: string }[] | null; count: number; digest: string; error: string; row: number;
};
type ExportResult = { count: number; path: string; partialPath: string; error: string };
type Bridge = {
  ExportDatabaseData(workspace: string, input: ExportSource & { format: Format; table: string; engine: string }, request: string): Promise<ExportResult>;
  ImportDatabaseData(workspace: string, path: string, input: ImportInput, action: string, request: string): Promise<ImportResult>;
};
const backend = () => (window as unknown as { go: { main: { App: Bridge } } }).go.main.App;
const pageSize = 20;

type BusyListener = (busy: boolean) => void;

function useTransferRequest(workspaceId: string, visible: boolean, onBusyChange?: BusyListener) {
  const listener = useRef(onBusyChange);
  useLayoutEffect(() => { listener.current = onBusyChange; }, [onBusyChange]);
  const current = useRef<string>();
  const [busy, setBusy] = useState(false);
  useLayoutEffect(() => {
    setBusy(false);
    return () => {
      const request = current.current;
      current.current = undefined;
      if (request) {
        listener.current?.(false);
        void CancelDatabaseRequest(workspaceId, request).catch(() => {});
      }
    };
  }, [workspaceId]);
  function begin() {
    if (!visible || current.current) return;
    const request = crypto.randomUUID();
    current.current = request;
    setBusy(true);
    listener.current?.(true);
    return request;
  }
  function end(request: string) {
    if (current.current === request) {
      current.current = undefined;
      setBusy(false);
      listener.current?.(false);
    }
  }
  function cancel() {
    const request = current.current;
    if (request) void CancelDatabaseRequest(workspaceId, request).catch(() => {});
  }
  return { begin, end, cancel, busy, current };
}

function TransferFormat({ value, onChange, disabled }: { value: Format; onChange(value: Format): void; disabled: boolean }) {
  return <label className="db-transfer-field">{t('文件格式')}
    <Dropdown inline value={value} disabled={disabled} aria-label={t('文件格式')} onValueChange={value => onChange(value as Format)}>
      <option value="csv">CSV</option><option value="xlsx">Excel (.xlsx)</option>
      <option value="json">JSON</option><option value="sql">SQL</option>
    </Dropdown>
  </label>;
}

export function DatabaseExport({ workspaceId, visible, engine, sources, tableName, onBusyChange }: {
  onBusyChange?: BusyListener;
  workspaceId: string; visible: boolean; engine: string; tableName: string;
  sources: { value: string; label: string; data?: ExportSource }[];
}) {
  const [format, setFormat] = useState<Format>('csv');
  const [scope, setScope] = useState(sources[0].value);
  const [table, setTable] = useState(tableName);
  const [result, setResult] = useState<ExportResult>();
  const [error, setError] = useState('');
  const run = useTransferRequest(workspaceId, visible, onBusyChange);
  const source = sources.find(item => item.value === scope)?.data;
  async function save() {
    if (!source) return;
    const request = run.begin();
    if (!request) return;
    setResult(undefined);
    setError('');
    try {
      const response = await backend().ExportDatabaseData(workspaceId, { ...source, table, engine, format }, request);
      if (run.current.current === request) setResult(response);
    } catch (failure) {
      if (run.current.current === request) setError(diagnostic(failure));
    } finally {
      run.end(request);
    }
  }
  return <section className="db-transfer" aria-label={t('导出数据')}>
    <div className="db-transfer-fields">
      <TransferFormat value={format} disabled={run.busy} onChange={setFormat} />
      {sources.length > 1 && <label className="db-transfer-field">{t('导出范围')}
        <Dropdown inline aria-label={t('导出范围')} value={scope} onValueChange={setScope} disabled={run.busy}>
          {sources.map(item => <option key={item.value} value={item.value} disabled={!item.data}>{item.label}</option>)}
        </Dropdown></label>}
      {format === 'sql' && <label className="db-transfer-field">{t('SQL 目标表')}
        <input className="input" value={table} disabled={run.busy} onChange={event => setTable(event.target.value)} /></label>}
    </div>
    <div className="db-form-actions">
      <button className="btn btn-sm" type="button" disabled={run.busy || !source || (format === 'sql' && !table.trim())} onClick={() => void save()}>{t('保存导出文件')}</button>
      {run.busy && <button className="btn btn-sm" type="button" onClick={run.cancel}>{t('取消导出')}</button>}
    </div>
    {result?.path && <p role="status">{t('已导出 {0} 行', result.count)} · {result.path}</p>}
    {result?.partialPath && <p role="alert">{t('导出未完成，部分文件已保留')} · {result.partialPath} · {diagnostic(result.error)}</p>}
    {error && <p role="alert">{error}</p>}
  </section>;
}

type ImportProps = {
  confirmApply?(count: number): Promise<boolean>;
  onBusyChange?: BusyListener;
  workspaceId: string; visible: boolean; target: TableTarget; engine: string; onImported(): void;
};

export function DatabaseImport(props: ImportProps) {
  const { workspaceId, engine, target: { connectionId, database, schema, table } } = props;
  // Changing destinations also disposes in-flight requests and their late results.
  const key = JSON.stringify([workspaceId, engine, connectionId, database, schema, table]);
  return <ImportPanel key={key} {...props} />;
}

function ImportPanel({ workspaceId, visible, target, engine, onImported, onBusyChange, confirmApply }: ImportProps) {
  const run = useTransferRequest(workspaceId, visible, onBusyChange);
  const [format, setFormat] = useState<Format>('csv');
  const [encoding, setEncoding] = useState('utf8');
  const [header, setHeader] = useState(true);
  const [path, setPath] = useState('');
  const [mapping, setMapping] = useState<string[]>([]);
  const [metadata, setMetadata] = useState<ImportResult>();
  const [preview, setPreview] = useState<ImportResult>();
  const [offset, setOffset] = useState(0);
  // The server digest covers file bytes, session, target, and import settings.
  const [approvedDigest, setApprovedDigest] = useState('');
  const reviewed = !!preview?.digest && approvedDigest === preview.digest;
  const [error, setError] = useState('');
  const [imported, setImported] = useState<number>();
  const sql = format === 'sql';

  function resetPreview() {
    setPreview(undefined);
    setOffset(0);
    setApprovedDigest('');
    setError('');
    setImported(undefined);
  }
  function resetMapping() {
    setMetadata(undefined);
    setMapping([]);
    resetPreview();
  }
  async function chooseFile() {
    const request = run.begin();
    if (!request) return;
    try {
      const selected = await PickLocalFile(t('选择导入文件'));
      if (selected && run.current.current === request) {
        setPath(selected);
        const extension = selected.split('.').pop()?.toLowerCase();
        if (extension === 'csv' || extension === 'xlsx' || extension === 'json' || extension === 'sql') setFormat(extension);
        resetMapping();
      }
    } catch (failure) {
      if (run.current.current === request) setError(diagnostic(failure));
    } finally {
      run.end(request);
    }
  }
  async function transfer(action: 'inspect' | 'preview' | 'apply', reviewOffset = 0) {
    if (action === 'apply' && (!preview?.digest || !preview.count || (sql && !reviewed))) return;
    const request = run.begin();
    if (!request) return;
    setError('');
    setImported(undefined);
    setApprovedDigest('');
    try {
      if (action === 'apply' && confirmApply && !await confirmApply(preview!.count)) return;
      if (run.current.current !== request) return;
      const response = await backend().ImportDatabaseData(workspaceId, path, {
        ...target, format, encoding, header, mapping, sourceColumns: metadata?.source ?? undefined, reviewOffset, reviewDigest: preview?.digest ?? '',
      }, action, request);
      if (run.current.current !== request) return;
      if (response.error) {
        resetPreview();
        setError(t('第 {0} 行', response.row) + ' · ' + diagnostic(response.error));
      } else if (action === 'inspect') {
        setMetadata(response);
        setMapping((response.source ?? []).map(name => response.target?.some(column => column.name === name) ? name : ''));
        resetPreview();
      } else if (action === 'preview') {
        if (preview && reviewOffset !== offset && preview.digest !== response.digest) {
          resetPreview();
          setError(t('文件已更改，请重新预览'));
        } else {
          setOffset(reviewOffset);
          setPreview(response);
        }
      } else {
        resetPreview();
        setImported(response.count);
        onImported();
      }
    } catch (failure) {
      if (run.current.current === request) {
        resetPreview();
        setError(diagnostic(failure));
      }
    } finally {
      run.end(request);
    }
  }
  return <section className="db-transfer" aria-label={t('导入数据')}>
    <div className="db-transfer-fields">
      <TransferFormat value={format} disabled={run.busy} onChange={value => { setFormat(value); resetMapping(); }} />
      {format !== 'xlsx' && <label className="db-transfer-field">{t('文件编码')}
        <Dropdown inline aria-label={t('文件编码')} value={encoding} disabled={run.busy} onValueChange={value => { setEncoding(value); resetMapping(); }}>
          <option value="utf8">UTF-8</option><option value="gb18030">GB18030</option>
          <option value="utf16le">UTF-16 LE</option><option value="utf16be">UTF-16 BE</option>
        </Dropdown></label>}
      {(format === 'csv' || format === 'xlsx') && <label className="db-form-check">
        <input type="checkbox" checked={header} disabled={run.busy} onChange={event => { setHeader(event.target.checked); resetMapping(); }} />{t('首行为表头')}</label>}
      <div className="db-transfer-field">
        <button className="btn btn-sm" type="button" disabled={run.busy} onClick={() => void chooseFile()}>{t('选择文件')}</button>
        {path && <span title={path}>{path.split(/[\\/]/).pop()}</span>}
      </div>
    </div>
    {format === 'csv' && <p>{t('CSV 中使用 \\N 表示 NULL，空文本保留为空。')}</p>}
    {format === 'xlsx' && <p>{t('读取首个工作表。将标识符、高精度数值及 ISO 日期时间保存为文本可保留原始值。')}</p>}
    {sql && <p>{t('SQL 按当前数据库账号权限执行，支持 INSERT、UPDATE、DELETE。请核对脚本内的目标表。')}
      {(engine === 'mysql' || engine === 'mariadb') && t('对非事务表的修改可能无法回滚。')}</p>}
    {!sql && metadata && <div className="db-transfer-fields db-transfer-mapping">
      {metadata.source?.map((column, index) => <label key={index} className="db-transfer-field">{column}
        <Dropdown inline aria-label={t('映射源列 {0}', column)} value={mapping[index]} disabled={run.busy}
          onValueChange={value => { setMapping(current => current.map((old, i) => i === index ? value : old)); resetPreview(); }}>
          <option value="">{t('跳过此列')}</option>
          {(metadata.target ?? []).map(targetColumn => <option key={targetColumn.name} value={targetColumn.name}
            disabled={mapping.some((mapped, i) => mapped === targetColumn.name && index !== i)}>{targetColumn.name} · {targetColumn.type}</option>)}
        </Dropdown></label>)}
    </div>}
    <div className="db-form-actions">
      {!sql && <button className="btn btn-sm" type="button" disabled={!path || run.busy} onClick={() => void transfer('inspect')}>{t('读取源列')}</button>}
      <button className="btn btn-sm" type="button" disabled={!path || run.busy || (!sql && !mapping.some(Boolean))} onClick={() => void transfer('preview')}>{t('校验并预览')}</button>
      {run.busy && <button className="btn btn-sm" type="button" onClick={run.cancel}>{t('取消操作')}</button>}
    </div>
    {error && <p role="alert">{error}</p>}
    {imported !== undefined && <p role="status">{t('已导入 {0} 行或语句', imported)}</p>}
    {preview && <>
      <p role="status">{sql ? t('待执行 {0} 条语句', preview.count) : t('已校验 {0} 行', preview.count)}</p>
      {sql ? preview.statements?.map((statement, index) => <pre key={index}>{t('第 {0} 行', statement.line)}{'\n'}{statement.sql}</pre>)
        : <div className="db-transfer-preview"><table><thead><tr>{preview.source?.map((name, i) => <th key={i}>{name}</th>)}</tr></thead>
          <tbody>{preview.rows?.map((row, i) => <tr key={i}>{row.map((cell, j) => <td key={j}>{cell ?? 'NULL'}</td>)}</tr>)}</tbody></table></div>}
      <div className="db-form-actions">
        <button type="button" className="btn btn-sm" disabled={run.busy || offset === 0} onClick={() => void transfer('preview', offset - pageSize)}>{t('上一页')}</button>
        <button type="button" className="btn btn-sm" disabled={run.busy || offset + pageSize >= preview.count} onClick={() => void transfer('preview', offset + pageSize)}>{t('下一页')}</button>
      </div>
      {sql && <label className="db-form-check"><input type="checkbox" disabled={run.busy || !preview.digest} checked={reviewed}
        onChange={event => setApprovedDigest(event.target.checked ? preview.digest : '')} />{t('我已审阅 SQL 脚本及其目标')}</label>}
      <div className="db-form-actions"><button className="btn btn-sm btn-primary" type="button" disabled={run.busy || !preview.digest || (sql && !reviewed) || !preview.count}
        onClick={() => void transfer('apply')}>{sql ? t('执行 SQL 脚本') : t('确认导入')}</button></div>
    </>}
  </section>;
}
