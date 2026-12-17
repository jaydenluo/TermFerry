import { service } from '../../../wailsjs/go/models';
import { t } from '../../i18n';

type Scan = { name: string; method: string; rows: string; index: string };

export function explainScans(raw: string): Scan[] {
  const scans: Scan[] = [];
  function visit(value: unknown) {
    if (!value || typeof value !== 'object') return;
    if (Array.isArray(value)) {
      value.forEach(visit);
      return;
    }
    const node = value as Record<string, unknown>;
    const method = node['Node Type'] ?? node.access_type;
    if (typeof method === 'string') {
      scans.push({
        name: String(node['Relation Name'] ?? node.table_name ?? '—'),
        method,
        rows: String(node['Plan Rows'] ?? node.rows_examined_per_scan ?? node.rows ?? '—'),
        index: String(node['Index Name'] ?? node.key ?? '—'),
      });
    }
    Object.values(node).forEach(visit);
  }
  visit(JSON.parse(raw));
  return scans;
}

export function DatabaseExplainPlan({ result }: { result: service.DatabaseQueryResult }) {
  const raw = result.rows?.[0]?.[0] ?? '';
  let scans: Scan[] = [];
  let invalid = false;
  try { scans = explainScans(raw); } catch { invalid = true; }
  return <div className="db-explain-plan">
    {scans.length > 0 && <table className="db-explain-scans">
      <thead><tr>{['表', '扫描方式', '估计行数', '索引'].map((label) => <th key={label}>{t(label)}</th>)}</tr></thead>
      <tbody>{scans.map((scan, i) => <tr key={i}><td>{scan.name}</td><td>{scan.method}</td><td>{scan.rows}</td><td>{scan.index}</td></tr>)}</tbody>
    </table>}
    {invalid && <p role="alert">{t('无法解析执行计划，请查看原文。')}</p>}
    <h3>{t('执行计划原文')}</h3>
    <pre>{raw}</pre>
  </div>;
}
