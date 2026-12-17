package service

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

var localFilterServers = flag.String("filter-mysql-bin", "", "MySQL bin directory for temporary two-engine tests")

// Optional local fixture for machines with server binaries but no Docker.
func TestAdvancedFiltersLocal(t *testing.T) {
	if *localFilterServers == "" {
		t.Skip("opt in to temporary local servers")
	}
	for _, engine := range []string{"postgres", "mysql"} {
		t.Run(engine, func(t *testing.T) {
			dir, err := os.MkdirTemp("/tmp", "tf-filter-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			data := filepath.Join(dir, "data")
			run := func(binary string, args ...string) {
				cmd := exec.Command(binary, args...)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%s: %v %s", binary, err, out)
				}
			}
			var dsn string
			if engine == "postgres" {
				run("initdb", "-D", data, "-A", "trust")
				run("pg_ctl", "-D", data, "-o", "-k "+dir+" -h ''", "-l", dir+"/log", "start")
				defer run("pg_ctl", "-D", data, "-m", "fast", "stop")
				dsn = "host=" + dir + " dbname=postgres sslmode=disable default_query_exec_mode=exec"
			} else {
				socket := dir + "/mysql.sock"
				run(filepath.Join(*localFilterServers, "mysqld"), "--no-defaults", "--initialize-insecure", "--datadir="+data)
				run(filepath.Join(*localFilterServers, "mysqld"), "--no-defaults", "--daemonize", "--skip-networking", "--mysqlx=OFF", "--datadir="+data, "--socket="+socket, "--log-error="+dir+"/log")
				defer run(filepath.Join(*localFilterServers, "mysqladmin"), "--no-defaults", "-uroot", "--socket="+socket, "shutdown")
				dsn = fmt.Sprintf("root@unix(%s)/mysql?timeout=%s", socket, 5*time.Second)
			}
			testFilterComparison(t, engine, dsn)
		})
	}
}

// Optional Playwright bridge. Use the actual page SQL and export encoder against the same temporary table.
var filterBrowser = flag.String("filter-playwright", "", "path to installed playwright package")

func checkFilterBrowser(t *testing.T, db *sql.DB, engine, schema string, layout DatabaseTableStructure) {
	ctx := t.Context()
	for i := 6; i <= 65; i++ {
		if _, err := db.Exec(fmt.Sprintf("INSERT INTO items VALUES (%d,'row','2026-01-01')", i)); err != nil {
			t.Fatal(err)
		}
	}
	layout.Indexes = []DatabaseIndex{{Primary: true, orderable: true, Columns: []string{"id"}}}
	cmd := exec.CommandContext(ctx, "node", "../../frontend/tests/database-filters.cjs", *filterBrowser, engine)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	dec, enc := json.NewDecoder(out), json.NewEncoder(in)
	for dec.More() {
		var req struct {
			Export bool
			Input  DatabasePreviewInput
		}
		if err := dec.Decode(&req); err != nil {
			t.Fatal(err)
		}
		if req.Export {
			var buf bytes.Buffer
			n, err := exportPreviewRows(ctx, db, engine, schema, layout, req.Input, &buf)
			if err != nil || n != 60 {
				t.Fatal(n, err)
			}
			exported := json.NewDecoder(&buf)
			for id := 6; id <= 65; id++ {
				var row struct{ ID, Label string }
				if err := exported.Decode(&row); err != nil || row.ID != fmt.Sprint(id) || row.Label != "row" {
					t.Fatalf("expected exported ID %d, got %+v, error %v", id, row, err)
				}
			}
			if err := enc.Encode(n); err != nil {
				t.Fatal(err)
			}
		} else {
			q, args, _, err := databasePreviewSQL(engine, schema, layout, req.Input)
			if err != nil {
				t.Fatal(err)
			}
			page, err := collectDatabaseRows(ctx, req.Input.Limit, true, db.QueryContext, q, args...)
			if err != nil {
				t.Fatal(err)
			}
			if err := enc.Encode(page); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}
