package service

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Run with -args -cell-edit-local, or a disposable MariaDB port via TERMFERRY_CELL_EDIT_MARIADB.
func TestDatabaseTransferRoundTrip(t *testing.T) {
	for _, engine := range []string{DatabasePostgres, DatabaseMySQL, DatabaseMariaDB} {
		t.Run(engine, func(t *testing.T) {
			var port int
			if engine == DatabaseMariaDB {
				var err error
				port, err = strconv.Atoi(os.Getenv("TERMFERRY_CELL_EDIT_MARIADB"))
				if err != nil {
					t.Skip("set TERMFERRY_CELL_EDIT_MARIADB to a disposable MariaDB server")
				}
			} else if *localCellEdit {
				port = startCellEditFixture(t, engine)
			} else {
				t.Skip("use -cell-edit-local")
			}
			ctx := t.Context()
			svc, err := New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer svc.Close()
			user, schema, blob, empty, hex := "root", "termferry", "VARBINARY(32)", "X''", "LOWER(HEX(data))"
			if engine == DatabasePostgres {
				user, schema, blob, empty, hex = "termferry", "public", "BYTEA", "decode('','hex')", "encode(data,'hex')"
			}
			profile, err := svc.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{Name: engine, Engine: engine, Transport: "direct", Host: "127.0.0.1", Port: port, Username: user, Database: "termferry"}, Password: "fixture-local-only", RememberPassword: true})
			if err != nil {
				t.Fatal(err)
			}
			const ws = directDatabaseWorkspaceID
			if _, err := svc.OpenDatabaseConnection(ctx, ws, profile.ID, ""); err != nil {
				t.Fatal(err)
			}
			pool, _, _, err := svc.DatabaseSession(ws, profile.ID, "termferry")
			if err != nil {
				t.Fatal(err)
			}
			pool.SetMaxOpenConns(1)
			exec := func(q string) {
				t.Helper()
				if _, err := pool.ExecContext(ctx, q); err != nil {
					t.Fatal(err)
				}
			}
			for _, table := range []string{"transfer_src", "transfer_dst"} {
				exec("CREATE TABLE " + table + "(id INT PRIMARY KEY,data " + blob + ",note VARCHAR(20))")
				defer pool.Exec("DROP TABLE " + table)
			}
			literal := "X'00ff'"
			if engine == DatabasePostgres {
				literal = "decode('00ff','hex')"
			}
			exec("INSERT INTO transfer_src VALUES (1," + literal + ",'0x00ff'), (2," + empty + ",''), (3,NULL,NULL)")
			preview := DatabasePreviewInput{Database: "termferry", ConnectionID: profile.ID, Schema: schema, Table: "transfer_src", Limit: 20}
			page, err := svc.PreviewDatabaseTable(ctx, ws, preview)
			if err != nil {
				t.Fatal(err)
			}
			target := DatabaseTableInput{ConnectionID: profile.ID, Database: "termferry", Schema: schema, Table: "transfer_dst"}
			path := filepath.Join(t.TempDir(), "records")
			apply := func(t *testing.T, format string, content []byte, want int) DatabaseImportResult {
				t.Helper()
				if err := os.WriteFile(path, content, 0600); err != nil {
					t.Fatal(err)
				}
				input := DatabaseImportInput{DatabaseTableInput: target, Format: format, Encoding: "utf8", Header: true}
				run := func(action string) DatabaseImportResult {
					t.Helper()
					r, e := svc.ImportDatabaseData(ctx, ws, path, input, action)
					if e != nil {
						t.Fatal(e)
					}
					return r
				}
				if format != "sql" {
					input.Mapping = run("inspect").Source
				}
				prior := run("preview")
				if prior.Error != "" {
					return prior
				}
				if prior.Count != want {
					t.Fatalf("preview %+v", prior)
				}
				var n int
				if err := pool.QueryRow("SELECT count(*) FROM transfer_dst").Scan(&n); err != nil || n != 0 {
					t.Fatalf("preview wrote %d %v", n, err)
				}
				input.ReviewDigest = prior.Digest
				return run("apply")
			}
			for _, format := range []string{"csv", "xlsx", "json", "sql"} {
				for _, selected := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/selected=%t", format, selected), func(t *testing.T) {
						exec("TRUNCATE TABLE transfer_dst")
						input := DatabaseExportInput{Engine: engine, Table: target.Table, Format: format, Preview: &preview}
						if selected {
							input.Preview = nil
							input.Columns = page.Columns
							input.Rows = page.Rows
						}
						var output bytes.Buffer
						if n, e := svc.ExportDatabaseData(ctx, ws, input, &output); e != nil || n != 3 {
							t.Fatalf("export %d %v", n, e)
						}
						result := apply(t, format, output.Bytes(), 3)
						if result.Error != "" || result.Count != 3 {
							t.Fatalf("import %+v", result)
						}
						var n int
						if e := pool.QueryRow("SELECT count(*) FROM transfer_dst WHERE (id=1 AND " + hex + "='00ff' AND note='0x00ff') OR (id=2 AND " + hex + "='' AND note='') OR (id=3 AND data IS NULL AND note IS NULL)").Scan(&n); e != nil || n != 3 {
							t.Fatalf("matched %d/3 rows: %v", n, e)
						}
					})
				}
			}
			if !isMySQLDatabase(engine) {
				return
			}
			t.Run("sqlSafety", func(t *testing.T) {
				exec("TRUNCATE TABLE transfer_dst")
				exec("SET SESSION sql_mode=''")
				exec("CREATE TABLE transfer_unsafe(id INT) ENGINE=MyISAM")
				defer pool.Exec("DROP TABLE transfer_unsafe")
				cases := []string{"INSERT INTO transfer_unsafe VALUES(1)", "INSERT INTO transfer_dst(id,note) VALUES(2,'" + strings.Repeat("x", 21) + "')", "INSERT INTO transfer_dst(id) VALUES(1)"}
				for _, q := range cases {
					r := apply(t, "sql", []byte("INSERT INTO transfer_dst(id) VALUES (1);\n"+q+";"), 2)
					var n int
					if e := pool.QueryRow("SELECT (SELECT count(*) FROM transfer_dst)+(SELECT count(*) FROM transfer_unsafe)").Scan(&n); e != nil || n != 0 || r.Row != 2 || r.Error == "" {
						t.Fatalf("rollback failed n=%d result=%+v err=%v", n, r, e)
					}
				}
				r := apply(t, "sql", []byte("INSERT INTO transfer_dst(id) VALUES(1); UPDATE transfer_dst SET id=2 WHERE id=1; DELETE FROM transfer_dst WHERE id=2;"), 3)
				if r.Error != "" || r.Count != 3 {
					t.Fatalf("simple DML %+v", r)
				}
			})
		})
	}
}

// Exercise the file contract even when local database fixtures aren't enabled.
func TestDatabaseTransferBinaryEncoding(t *testing.T) {
	for _, kind := range []string{"BYTEA", "binary(8)", "VARBINARY(100)", "tinyblob", "mediumblob", "blob", "LONGBLOB"} {
		if !databaseTransferBinary(kind) {
			t.Fatalf("not identified as binary: %s", kind)
		}
	}
	for _, kind := range []string{"text", "varchar(20)", "jsonb", "character varying(10)"} {
		if databaseTransferBinary(kind) {
			t.Fatalf("misidentified text column: %s", kind)
		}
	}
	for _, text := range []string{"0x0", "plain", "0xzz", "0x12'"} {
		if _, err := databaseTransferBytes(text); err == nil {
			t.Errorf("expected invalid binary cell: %q", text)
		}
	}
	for encoded, expected := range map[string][]byte{"0x": {}, "0x00ff": {0, 255}, "0XDEAD": {222, 173}} {
		got, err := databaseTransferBytes(encoded)
		if err != nil || got == nil || !bytes.Equal(got, expected) {
			t.Fatalf("%q became %x: %v", encoded, got, err)
		}
	}
}
