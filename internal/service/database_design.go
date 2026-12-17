package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

type DatabaseDesignChange struct {
	Kind            string   `json:"kind"`
	Name            string   `json:"name"`
	Type            string   `json:"type"`
	Nullable        bool     `json:"nullable"`
	Default         *string  `json:"default"`
	Columns         []string `json:"columns"`
	Unique          bool     `json:"unique"`
	PreserveDefault bool     `json:"preserveDefault"`
}
type DatabaseDesignInput struct {
	DatabaseTableInput
	Changes []DatabaseDesignChange `json:"changes"`
	Token   string                 `json:"token"`
}
type DatabaseDesignStep struct {
	SQL    string `json:"sql"`
	Before string `json:"before"`
	After  string `json:"after"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}
type DatabaseDesignResult struct {
	Original     DatabaseTableStructure  `json:"original"`
	Actual       *DatabaseTableStructure `json:"actual,omitempty"`
	Steps        []DatabaseDesignStep    `json:"steps"`
	Dependencies []string                `json:"dependencies"`
	Warnings     []string                `json:"warnings"`
	Blockers     []string                `json:"blockers"`
	Token        string                  `json:"token"`
	Error        string                  `json:"error,omitempty"`
}
type databaseDesignSnapshot struct {
	Input        DatabaseTableInput
	Structure    DatabaseTableStructure
	Identity     string
	Definition   string
	Dependencies []string
}

func (s *Service) PreviewDatabaseDesign(ctx context.Context, workspaceID string, input DatabaseDesignInput) (DatabaseDesignResult, error) {
	return s.databaseDesign(ctx, workspaceID, input, false)
}
func (s *Service) ApplyDatabaseDesign(ctx context.Context, workspaceID string, input DatabaseDesignInput) (DatabaseDesignResult, error) {
	return s.databaseDesign(ctx, workspaceID, input, true)
}

func (s *Service) databaseDesign(ctx context.Context, workspaceID string, input DatabaseDesignInput, apply bool) (DatabaseDesignResult, error) {
	pool, session, engine, err := s.databaseTargetSession(workspaceID, input.ConnectionID, input.Database, apply)
	if err != nil {
		return DatabaseDesignResult{}, err
	}
	if engine != DatabaseMySQL && engine != DatabasePostgres {
		return DatabaseDesignResult{}, fmt.Errorf("此设计器仅支持 MySQL 和 PostgreSQL")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopSession := context.AfterFunc(session, cancel)
	defer stopSession()
	if session.Err() != nil {
		return DatabaseDesignResult{}, context.Canceled
	}
	conn, err := pool.Conn(ctx)
	if err != nil {
		return DatabaseDesignResult{}, err
	}
	defer conn.Close()
	// Discard connection-local settings; never leak them to the normal query pool.
	defer conn.Raw(func(any) error { return driver.ErrBadConn })
	settings := []string{"SET standard_conforming_strings = on", "SET lock_timeout = '5s'"}
	if engine == DatabaseMySQL {
		settings = []string{"SET SESSION sql_mode = 'STRICT_ALL_TABLES,NO_BACKSLASH_ESCAPES,NO_ENGINE_SUBSTITUTION'", "SET SESSION lock_wait_timeout = 5"}
	}
	for _, setting := range settings {
		if _, err := conn.ExecContext(ctx, setting); err != nil {
			return DatabaseDesignResult{}, err
		}
	}
	input.Schema, err = databaseTableSchema(ctx, conn, engine, input.DatabaseTableInput)
	if err != nil {
		return DatabaseDesignResult{}, err
	}
	qualified := quoteDatabaseIdentifier(engine, input.Schema) + "." + quoteDatabaseIdentifier(engine, input.Table)
	if apply {
		lockKey := designHash(input.Schema, input.Table)
		query := "SELECT pg_try_advisory_lock(hashtextextended($1, 0))"
		if engine == DatabaseMySQL {
			query = "SELECT GET_LOCK(?, 5)"
		}
		var locked bool
		if err := conn.QueryRowContext(ctx, query, lockKey).Scan(&locked); err != nil {
			return DatabaseDesignResult{}, err
		}
		if !locked {
			return DatabaseDesignResult{}, fmt.Errorf("另一条表结构设计正在执行")
		}
	}
	snapshot, err := readDatabaseDesignSnapshot(ctx, conn, engine, input.DatabaseTableInput)
	if err != nil {
		return DatabaseDesignResult{}, err
	}
	preview, err := planDatabaseDesign(ctx, conn, engine, qualified, snapshot, input.Changes)
	if err != nil {
		return preview, err
	}
	preview.Token = designHash(workspaceID, fmt.Sprintf("%p", pool), input.DatabaseTableInput, engine, snapshot, input.Changes, preview.Steps)
	if !apply {
		return preview, nil
	}
	if input.Token == "" || input.Token != preview.Token {
		return preview, fmt.Errorf("表结构或执行计划已变化，请重新预览")
	}
	if len(preview.Blockers) > 0 {
		return preview, fmt.Errorf("存在数据风险，请修正后重新预览")
	}
	current := snapshot
	for i, change := range input.Changes {
		step := &preview.Steps[i]
		run := func(db databaseDesignExecutor) error {
			fresh, err := readDatabaseDesignSnapshot(ctx, db, engine, input.DatabaseTableInput)
			if err != nil {
				return err
			}
			if designHash(fresh) != designHash(current) {
				return fmt.Errorf("表结构已变化，请重新预览")
			}
			check, err := planDatabaseDesign(ctx, db, engine, qualified, fresh, []DatabaseDesignChange{change})
			if err != nil {
				return err
			}
			if len(check.Blockers) > 0 {
				return fmt.Errorf("%s", strings.Join(check.Blockers, "；"))
			}
			if check.Steps[0].SQL != step.SQL {
				return fmt.Errorf("步骤 SQL 已变化，请重新预览")
			}
			_, err = db.ExecContext(ctx, step.SQL)
			return err
		}
		var stepErr error
		if engine == DatabasePostgres {
			tx, err := conn.BeginTx(ctx, nil)
			if err != nil {
				stepErr = err
			} else {
				_, stepErr = tx.ExecContext(ctx, "LOCK TABLE "+qualified+" IN ACCESS EXCLUSIVE MODE")
				if stepErr == nil {
					stepErr = run(tx)
				}
				if stepErr == nil {
					stepErr = tx.Commit()
				} else {
					_ = tx.Rollback()
				}
			}
		} else {
			stepErr = run(conn)
		}
		// Read actual structure even after a cancellation/ambiguous commit, using a fresh pool connection.
		verifyCtx, stop := context.WithTimeout(session, 10*time.Second)
		actual, verifyErr := readDatabaseDesignSnapshot(verifyCtx, pool, engine, input.DatabaseTableInput)
		stop()
		if verifyErr != nil {
			step.Status = "unknown"
			step.Error = fmt.Sprint(stepErr, "；重查失败：", verifyErr)
			preview.Error = step.Error
			preview.Actual = nil
			break
		}
		preview.Actual = &actual.Structure
		if stepErr != nil {
			step.Status = "failed"
			if designHash(actual) != designHash(current) {
				step.Status = "unknown"
			}
			step.Error = stepErr.Error()
			preview.Error = step.Error
			break
		}
		step.Status = "committed"
		current = actual
	}
	return preview, nil
}

type databaseDesignExecutor interface {
	databaseReader
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func designHash(values ...any) string {
	data, _ := json.Marshal(values)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func readDatabaseDesignSnapshot(ctx context.Context, db databaseReader, engine string, input DatabaseTableInput) (databaseDesignSnapshot, error) {
	result := databaseDesignSnapshot{Input: input}
	var err error
	result.Structure, err = readDatabaseTableStructure(ctx, db, engine, input)
	if err != nil {
		return result, err
	}
	identity := `SELECT concat_ws(':', current_database(), c.oid, pg_postmaster_start_time()) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname=$2 AND c.relkind='r'`
	dependencies := `SELECT DISTINCT concat(n.nspname,'.',c.relname,': ',con.conname,' ',pg_get_constraintdef(con.oid)) FROM pg_constraint con JOIN pg_class c ON c.oid=con.conrelid JOIN pg_namespace n ON n.oid=c.relnamespace JOIN pg_class target ON target.oid=con.confrelid JOIN pg_namespace tn ON tn.oid=target.relnamespace WHERE tn.nspname=$1 AND target.relname=$2
 UNION SELECT DISTINCT concat(vn.nspname,'.',v.relname,': VIEW')
 FROM pg_depend d JOIN pg_rewrite rw ON rw.oid=d.objid JOIN pg_class v ON v.oid=rw.ev_class
 JOIN pg_namespace vn ON vn.oid=v.relnamespace JOIN pg_class target ON target.oid=d.refobjid
 JOIN pg_namespace tn ON tn.oid=target.relnamespace
 WHERE d.classid='pg_rewrite'::regclass AND d.refclassid='pg_class'::regclass AND tn.nspname=$1 AND target.relname=$2 AND v.relkind IN ('v','m')
 ORDER BY 1`
	if engine == DatabaseMySQL {
		identity = `SELECT CONCAT(@@server_uuid, ':', TABLE_SCHEMA, ':', TABLE_NAME, ':', COALESCE(UNIX_TIMESTAMP(CREATE_TIME),0)) FROM information_schema.TABLES WHERE TABLE_SCHEMA=? AND TABLE_NAME=? AND TABLE_TYPE='BASE TABLE'`
		dependencies = `SELECT DISTINCT CONCAT(TABLE_SCHEMA,'.',TABLE_NAME,': ',CONSTRAINT_NAME,' (',COLUMN_NAME,' -> ',REFERENCED_COLUMN_NAME,')') FROM information_schema.KEY_COLUMN_USAGE WHERE REFERENCED_TABLE_SCHEMA=? AND REFERENCED_TABLE_NAME=? ORDER BY 1`
	}
	if err = db.QueryRowContext(ctx, identity, input.Schema, input.Table).Scan(&result.Identity); err != nil {
		return result, fmt.Errorf("无法确认普通表身份: %w", err)
	}
	if engine == DatabaseMySQL {
		var name string
		if err = db.QueryRowContext(ctx, "SHOW CREATE TABLE "+quoteDatabaseIdentifier(engine, input.Schema)+"."+quoteDatabaseIdentifier(engine, input.Table)).Scan(&name, &result.Definition); err != nil {
			return result, err
		}
		// Auto-increment counters are data state, not schema.
		result.Definition = designAutoIncrement.ReplaceAllString(result.Definition, "$1")
	}
	rows, err := db.QueryContext(ctx, dependencies, input.Schema, input.Table)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return result, err
		}
		result.Dependencies = append(result.Dependencies, value)
	}
	return result, rows.Err()
}

var designTypes = regexp.MustCompile(`^(smallint|int|integer|bigint|real|float|double precision|double|boolean|bool|text|date|timestamp|datetime|uuid|json|jsonb|bytea|blob|varchar\([1-9][0-9]{0,4}\)|char\([1-9][0-9]{0,4}\)|(?:decimal|numeric)\([1-9][0-9]?,[0-9]{1,2}\))$`)
var designAutoIncrement = regexp.MustCompile(`(?m)(^\) [^\n]*) AUTO_INCREMENT=[0-9]+`)
var designLength = regexp.MustCompile(`^(?:varchar|char)\(([0-9]+)\)$`)
var designInteger = map[string][2]string{"smallint": {"-32768", "32767"}, "integer": {"-2147483648", "2147483647"}, "int": {"-2147483648", "2147483647"}, "bigint": {"-9223372036854775808", "9223372036854775807"}}

func designColumnDefinition(c DatabaseDesignChange) string {
	def := strings.ToUpper(c.Type)
	if c.Nullable {
		def += " NULL"
	} else {
		def += " NOT NULL"
	}
	if c.Default != nil {
		def += " DEFAULT '" + strings.ReplaceAll(*c.Default, "'", "''") + "'"
	}
	return def
}

func designColumnText(c DatabaseColumn) string {
	text := c.Name + " " + c.Type
	if !c.Nullable {
		text += " NOT NULL"
	} else {
		text += " NULL"
	}
	if c.Default != nil {
		text += " DEFAULT " + *c.Default
	}
	return text
}

func planDatabaseDesign(ctx context.Context, db databaseReader, engine, table string, snapshot databaseDesignSnapshot, changes []DatabaseDesignChange) (DatabaseDesignResult, error) {
	result := DatabaseDesignResult{Original: snapshot.Structure, Dependencies: snapshot.Dependencies, Warnings: []string{"DDL 可能等待排他锁、阻塞读写或重建表。每个步骤单独提交，失败后停止并重查。"}, Steps: []DatabaseDesignStep{}}
	if len(changes) == 0 || len(changes) > 50 {
		return result, fmt.Errorf("请选择 1–50 个结构变更")
	}
	columns := map[string]DatabaseColumn{}
	original := map[string]DatabaseColumn{}
	indexes := map[string]DatabaseIndex{}
	for _, c := range snapshot.Structure.Columns {
		columns[c.Name] = c
		original[c.Name] = c
	}
	for _, i := range snapshot.Structure.Indexes {
		indexes[i.Name] = i
	}
	constraints := map[string]DatabaseConstraint{}
	for _, c := range snapshot.Structure.Constraints {
		constraints[c.Name] = c
	}
	quote := func(name string) string { return quoteDatabaseIdentifier(engine, name) }
	alter := "ALTER TABLE " + table + " "
	check := func(query, message string) error {
		var exists bool
		if err := db.QueryRowContext(ctx, query).Scan(&exists); err != nil {
			return err
		}
		if exists {
			result.Blockers = append(result.Blockers, message)
		}
		return nil
	}
	seenColumns := map[string]bool{}
	primaryChanged := false
	for _, change := range changes {
		step := DatabaseDesignStep{Status: "pending"}
		if strings.ContainsRune(change.Name, 0) || len(change.Name) > 63 || (change.Name == "" && change.Kind != "primary") {
			return result, fmt.Errorf("对象名称无效")
		}
		name := quote(change.Name)
		switch change.Kind {
		case "addColumn", "editColumn":
			if seenColumns[change.Name] {
				return result, fmt.Errorf("同一字段只能在一个步骤修改")
			}
			seenColumns[change.Name] = true
			old, exists := columns[change.Name]
			change.Type = strings.ToLower(strings.TrimSpace(change.Type))
			if !designTypes.MatchString(change.Type) || (change.Default != nil && strings.ContainsRune(*change.Default, 0)) {
				return result, fmt.Errorf("不支持的字段类型或默认值: %s", change.Type)
			}
			if exists != (change.Kind == "editColumn") {
				return result, fmt.Errorf("字段已存在或不存在: %s", change.Name)
			}
			if old.Generated || old.AutoIncrement {
				return result, fmt.Errorf("生成字段或自增字段需使用专用定义: %s", change.Name)
			}
			if change.PreserveDefault {
				if !exists || change.Default != nil {
					return result, fmt.Errorf("仅修改字段时可以保留原默认值")
				}
				if engine == DatabaseMySQL {
					change.Default = old.Default
				}
			}
			step.After = change.Name + " " + designColumnDefinition(change)
			if engine == DatabasePostgres && change.PreserveDefault && old.Default != nil {
				step.After += " DEFAULT " + *old.Default
			}
			if !exists {
				step.Before = "—"
				step.SQL = alter + "ADD COLUMN " + name + " " + designColumnDefinition(change)
				if !change.Nullable && change.Default == nil {
					if err := check("SELECT EXISTS (SELECT 1 FROM "+table+")", change.Name+"：非空新字段需要默认值"); err != nil {
						return result, err
					}
				}
			} else {
				step.Before = designColumnText(old)
				result.Warnings = append(result.Warnings, change.Name+"：类型转换可能截断、舍入或因依赖失败，请检查原类型及新定义。")
				if engine == DatabaseMySQL {
					// MODIFY replaces the whole definition. Preserve attributes or refuse unsupported definitions.
					var extra, comment, charset, collation string
					if _, ok := original[change.Name]; ok {
						if err := db.QueryRowContext(ctx, "SELECT EXTRA,COLUMN_COMMENT,COALESCE(CHARACTER_SET_NAME,''),COALESCE(COLLATION_NAME,'') FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=? AND TABLE_NAME=? AND COLUMN_NAME=?", snapshot.Input.Schema, snapshot.Input.Table, change.Name).Scan(&extra, &comment, &charset, &collation); err != nil {
							return result, err
						}
					}
					if extra != "" {
						return result, fmt.Errorf("字段包含特殊属性: %s", extra)
					}
					def := designColumnDefinition(change)
					if charset != "" && (strings.HasPrefix(change.Type, "char") || strings.HasPrefix(change.Type, "varchar") || change.Type == "text") {
						def = strings.ToUpper(change.Type) + " CHARACTER SET " + quote(charset) + " COLLATE " + quote(collation) + strings.TrimPrefix(def, strings.ToUpper(change.Type))
					}
					if comment != "" {
						def += " COMMENT '" + strings.ReplaceAll(comment, "'", "''") + "'"
					}
					step.SQL = alter + "MODIFY COLUMN " + name + " " + def
				} else {
					clauses := []string{}
					typeChanged := old.Type != change.Type && !(strings.Replace(old.Type, "character varying", "varchar", 1) == change.Type)
					if typeChanged {
						if old.Default != nil {
							clauses = append(clauses, "ALTER COLUMN "+name+" DROP DEFAULT")
						}
						clauses = append(clauses, "ALTER COLUMN "+name+" TYPE "+change.Type+" USING "+name+"::"+change.Type)
					}
					if change.Nullable {
						clauses = append(clauses, "ALTER COLUMN "+name+" DROP NOT NULL")
					} else {
						clauses = append(clauses, "ALTER COLUMN "+name+" SET NOT NULL")
					}
					if change.Default != nil {
						clauses = append(clauses, "ALTER COLUMN "+name+" SET DEFAULT '"+strings.ReplaceAll(*change.Default, "'", "''")+"'")
					} else if change.PreserveDefault {
						if typeChanged && old.Default != nil {
							clauses = append(clauses, "ALTER COLUMN "+name+" SET DEFAULT ("+*old.Default+")::"+change.Type)
						}
					} else if !typeChanged {
						clauses = append(clauses, "ALTER COLUMN "+name+" DROP DEFAULT")
					}
					step.SQL = alter + strings.Join(clauses, ", ")
				}
				if _, ok := original[change.Name]; ok {
					if !change.Nullable {
						if err := check("SELECT EXISTS (SELECT 1 FROM "+table+" WHERE "+name+" IS NULL)", change.Name+" 包含 NULL"); err != nil {
							return result, err
						}
					}
					if length := designLength.FindStringSubmatch(change.Type); length != nil {
						expr := name
						if engine == DatabasePostgres {
							expr += "::text"
						}
						if err := check("SELECT EXISTS (SELECT 1 FROM "+table+" WHERE CHAR_LENGTH("+expr+") > "+length[1]+")", change.Name+" 存在截断风险"); err != nil {
							return result, err
						}
					}
					if bounds, ok := designInteger[change.Type]; ok && (strings.Contains(old.Type, "int") || strings.HasPrefix(old.Type, "numeric") || strings.HasPrefix(old.Type, "decimal")) {
						if err := check("SELECT EXISTS (SELECT 1 FROM "+table+" WHERE "+name+" < "+bounds[0]+" OR "+name+" > "+bounds[1]+" OR "+name+" <> FLOOR("+name+"))", change.Name+" 存在整数溢出或精度损失"); err != nil {
							return result, err
						}
					}
				}
			}
			columns[change.Name] = DatabaseColumn{Name: change.Name, Type: change.Type, Nullable: change.Nullable, Default: change.Default}
		case "primary", "addIndex":
			if change.Kind == "addIndex" {
				if _, exists := indexes[change.Name]; exists {
					return result, fmt.Errorf("索引已存在: %s", change.Name)
				}
			}
			if len(change.Columns) == 0 && change.Kind != "primary" {
				return result, fmt.Errorf("请选择索引字段")
			}
			fields := []string{}
			allExisting := true
			for _, field := range change.Columns {
				if _, ok := columns[field]; !ok || slices.Contains(fields, quote(field)) {
					return result, fmt.Errorf("无效或重复字段: %s", field)
				}
				fields = append(fields, quote(field))
				if _, ok := original[field]; !ok || seenColumns[field] {
					allExisting = false
				}
			}
			list := strings.Join(fields, ", ")
			step.Before = "—"
			step.After = change.Name + " (" + list + ")"
			if change.Unique {
				step.After = "UNIQUE " + step.After
			}
			if change.Kind == "primary" {
				if primaryChanged {
					return result, fmt.Errorf("每次计划只能变更一次主键")
				}
				primaryChanged = true
				var clauses []string
				for key, index := range indexes {
					if index.Primary {
						step.Before = index.Name + " (" + strings.Join(index.Columns, ", ") + ")"
						if engine == DatabaseMySQL {
							clauses = append(clauses, "DROP PRIMARY KEY")
						} else {
							clauses = append(clauses, "DROP CONSTRAINT "+quote(key))
						}
						delete(indexes, key)
					}
				}
				if len(fields) > 0 {
					clauses = append(clauses, "ADD PRIMARY KEY ("+list+")")
					indexes["PRIMARY"] = DatabaseIndex{Name: "PRIMARY", Primary: true, Unique: true, Columns: change.Columns}
				}
				if len(clauses) == 0 {
					return result, fmt.Errorf("没有主键可移除")
				}
				step.After = "PRIMARY KEY (" + list + ")"
				step.SQL = alter + strings.Join(clauses, ", ")
			} else {
				unique := ""
				if change.Unique {
					unique = "UNIQUE "
				}
				step.SQL = "CREATE " + unique + "INDEX " + name + " ON " + table + " (" + list + ")"
				indexes[change.Name] = DatabaseIndex{Name: change.Name, Columns: change.Columns, Unique: change.Unique}
			}
			if len(fields) > 0 && (change.Unique || change.Kind == "primary") {
				if allExisting {
					nonnull := []string{}
					for _, field := range fields {
						nonnull = append(nonnull, field+" IS NOT NULL")
					}
					if change.Kind == "primary" {
						if err := check("SELECT EXISTS (SELECT 1 FROM "+table+" WHERE NOT ("+strings.Join(nonnull, " AND ")+"))", "主键包含 NULL"); err != nil {
							return result, err
						}
					}
					if err := check("SELECT EXISTS (SELECT 1 FROM "+table+" WHERE "+strings.Join(nonnull, " AND ")+" GROUP BY "+list+" HAVING COUNT(*) > 1)", "唯一键存在重复值: "+list); err != nil {
						return result, err
					}
				} else {
					result.Warnings = append(result.Warnings, "涉及前序字段变更的重复键检查将在该步骤前运行。")
				}
			}
		case "dropIndex":
			index, ok := indexes[change.Name]
			if !ok || index.Primary {
				return result, fmt.Errorf("请选择非主键索引")
			}
			step.Before = index.Definition
			step.After = "—"
			if engine == DatabaseMySQL {
				step.SQL = alter + "DROP INDEX " + name
			} else {
				if _, ok := constraints[change.Name]; ok {
					return result, fmt.Errorf("索引由约束管理，请检查依赖")
				}
				schema := quote(snapshot.Input.Schema)
				step.SQL = "DROP INDEX " + schema + "." + name
			}
			delete(indexes, change.Name)
		case "dropForeignKey":
			constraint, ok := constraints[change.Name]
			if !ok || constraint.Kind != "FOREIGN KEY" {
				return result, fmt.Errorf("请选择外键约束")
			}
			step.Before = constraint.Definition
			step.After = "—"
			if engine == DatabaseMySQL {
				step.SQL = alter + "DROP FOREIGN KEY " + name
			} else {
				step.SQL = alter + "DROP CONSTRAINT " + name
			}
			delete(constraints, change.Name)
		default:
			return result, fmt.Errorf("未知结构操作")
		}
		if change.Kind != "addColumn" && (len(snapshot.Dependencies) > 0 || len(snapshot.Structure.Constraints) > 0) {
			result.Warnings = append(result.Warnings, "请检查相关约束与引用关系，数据库可能拒绝涉及依赖的操作。")
		}
		result.Steps = append(result.Steps, step)
	}
	return result, nil
}
