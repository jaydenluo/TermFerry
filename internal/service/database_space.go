package service

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
	"time"
)

const databaseSpaceLimit = 1000

type DatabaseSpaceInput struct {
	Database string `json:"database"`
	Schema   string `json:"schema"`
	Table    string `json:"table"`
}

type DatabaseSpaceObject struct {
	rootSchema, rootTable string

	Schema       string `json:"schema"`
	Name         string `json:"name"`
	Parent       string `json:"parent"`
	Kind         string `json:"kind"`
	DataBytes    *int64 `json:"dataBytes"`
	IndexBytes   *int64 `json:"indexBytes"`
	TotalBytes   *int64 `json:"totalBytes"`
	FreeBytes    *int64 `json:"freeBytes"`
	LiveRows     *int64 `json:"liveRows"`
	DeadRows     *int64 `json:"deadRows"`
	ReplicaCount *int64 `json:"replicaCount"`
	Storage      string `json:"storage"`
	Estimate     bool   `json:"estimate"`
}

type DatabaseSpaceSample struct {
	Time       time.Time `json:"time"`
	TotalBytes int64     `json:"totalBytes"`
}

type DatabaseSpaceResult struct {
	LogBytes  *int64                `json:"logBytes"`
	FreeBytes *int64                `json:"freeBytes"`
	Daily     []DatabaseSpaceDay    `json:"daily"`
	Tables    []DatabaseSpaceGrowth `json:"tables"`
	Databases []DatabaseSpaceGrowth `json:"databases"`

	Engine             string                `json:"engine"`
	Database           string                `json:"database"`
	Schema             string                `json:"schema"`
	Table              string                `json:"table"`
	Source             string                `json:"source"`
	Basis              string                `json:"basis"`
	CollectedAt        time.Time             `json:"collectedAt"`
	Coverage           string                `json:"coverage"`
	ObjectCount        int64                 `json:"objectCount"`
	VisibleCount       int64                 `json:"visibleCount"`
	VisibleTotalBytes  *int64                `json:"visibleTotalBytes"`
	DataBytes          *int64                `json:"dataBytes"`
	IndexBytes         *int64                `json:"indexBytes"`
	DatabaseBytes      *int64                `json:"databaseBytes"`
	RemoteBytes        *int64                `json:"remoteBytes"`
	RecycleBytes       *int64                `json:"recycleBytes"`
	RecycleRemoteBytes *int64                `json:"recycleRemoteBytes"`
	Estimate           bool                  `json:"estimate"`
	Truncated          bool                  `json:"truncated"`
	Objects            []DatabaseSpaceObject `json:"objects"`
	Samples            []DatabaseSpaceSample `json:"samples"`
	Warnings           []string              `json:"warnings"`
}

func (s *Service) ReadDatabaseSpace(ctx context.Context, workspaceID, profileID string, input DatabaseSpaceInput) (DatabaseSpaceResult, error) {
	result := DatabaseSpaceResult{Schema: input.Schema, Table: input.Table, Coverage: "visible", Objects: []DatabaseSpaceObject{}, Samples: []DatabaseSpaceSample{}, Warnings: []string{}}
	pool, lifetime, engine, err := s.DatabaseSession(workspaceID, profileID, input.Database)
	if err != nil {
		return result, err
	}
	ctx, finish := databaseRequestContext(ctx, lifetime)
	defer finish()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	target, err := s.databaseBackupTarget(workspaceID, profileID)
	if err != nil {
		return result, err
	}
	if target.lifetime != lifetime {
		return result, context.Canceled
	}
	result.Engine = engine
	if engine == DatabaseSQLite {
		err = sqliteDatabaseSpace(ctx, pool, target.profile.LocalPath, &result)
	} else {
		databaseQuery := "SELECT COALESCE(DATABASE(), '')"
		if engine == DatabasePostgres {
			databaseQuery = "SELECT current_database()"
		}
		if err := pool.QueryRowContext(ctx, databaseQuery).Scan(&result.Database); err != nil {
			return result, err
		}
		if input.Database != "" && input.Database != result.Database {
			return result, fmt.Errorf("实际连接的数据库与请求不一致")
		}
		if result.Database == "" {
			return result, fmt.Errorf("请选择要统计的数据库")
		}
		switch engine {
		case DatabasePostgres:
			err = postgresDatabaseSpace(ctx, pool, &result)
		case DatabaseMySQL, DatabaseMariaDB:
			err = mysqlDatabaseSpace(ctx, pool, &result)
		case DatabaseDoris:
			err = s.dorisDatabaseSpace(ctx, workspaceID, profileID, pool, &result)
		default:
			return result, fmt.Errorf("此数据库引擎暂不支持空间统计")
		}
	}
	if err != nil {
		return result, err
	}
	result.CollectedAt = time.Now().UTC()
	if result.Truncated {
		result.Warnings = append(result.Warnings, "达到对象采集上限，明细和可见大小仅涵盖已采集对象。")
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if err := s.recordDatabaseSpaceSample(ctx, target.profile, &result); err != nil {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		result.Warnings = append(result.Warnings, "无法保存此空间快照。")
	}
	return result, nil
}

func postgresDatabaseSpace(ctx context.Context, pool *sql.DB, result *DatabaseSpaceResult) error {
	result.Source = "pg_table_size · pg_indexes_size · pg_total_relation_size"
	result.Basis = "postgres-relations-v1"
	if result.Schema == "" && result.Table == "" {
		var size *int64
		err := pool.QueryRowContext(ctx, `SELECT CASE WHEN has_database_privilege(current_database(), 'CONNECT')
			OR pg_has_role('pg_read_all_stats', 'USAGE') THEN pg_database_size(current_database()) END`).Scan(&size)
		if err == nil && size != nil {
			result.DatabaseBytes = size
		} else {
			result.Warnings = append(result.Warnings, "无法读取数据库总占用，请检查 pg_database_size 权限。")
		}
	}
	rows, err := pool.QueryContext(ctx, `
		WITH candidates AS (
			SELECT c.oid, n.nspname AS schema_name, c.relname, c.relispartition,
				COALESCE(r.relname::text, c.relname::text) AS root_name,
				COALESCE(rn.nspname::text, n.nspname::text) AS root_schema,
				(has_schema_privilege(n.oid, 'USAGE') AND has_table_privilege(c.oid, 'SELECT')) AS visible
			FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			LEFT JOIN pg_class r ON c.relispartition AND r.oid = pg_partition_root(c.oid)::oid
			LEFT JOIN pg_namespace rn ON rn.oid = r.relnamespace
			WHERE c.relkind IN ('r', 'm') AND n.nspname NOT IN ('pg_catalog', 'information_schema')
			  AND n.nspname !~ '^pg_toast' AND n.nspname !~ '^pg_temp_'
		), scoped AS (
			SELECT * FROM candidates WHERE
				(($1 = '' OR root_schema = $1) AND ($2 = '' OR root_name = $2))
				OR ($2 <> '' AND ($1 = '' OR schema_name::text = $1) AND relname::text = $2)
		), totals AS (
			SELECT count(*) AS all_count, count(*) FILTER (WHERE visible) AS visible_count FROM scoped
		), selected AS (
			SELECT * FROM scoped WHERE visible ORDER BY schema_name, relname LIMIT $3
		)
		SELECT totals.all_count, totals.visible_count, picked.schema_name, picked.relname,
			picked.root_schema, picked.root_name, picked.relispartition,
			pg_table_size(picked.oid), pg_indexes_size(picked.oid), pg_total_relation_size(picked.oid),
			stat.n_live_tup, stat.n_dead_tup, ts.spcname
		FROM totals LEFT JOIN selected picked ON true
		LEFT JOIN pg_stat_all_tables stat ON stat.relid = picked.oid
		LEFT JOIN pg_class c ON c.oid = picked.oid
		LEFT JOIN pg_database db ON db.datname = current_database()
		LEFT JOIN pg_tablespace ts ON ts.oid = CASE WHEN c.reltablespace = 0 THEN db.dattablespace ELSE c.reltablespace END`,
		result.Schema, result.Table, databaseSpaceLimit)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var schema, name, rootSchema, rootTable, storage *string
		var partition *bool
		var object DatabaseSpaceObject
		if err := rows.Scan(&result.ObjectCount, &result.VisibleCount, &schema, &name, &rootSchema, &rootTable, &partition,
			&object.DataBytes, &object.IndexBytes, &object.TotalBytes, &object.LiveRows, &object.DeadRows, &storage); err != nil {
			return err
		}
		if name == nil {
			continue
		}
		object.Schema, object.Name, object.Kind = *schema, *name, "table"
		if partition != nil && *partition {
			object.rootSchema, object.rootTable = *rootSchema, *rootTable
			object.Parent, object.Kind = *rootSchema+"."+*rootTable, "partition"
		}
		if storage != nil {
			object.Storage = *storage
		}
		result.Objects = append(result.Objects, object)
	}
	result.Coverage = "known"
	result.Truncated = result.VisibleCount > int64(len(result.Objects))
	if result.VisibleCount < result.ObjectCount {
		result.Warnings = append(result.Warnings, "部分对象缺少读取权限，大小不计入可见合计。")
	}
	if err := rows.Err(); err != nil {
		return err
	}
	sumDatabaseSpace(result)
	if err := pool.QueryRowContext(ctx, "SELECT sum(size)::bigint FROM pg_catalog.pg_ls_waldir()").Scan(&result.LogBytes); err != nil || result.LogBytes == nil {
		result.Warnings = append(result.Warnings, "无法读取实例 WAL，需检查 pg_ls_waldir 执行权限。")
	}
	result.Warnings = append(result.Warnings, "PostgreSQL 未提供可直接汇总的表内空闲空间。")
	return nil
}

func mysqlDatabaseSpace(ctx context.Context, pool *sql.DB, result *DatabaseSpaceResult) error {
	result.Source = "information_schema.PARTITIONS"
	result.Basis, result.Estimate = "mysql-metadata-v1", true
	result.Schema = result.Database
	rows, err := pool.QueryContext(ctx, `
		SELECT TABLE_NAME, PARTITION_NAME, SUBPARTITION_NAME, DATA_LENGTH, INDEX_LENGTH, DATA_FREE, TABLE_ROWS, COALESCE(TABLESPACE_NAME, '')
		FROM information_schema.PARTITIONS
		WHERE TABLE_SCHEMA = ? AND (? = '' OR TABLE_NAME = ?)
		ORDER BY TABLE_NAME, PARTITION_ORDINAL_POSITION, SUBPARTITION_ORDINAL_POSITION LIMIT ?`,
		result.Database, result.Table, result.Table, databaseSpaceLimit+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if len(result.Objects) == databaseSpaceLimit {
			result.Truncated = true
			break
		}
		object := DatabaseSpaceObject{Schema: result.Database, Kind: "table", Estimate: true}
		var partition, subpartition *string
		if err := rows.Scan(&object.Name, &partition, &subpartition,
			&object.DataBytes, &object.IndexBytes, &object.FreeBytes, &object.LiveRows, &object.Storage); err != nil {
			return err
		}
		if partition != nil {
			object.Parent, object.Name, object.Kind = object.Name, *partition, "partition"
			if subpartition != nil {
				object.Name += "/" + *subpartition
			}
		}
		object.TotalBytes = addDatabaseSpaceBytes(object.DataBytes, object.IndexBytes)
		result.Objects = append(result.Objects, object)
	}
	result.VisibleCount = int64(len(result.Objects))
	if err := rows.Close(); err != nil {
		return err
	}
	result.FreeBytes = mysqlSpaceFree(ctx, pool, result)
	if result.FreeBytes == nil {
		result.Warnings = append(result.Warnings, "无法确认表空间归属或空闲值，未合并 DATA_FREE。请检查元数据权限。")
	}
	result.LogBytes = mysqlBinaryLogBytes(ctx, pool)
	if result.LogBytes == nil {
		result.Warnings = append(result.Warnings, "无法读取实例 binlog，可能未启用或缺少 REPLICATION CLIENT 权限。")
	}
	result.Warnings = append(result.Warnings, "表和分区大小为估算。共享空闲按表空间去重，仅统计当前权限可见的对象。")
	sumDatabaseSpace(result)
	return rows.Err()
}

func addDatabaseSpaceBytes(values ...*int64) *int64 {
	total := int64(0)
	for _, value := range values {
		if value == nil || *value < 0 || *value > math.MaxInt64-total {
			return nil
		}
		total += *value
	}
	return &total
}

func sumDatabaseSpace(result *DatabaseSpaceResult) {
	if len(result.Objects) == 0 {
		return
	}
	var data, indices, totals []*int64
	for _, object := range result.Objects {
		data = append(data, object.DataBytes)
		indices = append(indices, object.IndexBytes)
		totals = append(totals, object.TotalBytes)
	}
	result.DataBytes = addDatabaseSpaceBytes(data...)
	result.IndexBytes = addDatabaseSpaceBytes(indices...)
	result.VisibleTotalBytes = addDatabaseSpaceBytes(totals...)
}

// DATA_FREE describes a tablespace, not the individual members. Match only
// unambiguous dictionary names. Encoded identifiers stay unknown on a miss.
func mysqlSpaceFree(ctx context.Context, pool *sql.DB, r *DatabaseSpaceResult) *int64 {
	if len(r.Objects) == 0 || r.Truncated {
		return nil
	}
	if len(r.Objects) == 1 {
		return r.Objects[0].FreeBytes
	}
	rows, err := pool.QueryContext(ctx, `SELECT t.NAME,t.SPACE,s.NAME FROM information_schema.INNODB_TABLES t
 JOIN information_schema.INNODB_TABLESPACES s ON t.SPACE=s.SPACE
 WHERE SUBSTRING_INDEX(t.NAME,'/',1)=? LIMIT ?`, r.Database, databaseSpaceLimit+1)
	if err != nil {
		return nil
	}
	defer rows.Close()
	type space struct {
		id   int64
		name string
	}
	spaces := map[string]space{}
	for rows.Next() {
		var name string
		var entry space
		if rows.Scan(&name, &entry.id, &entry.name) != nil {
			return nil
		}
		spaces[strings.ReplaceAll(strings.ReplaceAll(name, "#P#", "#p#"), "#SP#", "#sp#")] = entry
	}
	if rows.Err() != nil {
		return nil
	}
	seen := map[int64]int64{}
	var values []*int64
	for i := range r.Objects {
		o := &r.Objects[i]
		name := o.Name
		if o.Kind == "partition" {
			name = o.Parent + "#p#" + strings.Replace(o.Name, "/", "#sp#", 1)
		}
		entry, ok := spaces[r.Database+"/"+name]
		if !ok || o.FreeBytes == nil {
			return nil
		}
		o.Storage = entry.name
		if old, ok := seen[entry.id]; ok {
			if old != *o.FreeBytes {
				return nil
			}
			continue
		}
		seen[entry.id] = *o.FreeBytes
		values = append(values, o.FreeBytes)
	}
	return addDatabaseSpaceBytes(values...)
}

func mysqlBinaryLogBytes(ctx context.Context, pool *sql.DB) *int64 {
	rows, err := pool.QueryContext(ctx, "SHOW BINARY LOGS")
	if err != nil {
		return nil
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil || len(columns) < 2 || !strings.EqualFold(columns[1], "File_size") {
		return nil
	}
	var size, total *int64
	args := make([]any, len(columns))
	for i := range args {
		args[i] = new(sql.RawBytes)
	}
	args[1] = &size
	for rows.Next() {
		if rows.Scan(args...) != nil || size == nil || *size < 0 {
			return nil
		}
		if total == nil {
			total = size
		} else {
			total = addDatabaseSpaceBytes(total, size)
		}
		if total == nil {
			return nil
		}
	}
	if rows.Err() != nil {
		return nil
	}
	return total
}
