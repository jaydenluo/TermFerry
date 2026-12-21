package database

import (
	"context"
	"errors"
	"flag"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/text/encoding/simplifiedchinese"
	"termferry/internal/service"
)

var testTransferPostgres = flag.Bool("transfer-postgres", false, "start a disposable PostgreSQL instance for transfer tests")

func TestDatabaseTransferPostgres(t *testing.T) {
	if !*testTransferPostgres {
		t.Skip("pass -args -transfer-postgres to start PostgreSQL")
	}
	dir := t.TempDir()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	run := func(name string, args ...string) {
		t.Helper()
		if output, err := exec.Command(name, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", name, err, output)
		}
	}
	data := filepath.Join(dir, "postgres")
	run("initdb", "-D", data, "-U", "fixture", "-A", "trust", "--no-sync", "-E", "UTF8")
	run("pg_ctl", "-D", data, "-l", filepath.Join(dir, "pg.log"), "-o",
		"-h 127.0.0.1 -p "+strconv.Itoa(port)+" -c unix_socket_directories=''", "-w", "start")
	t.Cleanup(func() { run("pg_ctl", "-D", data, "-m", "immediate", "-w", "stop") })

	app, _ := newTabFixture(t)
	connect := func(user string) string {
		t.Helper()
		profile, err := app.svc.CreateDatabaseProfile("", service.DatabaseConnectionInput{Profile: service.DatabaseProfile{
			Name: user, Engine: service.DatabasePostgres, Transport: "direct", Host: "127.0.0.1", Port: port,
			Username: user, Database: "postgres",
		}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := app.OpenDatabaseConnection(tabFixtureWorkspace, profile.ID, ""); err != nil {
			t.Fatal(err)
		}
		return profile.ID
	}
	connection := connect("fixture")
	pool, _, _, err := app.svc.DatabaseSession(tabFixtureWorkspace, connection, "postgres")
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	execute := func(statement string, args ...any) {
		t.Helper()
		if _, err := pool.ExecContext(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	execute("CREATE TABLE source(id bigint PRIMARY KEY, code text NOT NULL, note text, moment timestamptz, amount numeric(28,10))")
	execute("CREATE TABLE dest (LIKE source INCLUDING ALL)")
	execute("CREATE ROLE reader LOGIN")
	execute("GRANT SELECT ON dest TO reader")
	execute("INSERT INTO source VALUES ($1, $2, $3, $4, $5), (1, '', NULL, NULL, NULL)",
		"9223372036854775807", "00027", "中文;\r\n下一行\n\\N' _x0041_ 😀", "2025-03-04T12:13:14.123456+05:30", "123456789012345678.1234567891")
	previewInput := service.DatabasePreviewInput{ConnectionID: connection, Database: "postgres", Schema: "public", Table: "source", Offset: 1, Limit: 1}
	input := service.DatabaseImportInput{DatabaseTableInput: service.DatabaseTableInput{
		ConnectionID: connection, Database: "postgres", Schema: "public", Table: "dest",
	}, Header: true}
	count := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRowContext(ctx, "SELECT count(*) FROM dest").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	importRun := func(path string, input service.DatabaseImportInput, action string) service.DatabaseImportResult {
		t.Helper()
		result, err := app.svc.ImportDatabaseData(ctx, tabFixtureWorkspace, path, input, action)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	for _, format := range []string{"csv", "xlsx", "json", "sql"} {
		t.Run(format, func(t *testing.T) {
			execute("TRUNCATE dest")
			path := filepath.Join(dir, "data."+format)
			result, err := app.saveDatabaseTransfer(ctx, tabFixtureWorkspace, service.DatabaseExportInput{
				Format: format, Table: "dest", Preview: &previewInput,
			}, path)
			if err != nil || result.Error != "" || result.Count != 2 {
				t.Fatalf("export %+v %v", result, err)
			}
			job := input
			job.Format = format
			if format != "sql" {
				metadata := importRun(path, job, "inspect")
				job.Mapping = metadata.Source
			}
			preview := importRun(path, job, "preview")
			if preview.Count != 2 || preview.Digest == "" || preview.Error != "" || count() != 0 {
				t.Fatalf("preview %+v", preview)
			}
			job.ReviewDigest = preview.Digest
			resultImport := importRun(path, job, "apply")
			if resultImport.Count != 2 || resultImport.Error != "" || count() != 2 {
				t.Fatalf("apply %+v", resultImport)
			}
			var differences int
			if err := pool.QueryRowContext(ctx, "SELECT count(*) FROM (TABLE source EXCEPT ALL TABLE dest) AS difference").Scan(&differences); err != nil || differences != 0 {
				t.Fatalf("database values differ: %d, %v", differences, err)
			}
			if format == "sql" {
				reader := job
				reader.ConnectionID = connect("reader")
				reader.ReviewDigest = importRun(path, reader, "preview").Digest
				denied := importRun(path, reader, "apply")
				if !strings.Contains(denied.Error, "permission denied") || denied.Row != 1 {
					t.Fatalf("expected permission denial: %+v", denied)
				}
			}
		})
	}
	t.Run("batch", func(t *testing.T) {
		execute("TRUNCATE dest")
		execute("INSERT INTO source(id,code) SELECT i, 'keep' FROM generate_series(2, 15001) i")
		filter := previewInput
		filter.Filters = []service.DatabasePreviewFilter{{Column: "code", Operator: "eq", Value: "keep"}}
		path := filepath.Join(dir, "large.csv")
		export, err := app.saveDatabaseTransfer(ctx, tabFixtureWorkspace, service.DatabaseExportInput{Format: "csv", Preview: &filter}, path)
		if err != nil || export.Count != 15000 || export.Error != "" {
			t.Fatalf("cross-page export %+v %v", export, err)
		}
		job := input
		job.Format = "csv"
		job.Mapping = importRun(path, job, "inspect").Source
		checked := importRun(path, job, "preview")
		if checked.Count != 15000 || checked.Error != "" || count() != 0 {
			t.Fatalf("preview %+v", checked)
		}
		job.ReviewDigest = checked.Digest
		block, err := pool.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer block.Rollback()
		_, err = block.ExecContext(ctx, "INSERT INTO dest(id,code) VALUES (600,'lock')")
		if err != nil {
			t.Fatal(err)
		}
		cancelCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := app.svc.ImportDatabaseData(cancelCtx, tabFixtureWorkspace, path, job, "apply")
			done <- err
		}()
		deadline := time.Now().Add(8 * time.Second)
		for {
			var waiting int
			err := pool.QueryRowContext(ctx, "SELECT count(*) FROM pg_stat_activity WHERE wait_event_type='Lock' AND query LIKE 'INSERT INTO %dest%'").Scan(&waiting)
			if err != nil {
				t.Fatal(err)
			}
			if waiting > 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("import did not reach blocked row")
			}
			select {
			case err := <-done:
				t.Fatalf("import ended early: %v", err)
			case <-time.After(10 * time.Millisecond):
			}
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation, got %v", err)
		}
		if err := block.Rollback(); err != nil {
			t.Fatal(err)
		}
		if count() != 0 {
			t.Fatal("cancelled batches persisted")
		}
		execute("INSERT INTO dest(id,code) VALUES (600, 'conflict')")
		failed := importRun(path, job, "apply")
		if failed.Row != 600 || !strings.Contains(failed.Error, "duplicate key") || count() != 1 {
			t.Fatalf("expected line-specific rollback: %+v", failed)
		}
		execute("TRUNCATE dest")
		if retried := importRun(path, job, "apply"); retried.Count != 15000 || retried.Error != "" || count() != 15000 {
			t.Fatalf("retry %+v", retried)
		}
		invalid := filter
		invalid.Filters = []service.DatabasePreviewFilter{{Column: "missing", Operator: "eq", Value: "x"}}
		partial, err := app.saveDatabaseTransfer(ctx, tabFixtureWorkspace, service.DatabaseExportInput{Format: "csv", Preview: &invalid}, path)
		if err != nil || partial.Error == "" || !strings.HasSuffix(partial.PartialPath, ".part") {
			t.Fatalf("partial %+v %v", partial, err)
		}
		if _, err := os.Stat(partial.PartialPath); err != nil {
			t.Fatal(err)
		}
		if rechecked := importRun(path, job, "preview"); rechecked.Digest != checked.Digest {
			t.Fatal("existing export changed")
		}
	})
	t.Run("query-and-cancelled-export", func(t *testing.T) {
		path := filepath.Join(dir, "query.json")
		query := service.DatabaseQueryInput{ConnectionID: connection, Database: "postgres", SQL: "SELECT i FROM generate_series(1, 501) i", Limit: 10}
		result, err := app.saveDatabaseTransfer(ctx, tabFixtureWorkspace, service.DatabaseExportInput{Format: "json", Query: &query}, path)
		if err != nil || result.Count != 501 || result.Error != "" {
			t.Fatalf("full query export: %+v, %v", result, err)
		}
		query.SQL = "SELECT i, repeat('x', 70000) AS large_value, CASE WHEN i=2 THEN pg_sleep(10) END AS pause FROM generate_series(1, 2) i"
		cancelCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		type outcome struct {
			result databaseTransferExportResult
			err    error
		}
		done := make(chan outcome, 1)
		go func() {
			export, err := app.saveDatabaseTransfer(cancelCtx, tabFixtureWorkspace, service.DatabaseExportInput{Format: "json", Query: &query}, path)
			done <- outcome{export, err}
		}()
		deadline := time.Now().Add(6 * time.Second)
		for {
			var waiting int
			if err := pool.QueryRowContext(ctx, "SELECT count(*) FROM pg_stat_activity WHERE wait_event='PgSleep' AND query LIKE 'SELECT i, repeat%'").Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting > 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("export did not reach the slow row")
			}
			select {
			case outcome := <-done:
				t.Fatalf("export ended early: %+v", outcome)
			case <-time.After(10 * time.Millisecond):
			}
		}
		cancel()
		out := <-done
		if out.err != nil || !strings.Contains(out.result.Error, "context canceled") || !strings.HasSuffix(out.result.PartialPath, ".part") {
			t.Fatalf("cancelled export: %+v", out)
		}
		if _, err := os.Stat(out.result.PartialPath); err != nil {
			t.Fatal(err)
		}
		original, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(original), `"i":"501"`) {
			t.Fatal("cancelled export changed the destination")
		}
	})

	t.Run("mapping-encoding-and-file-change", func(t *testing.T) {
		execute("TRUNCATE dest")
		path := filepath.Join(dir, "mapped.csv")
		write := func(text string) {
			t.Helper()
			encoded, err := simplifiedchinese.GB18030.NewEncoder().String(text)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(encoded), 0600); err != nil {
				t.Fatal(err)
			}
		}
		job := input
		job.Format, job.Encoding, job.Header = "csv", "gb18030", false
		job.Mapping = []string{"code", "id", "note"}
		write("00007,invalid,中文\n")
		invalid := importRun(path, job, "preview")
		if invalid.Row != 1 || !strings.Contains(invalid.Error, "id") || count() != 0 {
			t.Fatalf("%+v", invalid)
		}
		write("00007,7,中文\n")
		job.ReviewDigest = importRun(path, job, "preview").Digest
		write("00007,8,中文\n")
		if _, err := app.svc.ImportDatabaseData(ctx, tabFixtureWorkspace, path, job, "apply"); err == nil {
			t.Fatal("changed file applied")
		}
		job.ReviewDigest = importRun(path, job, "preview").Digest
		if result := importRun(path, job, "apply"); result.Count != 1 || result.Error != "" {
			t.Fatalf("%+v", result)
		}
		var values [3]string
		if err := pool.QueryRowContext(ctx, "SELECT code,id::text,note FROM dest").Scan(&values[0], &values[1], &values[2]); err != nil || !reflect.DeepEqual(values, [3]string{"00007", "8", "中文"}) {
			t.Fatal(values, err)
		}
	})
}

func TestDatabaseTransferSelectedRows(t *testing.T) {
	app, profiles := newTabFixture(t)
	id := profiles[0].ID
	if _, err := app.OpenDatabaseConnection(tabFixtureWorkspace, id, ""); err != nil {
		t.Fatal(err)
	}
	page, err := app.PreviewDatabaseTable(tabFixtureWorkspace, service.DatabasePreviewInput{ConnectionID: id, Schema: "main", Table: "items", Offset: 20, Limit: 3}, "selected")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "selected.json")
	out, err := app.saveDatabaseTransfer(t.Context(), tabFixtureWorkspace, service.DatabaseExportInput{
		Format: "json", Columns: page.Columns, Rows: [][]*string{page.Rows[0], page.Rows[2]},
	}, path)
	if err != nil || out.Error != "" || out.Count != 2 {
		t.Fatalf("%+v %v", out, err)
	}
	encoded, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(encoded), `"id":"21"`) || !strings.Contains(string(encoded), `"id":"23"`) || strings.Contains(string(encoded), `"id":"22"`) {
		t.Fatalf("%s %v", encoded, err)
	}
}
