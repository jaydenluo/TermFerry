package service

import (
	"bufio"
	"context"
	"fmt"
	"regexp"
	"strings"
)

type mysqlRestoreTable struct {
	ddl          string
	data         []mysqlRestoreSpan
	deferredKeys []string
}
type mysqlRestoreSpan struct {
	offset int64
	size   int
}

const mysqlRestoreIdentifier = "`(?:[^`]|\x60\x60)+`"
const mysqlRestoreColumns = "\\(" + mysqlRestoreIdentifier + "(?:, " + mysqlRestoreIdentifier + ")*\\)"

var mysqlRestoreReference = regexp.MustCompile("(?m)^  CONSTRAINT (" + mysqlRestoreIdentifier + ") FOREIGN KEY " +
	mysqlRestoreColumns + " REFERENCES (" + mysqlRestoreIdentifier + ") " + mysqlRestoreColumns +
	"(?: ON (?:UPDATE|DELETE) (?:RESTRICT|CASCADE|SET NULL|NO ACTION)){0,2},?$")

func mysqlRestoreUnquote(quoted string) string {
	return strings.ReplaceAll(quoted[1:len(quoted)-1], "``", "`")
}

var mysqlRestoreNumber = regexp.MustCompile(`^(?:NULL|DEFAULT|0x[0-9A-Fa-f]+|[-+]?[0-9]+(?:\.[0-9]*)?(?:[eE][+-]?[0-9]+)?)$`)

// Only accept the literal tuple form emitted by mysqldump. In particular a
// semicolon or SQL-looking text in a quoted string is part of that value.
func mysqlRestoreValues(s string) bool {
	for strings.HasPrefix(s, "(") {
		s = s[1:]
		for {
			if s == "" {
				return false
			}
			end := strings.IndexAny(s, ",)")
			if s[0] == '\'' {
				end = endDatabaseSQLQuote(s, 0, '\'', true)
			} else if end < 1 || !mysqlRestoreNumber.MatchString(s[:end]) {
				return false
			}
			if end < 1 || end >= len(s) {
				return false
			}
			delim := s[end]
			s = s[end+1:]
			if delim == ')' {
				break
			}
			if delim != ',' {
				return false
			}
		}
		if s == ";" {
			return true
		}
		if !strings.HasPrefix(s, ",") {
			return false
		}
		s = s[1:]
	}
	return false
}

// Index offsets in the private verified snapshot, not the original path.
// Do not execute dump control statements, locks, SETs or client commands.
func (p *databaseRestorePlan) indexMySQLTables(ctx context.Context) error {
	r, m := p.selection, p.preview.Manifest
	r.mysql = map[string]*mysqlRestoreTable{}
	invalid := limitedTableRestore("需要标准 mysqldump InnoDB 建表和数据段，不支持触发器、存储程序或自定义 SQL")
	scanner := bufio.NewScanner(databaseBackupReader{ctx, p.payload})
	scanner.Buffer(nil, 64<<20)
	// ScanLines strips CRLF. Use the actual byte advance to keep every
	// INSERT tied to precisely the bytes validated during indexing.
	var start, offset int64
	scanner.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		advance, token, err := bufio.ScanLines(data, atEOF)
		start = offset
		offset += int64(advance)
		return advance, token, err
	})
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "", strings.HasPrefix(line, "--"), strings.HasPrefix(line, "LOCK TABLES "), line == "UNLOCK TABLES;", strings.HasPrefix(line, "/*!40000 ALTER TABLE "), strings.HasPrefix(line, "/*!") && strings.Contains(line, " SET ") && strings.HasSuffix(line, "*/;"):
			continue
		case strings.HasPrefix(line, "CREATE TABLE `"):
			name, tail, ok := strings.Cut(line[len("CREATE TABLE `"):], "`")
			if !ok || tail != " (" {
				return invalid
			}
			var ddl strings.Builder
			ddl.WriteString(line)
			for scanner.Scan() {
				line = scanner.Text()
				if !strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, ") ENGINE=") {
					return invalid
				}
				ddl.WriteString("\n" + line)
				if ddl.Len() > databaseBackupManifestMax {
					return invalid
				}
				if strings.HasPrefix(line, ") ENGINE=") {
					break
				}
			}
			key := restoreTableKey{m.Database, name}
			if !r.selected[key] {
				continue
			}
			if r.mysql[name] != nil || !strings.HasPrefix(line, ") ENGINE=InnoDB ") || !strings.HasSuffix(line, ";") {
				return invalid
			}
			sql := ddl.String()
			if strings.ContainsAny(sql[:len(sql)-1], ";") || strings.Contains(sql, "/*") || strings.Contains(sql, "--") || strings.Contains(strings.ToUpper(sql), " SELECT ") {
				return invalid
			}
			refs := mysqlRestoreReference.FindAllStringSubmatch(sql, -1)
			if len(refs) != strings.Count(sql, " FOREIGN KEY ") {
				return limitedTableRestore(name + " 包含跨库或无法识别的外键")
			}
			for _, ref := range refs {
				r.parents[key] = append(r.parents[key], restoreTableKey{m.Database, mysqlRestoreUnquote(ref[2])})
				r.conflicts = append(r.conflicts, restoreTableKey{m.Database, mysqlRestoreUnquote(ref[1])})
			}
			r.mysql[name] = &mysqlRestoreTable{ddl: sql}
		case strings.HasPrefix(line, "INSERT INTO `"):
			name, values, ok := strings.Cut(line[len("INSERT INTO `"):], "` VALUES ")
			if !ok || m.StructureOnly {
				return invalid
			}
			if !r.selected[restoreTableKey{m.Database, name}] {
				continue
			}
			table := r.mysql[name]
			if table == nil || !mysqlRestoreValues(values) {
				return invalid
			}
			table.data = append(table.data, mysqlRestoreSpan{start, len(line)})
		default:
			return invalid
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("%w: %w", invalid, err)
	}
	// Load parents first. When only cycles and their dependents remain,
	// defer forward references until all the referenced rows exist.
	var ordered []DatabaseBackupObject
	done := map[restoreTableKey]bool{}
	for len(ordered) < len(r.tables) {
		if err := ctx.Err(); err != nil {
			return err
		}
		before := len(ordered)
		for _, o := range r.tables {
			key := restoreKeyOf(o)
			if r.mysql[o.Name] == nil {
				return invalid
			}
			if done[key] {
				continue
			}
			ready := true
			for _, parent := range r.parents[key] {
				if r.selected[parent] && !done[parent] {
					ready = false
				}
			}
			if ready {
				ordered = append(ordered, o)
				done[key] = true
			}
		}
		if len(ordered) == before {
			for _, o := range r.tables {
				key := restoreKeyOf(o)
				if done[key] {
					continue
				}
				table := r.mysql[o.Name]
				table.deferForwardKeys(r, key, done)
				if len(table.deferredKeys) != 0 {
					p.preview.Warnings = append(p.preview.Warnings, fmt.Sprintf("%s 的部分外键将在数据加载后创建并校验。", key))
				}
				ordered = append(ordered, o)
				done[key] = true
			}
		}
	}
	r.tables = ordered
	p.preview.Objects = ordered
	p.preview.Warnings = append(p.preview.Warnings, "MySQL 按依赖顺序逐表恢复，建表无法回滚。失败时请核对已建表和数据。")
	return nil
}

// SHOW CREATE TABLE emits one constraint per line. Only move a complete
// foreign-key clause. Preserve its name, column order and referential actions.
func (table *mysqlRestoreTable) deferForwardKeys(r *restoreTables, key restoreTableKey, done map[restoreTableKey]bool) {
	lines := strings.Split(table.ddl, "\n")
	kept := lines[:1]
	for _, line := range lines[1 : len(lines)-1] {
		ref := mysqlRestoreReference.FindStringSubmatch(line)
		if ref != nil {
			parent := restoreTableKey{key.schema, mysqlRestoreUnquote(ref[2])}
			if r.selected[parent] && !done[parent] {
				clause := strings.TrimSuffix(strings.TrimSpace(line), ",")
				table.deferredKeys = append(table.deferredKeys, "ADD "+clause)
				continue
			}
		}
		kept = append(kept, line)
	}
	kept[len(kept)-1] = strings.TrimSuffix(kept[len(kept)-1], ",")
	table.ddl = strings.Join(kept, "\n") + "\n" + lines[len(lines)-1]
}

func (p *databaseRestorePlan) restoreMySQLTables(ctx context.Context, result *DatabaseRestoreResult) error {
	conn, err := p.pool.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	for _, stmt := range []string{"SET NAMES utf8mb4", "SET SESSION time_zone='+00:00', sql_mode='STRICT_ALL_TABLES,NO_AUTO_VALUE_ON_ZERO', foreign_key_checks=1"} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	for _, o := range p.selection.tables {
		table := p.selection.mysql[o.Name]
		if _, err := conn.ExecContext(ctx, table.ddl); err != nil {
			return fmt.Errorf("%s 建表失败: %w", o.Name, err)
		}
		var written int64
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		for _, span := range table.data {
			raw := make([]byte, span.size)
			if _, err = p.payload.ReadAt(raw, span.offset); err == nil {
				res, execErr := tx.ExecContext(ctx, string(raw))
				err = execErr
				if err == nil {
					var rows int64
					rows, err = res.RowsAffected()
					written += rows
				}
			}
			if err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("%s 已建表，写入数据失败: %w", o.Name, err)
			}
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("%s 提交失败: %w", o.Name, err)
		}
		var rows int64
		if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+quoteDatabaseIdentifier(DatabaseMySQL, o.Name)).Scan(&rows); err != nil {
			return err
		}
		if rows != written {
			return fmt.Errorf("%s 恢复后行数不一致，写入 %d，实际 %d", o.Name, written, rows)
		}
		if len(table.deferredKeys) == 0 {
			result.Objects = append(result.Objects, o)
		}
	}
	for _, o := range p.selection.tables {
		keys := p.selection.mysql[o.Name].deferredKeys
		if len(keys) == 0 {
			continue
		}
		stmt := "ALTER TABLE " + quoteDatabaseIdentifier(DatabaseMySQL, o.Name) + " " + strings.Join(keys, ", ")
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("%s 已写入数据，外键校验失败: %w", o.Name, err)
		}
		result.Objects = append(result.Objects, o)
	}
	result.Verified = true
	return nil
}
