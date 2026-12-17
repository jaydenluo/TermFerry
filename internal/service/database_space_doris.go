package service

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strconv"
	"strings"
)

func readDorisSpaceRows(ctx context.Context, pool *sql.DB, statement string, visit func(map[string]string)) (bool, error) {
	rows, err := pool.QueryContext(ctx, statement)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return false, err
	}
	values, args := make([]sql.NullString, len(columns)), make([]any, len(columns))
	for i := range values {
		args[i] = &values[i]
	}
	for i := 0; rows.Next(); i++ {
		if i > databaseSpaceLimit+3 {
			return true, nil
		}
		if err := rows.Scan(args...); err != nil {
			return false, err
		}
		record := make(map[string]string, len(columns))
		for i, column := range columns {
			record[strings.ToLower(column)] = values[i].String
		}
		visit(record)
	}
	return false, rows.Err()
}

func parseDorisSpaceSize(value string) *int64 {
	value = strings.TrimSpace(value)
	if exact, err := strconv.ParseInt(value, 10, 64); err == nil && exact >= 0 {
		return &exact
	}
	// Doris 3.0 formats zero-size entries as "0.000 " without a unit.
	if amount, err := strconv.ParseFloat(value, 64); err == nil && amount == 0 {
		zero := int64(0)
		return &zero
	}
	value = strings.ToUpper(strings.ReplaceAll(value, " ", ""))
	for index, unit := range []string{"B", "KB", "MB", "GB", "TB", "PB", "EB"} {
		if !strings.HasSuffix(value, unit) {
			continue
		}
		amount, err := strconv.ParseFloat(strings.TrimSuffix(value, unit), 64)
		if err == nil {
			size := math.Ldexp(amount, index*10)
			if size >= 0 && size < math.Exp2(63) {
				parsed := int64(math.Round(size))
				return &parsed
			}
		}
	}
	return nil
}

func (s *Service) dorisDatabaseSpace(ctx context.Context, workspaceID, profileID string, pool *sql.DB, result *DatabaseSpaceResult) error {
	result.Source, result.Estimate, result.Basis = "SHOW DATA", true, "doris-replica-bytes-v1"
	result.Schema = result.Database
	result.Warnings = append(result.Warnings, "Doris 大小已含副本，按服务端格式估算。分区与索引重叠，仅合计分区。日志、空闲及独立数据和索引大小不可用。")
	if result.Table != "" {
		result.Source = "SHOW PARTITIONS · SHOW DATA FROM"
		result.Basis = "doris-partitions-v1"
		qualified := quoteDatabaseIdentifier(DatabaseMySQL, result.Database) + "." + quoteDatabaseIdentifier(DatabaseMySQL, result.Table)
		partitionTruncated, err := readDorisSpaceRows(ctx, pool, fmt.Sprintf("SHOW PARTITIONS FROM %s LIMIT %d", qualified, databaseSpaceLimit+1), func(row map[string]string) {
			if len(result.Objects) >= databaseSpaceLimit {
				result.Truncated = true
				return
			}
			result.Objects = append(result.Objects, DatabaseSpaceObject{Schema: result.Database, Name: row["partitionname"], Parent: result.Table,
				Kind: "partition", TotalBytes: parseDorisSpaceSize(row["datasize"]), ReplicaCount: parseDorisSpaceSize(row["replicationnum"]),
				LiveRows: parseDorisSpaceSize(row["rowcount"]), Storage: row["storagemedium"], Estimate: true})
		})
		result.Truncated = result.Truncated || partitionTruncated
		if err != nil {
			result.Objects = nil
			result.Warnings = append(result.Warnings, "无法读取 Doris 分区统计，权限或版本可能受限。")
		}
		partitionCount := len(result.Objects)
		indexTruncated, indexErr := readDorisSpaceRows(ctx, pool, "SHOW DATA FROM "+qualified, func(row map[string]string) {
			if row["indexname"] == "" || (row["tablename"] == "" && row["indexname"] == "Total") {
				return
			}
			if len(result.Objects) >= databaseSpaceLimit {
				result.Truncated = true
				return
			}
			result.Objects = append(result.Objects, DatabaseSpaceObject{Schema: result.Database, Name: row["indexname"], Parent: result.Table,
				Kind: "index", TotalBytes: parseDorisSpaceSize(row["size"]), ReplicaCount: parseDorisSpaceSize(row["replicacount"]),
				LiveRows: parseDorisSpaceSize(row["rowcount"]), Estimate: true})
		})
		result.Truncated = result.Truncated || indexTruncated
		if indexErr != nil {
			result.Warnings = append(result.Warnings, "无法读取 Doris 索引统计，权限或版本可能受限。")
		}
		result.VisibleCount = int64(len(result.Objects))
		// Partition sizes and index sizes overlap. Only sum the partition layer.
		partitions := result.Objects[:partitionCount]
		if len(partitions) > 0 {
			var sizes []*int64
			for _, partition := range partitions {
				sizes = append(sizes, partition.TotalBytes)
			}
			result.VisibleTotalBytes = addDatabaseSpaceBytes(sizes...)
		}
		return nil
	}
	truncated, err := readDorisSpaceRows(ctx, pool, "SHOW DATA", func(row map[string]string) {
		name := row["tablename"]
		if name == "" || name == "Total" || name == "Quota" || name == "Left" {
			return
		}
		if len(result.Objects) >= databaseSpaceLimit {
			result.Truncated = true
			return
		}
		result.Objects = append(result.Objects, DatabaseSpaceObject{Schema: result.Database, Name: name, Kind: "table",
			TotalBytes: parseDorisSpaceSize(row["size"]), ReplicaCount: parseDorisSpaceSize(row["replicacount"]), Estimate: true})
	})
	if err != nil {
		return err
	}
	result.Truncated = result.Truncated || truncated
	result.VisibleCount = int64(len(result.Objects))
	sumDatabaseSpace(result)
	if err := s.readDorisDatabaseTotals(ctx, workspaceID, profileID, result); err != nil || result.DatabaseBytes == nil {
		result.Warnings = append(result.Warnings, "远端和回收站大小需要 Doris 库级统计权限。")
	}
	return nil
}

func (s *Service) readDorisDatabaseTotals(ctx context.Context, workspaceID, profileID string, result *DatabaseSpaceResult) error {
	target, err := s.databaseBackupTarget(workspaceID, profileID)
	if err != nil {
		return err
	}
	target.profile.Database = ""
	pool, err := s.newDatabasePool(target.lifetime, workspaceID, target.workspace, target.profile, target.password)
	if err != nil {
		return err
	}
	defer pool.Close()
	_, err = readDorisSpaceRows(ctx, pool, "SHOW DATA", func(row map[string]string) {
		if row["dbname"] != result.Database {
			return
		}
		result.DatabaseBytes = parseDorisSpaceSize(row["size"])
		result.RemoteBytes = parseDorisSpaceSize(row["remotesize"])
		result.RecycleBytes = parseDorisSpaceSize(row["recyclesize"])
		result.RecycleRemoteBytes = parseDorisSpaceSize(row["recycleremotesize"])
	})
	return err
}
