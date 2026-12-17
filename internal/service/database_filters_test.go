package service

import (
	"bytes"
	"database/sql"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

func sampleFilters() DatabasePreviewInput {
	return DatabasePreviewInput{Table: "items", Limit: 1, Sorts: []DatabasePreviewSort{{Column: "id"}}, Filters: []DatabasePreviewFilter{
		{Column: "label", Operator: "contains", Value: "%_!'", Or: true},
		{Column: "label", Null: true},
		{Column: "id", Operator: "in", Values: []string{"1", "2", "3", "4"}, NewGroup: true},
		{Column: "id", Operator: "gt", Value: "1"},
		{Column: "stamp", Operator: "dates", Value: "2026-01-01", End: "2026-01-01"},
	}}
}

func TestAdvancedFilters(t *testing.T) {
	layout := DatabaseTableStructure{Columns: []DatabaseColumn{{Name: "label"}, {Name: "id"}, {Name: "stamp"}}}
	for _, engine := range []string{"mysql", "postgres"} {
		input := sampleFilters()
		q, args, _, err := databasePreviewSQL(engine, "db", layout, input)
		if err != nil || !strings.Contains(q, ") AND (") || !strings.Contains(q, " OR ") || strings.Contains(q, "%_!'") || !slices.Equal(args, []any{"%!%!_!!'%", "1", "2", "3", "4", "1", "2026-01-01", "2026-01-02", 2, 0}) {
			t.Fatal(q, args, err)
		}
		input.OrGroups = true
		input.Sorts = append(input.Sorts, DatabasePreviewSort{Column: "label", Descending: true})
		q, args, _, err = databaseSelectionSQL(engine, "db", layout, input, false)
		if err != nil || !strings.Contains(q, ") OR (") || !strings.Contains(q, " ASC, ") || !strings.HasSuffix(q, " DESC") || len(args) != 8 {
			t.Fatal(q, args, err)
		}
		for _, bad := range []DatabasePreviewFilter{{Column: "id OR 1=1"}, {Column: "id", Operator: "gt OR 1=1"}, {Column: "stamp", Operator: "dates", Value: "2026-02-30", End: "2026-03-01"}} {
			input.Filters = []DatabasePreviewFilter{bad}
			if _, _, _, err := databasePreviewSQL(engine, "db", layout, input); err == nil {
				t.Fatal(bad)
			}
		}
	}
}

func TestAdvancedFiltersIntegration(t *testing.T) {
	for _, engine := range []string{"mysql", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			dsn := os.Getenv("TERMFERRY_DATABASE_TEST_" + strings.ToUpper(engine))
			if dsn == "" {
				t.Skip("requires disposable database")
			}
			testFilterComparison(t, engine, dsn)
		})
	}
}

func testFilterComparison(t *testing.T, engine, dsn string) {
	driver, zone, typ, schema := "mysql", "SET time_zone = '+08:00'", "TIMESTAMP(6)", ""
	if engine == "postgres" {
		driver, zone, typ, schema = "pgx", "SET TIME ZONE 'Asia/Shanghai'", "TIMESTAMPTZ", "pg_temp"
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx := t.Context()
	if schema == "" {
		if err := db.QueryRow("SELECT DATABASE()").Scan(&schema); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []string{zone, "CREATE TEMPORARY TABLE items(id INT PRIMARY KEY,label VARCHAR(32),stamp " + typ + ")",
		"INSERT INTO items VALUES (1,'a%_!''','2026-01-01'),(2,NULL,'2026-01-01'),(3,'a%_!''','2026-01-01 23:59:59.999999'),(4,NULL,'2026-01-02'),(5,'ab!''','2026-01-01')"} {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	layout := DatabaseTableStructure{Columns: []DatabaseColumn{{Name: "id"}, {Name: "label"}, {Name: "stamp"}}}
	input := sampleFilters()
	for _, empty := range []bool{false, true} {
		if empty {
			input.Filters[2].Values = nil
		}
		ref := "SELECT id FROM items WHERE (label LIKE '%!%!_!!''%' ESCAPE '!' OR label IS NULL) AND id IN (1,2,3,4) AND id>1 AND stamp >= '2026-01-01' AND stamp < '2026-01-02' ORDER BY id"
		if empty {
			ref = "SELECT id FROM items WHERE FALSE"
		}
		rows, err := db.Query(ref)
		if err != nil {
			t.Fatal(err)
		}
		var want, got []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			want = append(want, id)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		for input.Offset = 0; ; input.Offset++ {
			q, args, _, err := databasePreviewSQL(engine, schema, layout, input)
			if err != nil {
				t.Fatal(err)
			}
			page, err := collectDatabaseRows(ctx, 1, true, db.QueryContext, q, args...)
			if err != nil {
				t.Fatal(q, err)
			}
			for _, row := range page.Rows {
				got = append(got, *row[0])
			}
			if !page.HasMore {
				break
			}
		}
		if !slices.Equal(want, got) || (!empty && fmt.Sprint(got) != "[2 3]") {
			t.Fatal(want, got)
		}
		var out bytes.Buffer
		n, err := exportPreviewRows(ctx, db, engine, schema, layout, input, &out)
		if err != nil || n != len(want) || bytes.Count(out.Bytes(), []byte("\n")) != n {
			t.Fatal(n, out.String(), err)
		}
		t.Log(engine, got, out.String())
	}
	// Reuse the same instants. Midnight +08 now falls on the previous day.
	utc := "SET time_zone = '+00:00'"
	if engine == "postgres" {
		utc = "SET TIME ZONE 'UTC'"
	}
	if _, err := db.Exec(utc); err != nil {
		t.Fatal(err)
	}
	input = sampleFilters()
	for _, outerOr := range []bool{false, true} {
		input.OrGroups = outerOr
		join, expected := " AND ", "[3 4]"
		if outerOr {
			join, expected = " OR ", "[1 2 3 4]"
		}
		ref := "SELECT id FROM items WHERE (label IS NULL OR label = 'a%_!''')" + join +
			"(id IN (1,2,3,4) AND id > 1 AND stamp >= '2026-01-01' AND stamp < '2026-01-02') ORDER BY id"
		q, args, _, err := databaseSelectionSQL(engine, schema, layout, input, false)
		if err != nil {
			t.Fatal(err)
		}
		check := func(statement string, params ...any) {
			t.Helper()
			result, err := collectDatabaseRows(ctx, 10, false, db.QueryContext, statement, params...)
			if err != nil {
				t.Fatal(statement, err)
			}
			var ids []string
			for _, row := range result.Rows {
				ids = append(ids, *row[0])
			}
			if fmt.Sprint(ids) != expected {
				t.Fatal(statement, ids, expected)
			}
		}
		check(ref)
		check(q, args...)
		t.Log("UTC", join, expected)
	}
	if *filterBrowser != "" {
		checkFilterBrowser(t, db, engine, schema, layout)
	}
}
