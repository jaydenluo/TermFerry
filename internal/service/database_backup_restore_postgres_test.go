//go:build restore_postgres

package service

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

var testRestorePanel = flag.String("restore-panel", "", "Node module directory containing jsdom for the optional panel test")

// Run with go test -tags restore_postgres ./internal/service -run TestRestorePreviewPostgres -v.
// Set -args -restore-panel=/path/to/node_modules to also check the React confirmation.
// Use only a freshly initialized, loopback-only cluster, never an existing DSN.
func isolatedRestorePostgres(t *testing.T) (*Service, DatabaseProfile, *sql.DB) {
	dir := t.TempDir()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	run := func(name string, args ...string) {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Env = nativeDatabaseEnv()
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", name, err, output)
		}
	}
	data := filepath.Join(dir, "pgdata")
	run("initdb", "-D", data, "-U", "fixture", "-A", "trust", "--no-sync", "-E", "UTF8")
	run("pg_ctl", "-D", data, "-l", filepath.Join(dir, "postgres.log"), "-o",
		"-h 127.0.0.1 -p "+strconv.Itoa(port)+" -c unix_socket_directories=''", "-w", "start")
	t.Cleanup(func() { run("pg_ctl", "-D", data, "-m", "immediate", "-w", "stop") })

	ctx := context.Background()
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	const ws = directDatabaseWorkspaceID
	p, err := svc.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{
		Name: "Restore fixture", Engine: DatabasePostgres, Transport: "direct", Host: "127.0.0.1",
		Port: port, Username: "fixture", Database: "postgres",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenDatabaseConnection(ctx, ws, p.ID, ""); err != nil {
		t.Fatal(err)
	}
	src, _, _, err := svc.DatabaseSession(ws, p.ID, "postgres")
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{"CREATE DATABASE empty_b", "CREATE DATABASE other_db",
		"CREATE TABLE marker (label text)", "INSERT INTO marker VALUES ('A')"} {
		if _, err := src.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	return svc, p, src
}

func TestRestorePreviewPostgres(t *testing.T) {
	svc, p, src := isolatedRestorePostgres(t)
	ctx, ws, dir := t.Context(), directDatabaseWorkspaceID, t.TempDir()
	path := filepath.Join(dir, "same.tfbackup")
	backup := func(label string) DatabaseBackupManifest {
		result, err := svc.CreateDatabaseBackup(ctx, ws, p.ID, DatabaseBackupInput{
			Path: path, Note: label, Overwrite: label == "B",
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return result.Manifest
	}
	input := DatabaseRestoreInput{Path: path, Database: "empty_b"}
	preview := func(want DatabaseBackupManifest) DatabaseRestorePreview {
		next, err := svc.PreviewDatabaseRestore(ctx, ws, p.ID, input)
		if err != nil || !next.Ready || next.Database != input.Database || next.PreviewToken == "" ||
			next.Manifest.Files[0] != want.Files[0] || next.Manifest.Note != want.Note {
			t.Fatalf("preview mismatch: %+v, %v", next, err)
		}
		input.PreviewToken = next.PreviewToken
		return next
	}
	reject := func(reason string, changed DatabaseRestoreInput) {
		t.Helper()
		if _, err := svc.RestoreDatabaseBackup(ctx, ws, p.ID, changed); err == nil || !strings.Contains(err.Error(), "重新预览") {
			t.Fatalf("expected stale preview rejection for %s, got %v", reason, err)
		}
		t.Log("rejected", reason)
	}
	a := backup("A")
	if verified, err := svc.VerifyDatabaseBackup(ctx, path); err != nil || verified.Version != 1 || verified.Files[0] != a.Files[0] {
		t.Fatalf("legacy backup verification: %v", err)
	}
	preview(a)
	if _, err := src.ExecContext(ctx, "UPDATE marker SET label='B'"); err != nil {
		t.Fatal(err)
	}
	b := backup("B")
	if a.Files[0].SHA256 == b.Files[0].SHA256 {
		t.Fatal("expected different payloads")
	}
	reject("same path, different valid archive", input)
	preview(b)
	changed := input
	changed.PreviewToken = ""
	reject("missing preview", changed)
	changed = input
	changed.Database = "other_db"
	reject("other target", changed)
	changed = input
	var err error
	changed.ToolPath, err = exec.LookPath("pg_restore")
	if err != nil {
		t.Fatal(err)
	}
	reject("different tool selection", changed)
	if _, err := svc.OpenDatabaseConnection(ctx, ws, p.ID, ""); err != nil {
		t.Fatal(err)
	}
	reject("reconnected profile", input)
	confirmed := preview(b)
	if *testRestorePanel != "" {
		fixture := filepath.Join(dir, "panel.json")
		output := filepath.Join(dir, "request.json")
		if err := writeDatabaseBackupJSON(fixture, map[string]any{
			"workspace": ws, "profile": p.ID, "path": path, "manifest": b, "preview": confirmed, "output": output,
		}); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("node", "--test", "../../frontend/tests/database-backup-panel.test.cjs")
		cmd.Env = append(os.Environ(), "NODE_PATH="+*testRestorePanel, "TERMFERRY_PANEL_FIXTURE="+fixture)
		if log, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("panel: %v %s", err, log)
		}
		raw, err := os.ReadFile(output)
		if err != nil {
			t.Fatal(err)
		}
		var request DatabaseRestoreInput
		if err := json.Unmarshal(raw, &request); err != nil || request != input {
			t.Fatalf("panel did not submit the confirmed preview: %v", err)
		}
		input = request
		t.Log("confirmed panel path, target, tool and SHA-256 match the submitted preview")
	}
	target, _, _, err := svc.DatabaseSession(ws, p.ID, input.Database)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkEmptyDatabase(ctx, target, DatabasePostgres); err != nil {
		t.Fatal(err)
	}
	result, err := svc.RestoreDatabaseBackup(ctx, ws, p.ID, input)
	if err != nil || !result.Verified || result.Database != input.Database || result.Manifest.Files[0] != b.Files[0] {
		t.Fatalf("restored wrong backup: %+v, %v", result, err)
	}
	var labels string
	if err := target.QueryRowContext(ctx, "SELECT string_agg(label, ',') FROM marker").Scan(&labels); err != nil || labels != "B" {
		t.Fatalf("restored markers=%q: %v", labels, err)
	}
	t.Logf("verified %s marker=%s SHA256=%s", result.Database, labels, b.Files[0].SHA256)
}

func TestPackedRestorePostgres(t *testing.T) {
	svc, p, src := isolatedRestorePostgres(t)
	ctx, ws := t.Context(), directDatabaseWorkspaceID
	const secret = "临时测试-phrase-923"
	if _, err := src.Exec("INSERT INTO marker SELECT md5(i::text) FROM generate_series(1,20000) i"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "packed.tfbackup")
	backup, err := svc.CreateDatabaseBackup(ctx, ws, p.ID, DatabaseBackupInput{Path: path, CompressionLevel: 6, Passphrase: secret}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.VerifyDatabaseBackupWithPassphrase(ctx, path, secret); err != nil {
		t.Fatal(err)
	}
	input := DatabaseRestoreInput{Path: path, Database: "empty_b", Passphrase: secret}
	preview, err := svc.PreviewDatabaseRestore(ctx, ws, p.ID, input)
	if err != nil || !preview.Ready {
		t.Fatal(err)
	}
	input.PreviewToken = preview.PreviewToken
	dst, _, _, err := svc.DatabaseSession(ws, p.ID, input.Database)
	if err != nil {
		t.Fatal(err)
	}
	reject := func(label string, req DatabaseRestoreInput) {
		t.Helper()
		if _, err := svc.RestoreDatabaseBackup(ctx, ws, p.ID, req); err == nil || strings.Contains(err.Error(), req.Passphrase) || strings.Contains(err.Error(), "重新预览") {
			t.Fatalf("%s: %v", label, err)
		}
		if err := checkEmptyDatabase(ctx, dst, DatabasePostgres); err != nil {
			t.Fatal(err)
		}
		t.Log(label, "rejected before writes")
	}
	wrong := input
	wrong.Passphrase = "wrong-phrase-987"
	reject("wrong passphrase", wrong)
	file := filepath.Join(path, backup.Manifest.Files[0].Name)
	raw, err := os.ReadFile(file)
	if err != nil || len(raw) < 2*65536 {
		t.Fatalf("expected multiple blocks: %d %v", len(raw), err)
	}
	corrupt := bytes.Clone(raw)
	corrupt[len(raw)-18] ^= 1
	for label, data := range map[string][]byte{"tampered": corrupt, "truncated": raw[:len(raw)-1]} {
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
		reject(label, input)
	}
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(path, databaseBackupManifestName)
	original, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	var header encryptedBackupManifest
	if err := json.Unmarshal(original, &header); err != nil || len(header.Ciphertext) == 0 || bytes.Contains(original, []byte("marker")) {
		t.Fatal("expected encrypted manifest", err)
	}
	header.Ciphertext[len(header.Ciphertext)/2] ^= 1
	if err := writeDatabaseBackupJSON(manifest, header); err != nil {
		t.Fatal(err)
	}
	reject("metadata", input)
	if err := os.WriteFile(manifest, original, 0600); err != nil {
		t.Fatal(err)
	}
	result, err := svc.RestoreDatabaseBackup(ctx, ws, p.ID, input)
	if err != nil || !result.Verified {
		t.Fatal(err)
	}
	var rows int
	if err := dst.QueryRow("SELECT count(*) FROM marker").Scan(&rows); err != nil || rows != 20001 {
		t.Fatalf("rows=%d err=%v", rows, err)
	}
	t.Log("restored rows", rows)
	jobs, err := svc.ListDatabaseBackupJobs()
	if err != nil || len(jobs) < 6 {
		t.Fatal(err)
	}
	for _, dir := range []string{path, filepath.Join(svc.dataDir, "database-backup-jobs")} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			if err != nil || bytes.Contains(data, []byte(secret)) || bytes.Contains(data, []byte(wrong.Passphrase)) {
				t.Fatal("secret in archive/history", err)
			}
		}
	}
}
