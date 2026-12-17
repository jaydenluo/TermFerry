package service

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestEditDatabaseCellIntegration(t *testing.T) {
	for _, engine := range []string{DatabasePostgres, DatabaseMySQL, DatabaseMariaDB} {
		t.Run(engine, func(t *testing.T) {
			port, err := strconv.Atoi(os.Getenv("TERMFERRY_CELL_EDIT_" + strings.ToUpper(engine)))
			if *localCellEdit && engine != DatabaseMariaDB {
				port = startCellEditFixture(t, engine)
			} else if err != nil {
				t.Skip("set the dedicated loopback database fixture port")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			svc, err := New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = svc.Close() })
			username, schema := "root", "termferry"
			if engine == DatabasePostgres {
				username, schema = "termferry", "public"
			}
			profile, err := svc.CreateDatabaseProfile("", DatabaseConnectionInput{
				Profile: DatabaseProfile{
					Name: engine, Engine: engine, Transport: "direct", Host: "127.0.0.1",
					Port: port, Username: username, Database: "termferry",
				},
				Password: "fixture-local-only", RememberPassword: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.OpenDatabaseConnection(ctx, directDatabaseWorkspaceID, profile.ID, ""); err != nil {
				t.Fatal(err)
			}
			pool, _, _, err := svc.DatabaseSession(directDatabaseWorkspaceID, profile.ID, "termferry")
			if err != nil {
				t.Fatal(err)
			}
			name := "cell_edit_" + strconv.FormatInt(time.Now().UnixNano(), 10)
			qualified := quoteDatabaseIdentifier(engine, schema) + "." + quoteDatabaseIdentifier(engine, name)
			execDatabaseFixture(t, ctx, pool, "CREATE TABLE "+qualified+" (tenant int NOT NULL, id bigint NOT NULL, "+
				"note text, count int, PRIMARY KEY (tenant, id))")
			defer pool.Exec("DROP TABLE " + qualified)
			execDatabaseFixture(t, ctx, pool, "INSERT INTO "+qualified+" VALUES "+
				"(1, 9007199254740992, 'old', 7), (1, 9007199254740993, 'neighbor', 8), (2, 9007199254740992, 'other tenant', 9)")
			preview := func(table string) DatabaseQueryResult {
				t.Helper()
				result, err := svc.PreviewDatabaseTable(ctx, directDatabaseWorkspaceID, DatabasePreviewInput{
					ConnectionID: profile.ID, Database: "termferry", Schema: schema, Table: table,
				})
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			page := preview(name)
			if page.Editing == nil || !slices.Equal(page.Editing.Key, []string{"tenant", "id"}) || !slices.Contains(page.Editing.Columns, "note") {
				t.Fatalf("Unexpected capabilities: %+v", page.Editing)
			}
			old, replacement, empty := "old", "first line\nsecond line", ""
			edit := DatabaseCellEditInput{
				DatabaseTableInput: DatabaseTableInput{ConnectionID: profile.ID, Database: "termferry", Schema: schema, Table: name},
				Key:                map[string]string{"tenant": "1", "id": "9007199254740992"}, Column: "note", Before: &old, Value: &replacement,
			}
			update := func(edit DatabaseCellEditInput) error {
				return svc.UpdateDatabaseCell(ctx, directDatabaseWorkspaceID, edit)
			}
			if err := update(edit); err != nil {
				t.Fatal(err)
			}
			if err := update(edit); err == nil || !strings.Contains(err.Error(), "记录已被修改或删除") {
				t.Fatalf("Expected stale-value conflict, got %v", err)
			}
			edit.Before, edit.Value = &replacement, nil
			if err := update(edit); err != nil {
				t.Fatal(err)
			}
			page = preview(name)
			if page.Rows[0][2] != nil || *page.Rows[1][2] != "neighbor" || *page.Rows[2][2] != "other tenant" {
				t.Fatal("The update did not affect exactly the selected record")
			}
			edit.Before, edit.Value = nil, &empty
			if err := update(edit); err != nil {
				t.Fatal(err)
			}
			if value := preview(name).Rows[0][2]; value == nil || *value != "" {
				t.Fatal("An empty string was not preserved")
			}
			edit.Column = "id"
			if err := update(edit); err == nil {
				t.Fatal("Primary key edits must be rejected")
			}
			first, second, neighbor, concurrent, seven, ten := "batch first", "batch second", "neighbor", "concurrent", "7", "10"
			batch := DatabaseBatchEditInput{DatabaseTableInput: edit.DatabaseTableInput, Rows: []DatabaseRowChange{
				{Key: edit.Key, Changes: []DatabaseCellChange{
					{Column: "note", Before: &empty, Value: &first},
					{Column: "count", Before: &seven, Value: &ten},
				}},
				{Key: map[string]string{"tenant": "1", "id": "9007199254740993"}, Changes: []DatabaseCellChange{
					{Column: "note", Before: &neighbor, Value: &second},
				}},
			}}
			// Commit a competing edit after taking the original snapshot.
			execDatabaseFixture(t, ctx, pool, "UPDATE "+qualified+" SET note='concurrent' WHERE tenant=1 AND id=9007199254740993")
			if err := svc.UpdateDatabaseCells(ctx, directDatabaseWorkspaceID, batch); err != errDatabaseCellConflict {
				t.Fatalf("Expected a conflict on the second row, got %v", err)
			}
			page = preview(name)
			if *page.Rows[0][2] != "" || *page.Rows[0][3] != seven || *page.Rows[1][2] != concurrent {
				t.Fatal("A conflicting batch must roll back earlier changes")
			}
			if *batch.Rows[1].Changes[0].Before != neighbor || *batch.Rows[0].Changes[0].Value != first {
				t.Fatal("Conflict changed the submitted draft")
			}
			batch.Rows[1].Changes[0].Before = &concurrent
			if err := svc.UpdateDatabaseCells(ctx, directDatabaseWorkspaceID, batch); err != nil {
				t.Fatal(err)
			}
			page = preview(name)
			if *page.Rows[0][2] != first || *page.Rows[0][3] != ten || *page.Rows[1][2] != second {
				t.Fatal("The batch did not update both rows and columns")
			}
			// A delete carries the complete preview snapshot. A competing writer must
			// cause a conflict instead of deleting a record that has changed since it
			// was selected; the user can then undo the draft locally or refresh it.
			deleteKey := map[string]string{"tenant": "2", "id": "9007199254740992"}
			deleteBefore := map[string]DatabaseWriteValue{
				"tenant": {Value: "2"}, "id": {Value: "9007199254740992"}, "note": {Value: "other tenant"}, "count": {Value: "9"},
			}
			execDatabaseFixture(t, ctx, pool, "UPDATE "+qualified+" SET note='changed before delete' WHERE tenant=2 AND id=9007199254740992")
			deleteBatch := DatabaseBatchEditInput{DatabaseTableInput: edit.DatabaseTableInput, Rows: []DatabaseRowChange{{
				Operation: "delete", Key: deleteKey, Before: deleteBefore,
			}}}
			if err := svc.UpdateDatabaseCells(ctx, directDatabaseWorkspaceID, deleteBatch); err != errDatabaseCellConflict {
				t.Fatalf("Expected a concurrent delete conflict, got %v", err)
			}
			deleteBatch.Rows[0].Before["note"] = DatabaseWriteValue{Value: "changed before delete"}
			if err := svc.UpdateDatabaseCells(ctx, directDatabaseWorkspaceID, deleteBatch); err != nil {
				t.Fatal(err)
			}
			if rows := preview(name).Rows; len(rows) != 2 {
				t.Fatalf("Expected exactly one selected composite-key row to be deleted, got %d rows", len(rows))
			}

			writeName := name + "_writes"
			writeTable := quoteDatabaseIdentifier(engine, schema) + "." + quoteDatabaseIdentifier(engine, writeName)
			definition := "(id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, code text NOT NULL UNIQUE, note text DEFAULT 'server default', computed text GENERATED ALWAYS AS (code || '-g') STORED)"
			if isMySQLDatabase(engine) {
				definition = "(id bigint NOT NULL AUTO_INCREMENT PRIMARY KEY, code varchar(255) NOT NULL UNIQUE, note varchar(255) DEFAULT 'server default', computed varchar(255) GENERATED ALWAYS AS (concat(code, '-g')) STORED)"
			}
			execDatabaseFixture(t, ctx, pool, "CREATE TABLE "+writeTable+" "+definition)
			defer pool.Exec("DROP TABLE " + writeTable)
			writes := preview(writeName)
			if writes.Editing == nil || !writes.Editing.CanInsert || slices.Contains(writes.Editing.InsertColumns, "id") ||
				slices.Contains(writes.Editing.InsertColumns, "computed") || !slices.Contains(writes.Editing.InsertColumns, "code") ||
				!slices.Contains(writes.Editing.InsertColumns, "note") {
				t.Fatalf("Unexpected insert capabilities: %+v", writes.Editing)
			}
			value := func(text string) DatabaseWriteValue { return DatabaseWriteValue{Value: text} }
			insert := func(values map[string]DatabaseWriteValue) error {
				return svc.UpdateDatabaseCells(ctx, directDatabaseWorkspaceID, DatabaseBatchEditInput{
					DatabaseTableInput: DatabaseTableInput{ConnectionID: profile.ID, Database: "termferry", Schema: schema, Table: writeName},
					Rows:               []DatabaseRowChange{{Operation: "insert", Values: values}},
				})
			}
			if err := insert(map[string]DatabaseWriteValue{"code": value("uses-default")}); err != nil {
				t.Fatal(err)
			}
			if err := insert(map[string]DatabaseWriteValue{"code": value("explicit-null"), "note": {Null: true}}); err != nil {
				t.Fatal(err)
			}
			writes = preview(writeName)
			if len(writes.Rows) != 2 || writes.Rows[0][0] == nil || *writes.Rows[0][2] != "server default" || *writes.Rows[0][3] != "uses-default-g" || writes.Rows[1][2] != nil {
				t.Fatalf("Default, explicit NULL, identity, or generated columns were not preserved: %+v", writes.Rows)
			}
			if err := insert(map[string]DatabaseWriteValue{"note": value("missing-code")}); err == nil || !strings.Contains(err.Error(), `字段 "code"`) {
				t.Fatalf("Required-column error must identify code, got %v", err)
			}
			if err := insert(map[string]DatabaseWriteValue{"code": value("uses-default")}); err == nil || !strings.Contains(err.Error(), `字段 "code"`) {
				t.Fatalf("Unique-column error must identify code, got %v", err)
			}
			snapshot := func(row []*string) map[string]DatabaseWriteValue {
				result := make(map[string]DatabaseWriteValue, len(writes.Columns))
				for index, column := range writes.Columns {
					if row[index] == nil {
						result[column.Name] = DatabaseWriteValue{Null: true}
					} else {
						result[column.Name] = value(*row[index])
					}
				}
				return result
			}
			firstWrite, secondWrite := writes.Rows[0], writes.Rows[1]
			// Deletes are executed before inserts. A later unique error must roll
			// back the marked delete, rather than partially applying the batch.
			rollbackBatch := DatabaseBatchEditInput{DatabaseTableInput: DatabaseTableInput{ConnectionID: profile.ID, Database: "termferry", Schema: schema, Table: writeName}, Rows: []DatabaseRowChange{
				{Operation: "delete", Key: map[string]string{"id": *firstWrite[0]}, Before: snapshot(firstWrite)},
				{Operation: "insert", Values: map[string]DatabaseWriteValue{"code": value(*secondWrite[1])}},
			}}
			if err := svc.UpdateDatabaseCells(ctx, directDatabaseWorkspaceID, rollbackBatch); err == nil || !strings.Contains(err.Error(), `字段 "code"`) {
				t.Fatalf("Expected identified unique error and rollback, got %v", err)
			}
			if rows := preview(writeName).Rows; len(rows) != 2 || rows[0][0] == nil {
				t.Fatalf("Failed mixed write must restore the marked delete: %+v", rows)
			}
			mixedNote := "updated with mixed batch"
			mixed := DatabaseBatchEditInput{DatabaseTableInput: rollbackBatch.DatabaseTableInput, Rows: []DatabaseRowChange{
				{Key: map[string]string{"id": *firstWrite[0]}, Changes: []DatabaseCellChange{{Column: "note", Before: firstWrite[2], Value: &mixedNote}}},
				{Operation: "delete", Key: map[string]string{"id": *secondWrite[0]}, Before: snapshot(secondWrite)},
				{Operation: "insert", Values: map[string]DatabaseWriteValue{"code": value("mixed-insert")}},
			}}
			if err := svc.UpdateDatabaseCells(ctx, directDatabaseWorkspaceID, mixed); err != nil {
				t.Fatalf("Mixed insert/update/delete did not commit atomically: %v", err)
			}
			writes = preview(writeName)
			if len(writes.Rows) != 2 || *writes.Rows[0][2] != mixedNote || *writes.Rows[1][1] != "mixed-insert" {
				t.Fatalf("Mixed write result is wrong: %+v", writes.Rows)
			}
			if isMySQLDatabase(engine) {
				t.Run("non-strict insert warning rolls back mixed batch", func(t *testing.T) {
					// sql_mode is session-local. Keep the edit on this connection.
					defer pool.SetMaxOpenConns(pool.Stats().MaxOpenConnections)
					pool.SetMaxOpenConns(1)
					var mode string
					if err := pool.QueryRowContext(ctx, "SELECT @@SESSION.sql_mode").Scan(&mode); err != nil {
						t.Fatal(err)
					}
					execDatabaseFixture(t, ctx, pool, "SET SESSION sql_mode=''")
					defer func() {
						if _, err := pool.ExecContext(ctx, "SET SESSION sql_mode=?", mode); err != nil {
							t.Error(err)
						}
					}()
					changed := "must roll back"
					batch := DatabaseBatchEditInput{DatabaseTableInput: mixed.DatabaseTableInput, Rows: []DatabaseRowChange{
						{SourceRow: 10, Key: map[string]string{"id": *firstWrite[0]}, Changes: []DatabaseCellChange{{Column: "note", Before: &mixedNote, Value: &changed}}},
						{Operation: "insert", SourceRow: 11, Values: map[string]DatabaseWriteValue{"code": value("valid")}},
						{Operation: "insert", SourceRow: 12, Values: map[string]DatabaseWriteValue{"code": value("truncated"), "note": value(strings.Repeat("x", 256))}},
					}}
					err := svc.UpdateDatabaseCells(ctx, directDatabaseWorkspaceID, batch)
					if err == nil || !strings.Contains(err.Error(), "第 12 行") || !strings.Contains(err.Error(), "警告") {
						t.Errorf("Expected a warning for the truncated source row, got %v", err)
					}
					var total, unchanged int
					if err := pool.QueryRowContext(ctx, "SELECT COUNT(*), SUM(note=?) FROM "+writeTable, mixedNote).Scan(&total, &unchanged); err != nil {
						t.Fatal(err)
					}
					if total != 2 || unchanged != 1 {
						t.Fatalf("Warning failed to roll back the update and both inserts, row count %d, original note count %d", total, unchanged)
					}
				})
			}
			if engine == DatabasePostgres {
				// Defer validation so the driver returns an error from Commit itself.
				execDatabaseFixture(t, ctx, pool, "ALTER TABLE "+writeTable+" ADD CONSTRAINT deferred_note UNIQUE (note) DEFERRABLE INITIALLY DEFERRED")
				err := insert(map[string]DatabaseWriteValue{"code": value("commit-error"), "note": value(mixedNote)})
				if err == nil || !strings.HasPrefix(err.Error(), "[DB_EDIT_COMMIT_UNKNOWN] ") {
					t.Fatalf("Expected stable commit error code, got %v", err)
				}
				execDatabaseFixture(t, ctx, pool, "ALTER TABLE "+writeTable+" DROP CONSTRAINT deferred_note")
			}
			invalid := DatabaseBatchEditInput{DatabaseTableInput: edit.DatabaseTableInput, Rows: []DatabaseRowChange{{
				Operation: "insert", SourceRow: 12, Values: map[string]DatabaseWriteValue{
					"tenant": value("1"), "id": value("100"), "count": value("invalid-count"),
				},
			}}}
			if err := svc.UpdateDatabaseCells(ctx, directDatabaseWorkspaceID, invalid); err == nil || !strings.Contains(err.Error(), "第 12 行") || !strings.Contains(err.Error(), `字段 "count"`) {
				t.Fatalf("Invalid number should identify the spreadsheet cell, got %v", err)
			}
			// Spreadsheet appends can cross a page boundary. Keep all 101
			// records in one transaction: a source-row-specific duplicate must
			// roll back the first 100 inserts, and retrying the same batch after
			// correcting it must not duplicate either original record.
			appendRows := make([]DatabaseRowChange, 101)
			for index := range appendRows {
				code := fmt.Sprintf("excel-%03d", index)
				values := map[string]DatabaseWriteValue{"code": value(code)}
				switch index {
				case 0:
					values["note"] = value("中文 \"引号\"\n制表\t符")
				case 1:
					values["note"] = DatabaseWriteValue{Null: true}
				case 2:
					values["note"] = value("")
				}
				appendRows[index] = DatabaseRowChange{Operation: "insert", Values: values, SourceRow: index + 2}
			}
			// Use a non-lexicographic first value so sorting the INSERTs would
			// assign identities in a different order than the spreadsheet.
			appendRows[0].Values["code"] = value("z-excel-000")
			appendRows[100].Values["code"] = value("mixed-insert")
			appendBatch := DatabaseBatchEditInput{DatabaseTableInput: rollbackBatch.DatabaseTableInput, Rows: appendRows}
			if err := svc.UpdateDatabaseCells(ctx, directDatabaseWorkspaceID, appendBatch); err == nil ||
				!strings.Contains(err.Error(), "第 102 行") || !strings.Contains(err.Error(), `字段 "code"`) {
				t.Fatalf("Append error must identify the spreadsheet row and column, got %v", err)
			}
			var count int
			if err := pool.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+writeTable).Scan(&count); err != nil || count != 2 {
				t.Fatalf("Failed append must preserve original records, count=%d err=%v", count, err)
			}
			appendRows[100].Values["code"] = value("excel-100")
			if *localCellEdit && engine != DatabaseMariaDB {
				cancelCellEditAppend(t, ctx, pool, engine, writeTable, func(ctx context.Context) error {
					return svc.UpdateDatabaseCells(ctx, directDatabaseWorkspaceID, appendBatch)
				})
				if err := pool.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+writeTable).Scan(&count); err != nil || count != 2 {
					t.Fatalf("Cancelled append must preserve both originals, count=%d err=%v", count, err)
				}
			}
			if err := svc.UpdateDatabaseCells(ctx, directDatabaseWorkspaceID, appendBatch); err != nil {
				t.Fatalf("Retrying the corrected 101-row append failed: %v", err)
			}
			if err := pool.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+writeTable).Scan(&count); err != nil || count != 103 {
				t.Fatalf("101-row append did not preserve originals, count=%d err=%v", count, err)
			}
			originals := preview(writeName).Rows
			if len(originals) < 5 || *originals[0][0] != *firstWrite[0] || *originals[0][1] != "uses-default" ||
				*originals[0][2] != mixedNote || *originals[1][1] != "mixed-insert" || *originals[1][2] != "server default" ||
				*originals[2][1] != "z-excel-000" || *originals[3][1] != "excel-001" || originals[3][2] != nil {
				t.Fatal("originals or spreadsheet NULL changed")
			}
			lastPage, err := svc.PreviewDatabaseTable(ctx, directDatabaseWorkspaceID, DatabasePreviewInput{
				ConnectionID: profile.ID, Database: "termferry", Schema: schema, Table: writeName, Offset: 100, Limit: 50,
			})
			if err != nil || len(lastPage.Rows) != 3 || *lastPage.Rows[2][1] != "excel-100" || lastPage.HasMore {
				t.Fatalf("Incorrect third page after retry: %v %v", lastPage.Rows, err)
			}
			var pasted, emptyNote *string
			if err := pool.QueryRowContext(ctx, "SELECT note FROM "+writeTable+" WHERE code = "+dbPlaceholder(engine, 1), "z-excel-000").Scan(&pasted); err != nil || pasted == nil || *pasted != "中文 \"引号\"\n制表\t符" {
				t.Fatalf("Quoted multilingual spreadsheet value changed: %v, %v", pasted, err)
			}
			if err := pool.QueryRowContext(ctx, "SELECT note FROM "+writeTable+" WHERE code = "+dbPlaceholder(engine, 1), "excel-002").Scan(&emptyNote); err != nil || emptyNote == nil || *emptyNote != "" {
				t.Fatalf("Spreadsheet empty string changed: %v, %v", emptyNote, err)
			}
			protected := profile
			protected.ID, protected.Name, protected.ReadOnly = "", "read-only", true
			protected, err = svc.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: protected, Password: "fixture-local-only", RememberPassword: true})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.OpenDatabaseConnection(ctx, directDatabaseWorkspaceID, protected.ID, ""); err != nil {
				t.Fatal(err)
			}
			protectedInput := rollbackBatch.DatabaseTableInput
			protectedInput.ConnectionID = protected.ID
			if err := svc.UpdateDatabaseCells(ctx, directDatabaseWorkspaceID, DatabaseBatchEditInput{DatabaseTableInput: protectedInput, Rows: []DatabaseRowChange{
				{Operation: "insert", Values: map[string]DatabaseWriteValue{"code": value("must-not-write")}},
			}}); err != errDatabaseProfileReadOnly {
				t.Fatalf("expected connection protection, got %v", err)
			}
			if _, err := svc.RunDatabaseQuery(ctx, directDatabaseWorkspaceID, DatabaseQueryInput{ConnectionID: protected.ID, Database: "termferry", SQL: "SELECT 1"}); err != nil {
				t.Fatal(err)
			}
			if err := pool.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+writeTable).Scan(&count); err != nil || count != 103 {
				t.Fatalf("read-only edit changed data, count=%d err=%v", count, err)
			}
			view := quoteDatabaseIdentifier(engine, schema) + "." + quoteDatabaseIdentifier(engine, name+"_view")
			execDatabaseFixture(t, ctx, pool, "CREATE VIEW "+view+" AS SELECT * FROM "+qualified)
			defer pool.Exec("DROP VIEW " + view)
			if page := preview(name + "_view"); page.Editing != nil {
				t.Fatal("Views must be read-only")
			}
		})
	}
}
