package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

func (p *databaseCleanupPlan) previewDelete(ctx context.Context, pool *sql.DB) error {
	if p.preview.Engine != DatabasePostgres && p.preview.Engine != DatabaseMySQL {
		return fmt.Errorf("此引擎暂不支持按行清理")
	}
	conn, release, err := cleanupConnection(ctx, pool, p.preview.Engine)
	if err != nil {
		return err
	}
	defer release()
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := p.readDeleteTarget(ctx, tx); err != nil {
		return err
	}
	condition, params := p.deleteCondition()
	quotedKeys := make([]string, len(p.keys))
	selectKeys := make([]string, len(p.keys))
	for i, key := range p.keys {
		quotedKeys[i] = "tf_row." + quoteDatabaseIdentifier(p.preview.Engine, key)
		selectKeys[i] = p.textKey(quotedKeys[i])
	}
	selectKeys = append(selectKeys, p.rowToken, p.rowBytes)
	var estimated int64
	rows, err := tx.QueryContext(ctx, "SELECT "+strings.Join(selectKeys, ", ")+" FROM "+p.table+" AS tf_row WHERE "+condition+
		" ORDER BY "+strings.Join(quotedKeys, ", ")+" LIMIT "+strconv.Itoa(p.input.MaxRows+1), params...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if len(p.rows) >= p.input.MaxRows {
			p.preview.AtLeast = true
			break
		}
		values, dest := make([]string, len(p.keys)+1), make([]any, len(p.keys)+2)
		var bytes int64
		dest[len(values)] = &bytes
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		for _, value := range values {
			if len(value) > 4096 {
				return fmt.Errorf("主键值过长，无法安全预览清理")
			}
		}
		estimated += bytes
		p.rows = append(p.rows, values)
		if len(p.preview.SampleKeys) < 5 {
			p.preview.SampleKeys = append(p.preview.SampleKeys, values[:len(p.keys)])
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	p.preview.ExpectedRows = int64(len(p.rows))
	p.preview.EstimatedBytes = &estimated
	p.preview.Warnings = append(p.preview.Warnings, "按本次选中行的数据长度估算，不含索引。实际可重用空间和磁盘释放量取决于存储引擎。")
	p.preview.Statement = "DELETE FROM " + p.table + " WHERE " + condition + " AND (reviewed primary keys)"
	p.preview.Warnings = append(p.preview.Warnings, "每批事务会锁定并重新核对已预览的主键和筛选条件。")
	return nil
}

func (p *databaseCleanupPlan) readDeleteTarget(ctx context.Context, tx *sql.Tx) error {
	kind, identity, size, err := readCleanupTable(ctx, tx, p.preview.Engine, p.input.Schema, p.input.Table)
	if err != nil {
		return err
	}
	if p.preview.Engine == DatabaseMySQL && !strings.EqualFold(kind, "InnoDB") {
		return fmt.Errorf("按行清理需要 InnoDB 事务表")
	}
	if p.preview.Engine == DatabasePostgres {
		// pg_dump --table does not include the child tables affected by an
		// inherited DELETE. Their triggers and keys may differ as well.
		var children bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pg_inherits WHERE inhparent=$1::text::regclass)", p.table).Scan(&children); err != nil {
			return err
		}
		if children {
			return fmt.Errorf("请直接选择需要清理的子表，避免跨分区删除")
		}
	}
	structure, err := readDatabaseTableStructure(ctx, tx, p.preview.Engine, DatabaseTableInput{Database: p.input.Database, Schema: p.input.Schema, Table: p.input.Table})
	if err != nil {
		return err
	}
	for _, index := range structure.Indexes {
		if index.Primary {
			p.keys = index.Columns
			break
		}
	}
	if len(p.keys) == 0 || len(p.keys) > 16 {
		return fmt.Errorf("按行清理需要 1 到 16 个字段的主键")
	}
	column := slices.IndexFunc(structure.Columns, func(column DatabaseColumn) bool { return column.Name == p.input.Column })
	if column < 0 {
		return fmt.Errorf("清理筛选字段不存在或不可见")
	}
	filterType := strings.ToLower(structure.Columns[column].Type)
	if err := p.validateRange(filterType); err != nil {
		return err
	}
	for _, key := range p.keys {
		index := slices.IndexFunc(structure.Columns, func(column DatabaseColumn) bool { return column.Name == key })
		if index >= 0 {
			dataType := strings.ToLower(structure.Columns[index].Type)
			if !strings.Contains(dataType, "binary") && dataType != "bytea" && !strings.Contains(dataType, "blob") {
				continue
			}
		}
		return fmt.Errorf("此主键字段类型暂不支持按行清理")
	}
	// Keep the row version private. Comparing it in DELETE also protects the
	// window between a verified backup and each individual batch commit.
	p.rowToken = "tableoid::text || '/' || xmin::text || '/' || ctid::text"
	p.rowBytes = "pg_column_size(tf_row.*)"
	if p.preview.Engine == DatabaseMySQL {
		var hashes, sizes []string
		for _, column := range structure.Columns {
			value := "CAST(" + quoteDatabaseIdentifier(DatabaseMySQL, column.Name) + " AS BINARY)"
			hashes = append(hashes, "COALESCE(SHA2("+value+",256),'-')")
			sizes = append(sizes, "COALESCE(OCTET_LENGTH("+value+"),0)")
		}
		p.rowToken = "SHA2(CONCAT_WS(','," + strings.Join(hashes, ",") + "),256)"
		p.rowBytes = strings.Join(sizes, "+")
	}
	dependencyCount, err := p.readDeleteDependencies(ctx, tx)
	if err != nil {
		return err
	}
	if dependencyCount > 0 {
		return fmt.Errorf("表存在 DELETE 触发器或会自动修改关联行的外键，请先确认这些依赖")
	}
	shape, err := json.Marshal([]any{kind, identity, structure})
	if err != nil {
		return err
	}
	p.shape, p.preview.BeforeBytes = string(shape), size
	return nil
}

func (p *databaseCleanupPlan) validateRange(dataType string) error {
	if p.input.End == "" {
		return fmt.Errorf("请输入清理截止值")
	}
	switch {
	case strings.HasPrefix(dataType, "timestamp"), strings.HasPrefix(dataType, "datetime"), dataType == "date":
		layout := time.RFC3339
		p.boundType = "timestamptz"
		if dataType == "date" {
			layout = time.DateOnly
			p.boundType = "date"
		} else if !strings.Contains(dataType, "with time zone") {
			layout = time.DateTime
			p.boundType = "timestamp"
		}
		end, err := time.Parse(layout, p.input.End)
		if err != nil {
			return fmt.Errorf("时间截止值格式须为 %s", layout)
		}
		if p.input.Start != "" {
			start, err := time.Parse(layout, p.input.Start)
			if err != nil || !start.Before(end) {
				return fmt.Errorf("起始时间须有效且早于截止值")
			}
		}
		p.preview.Filter = "UTC · "
	case dataType == "smallint", dataType == "integer", dataType == "bigint", strings.HasPrefix(dataType, "int"),
		strings.HasPrefix(dataType, "tinyint"), strings.HasPrefix(dataType, "smallint"), strings.HasPrefix(dataType, "mediumint"),
		strings.HasPrefix(dataType, "bigint"), strings.HasPrefix(dataType, "numeric"), strings.HasPrefix(dataType, "decimal"):
		p.boundType = "numeric"
		if !slices.Contains(p.keys, p.input.Column) {
			return fmt.Errorf("数值清理范围须使用主键字段")
		}
		end, err := strconv.ParseInt(p.input.End, 10, 64)
		if err != nil {
			return fmt.Errorf("主键截止值须为 64 位整数")
		}
		if p.input.Start != "" {
			start, err := strconv.ParseInt(p.input.Start, 10, 64)
			if err != nil || start >= end {
				return fmt.Errorf("主键起始值须为小于截止值的整数")
			}
		}
	default:
		return fmt.Errorf("筛选只支持日期时间列或数值主键")
	}
	p.preview.Filter += p.input.Column + " < " + p.input.End
	if p.input.Start != "" {
		p.preview.Filter += " · " + p.input.Column + " ≥ " + p.input.Start
	}
	return nil
}

func (p databaseCleanupPlan) readDeleteDependencies(ctx context.Context, tx *sql.Tx) (int, error) {
	var count int
	if p.preview.Engine == DatabasePostgres {
		err := tx.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM pg_trigger t WHERE t.tgrelid = c.oid AND NOT t.tgisinternal AND t.tgenabled <> 'D' AND t.tgtype & 8 <> 0) +
			(SELECT count(*) FROM pg_constraint k WHERE k.contype = 'f' AND k.confrelid = c.oid AND k.confdeltype IN ('c','n','d'))
			FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname=$2`, p.input.Schema, p.input.Table).Scan(&count)
		return count, err
	}
	err := tx.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM information_schema.TRIGGERS WHERE EVENT_OBJECT_SCHEMA=? AND EVENT_OBJECT_TABLE=? AND EVENT_MANIPULATION='DELETE') +
		(SELECT count(*) FROM information_schema.REFERENTIAL_CONSTRAINTS WHERE UNIQUE_CONSTRAINT_SCHEMA=? AND REFERENCED_TABLE_NAME=?
		 AND DELETE_RULE IN ('CASCADE','SET NULL','SET DEFAULT'))`, p.input.Schema, p.input.Table, p.input.Schema, p.input.Table).Scan(&count)
	return count, err
}

func (p databaseCleanupPlan) deleteCondition() (string, []any) {
	column := quoteDatabaseIdentifier(p.preview.Engine, p.input.Column)
	bind := func(index int) string {
		if p.preview.Engine == DatabasePostgres {
			return "CAST(" + p.bind(index) + "::text AS " + p.boundType + ")"
		}
		if p.boundType == "numeric" {
			return "CAST(? AS DECIMAL(20,0))"
		}
		return "CAST(? AS DATETIME(6))"
	}
	comparison := column + " < " + bind(1)
	params := []any{p.input.End}
	if p.input.Start != "" {
		comparison += " AND " + column + " >= " + bind(2)
		params = append(params, p.input.Start)
	}
	return comparison, params
}

func (p databaseCleanupPlan) textKey(quoted string) string {
	if p.preview.Engine == DatabasePostgres {
		return "CAST(" + quoted + " AS TEXT)"
	}
	return "CAST(CAST(" + quoted + " AS CHAR) AS BINARY)"
}

func (p databaseCleanupPlan) deleteRows(ctx context.Context, pool *sql.DB, result *DatabaseCleanupResult, progress func(DatabaseCleanupResult)) error {
	conn, release, err := cleanupConnection(ctx, pool, p.preview.Engine)
	if err != nil {
		return err
	}
	defer release()
	for start := 0; start < len(p.rows); start += p.input.BatchSize {
		if err := p.check(ctx); err != nil {
			return err
		}
		end := min(start+p.input.BatchSize, len(p.rows))
		count, err := p.deleteBatch(ctx, conn, p.rows[start:end])
		if err != nil {
			return err
		}
		result.DeletedRows += count
		result.CommittedBatches++
		if progress != nil {
			progress(*result)
		}
	}
	return nil
}

func (p databaseCleanupPlan) deleteBatch(ctx context.Context, conn *sql.Conn, batch [][]string) (int64, error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	lockRows, err := tx.QueryContext(ctx, "SELECT 1 FROM "+p.table+" LIMIT 0")
	if err != nil {
		return 0, err
	}
	_ = lockRows.Close()
	confirmed := p
	if err := confirmed.readDeleteTarget(ctx, tx); err != nil {
		return 0, err
	}
	if confirmed.shape != p.shape {
		return 0, fmt.Errorf("清理对象结构已发生变化")
	}
	condition, params := p.deleteCondition()
	// Keep the version expression once per statement, even for wide tables.
	columns := make([]string, 0, len(p.keys)+1)
	for _, key := range p.keys {
		columns = append(columns, p.textKey(quoteDatabaseIdentifier(p.preview.Engine, key)))
	}
	columns = append(columns, p.rowToken)
	tuples := make([]string, 0, len(batch))
	for _, row := range batch {
		values := make([]string, len(row))
		for i, part := range row {
			params = append(params, part)
			values[i] = p.bind(len(params))
			if i < len(p.keys) && p.preview.Engine == DatabaseMySQL {
				values[i] = "CAST(" + values[i] + " AS BINARY)"
			}
		}
		tuples = append(tuples, "("+strings.Join(values, ",")+")")
	}
	statement := "DELETE FROM " + p.table + " WHERE (" + condition + ") AND (" + strings.Join(columns, ",") + ") IN (" + strings.Join(tuples, ",") + ")"
	deleted, err := tx.ExecContext(ctx, statement, params...)
	if err != nil {
		return 0, err
	}
	count, err := deleted.RowsAffected()
	if err != nil {
		return 0, err
	}
	if count != int64(len(batch)) {
		return 0, fmt.Errorf("部分预览行已变化，本批清理已回滚")
	}
	if err := p.check(ctx); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("清理批次提交结果未知: %w", err)
	}
	return count, nil
}
