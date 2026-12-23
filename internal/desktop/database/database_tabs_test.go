package database

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"termferry/internal/service"
)

const tabFixtureWorkspace = "database-direct"

func newTabFixture(t *testing.T) (*Database, []service.DatabaseProfile) {
	t.Helper()
	dir := t.TempDir()
	svc, err := service.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	app := &Database{ctx: context.Background, svc: svc}
	var profiles []service.DatabaseProfile
	for _, name := range []string{"Alpha", "Beta"} {
		path := filepath.Join(dir, name+".sqlite")
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(`CREATE TABLE items(id INTEGER PRIMARY KEY, note TEXT, tag TEXT);
			CREATE VIEW item_names AS SELECT note FROM items;
			WITH RECURSIVE numbers(id) AS (VALUES(1) UNION ALL SELECT id+1 FROM numbers WHERE id<125)
			INSERT INTO items SELECT id, ? || id, 'keep' FROM numbers;
			INSERT INTO items VALUES(126, 'excluded', 'other');`, name)
		_ = db.Close()
		if err != nil {
			t.Fatal(err)
		}
		profile, err := svc.CreateDatabaseProfile("", service.DatabaseConnectionInput{
			Profile: service.DatabaseProfile{Name: name, Engine: service.DatabaseSQLite, LocalPath: path},
		})
		if err != nil {
			t.Fatal(err)
		}
		profiles = append(profiles, profile)
	}
	return app, profiles
}

func TestDatabaseTabRequestCancellation(t *testing.T) {
	app, profiles := newTabFixture(t)
	for _, profile := range profiles {
		if _, err := app.OpenDatabaseConnection(tabFixtureWorkspace, profile.ID, ""); err != nil {
			t.Fatal(err)
		}
	}
	query := func(id string) <-chan error {
		done := make(chan error, 1)
		go func() {
			_, err := app.RunDatabaseQuery(tabFixtureWorkspace, service.DatabaseQueryInput{
				ConnectionID: profiles[0].ID,
				SQL:          "WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<1000000000) SELECT sum(x) FROM n",
			}, id)
			done <- err
		}()
		return done
	}
	for _, cancel := range []string{"request", "disconnect"} {
		pool, _, _, err := app.svc.DatabaseSession(tabFixtureWorkspace, profiles[0].ID, "")
		if err != nil {
			t.Fatal(err)
		}
		done := query(cancel)
		deadline := time.Now().Add(3 * time.Second)
		for pool.Stats().InUse == 0 && time.Now().Before(deadline) {
			select {
			case err := <-done:
				t.Fatalf("query ended before %s: %v", cancel, err)
			case <-time.After(time.Millisecond):
			}
		}
		if pool.Stats().InUse == 0 {
			t.Fatal("SQLite query did not start")
		}
		if cancel == "request" {
			app.CancelDatabaseRequest(tabFixtureWorkspace, cancel)
		} else if err := app.CloseDatabaseConnection(tabFixtureWorkspace, profiles[0].ID); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err == nil || pool.Stats().InUse != 0 {
				t.Fatalf("%s left query resources active: %v, %+v", cancel, err, pool.Stats())
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("query did not stop after %s", cancel)
		}
		result, err := app.RunDatabaseQuery(tabFixtureWorkspace, service.DatabaseQueryInput{
			ConnectionID: profiles[1].ID, SQL: "SELECT note FROM items WHERE id=1",
		}, "unrelated-"+cancel)
		if err != nil || len(result.Rows) != 1 || *result.Rows[0][0] != "Beta1" {
			t.Fatalf("other connection after %s: %+v, %v", cancel, result, err)
		}
	}
}

// The component test calls the production Wails methods over stdio so the
// SQLite fixtures run with the same catalog, query, and cancellation code.
func TestDatabaseTabsBrowserFixture(t *testing.T) {
	if os.Getenv("TERMFERRY_TAB_FIXTURE") != "1" {
		t.Skip("used by frontend/tests/database-tabs.test.cjs")
	}
	app, _ := newTabFixture(t)
	if address := os.Getenv("TERMFERRY_TAB_POSTGRES_PORT"); address != "" {
		port, err := strconv.Atoi(address)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := app.svc.CreateDatabaseProfile("", service.DatabaseConnectionInput{
			Profile: service.DatabaseProfile{Name: "Editor PostgreSQL", Engine: service.DatabasePostgres,
				Transport: "direct", Host: "127.0.0.1", Port: port, Username: "reader", Database: "postgres"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if slices.Contains(sql.Drivers(), "duckdb") {
		path := filepath.Join(t.TempDir(), "schemas.duckdb")
		db, err := sql.Open("duckdb", path)
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(`CREATE TABLE main.items AS SELECT 'Main schema' AS note;
			CREATE SCHEMA second;
			CREATE TABLE second.items AS SELECT 'Second schema' AS note;`)
		_ = db.Close()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := app.svc.CreateDatabaseProfile("", service.DatabaseConnectionInput{
			Profile: service.DatabaseProfile{Name: "Schemas", Engine: service.DatabaseDuckDB, LocalPath: path},
		}); err != nil {
			t.Fatal(err)
		}
	}
	methods := map[string]any{
		"ListDatabaseProfiles": app.ListDatabaseProfiles, "OpenDatabaseConnection": app.OpenDatabaseConnection,
		"CloseDatabaseConnection": app.CloseDatabaseConnection, "ListDatabaseCatalog": app.ListDatabaseCatalog,
		"GetDatabaseTableStructure": app.GetDatabaseTableStructure, "PreviewDatabaseTable": app.PreviewDatabaseTable,
		"ListDatabaseViews": app.ListDatabaseViews, "GetDatabaseView": app.GetDatabaseView, "ChangeDatabaseView": app.ChangeDatabaseView,
		"GetDatabaseRoutine": app.GetDatabaseRoutine, "ExecuteDatabaseRoutine": app.ExecuteDatabaseRoutine,
		"RunDatabaseQuery": app.RunDatabaseQuery, "CancelDatabaseRequest": app.CancelDatabaseRequest,
		"UpdateDatabaseCellsInTab":  app.UpdateDatabaseCellsInTab,
		"ListDatabaseBackupPresets": app.ListDatabaseBackupPresets,
		"ListDatabaseSQLRecords":    app.ListDatabaseSQLRecords,
		"SaveDatabaseSQLFavorite":   app.SaveDatabaseSQLFavorite,
		"DeleteDatabaseSQLRecord":   app.DeleteDatabaseSQLRecord,
		"ClearDatabaseSQLHistory":   app.ClearDatabaseSQLHistory,
	}
	type request struct {
		ID     int
		Method string
		Args   []json.RawMessage
	}
	var inflight sync.WaitGroup
	var output sync.Mutex
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var req request
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			t.Fatal(err)
		}
		method := reflect.ValueOf(methods[req.Method])
		if !method.IsValid() || len(req.Args) != method.Type().NumIn() {
			t.Fatalf("invalid fixture request: %s", req.Method)
		}
		args := make([]reflect.Value, len(req.Args))
		for i, raw := range req.Args {
			arg := reflect.New(method.Type().In(i))
			if err := json.Unmarshal(raw, arg.Interface()); err != nil {
				t.Fatal(err)
			}
			args[i] = arg.Elem()
		}
		inflight.Go(func() {
			response := map[string]any{"id": req.ID}
			values := method.Call(args)
			if len(values) == 2 {
				response["data"] = values[0].Interface()
			}
			if len(values) != 0 && !values[len(values)-1].IsNil() {
				response["error"] = values[len(values)-1].Interface().(error).Error()
			}
			data, _ := json.Marshal(response)
			output.Lock()
			fmt.Println(string(data))
			output.Unlock()
		})
	}
	inflight.Wait()
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
}
