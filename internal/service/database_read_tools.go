package service

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"

	"termferry/internal/model"
)

const toolDatabaseTimeout = 3 * time.Second

var errToolDatabaseUnsupported = errors.New("read-only database tools require MySQL 8 or PostgreSQL")
var toolDatabaseIdentifier = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]{0,62}$")

type toolDatabase struct {
	pool                               *sql.DB
	lifetime                           context.Context
	profile                            DatabaseProfile
	engine, database, schema, password string
	mu                                 sync.Mutex
	observations                       []toolDatabaseObservation
}

type toolDatabaseObservation struct {
	Table      string    `json:"table"`
	Columns    []string  `json:"columns"`
	RowLimit   int       `json:"rowLimit"`
	At         time.Time `json:"at"`
	DurationMS int64     `json:"durationMs"`
	Outcome    string    `json:"outcome"`
}

// GrantDatabaseToolResource binds the exact open connection, database and schema
// chosen by trusted controls. Closing that connection invalidates the handle.
func (s *Service) GrantDatabaseToolResource(session *ToolSession, workspaceID, connectionID, database, schema string, rule ToolRule) (string, error) {
	return s.grantDatabaseToolResource(session, workspaceID, connectionID, database, schema, rule, "")
}

func (s *Service) grantDatabaseToolResource(session *ToolSession, workspaceID, connectionID, database, schema string, rule ToolRule, mcpID string) (string, error) {
	if session == nil || session.service != s {
		return "", ErrToolDenied
	}
	if !toolDatabaseIdentifier.MatchString(database) || !toolDatabaseIdentifier.MatchString(schema) {
		return "", ErrToolArguments
	}
	ws, err := s.getDatabaseWorkspace(workspaceID)
	if err != nil {
		return "", err
	}
	ws.database.mu.Lock()
	bound := ws.database.sessions[connectionID]
	var pool *sql.DB
	if mcpID != "" {
		if bound == nil || bound.mcpID != mcpID || bound.pools[database] == nil || (bound.profile.ReadOnly && rule.effectivePermissions()&ToolWrite != 0) {
			ws.database.mu.Unlock()
			return "", ErrToolDenied
		}
		pool = bound.pools[database]
	}
	ws.database.mu.Unlock()
	if bound == nil {
		return "", ErrToolDenied
	}
	profile := bound.profile
	if expected := rule.databaseSelection; expected != nil {
		if expected.Account == "" || expected.Account != profile.Username || expected.ServerID != profile.ServerID ||
			expected.ResourceID != connectionID+"/"+database+"/"+schema || profile.ReadOnly && rule.Permissions&ToolWrite != 0 {
			return "", ErrToolDenied
		}
	}
	if profile.Engine != DatabaseMySQL && profile.Engine != DatabasePostgres {
		return "", errToolDatabaseUnsupported
	}
	if (!profile.ReadOnly && rule.effectivePermissions()&ToolWrite == 0) || (profile.Engine == DatabaseMySQL && database != schema) {
		return "", ErrToolDenied
	}
	lifetime, engine := bound.ctx, profile.Engine
	if pool == nil {
		var current context.Context
		pool, current, engine, err = s.DatabaseSession(workspaceID, connectionID, database)
		if err != nil {
			return "", err
		}
		if current != lifetime {
			return "", ErrToolDenied
		}
	}
	spec := ToolResourceSpec{WorkspaceID: workspaceID, ServerID: profile.ServerID, Account: profile.Username,
		Kind: ToolDatabaseResource, ResourceID: connectionID + "/" + database + "/" + schema}
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	state := s.tools.sessions[session.key()]
	if state == nil || (workspaceID != directDatabaseWorkspaceID && s.workspaces[workspaceID] != ws) ||
		ws.disconnected || lifetime.Err() != nil || (s.localOnlyLocked(ws) && session.caller.entry != "agent") {
		return "", ErrToolDenied
	}
	handle, err := s.grantToolLocked(state, ws, spec, rule, &toolDatabase{
		pool: pool, lifetime: lifetime, profile: profile, engine: engine, database: database, schema: schema, password: bound.password,
	}, nil)
	status := model.ResultAllowed
	if err != nil {
		status = model.ResultDenied
	}
	s.auditToolEvent(session.caller, ToolRequest{}, "", ToolResource{Handle: handle, ServerID: spec.ServerID, Account: spec.Account, ResourceID: spec.ResourceID}, model.ActionToolGrant, status, err)
	return handle, err
}

type toolDatabaseTable struct {
	Table string `json:"table"`
}
type toolDatabaseSelect struct {
	toolDatabaseTable
	Columns []string `json:"columns"`
	Limit   int      `json:"limit"`
}
type toolDatabaseCompare struct {
	SourceTable      string `json:"sourceTable"`
	TargetTable      string `json:"targetTable"`
	IncludeRowCounts bool   `json:"includeRowCounts"`
}
type toolDatabaseSlowQueries struct {
	IncludeActive bool `json:"includeActive"`
}

func (input toolDatabaseTable) validate() error {
	if !toolDatabaseIdentifier.MatchString(input.Table) {
		return ErrToolArguments
	}
	return nil
}

func (input toolDatabaseSelect) validate() error {
	if input.toolDatabaseTable.validate() != nil || len(input.Columns) == 0 || len(input.Columns) > 64 || input.Limit < 0 || input.Limit > databaseMaxPageSize {
		return ErrToolArguments
	}
	for _, column := range input.Columns {
		if !toolDatabaseIdentifier.MatchString(column) {
			return ErrToolArguments
		}
	}
	return nil
}

func (s *Service) registerDataReadTools() error {
	noArgs := func(struct{}) error { return nil }
	return errors.Join(
		registerTool(s, "database.catalog", ToolDatabaseResource, 0, noArgs, readToolDatabaseCatalog),
		registerTool(s, "database.structure", ToolDatabaseResource, 0, toolDatabaseTable.validate, readToolDatabaseStructure),
		registerTool(s, "database.query", ToolDatabaseResource, 0, toolDatabaseSelect.validate, queryToolDatabase(false)),
		registerTool(s, "database.explain", ToolDatabaseResource, 0, toolDatabaseSelect.validate, queryToolDatabase(true)),
		registerTool(s, "database.slow_queries", ToolDatabaseResource, 0, func(toolDatabaseSlowQueries) error { return nil }, readToolDatabaseObservations),
		registerPairedTool(s, "database.compare", ToolDatabaseResource, ToolDatabaseResource, 0, func(input toolDatabaseCompare) error {
			if !toolDatabaseIdentifier.MatchString(input.SourceTable) || !toolDatabaseIdentifier.MatchString(input.TargetTable) {
				return ErrToolArguments
			}
			return nil
		}, compareToolDatabases),
		s.registerFileReadTools(),
		s.registerDatabaseChangeTools(),
	)
}

func checkMySQLToolVersion(ctx context.Context, conn databaseReader) error {
	var version string
	if err := conn.QueryRowContext(ctx, "SELECT VERSION()").Scan(&version); err != nil {
		return err
	}
	if !strings.HasPrefix(version, "8.") || strings.Contains(strings.ToLower(version), "mariadb") {
		return errToolDatabaseUnsupported
	}
	return nil
}

func withToolDatabase(ctx context.Context, db *toolDatabase, read func(context.Context, *sql.Tx) (any, error)) (any, error) {
	if db.engine != DatabaseMySQL && db.engine != DatabasePostgres {
		return nil, errToolDatabaseUnsupported
	}
	ctx, cancel := context.WithTimeout(ctx, toolDatabaseTimeout)
	defer cancel()
	conn, err := db.pool.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	// MySQL's server-side timer is connection scoped. Discard this connection
	// after use so the timer cannot affect another workspace action.
	if db.engine == DatabaseMySQL {
		defer conn.Raw(func(any) error { return driver.ErrBadConn })
		if err := checkMySQLToolVersion(ctx, conn); err != nil {
			return nil, err
		}
		if _, err := conn.ExecContext(ctx, "SET SESSION max_execution_time = 2500, lock_wait_timeout = 2"); err != nil {
			return nil, err
		}
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if db.engine == DatabasePostgres {
		for _, setting := range []string{"SET LOCAL statement_timeout = '2500ms'", "SET LOCAL search_path = pg_catalog"} {
			if _, err := tx.ExecContext(ctx, setting); err != nil {
				return nil, err
			}
		}
	}
	value, err := read(ctx, tx)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return value, err
}

func readToolDatabaseCatalog(ctx context.Context, target ToolTarget, _ struct{}) (ToolOutput, error) {
	db := target.grant.database
	value, err := withToolDatabase(ctx, db, func(ctx context.Context, tx *sql.Tx) (any, error) {
		parameter := "?"
		if db.engine == DatabasePostgres {
			parameter = "$1"
		}
		return collectDatabaseRows(ctx, databaseMaxPageSize, true, tx.QueryContext,
			"SELECT table_name, table_type FROM information_schema.tables WHERE table_schema = "+parameter+" ORDER BY table_name LIMIT 1001", db.schema)
	})
	output := ToolOutput{Content: value, secrets: []string{db.password}}
	if rows, ok := value.(DatabaseQueryResult); ok {
		output.Truncated = rows.Truncated || rows.HasMore
	}
	return output, err
}

func toolDatabaseStructure(ctx context.Context, tx *sql.Tx, db *toolDatabase, table string) (DatabaseTableStructure, error) {
	return readDatabaseTableStructure(ctx, tx, db.engine, DatabaseTableInput{Database: db.database, Schema: db.schema, Table: table})
}

func readToolDatabaseStructure(ctx context.Context, target ToolTarget, input toolDatabaseTable) (ToolOutput, error) {
	db := target.grant.database
	value, err := withToolDatabase(ctx, db, func(ctx context.Context, tx *sql.Tx) (any, error) {
		return toolDatabaseStructure(ctx, tx, db, input.Table)
	})
	return ToolOutput{Content: value, secrets: []string{db.password}}, err
}

func queryToolDatabase(explain bool) func(context.Context, ToolTarget, toolDatabaseSelect) (ToolOutput, error) {
	return func(ctx context.Context, target ToolTarget, input toolDatabaseSelect) (ToolOutput, error) {
		db := target.grant.database
		started := time.Now().UTC()
		value, err := withToolDatabase(ctx, db, func(ctx context.Context, tx *sql.Tx) (any, error) {
			return selectToolDatabase(ctx, tx, db, input, explain)
		})
		if !explain {
			observation := toolDatabaseObservation{Table: input.Table, Columns: slices.Clone(input.Columns), RowLimit: dbPageSize(input.Limit),
				At: started, DurationMS: time.Since(started).Milliseconds(), Outcome: toolDatabaseQueryOutcome(err)}
			db.mu.Lock()
			if len(db.observations) == 100 {
				db.observations = slices.Delete(db.observations, 0, 1)
			}
			db.observations = append(db.observations, observation)
			db.mu.Unlock()
		}
		output := ToolOutput{Content: value, secrets: []string{db.password}}
		if rows, ok := value.(DatabaseQueryResult); ok {
			output.Truncated = rows.Truncated || rows.HasMore
		}
		return output, err
	}
}

func toolDatabaseQueryOutcome(err error) string {
	var pgErr *pgconn.PgError
	var mysqlErr *mysql.MySQLError
	switch {
	case err == nil:
		return "completed"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded),
		errors.As(err, &pgErr) && pgErr.Code == "57014",
		errors.As(err, &mysqlErr) && (mysqlErr.Number == 1205 || mysqlErr.Number == 3024):
		return "timed_out"
	default:
		return "failed"
	}
}

// All reads of table data, including counts, use the same relation checks.
func pinToolDatabaseRelation(ctx context.Context, tx *sql.Tx, db *toolDatabase, table string) (string, error) {
	quote := func(identifier string) string { return quoteDatabaseIdentifier(db.engine, identifier) }
	relation := quote(db.schema) + "." + quote(table)
	statement := `SELECT COUNT(*) = 1 FROM information_schema.tables WHERE table_schema = ? AND table_name = ? AND table_type = 'BASE TABLE' AND engine = 'InnoDB'`
	if db.engine == DatabasePostgres {
		// Pin the relation before inspecting it so concurrent DDL cannot replace it
		// with a view or policy between the catalog check and SELECT.
		if _, err := tx.ExecContext(ctx, "LOCK TABLE ONLY "+relation+" IN ACCESS SHARE MODE"); err != nil {
			return "", err
		}
		relation = "ONLY " + relation
		statement = `SELECT COUNT(*) = 1
   FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
   JOIN pg_catalog.pg_am am ON am.oid = c.relam
   WHERE n.nspname=$1 AND c.relname=$2 AND c.relkind='r' AND am.amname='heap'
   AND NOT c.relrowsecurity AND NOT c.relhassubclass
   AND NOT EXISTS (
     SELECT FROM pg_catalog.pg_attribute a
     WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped
     AND (a.atttypid>=16384 OR a.attgenerated='v')
   )`
	}
	checkTable := func() error {
		var safe bool
		if err := tx.QueryRowContext(ctx, statement, db.schema, table).Scan(&safe); err != nil {
			return err
		}
		if !safe {
			return errors.New("query requires an ordinary local table with built-in types")
		}
		return nil
	}
	if err := checkTable(); err != nil {
		return "", err
	}
	if db.engine == DatabaseMySQL {
		if err := pinMySQLToolTable(ctx, tx, relation); err != nil {
			return "", err
		}
		if err := checkTable(); err != nil {
			return "", err
		}
	}
	return relation, nil
}

// The tool accepts identifiers and a row cap only. No caller-controlled SQL,
// expressions, predicates, planner options or routine invocations are passed through.
func selectToolDatabase(ctx context.Context, tx *sql.Tx, db *toolDatabase, input toolDatabaseSelect, explain bool) (DatabaseQueryResult, error) {
	relation, err := pinToolDatabaseRelation(ctx, tx, db, input.Table)
	if err != nil {
		return DatabaseQueryResult{}, err
	}
	columns := make([]string, len(input.Columns))
	for i, column := range input.Columns {
		columns[i] = quoteDatabaseIdentifier(db.engine, column)
	}
	limit := dbPageSize(input.Limit)
	query := fmt.Sprintf("SELECT %s FROM %s LIMIT %d", strings.Join(columns, ", "), relation, limit+1)
	if explain {
		prefix := "EXPLAIN FORMAT=JSON "
		if db.engine == DatabasePostgres {
			prefix = "EXPLAIN (FORMAT JSON) "
		}
		query = prefix + query
	}
	return executeDatabasePreparedSQL(ctx, tx, query, limit, true)
}

func pinMySQLToolTable(ctx context.Context, tx *sql.Tx, relation string) error {
	// A handler opens a base table without running a SELECT and keeps its metadata
	// lock until the dedicated connection is discarded. SELECT privilege suffices.
	_, err := tx.ExecContext(ctx, "HANDLER "+relation+" OPEN")
	return err
}

// Only return timing and wait information. Process lists may also contain SQL,
// credentials and statements from accounts outside this grant.
func activeToolDatabaseQueries(ctx context.Context, db *toolDatabase, account string) (any, error) {
	return withToolDatabase(ctx, db, func(ctx context.Context, tx *sql.Tx) (any, error) {
		args := []any{db.schema, account}
		query := `SELECT TIME * 1000, COALESCE(STATE, '')
			FROM information_schema.PROCESSLIST
			WHERE BINARY DB = BINARY ? AND BINARY USER = BINARY ?
			AND ID <> CONNECTION_ID() AND COMMAND IN ('Query','Execute') AND TIME >= 1
			ORDER BY TIME DESC LIMIT 20`
		if db.engine == DatabasePostgres {
			args = args[:1]
			query = `SELECT (EXTRACT(EPOCH FROM statement_timestamp() - a.query_start) * 1000)::bigint,
				COALESCE(a.wait_event_type, '')
				FROM pg_catalog.pg_stat_activity a
				WHERE a.datname = current_database() AND a.usename = current_user
				AND a.pid <> pg_backend_pid() AND a.state = 'active'
				AND a.query_start <= statement_timestamp() - interval '1 second'
				AND EXISTS (SELECT FROM pg_catalog.pg_locks l
					JOIN pg_catalog.pg_class c ON c.oid = l.relation
					JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
					WHERE l.pid = a.pid AND l.database = a.datid AND n.nspname = $1
					AND has_schema_privilege(n.oid, 'USAGE') AND has_table_privilege(c.oid, 'SELECT'))
				ORDER BY a.query_start LIMIT 20`
		}
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		type sample struct {
			DurationMS int64  `json:"durationMs"`
			State      string `json:"state"`
		}
		active := []sample{}
		for rows.Next() {
			var entry sample
			if err := rows.Scan(&entry.DurationMS, &entry.State); err != nil {
				return nil, err
			}
			active = append(active, entry)
		}
		return active, rows.Err()
	})
}

func readToolDatabaseObservations(ctx context.Context, target ToolTarget, input toolDatabaseSlowQueries) (ToolOutput, error) {
	db := target.grant.database
	db.mu.Lock()
	observations := slices.Clone(db.observations)
	db.mu.Unlock()
	slices.SortStableFunc(observations, func(a, b toolDatabaseObservation) int {
		if a.DurationMS == b.DurationMS {
			return 0
		}
		if a.DurationMS > b.DurationMS {
			return -1
		}
		return 1
	})
	if len(observations) > 20 {
		observations = observations[:20]
	}
	content := map[string]any{"scope": "tool_queries", "observations": observations}
	output := ToolOutput{secrets: []string{db.password}}
	if input.IncludeActive {
		active, err := activeToolDatabaseQueries(ctx, db, target.Account)
		if err != nil {
			return output, err
		}
		content["server"] = map[string]any{"scope": "current_account", "minimumMs": 1000, "active": active}
	}
	output.Content = content
	return output, nil
}

func compareToolDatabases(ctx context.Context, target ToolTarget, input toolDatabaseCompare) (ToolOutput, error) {
	source, peer := target.grant.database, target.peer.grant.database
	type snapshot struct {
		DatabaseTableStructure
		count int
	}
	read := func(db *toolDatabase, table string) (snapshot, error) {
		value, err := withToolDatabase(ctx, db, func(ctx context.Context, tx *sql.Tx) (any, error) {
			var result snapshot
			if input.IncludeRowCounts {
				relation, err := pinToolDatabaseRelation(ctx, tx, db, table)
				if err != nil {
					return nil, err
				}
				query := fmt.Sprintf("SELECT COUNT(*) FROM (SELECT 1 FROM %s LIMIT %d) AS bounded_rows", relation, databaseMaxPageSize+1)
				if err := tx.QueryRowContext(ctx, query).Scan(&result.count); err != nil {
					return nil, err
				}
			}
			structure, err := toolDatabaseStructure(ctx, tx, db, table)
			result.DatabaseTableStructure = structure
			return result, err
		})
		if err != nil {
			return snapshot{}, err
		}
		return value.(snapshot), nil
	}
	output := ToolOutput{secrets: []string{source.password, peer.password}}
	from, err := read(source, input.SourceTable)
	if err != nil {
		return output, fmt.Errorf("source: %w", err)
	}
	to, err := read(peer, input.TargetTable)
	if err != nil {
		return output, fmt.Errorf("target: %w", err)
	}
	changes := append(compareStructureObjects("column", comparisonColumns(from.Columns, nil), comparisonColumns(to.Columns, nil)),
		compareStructureObjects("index", comparisonIndexes(from.Indexes, source.engine), comparisonIndexes(to.Indexes, peer.engine))...)
	changes = append(changes, compareStructureObjects("constraint", comparisonConstraints(from.Constraints), comparisonConstraints(to.Constraints))...)
	endpoint := func(resource ToolResource, db *toolDatabase) any {
		return struct {
			ToolResource
			Engine   string `json:"engine"`
			Database string `json:"database"`
			Schema   string `json:"schema"`
		}{resource, db.engine, db.database, db.schema}
	}
	content := map[string]any{"direction": "source_to_target", "source": endpoint(target.ToolResource, source), "target": endpoint(target.peer.ToolResource, peer),
		"sourceTable": input.SourceTable, "targetTable": input.TargetTable, "changes": changes}
	if input.IncludeRowCounts {
		counts := map[string]any{"source": min(from.count, databaseMaxPageSize), "target": min(to.count, databaseMaxPageSize),
			"sourceHasMore": from.count > databaseMaxPageSize, "targetHasMore": to.count > databaseMaxPageSize}
		output.Truncated = from.count > databaseMaxPageSize || to.count > databaseMaxPageSize
		if !output.Truncated {
			counts["targetMinusSource"] = to.count - from.count
		}
		content["rowCounts"] = counts
	}
	output.Content = content
	return output, nil
}
