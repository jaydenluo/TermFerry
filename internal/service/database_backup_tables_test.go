package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// go test ./internal/service -run '^TestRestoreSelectedTables$' -v -args -cell-edit-local -cell-edit-mysql-bin=/opt/homebrew/opt/mysql@8.0/bin
func TestRestoreSelectedTables(t *testing.T) {
	if !*localCellEdit {
		t.Skip("use -cell-edit-local for disposable database servers")
	}
	for _, engine := range []string{DatabasePostgres, DatabaseMySQL} {
		t.Run(engine, func(t *testing.T) {
			port := startCellEditFixture(t, engine)
			ctx, ws := t.Context(), directDatabaseWorkspaceID
			svc, err := New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer svc.Close()
			username, schema, identity, serial := "termferry", "public", "int generated always as identity", "serial"
			if engine == DatabaseMySQL {
				username, schema, identity, serial = "root", "termferry", "int auto_increment", "int auto_increment"
				t.Setenv("PATH", *cellEditMySQLBin+":"+os.Getenv("PATH"))
			}
			p, err := svc.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{Name: engine, Engine: engine, Transport: "direct", Host: "127.0.0.1", Port: port, Username: username, Database: "termferry"}, Password: "fixture-local-only", RememberPassword: true})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.OpenDatabaseConnection(ctx, ws, p.ID, ""); err != nil {
				t.Fatal(err)
			}
			src, _, _, err := svc.DatabaseSession(ws, p.ID, "termferry")
			if err != nil {
				t.Fatal(err)
			}
			for _, stmt := range []string{
				"CREATE DATABASE dst", "CREATE DATABASE single_dst", "CREATE DATABASE partial_dst",
				"CREATE TABLE parent(id " + serial + " PRIMARY KEY, label varchar(50) NOT NULL)",
				"CREATE TABLE child(id " + identity + " PRIMARY KEY, pid int, CONSTRAINT ref_parent FOREIGN KEY(pid) REFERENCES parent(id))",
				"CREATE INDEX ix_child ON child(pid)",
				"CREATE TABLE marker(id int primary key)",
				"INSERT INTO parent(label) VALUES ('alpha'),('beta')",
				"INSERT INTO child(pid) VALUES (2)",
				"INSERT INTO marker VALUES (9)",
			} {
				execDatabaseFixture(t, ctx, src, stmt)
			}
			if engine == DatabaseMySQL {
				execDatabaseFixture(t, ctx, src, "CREATE TABLE nontransactional(id int PRIMARY KEY) ENGINE=MyISAM")
				path := filepath.Join(t.TempDir(), "nontransactional.tfbackup")
				result, err := svc.CreateDatabaseBackup(ctx, ws, p.ID, DatabaseBackupInput{Path: path}, nil)
				if err == nil || !strings.Contains(err.Error(), "nontransactional") || !strings.Contains(err.Error(), "MyISAM") ||
					!strings.Contains(err.Error(), "全局读锁") || result.PartialPath != "" {
					t.Fatalf("non-transactional preflight: %+v %v", result, err)
				}
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unexpected artifact after preflight: %v", err)
				}
				t.Log("MyISAM reported before dump; no backup artifact created")
				execDatabaseFixture(t, ctx, src, "DROP TABLE nontransactional")
			}
			path := filepath.Join(t.TempDir(), "tables.tfbackup")
			backup, err := svc.CreateDatabaseBackup(ctx, ws, p.ID, DatabaseBackupInput{Path: path}, nil)
			if err != nil {
				t.Fatal(err)
			}

			dst, _, _, err := svc.DatabaseSession(ws, p.ID, "dst")
			if err != nil {
				t.Fatal(err)
			}
			execDatabaseFixture(t, ctx, dst, "CREATE TABLE marker(id int primary key)")
			execDatabaseFixture(t, ctx, dst, "INSERT INTO marker VALUES (77)")
			selectTables := func(database string, names ...string) DatabaseRestoreInput {
				sel := &DatabaseRestoreSelection{SHA256: backup.Manifest.Files[0].SHA256}
				for _, name := range names {
					sel.Tables = append(sel.Tables, DatabaseBackupObject{Schema: schema, Name: name, Kind: "TABLE"})
				}
				return DatabaseRestoreInput{Path: path, Database: database, Selection: sel}
			}
			reject := func(input DatabaseRestoreInput, reason string) {
				t.Helper()
				if _, err := svc.PreviewDatabaseRestore(ctx, ws, p.ID, input); err == nil || !strings.Contains(err.Error(), reason) {
					t.Fatalf("want %s: %v", reason, err)
				}
				t.Log("blocked", reason)
			}
			preview := func(input DatabaseRestoreInput) DatabaseRestoreInput {
				t.Helper()
				v, err := svc.PreviewDatabaseRestore(ctx, ws, p.ID, input)
				if err != nil || !v.Ready || v.PreviewToken == "" {
					t.Fatalf("preview: %v", err)
				}
				t.Log(v.Objects, v.Warnings)
				input.PreviewToken = v.PreviewToken
				return input
			}
			restore := func(input DatabaseRestoreInput) {
				t.Helper()
				result, err := svc.RestoreDatabaseBackup(ctx, ws, p.ID, input)
				if err != nil || !result.Verified {
					t.Fatalf("restore: %v", err)
				}
				for _, o := range result.Objects {
					if o.Name == "marker" {
						t.Fatal("unselected table included")
					}
				}
			}
			reject(DatabaseRestoreInput{Database: "dst", Path: path}, "空数据库")
			reject(selectTables("dst"), "请选择")
			reject(selectTables("dst", "marker"), "同名")
			reject(selectTables("dst", "child"), "parent")
			reject(selectTables("dst", "parent", "parent"), "重复")
			reject(selectTables("dst", "missing"), "清单")
			single := preview(selectTables("single_dst", "parent"))
			changed := selectTables("single_dst", "child", "parent")
			changed.PreviewToken = single.PreviewToken
			if _, err := svc.RestoreDatabaseBackup(ctx, ws, p.ID, changed); err == nil || !strings.Contains(err.Error(), "重新预览") {
				t.Fatalf("selection changed: %v", err)
			}
			restore(single)
			one, _, _, err := svc.DatabaseSession(ws, p.ID, "single_dst")
			if err != nil {
				t.Fatal(err)
			}
			var n int
			if err := one.QueryRow("SELECT count(*) FROM parent WHERE label='alpha' AND id=1").Scan(&n); err != nil || n != 1 {
				t.Fatal(n, err)
			}
			if _, err := one.Exec("SELECT * FROM child"); err == nil {
				t.Fatal("restored unselected child")
			}
			// A concurrent DDL after confirmation must stop the whole batch
			// before MySQL can commit the first CREATE TABLE.
			stale := preview(selectTables("dst", "parent", "child"))
			if engine == DatabasePostgres {
				execDatabaseFixture(t, ctx, dst, "CREATE INDEX ix_child ON marker(id)")
			} else {
				execDatabaseFixture(t, ctx, dst, "CREATE TABLE blocker (pid int, CONSTRAINT ref_parent FOREIGN KEY(pid) REFERENCES marker(id))")
			}
			reject(selectTables("dst", "parent", "child"), "同名索引或约束")
			if _, err := svc.RestoreDatabaseBackup(ctx, ws, p.ID, stale); err == nil || !strings.Contains(err.Error(), "同名") {
				t.Fatalf("stale preview: %v", err)
			}
			if _, err := dst.Exec("SELECT * FROM parent"); err == nil {
				t.Fatal("partially applied stale selection")
			}
			if engine == DatabasePostgres {
				execDatabaseFixture(t, ctx, dst, "DROP INDEX ix_child")
				execDatabaseFixture(t, ctx, dst, "CREATE SEQUENCE parent_id_seq")
				reject(selectTables("dst", "parent"), "parent_id_seq")
				execDatabaseFixture(t, ctx, dst, "DROP SEQUENCE parent_id_seq")
			} else {
				execDatabaseFixture(t, ctx, dst, "DROP TABLE blocker")
			}
			restore(preview(selectTables("dst", "child", "parent")))
			indexQuery := "SELECT count(*) FROM pg_indexes WHERE schemaname='public' AND tablename='child' AND indexname='ix_child'"
			if engine == DatabaseMySQL {
				indexQuery = "SELECT count(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='child' AND index_name='ix_child'"
			}
			if err := dst.QueryRow(indexQuery).Scan(&n); err != nil || n != 1 {
				t.Fatalf("index: %d %v", n, err)
			}
			execDatabaseFixture(t, ctx, dst, "INSERT INTO parent(label) VALUES ('next')")
			execDatabaseFixture(t, ctx, dst, "INSERT INTO child(pid) VALUES (3)")
			if _, err := dst.Exec("INSERT INTO child(pid) VALUES (999)"); err == nil {
				t.Fatal("foreign key not enforced")
			}
			if _, err := dst.Exec("INSERT INTO parent(label) VALUES (NULL)"); err == nil {
				t.Fatal("nullability lost")
			}
			for query, want := range map[string]int{
				"SELECT id FROM marker":                    77,
				"SELECT count(*) FROM parent":              3,
				"SELECT count(*) FROM child":               2,
				"SELECT id FROM parent WHERE label='next'": 3,
				"SELECT child.id FROM child JOIN parent ON parent.id=child.pid WHERE parent.label='beta'": 1,
				"SELECT id FROM child WHERE pid=3": 2,
			} {
				if err := dst.QueryRow(query).Scan(&n); err != nil || n != want {
					t.Fatalf("%s: %d %v", query, n, err)
				}
			}
			t.Log("single and multi verified, FK enforced, next IDs 3/2, marker=77")
			partial, _, _, err := svc.DatabaseSession(ws, p.ID, "partial_dst")
			if err != nil {
				t.Fatal(err)
			}
			execDatabaseFixture(t, ctx, partial, "CREATE TABLE parent(id int PRIMARY KEY)")
			// The external parent exists but lacks the referenced key. The
			// first table commits only on MySQL. PostgreSQL rolls back both.
			fail := preview(selectTables("partial_dst", "marker", "child"))
			canceled, cancel := context.WithCancel(ctx)
			cancel()
			if _, err := svc.RestoreDatabaseBackup(canceled, ws, p.ID, fail); !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel: %v", err)
			}
			failed, err := svc.RestoreDatabaseBackup(ctx, ws, p.ID, fail)
			if err == nil || failed.Verified || !strings.Contains(err.Error(), "待处理") || !strings.Contains(err.Error(), schema+".child") {
				t.Fatalf("missing failure report: %v", err)
			}
			t.Log(err)
			jobs, historyErr := svc.ListDatabaseBackupJobs()
			if historyErr != nil {
				t.Fatal(historyErr)
			}
			recorded := false
			for _, job := range jobs {
				if job.Database == "partial_dst" && job.Status == "failed" && job.Kind == "restore" && job.Error == err.Error() {
					recorded = true
				}
			}
			if !recorded {
				t.Fatal("failure report missing from job history")
			}
			if engine == DatabaseMySQL {
				if !strings.Contains(err.Error(), "已恢复："+schema+".marker") || len(failed.Objects) != 1 || failed.ApplyStatus != "partial" || failed.Recovery == "" {
					t.Fatalf("wrong completed tables: %v", err)
				}
				if err := partial.QueryRow("SELECT id FROM marker").Scan(&n); err != nil || n != 9 {
					t.Fatal(n, err)
				}
				if err := partial.QueryRow("SELECT COUNT(*) FROM child").Scan(&n); err != nil || n != 0 {
					t.Fatal(n, err)
				}
			} else {
				if !strings.Contains(err.Error(), "已恢复：无") || !strings.Contains(err.Error(), "public.marker") || len(failed.Objects) != 0 {
					t.Fatalf("unexpected partial commit: %v", err)
				}
				if err := partial.QueryRow("SELECT count(*) FROM pg_class WHERE relname IN ('marker','child','child_id_seq')").Scan(&n); err != nil || n != 0 {
					t.Fatal(n, err)
				}
			}
			if err := partial.QueryRow("SELECT count(*) FROM parent").Scan(&n); err != nil || n != 0 {
				t.Fatal(n, err)
			}
			// Also exercise encrypted/compressed selective restore and a format
			// that cannot be safely narrowed (a trigger on the selected table).
			path = filepath.Join(t.TempDir(), "packed.tfbackup")
			backup, err = svc.CreateDatabaseBackup(ctx, ws, p.ID, DatabaseBackupInput{Path: path, Passphrase: "local-test", CompressionLevel: 6}, nil)
			if err != nil {
				t.Fatal(err)
			}
			packed := selectTables("single_dst", "child")
			packed.Passphrase = "local-test"
			restore(preview(packed))
			if err := one.QueryRow("SELECT pid FROM child").Scan(&n); err != nil || n != 2 {
				t.Fatal(n, err)
			}
			// A second schema must not be confused with public. Cyclic
			// references must be validated after both tables have been loaded.
			if engine == DatabasePostgres {
				execDatabaseFixture(t, ctx, src, "CREATE SCHEMA other")
				execDatabaseFixture(t, ctx, src, "CREATE TABLE other.parent(id serial PRIMARY KEY)")
				execDatabaseFixture(t, ctx, src, "INSERT INTO other.parent DEFAULT VALUES")
			} else {
				execDatabaseFixture(t, ctx, src, "ALTER TABLE parent ADD child_id int, ADD CONSTRAINT ref_child FOREIGN KEY(child_id) REFERENCES child(id)")
				execDatabaseFixture(t, ctx, src, "UPDATE parent SET child_id=1 WHERE id=2")
				execDatabaseFixture(t, ctx, src, "CREATE TABLE tree(id int PRIMARY KEY, pid int, CONSTRAINT ref_tree FOREIGN KEY(pid) REFERENCES tree(id) ON DELETE CASCADE)")
				execDatabaseFixture(t, ctx, src, "INSERT INTO tree VALUES (2,NULL),(1,2)")
			}
			path = filepath.Join(t.TempDir(), "dependencies.tfbackup")
			backup, err = svc.CreateDatabaseBackup(ctx, ws, p.ID, DatabaseBackupInput{Path: path}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if engine == DatabasePostgres {
				other := selectTables("dst", "parent")
				other.Selection.Tables[0].Schema = "other"
				reject(other, "目标缺少 Schema other")
				execDatabaseFixture(t, ctx, dst, "CREATE SCHEMA other")
				restore(preview(other))
				execDatabaseFixture(t, ctx, dst, "INSERT INTO other.parent DEFAULT VALUES")
				if err := dst.QueryRow("SELECT max(id) FROM other.parent").Scan(&n); err != nil || n != 2 {
					t.Fatal(n, err)
				}
				if err := dst.QueryRow("SELECT COUNT(*) FROM public.parent").Scan(&n); err != nil || n != 3 {
					t.Fatal(n, err)
				}
			} else {
				execDatabaseFixture(t, ctx, src, "CREATE DATABASE cycle_dst")
				reject(selectTables("cycle_dst", "parent"), "child")
				restore(preview(selectTables("cycle_dst", "parent", "child")))
				restore(preview(selectTables("cycle_dst", "tree")))
				cycle, _, _, err := svc.DatabaseSession(ws, p.ID, "cycle_dst")
				if err != nil {
					t.Fatal(err)
				}
				if err := cycle.QueryRow("SELECT count(*) FROM parent p JOIN child c ON p.child_id=c.id AND c.pid=p.id").Scan(&n); err != nil || n != 1 {
					t.Fatal(n, err)
				}
				for _, stmt := range []string{"UPDATE parent SET child_id=999", "UPDATE child SET pid=999", "INSERT INTO tree VALUES(3,999)"} {
					if _, err := cycle.Exec(stmt); err == nil {
						t.Fatalf("missing foreign key: %s", stmt)
					}
				}
				execDatabaseFixture(t, ctx, cycle, "DELETE FROM tree WHERE id=2")
				if err := cycle.QueryRow("SELECT count(*) FROM tree").Scan(&n); err != nil || n != 0 {
					t.Fatal(n, err)
				}
				t.Log("cyclic and self-referencing foreign keys enforced, cascade preserved")
				// An inconsistent source must not be reported as fully restored
				// when a deferred foreign key cannot be validated.
				execDatabaseFixture(t, ctx, src, "CREATE DATABASE broken_dst")
				conn, err := src.Conn(ctx)
				if err != nil {
					t.Fatal(err)
				}
				for _, stmt := range []string{"SET SESSION foreign_key_checks=0", "INSERT INTO tree VALUES(3,999)", "SET SESSION foreign_key_checks=1"} {
					if _, err := conn.ExecContext(ctx, stmt); err != nil {
						conn.Close()
						t.Fatal(err)
					}
				}
				conn.Close()
				path = filepath.Join(t.TempDir(), "broken.tfbackup")
				backup, err = svc.CreateDatabaseBackup(ctx, ws, p.ID, DatabaseBackupInput{Path: path}, nil)
				if err != nil {
					t.Fatal(err)
				}
				broken := preview(selectTables("broken_dst", "tree", "marker"))
				failed, err := svc.RestoreDatabaseBackup(ctx, ws, p.ID, broken)
				if err == nil || failed.Verified || len(failed.Objects) != 1 || failed.Objects[0].Name != "marker" ||
					!strings.Contains(err.Error(), "外键校验失败") || !strings.Contains(err.Error(), "已恢复：termferry.marker") ||
					!strings.HasSuffix(err.Error(), "：termferry.tree") {
					t.Fatalf("deferred key failure: %v, completed %v", err, failed.Objects)
				}
				t.Log(err)
			}
			if engine == DatabaseMySQL {
				execDatabaseFixture(t, ctx, src, "CREATE TRIGGER touch_marker BEFORE INSERT ON marker FOR EACH ROW SET NEW.id=NEW.id")
			} else {
				execDatabaseFixture(t, ctx, src, "CREATE FUNCTION touch_marker() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$")
				execDatabaseFixture(t, ctx, src, "CREATE TRIGGER touch_marker BEFORE INSERT ON marker FOR EACH ROW EXECUTE FUNCTION touch_marker()")
			}
			path = filepath.Join(t.TempDir(), "limited.tfbackup")
			backup, err = svc.CreateDatabaseBackup(ctx, ws, p.ID, DatabaseBackupInput{Path: path}, nil)
			if err != nil {
				t.Fatal(err)
			}
			reject(selectTables("single_dst", "marker"), "隔离空库")
			file := filepath.Join(path, backup.Manifest.Files[0].Name)
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			data[len(data)-1] ^= 1
			if err := os.WriteFile(file, data, 0600); err != nil {
				t.Fatal(err)
			}
			reject(selectTables("dst", "parent"), "SHA-256")
			if err := os.Truncate(file, 100); err != nil {
				t.Fatal(err)
			}
			reject(selectTables("dst", "parent"), "大小")
		})
	}
}

func TestRestoreTableDeferredCompositeKey(t *testing.T) {
	const self = "CONSTRAINT `ref``self` FOREIGN KEY (`tenant`, `pid`) REFERENCES `tree` (`tenant`, `id`) ON DELETE CASCADE ON UPDATE RESTRICT"
	const external = "CONSTRAINT `ref_ext` FOREIGN KEY (`tenant`) REFERENCES `external` (`id`)"
	const start = "CREATE TABLE `tree` (\n  `tenant` int,\n  `id` int,\n  `pid` int,\n  PRIMARY KEY (`tenant`,`id`),\n  "
	const end = "\n) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;"
	key := restoreTableKey{"src", "tree"}
	r := &restoreTables{selected: map[restoreTableKey]bool{key: true}}
	for _, constraints := range []string{self + ",\n  " + external, external + ",\n  " + self} {
		table := mysqlRestoreTable{ddl: start + constraints + end}
		table.deferForwardKeys(r, key, nil)
		if table.ddl != start+external+end || len(table.deferredKeys) != 1 || table.deferredKeys[0] != "ADD "+self {
			t.Fatalf("unexpected DDL %s or deferred keys %v", table.ddl, table.deferredKeys)
		}
	}
	if mysqlRestoreReference.MatchString("  " + self + " EXTRA") {
		t.Fatal("unexpected clause accepted")
	}
}

func TestRestoreTableLiteralBoundaries(t *testing.T) {
	for _, valid := range []string{"(1,'x; INSERT INTO y VALUES (4);'),(2,'a,b');", "(0xFF,NULL,-4.5e-8,'a''b','back\\\\slash');"} {
		if !mysqlRestoreValues(valid) {
			t.Fatal(valid)
		}
	}
	for _, invalid := range []string{"(1); DELETE FROM other;", "(f());", "('bad);", "(1) ON DUPLICATE KEY UPDATE x=1;"} {
		if mysqlRestoreValues(invalid) {
			t.Fatal(invalid)
		}
	}
	const stmt = "INSERT INTO `a` VALUES (1,';');"
	data := strings.Join([]string{"-- MySQL dump", "CREATE TABLE `a` (", "  `id` int,", "  `note` text", ") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;", stmt, ""}, "\r\n")
	file, err := os.CreateTemp(t.TempDir(), "payload")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString(data); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	table := DatabaseBackupObject{Schema: "src", Name: "a", Kind: "TABLE"}
	manifest := DatabaseBackupManifest{Engine: DatabaseMySQL, Database: "src", Objects: []DatabaseBackupObject{table}, Files: []DatabaseBackupFile{{SHA256: "ok"}}}
	sel, err := newRestoreTables(manifest, &DatabaseRestoreSelection{SHA256: "ok", Tables: manifest.Objects})
	if err != nil {
		t.Fatal(err)
	}
	plan := databaseRestorePlan{preview: DatabaseRestorePreview{Manifest: manifest}, selection: sel, payload: file}
	if err := plan.indexMySQLTables(t.Context()); err != nil {
		t.Fatal(err)
	}
	span := sel.mysql["a"].data[0]
	if got := data[span.offset : span.offset+int64(span.size)]; got != stmt {
		t.Fatal(got)
	}
}
