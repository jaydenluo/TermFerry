import clickhouse from '../../assets/database/clickhouse.svg';
import doris from '../../assets/database/doris.svg';
import duckdb from '../../assets/database/duckdb.svg';
import mariadb from '../../assets/database/mariadb.svg';
import mysql from '../../assets/database/mysql.svg';
import oracle from '../../assets/database/oracle.svg';
import postgres from '../../assets/database/postgres.svg';
import sqlite from '../../assets/database/sqlite.svg';
import sqlserver from '../../assets/database/sqlserver.svg';
import starrocks from '../../assets/database/starrocks.svg';
import './DatabaseEngineIcon.css';

const icons = new Map(Object.entries({
  clickhouse, doris, duckdb, mariadb, mysql, oracle, postgres, sqlite, sqlserver, starrocks,
}));

export default function DatabaseEngineIcon({ engine }: { engine: string }) {
  const icon = icons.get(engine);

  return <span className="db-engine-icon" data-engine={engine} aria-hidden="true">
    {icon ? <span className="db-engine-symbol" style={{ maskImage: `url("${icon.replaceAll('"', '%22')}")` }} />
      : <svg width="13" height="13" viewBox="0 0 16 16" fill="none" stroke="currentColor">
        <ellipse cx="8" cy="4" rx="5" ry="2" />
        <path d="M3 4v8a5 2 0 0 0 10 0V4M3 8a5 2 0 0 0 10 0" />
      </svg>}
  </span>;
}
