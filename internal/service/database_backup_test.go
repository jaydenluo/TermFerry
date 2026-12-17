package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
)

type exhaustedBackupDisk struct{}

func TestDatabaseRestoreCopySurvivesInPlaceEdit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "same.tfbackup")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	before := []byte("PGDMP backup B")
	payload := databaseBackupPayloadName(DatabasePostgres)
	payloadPath := filepath.Join(path, payload)
	if err := os.WriteFile(payloadPath, before, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(before))
	manifest := DatabaseBackupManifest{Version: 1, Engine: DatabasePostgres, Files: []DatabaseBackupFile{
		{Name: payload, Size: int64(len(before)), SHA256: digest},
	}}
	if err := writeDatabaseBackupJSON(filepath.Join(path, databaseBackupManifestName), manifest); err != nil {
		t.Fatal(err)
	}
	var snapshot bytes.Buffer
	verified, original, err := openDatabaseBackup(context.Background(), path, &snapshot)
	if err != nil {
		t.Fatal(err)
	}
	defer original.Close()
	if err := os.WriteFile(payloadPath, []byte("PGDMP backup A"), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := io.ReadAll(original)
	if err != nil || bytes.Equal(changed, before) {
		t.Fatalf("expected the open original to change: %q, %v", changed, err)
	}
	if !bytes.Equal(snapshot.Bytes(), before) || verified.Files[0].SHA256 != digest {
		t.Fatalf("snapshot does not match the verified manifest: %q, %+v", &snapshot, verified.Files[0])
	}
	if _, _, err := openDatabaseBackup(context.Background(), path, io.Discard); err == nil {
		t.Fatal("expected a new verification of the modified payload to fail")
	}
}

func (exhaustedBackupDisk) Write(data []byte) (int, error) {
	return min(3, len(data)), syscall.ENOSPC
}

func TestDatabaseBackupWriterTracksDiskFull(t *testing.T) {
	var updated int64
	output := databaseBackupWriter{
		Writer: exhaustedBackupDisk{}, ctx: context.Background(),
		progress: func(bytes int64) { updated = bytes },
	}
	count, err := output.Write([]byte("partially written"))
	if !errors.Is(err, syscall.ENOSPC) || !errors.Is(output.writeErr, syscall.ENOSPC) || count != 3 || output.bytes != 3 || updated != 3 {
		t.Fatalf("short write not tracked: count=%d bytes=%d update=%d err=%v saved=%v", count, output.bytes, updated, err, output.writeErr)
	}
}

func TestDatabaseBackupPublishPreservesPrevious(t *testing.T) {
	dir := t.TempDir()
	dest, draft := filepath.Join(dir, "existing.tfbackup"), filepath.Join(dir, ".draft")
	if err := os.Mkdir(dest, 0o700); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(dest, "important")
	if err := os.WriteFile(oldPath, []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}
	existing, err := os.Lstat(dest)
	if err != nil {
		t.Fatal(err)
	}
	// Force the second rename to fail after moving the existing package.
	if _, err := publishDatabaseBackup(dest, draft, existing); err == nil {
		t.Fatal("published a missing draft")
	}
	content, err := os.ReadFile(oldPath)
	if err != nil || string(content) != "preserve" {
		t.Fatalf("existing package not restored: %q %v", content, err)
	}
}

func TestDatabaseBackupVersionPolicy(t *testing.T) {
	for _, tt := range []struct {
		engine string
		server string
		major  int
		ok     bool
	}{
		{DatabaseMySQL, "8.4.1", 8, true},
		{DatabaseMySQL, "8.4.1", 5, false},
		{DatabasePostgres, "PostgreSQL 18.2", 16, false},
		{DatabasePostgres, "PostgreSQL 16.9", 18, true},
	} {
		err := validateBackupToolVersion(tt.engine, tt.server, databaseNativeTool{major: tt.major})
		if (err == nil) != tt.ok {
			t.Fatalf("version check %+v: %v", tt, err)
		}
	}
}

func TestDatabaseBackupCredentialsStayInPrivateFile(t *testing.T) {
	const secret = "secret:with\\slashes"
	for _, engine := range []string{DatabaseMySQL, DatabasePostgres} {
		dir, err := makeDatabaseBackupDirectory(t.TempDir(), "credentials-")
		if err != nil {
			t.Fatal(err)
		}
		args, env, err := writeNativeDatabaseCredentials(dir, DatabaseProfile{Engine: engine, Database: "archive", Username: "backup"}, secret, 62132, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, value := range append(args, env...) {
			if value == secret {
				t.Fatal("plaintext secret appears in process invocation")
			}
		}
		files, err := os.ReadDir(dir)
		if err != nil || len(files) != 1 {
			t.Fatalf("credential file: %v, %v", files, err)
		}
		file, err := os.Open(filepath.Join(dir, files[0].Name()))
		if err != nil {
			t.Fatal(err)
		}
		info, statErr := file.Stat()
		_, readErr := io.ReadAll(file)
		_ = file.Close()
		if statErr != nil || readErr != nil || runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("credential file permission: %v %v", statErr, readErr)
		}
	}
}
