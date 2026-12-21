export type DatabaseContainer = {
  id: string;
  name: string;
  image: string;
  project: string;
  service: string;
  state: string;
};

export type DockerDatabaseRequest = { workspaceId: string; container: DatabaseContainer };
export type DatabaseConnectionServer = { id: string; alias: string; workspaceId?: string };

import type { DiagnosticAction } from '../diagnosticEvidence';

export type DatabasePageRequest = { profileId: string; takePassword?: () => string } | { action: 'discover' }
  | { action: 'backup-history'; jobId: string }
  | { action: 'diagnostic'; target: Extract<DiagnosticAction, { kind: 'database' | 'compare' }> };

export type OpenDatabaseEndpoint = { profileId: string; name: string; engine: string; database: string };
export type ConnectedDatabaseWorkspace = { workspaceId: string; name: string; endpoints: OpenDatabaseEndpoint[] };

export const databaseEngines: Record<string, string> = {
  mysql: 'MySQL',
  postgres: 'PostgreSQL',
  doris: 'Apache Doris',
  mariadb: 'MariaDB',
  sqlite: 'SQLite',
  sqlserver: 'SQL Server',
  oracle: 'Oracle',
  starrocks: 'StarRocks',
  clickhouse: 'ClickHouse',
  duckdb: 'DuckDB',
};

export function isLocalDatabase(engine: string) {
  return engine === 'sqlite' || engine === 'duckdb';
}

export function allowsDatabaseSocket(engine: string) {
  return ['mysql', 'postgres', 'mariadb'].includes(engine);
}

export function defaultDatabasePort(engine: string) {
  const ports: Record<string, number> = {
    postgres: 5432, doris: 9030, sqlserver: 1433, oracle: 1521, starrocks: 9030, clickhouse: 8123, sqlite: 0, duckdb: 0,
  };
  return ports[engine] ?? 3306;
}

export const directDatabaseWorkspaceId = "database-direct";
