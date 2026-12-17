package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
	"time"
)

type DatabaseSpaceDay struct {
	Day        string    `json:"day"`
	Time       time.Time `json:"time"`
	TotalBytes *int64    `json:"totalBytes"`
	DataBytes  *int64    `json:"dataBytes"`
	IndexBytes *int64    `json:"indexBytes"`
	LogBytes   *int64    `json:"logBytes"`
	FreeBytes  *int64    `json:"freeBytes"`
}

type DatabaseSpaceGrowth struct {
	Database    string    `json:"database"`
	Schema      string    `json:"schema"`
	Table       string    `json:"table"`
	Time        time.Time `json:"time"`
	TotalBytes  *int64    `json:"totalBytes"`
	GrowthBytes *int64    `json:"growthBytes"`
	GrowthRate  *float64  `json:"growthRate"`
	FirstSeen   bool      `json:"firstSeen"`
}

func (g *DatabaseSpaceGrowth) compare(previous *int64) {
	if previous == nil || g.TotalBytes == nil {
		return
	}
	delta := *g.TotalBytes - *previous
	g.GrowthBytes = &delta
	if *previous > 0 {
		rate := 100 * float64(delta) / float64(*previous)
		g.GrowthRate = &rate
	}
}

// Preserve identifiers as separate fields even when a schema contains a dot.
type spaceTable struct {
	Schema, Table string
	Size          *int64
}

func spaceTableTotals(r *DatabaseSpaceResult) []spaceTable {
	if r.Truncated || r.VisibleCount < r.ObjectCount || (r.Engine == DatabaseDoris && r.Table != "" && r.VisibleTotalBytes == nil) {
		return nil
	}
	tables := []spaceTable{}
	positions := map[[2]string]int{}
	for _, obj := range r.Objects {
		schema, name := obj.Schema, obj.Name
		switch obj.Kind {
		case "partition":
			name = obj.Parent
			if obj.rootTable != "" {
				schema, name = obj.rootSchema, obj.rootTable
			}
		case "table":
		default:
			continue // Doris indexes overlap partitions.
		}
		key := [2]string{schema, name}
		if i, ok := positions[key]; ok {
			tables[i].Size = addDatabaseSpaceBytes(tables[i].Size, obj.TotalBytes)
		} else {
			positions[key] = len(tables)
			tables = append(tables, spaceTable{schema, name, obj.TotalBytes})
		}
	}
	sort.Slice(tables, func(i, j int) bool {
		if tables[i].Schema != tables[j].Schema {
			return tables[i].Schema < tables[j].Schema
		}
		return tables[i].Table < tables[j].Table
	})
	return tables
}

func spaceHash(fields ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(fields, "\x00")))
	return hex.EncodeToString(sum[:])
}

func (s *Service) recordDatabaseSpaceSample(ctx context.Context, profile DatabaseProfile, r *DatabaseSpaceResult) error {
	profile.Name, profile.TLSRootCA, profile.HasPassword = "", "", false
	identity, err := json.Marshal(profile)
	if err != nil {
		return err
	}
	// Keep the legacy key and recent raw samples for existing consumers.
	key := spaceHash(string(identity), r.Database, r.Schema, r.Table, r.Basis)
	connection := spaceHash(string(identity), r.Basis)
	today := r.CollectedAt.Local()
	day := today.Format(time.DateOnly)
	yesterday := today.AddDate(0, 0, -1).Format(time.DateOnly)
	tables := spaceTableTotals(r)
	payload, err := json.Marshal(tables)
	if err != nil {
		return err
	}
	var database *string
	if r.Table == "" && (r.Schema == "" || r.Engine != DatabasePostgres) {
		database = &r.Database
	}
	total, data, index, free := r.VisibleTotalBytes, r.DataBytes, r.IndexBytes, r.FreeBytes
	if tables == nil {
		total, data, index, free = nil, nil, nil, nil
	}
	tx, err := s.db.SQL().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS database_space_samples (
		scope_key TEXT NOT NULL, collected_at TEXT NOT NULL, total_bytes INTEGER NOT NULL,
		PRIMARY KEY (scope_key,collected_at))`); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS database_space_days (
		scope_key TEXT NOT NULL, day TEXT NOT NULL, connection_key TEXT NOT NULL, database_name TEXT,
		at_ns INTEGER NOT NULL, total INTEGER, data INTEGER, idx INTEGER, log INTEGER, free INTEGER, tables_json TEXT NOT NULL,
		PRIMARY KEY (scope_key,day))`); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS database_space_rank ON database_space_days(connection_key,day,database_name)`); err != nil {
		return err
	}
	// Import aggregate-only samples before applying the raw sample cap.
	// A null table list prevents false "new" labels on upgrade.
	var exists bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM database_space_days WHERE scope_key=?)`, key).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		_, legacy, err := spaceHistory(ctx, tx, key)
		if err != nil {
			return err
		}
		for _, d := range legacy {
			if _, err = tx.ExecContext(ctx, `INSERT INTO database_space_days
        (scope_key,day,connection_key,database_name,at_ns,total,tables_json)
        VALUES(?,?,?,?,?,?,'null')`, key, d.Day, connection, database, d.Time.UnixNano(), d.TotalBytes); err != nil {
				return err
			}
		}
	}
	if total != nil {
		if _, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO database_space_samples VALUES (?,?,?)`, key, r.CollectedAt.UTC().Format(time.RFC3339Nano), total); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM database_space_samples WHERE scope_key=? AND collected_at NOT IN
		(SELECT collected_at FROM database_space_samples WHERE scope_key=? ORDER BY collected_at DESC LIMIT 100)`, key, key); err != nil {
			return err
		}
	}
	// A delayed write must not replace a more recent measurement of the same day.
	if _, err = tx.ExecContext(ctx, `INSERT INTO database_space_days VALUES (?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(scope_key,day) DO UPDATE SET at_ns=excluded.at_ns,total=excluded.total,data=excluded.data,
		idx=excluded.idx,log=excluded.log,free=excluded.free,tables_json=excluded.tables_json
		WHERE excluded.at_ns>database_space_days.at_ns`, key, day, connection, database, r.CollectedAt.UnixNano(), total, data, index, r.LogBytes, free, string(payload)); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM database_space_days WHERE scope_key=? AND day NOT IN
		(SELECT day FROM database_space_days WHERE scope_key=? ORDER BY day DESC LIMIT 100)`, key, key); err != nil {
		return err
	}
	samples, days, err := spaceHistory(ctx, tx, key)
	if err != nil {
		return err
	}
	var previous []spaceTable
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT tables_json FROM database_space_days WHERE scope_key=? AND day=?`, key, yesterday).Scan(&raw)
	if err == nil {
		err = json.Unmarshal([]byte(raw), &previous)
	}
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	baseline := make(map[[2]string]*int64, len(previous))
	for _, p := range previous {
		baseline[[2]string{p.Schema, p.Table}] = p.Size
	}
	growth := make([]DatabaseSpaceGrowth, 0, len(tables))
	for _, table := range tables {
		row := DatabaseSpaceGrowth{Database: r.Database, Schema: table.Schema, Table: table.Table, Time: r.CollectedAt, TotalBytes: table.Size}
		size, found := baseline[[2]string{table.Schema, table.Table}]
		row.FirstSeen = !found && previous != nil
		row.compare(size)
		growth = append(growth, row)
	}
	databases, err := spaceDatabaseGrowth(ctx, tx, connection, day, yesterday)
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	r.Samples, r.Daily, r.Tables, r.Databases = samples, days, growth, databases
	return nil
}

func spaceDatabaseGrowth(ctx context.Context, tx *sql.Tx, connection, day, yesterday string) ([]DatabaseSpaceGrowth, error) {
	rows, err := tx.QueryContext(ctx, `SELECT d.database_name,d.at_ns,d.total,p.total FROM database_space_days d
		LEFT JOIN database_space_days p ON p.scope_key=d.scope_key AND p.day=?
		WHERE d.connection_key=? AND d.day=? AND d.database_name IS NOT NULL ORDER BY d.database_name`, yesterday, connection, day)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	databases := []DatabaseSpaceGrowth{}
	for rows.Next() {
		var row DatabaseSpaceGrowth
		var at int64
		var previous *int64
		if err := rows.Scan(&row.Database, &at, &row.TotalBytes, &previous); err != nil {
			return nil, err
		}
		row.Time = time.Unix(0, at).UTC()
		row.compare(previous)
		databases = append(databases, row)
	}
	return databases, rows.Err()
}

func spaceHistory(ctx context.Context, tx *sql.Tx, key string) ([]DatabaseSpaceSample, []DatabaseSpaceDay, error) {
	rows, err := tx.QueryContext(ctx, `SELECT collected_at,total_bytes FROM database_space_samples WHERE scope_key=? ORDER BY collected_at`, key)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	samples := []DatabaseSpaceSample{}
	byDay := map[string]DatabaseSpaceDay{}
	for rows.Next() {
		var sample DatabaseSpaceSample
		var at string
		if err := rows.Scan(&at, &sample.TotalBytes); err != nil {
			return nil, nil, err
		}
		sample.Time, err = time.Parse(time.RFC3339Nano, at)
		if err != nil {
			return nil, nil, err
		}
		samples = append(samples, sample)
		day := sample.Time.Local().Format(time.DateOnly)
		if sample.Time.After(byDay[day].Time) {
			byDay[day] = DatabaseSpaceDay{Day: day, Time: sample.Time, TotalBytes: &sample.TotalBytes}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT day,at_ns,total,data,idx,log,free FROM database_space_days WHERE scope_key=?`, key)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d DatabaseSpaceDay
		var at int64
		if err := rows.Scan(&d.Day, &at, &d.TotalBytes, &d.DataBytes, &d.IndexBytes, &d.LogBytes, &d.FreeBytes); err != nil {
			return nil, nil, err
		}
		d.Time = time.Unix(0, at).UTC()
		byDay[d.Day] = d
	}
	days := make([]DatabaseSpaceDay, 0, len(byDay))
	for _, d := range byDay {
		days = append(days, d)
	}
	sort.Slice(days, func(i, j int) bool { return days[i].Day < days[j].Day })
	if len(days) > 100 {
		days = days[len(days)-100:]
	}
	return samples, days, rows.Err()
}
