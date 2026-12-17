package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

func TestRestorePassphraseIsInputOnly(t *testing.T) {
	var in DatabaseRestoreInput
	if err := json.Unmarshal([]byte(`{"path":"a.tfbackup","passphrase":"sensitive"}`), &in); err != nil || in.Passphrase != "sensitive" {
		t.Fatal("restore binding lost the passphrase", err)
	}
	raw, err := json.Marshal(in)
	if err != nil || bytes.Contains(raw, []byte("sensitive")) || !bytes.Contains(raw, []byte("a.tfbackup")) {
		t.Fatal("serialized restore request must omit the passphrase", err)
	}
}

func TestSQLiteArchiveCompatibility(t *testing.T) {
	s, p := retentionFixture(t)
	ctx := t.Context()
	for _, level := range []int{0, 6} {
		t.Run(fmt.Sprint(level), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "local.tfbackup")
			backup, err := s.CreateDatabaseBackup(ctx, directDatabaseWorkspaceID, p.ProfileID,
				DatabaseBackupInput{Path: path, CompressionLevel: level}, nil)
			if err != nil {
				t.Fatal(err)
			}
			m, err := s.VerifyDatabaseBackup(ctx, path)
			if err != nil || m.Salt != "" || m.CompressionLevel != level || m.Files[0] != backup.Manifest.Files[0] ||
				(level == 0 && m.Version != 1) || (level != 0 && m.Version != 2) {
				t.Fatalf("unexpected unencrypted archive v%d at level %d: %v", m.Version, level, err)
			}
			dst := filepath.Join(dir, "copy.sqlite3")
			if err := s.RestoreSQLiteBackup(ctx, path, "", m.Files[0].SHA256, dst); err != nil {
				t.Fatal(err)
			}
			checkSQLiteArchive(t, dst)
		})
	}
}

func TestSQLiteLegacyEncryptedArchive(t *testing.T) {
	// Reproduce the old v2 layout from a real SQLite online snapshot.
	// Its cleartext manifest had a GCM tag over the SHA-256 of the metadata.
	s, p := retentionFixture(t)
	ctx := t.Context()
	path := filepath.Join(p.Directory, "v2.tfbackup")
	result, err := s.CreateDatabaseBackup(ctx, directDatabaseWorkspaceID, p.ProfileID, DatabaseBackupInput{Path: path}, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := result.Manifest
	payload := filepath.Join(path, m.Files[0].Name)
	plain, err := os.ReadFile(payload)
	if err != nil || len(plain) > backupBlockSize {
		t.Fatal("expected a single block", err)
	}
	const secret = "legacy-fixture"
	var salt [16]byte
	rand.Read(salt[:])
	m.Version, m.Salt, m.PlainSize = 2, hex.EncodeToString(salt[:]), int64(len(plain))
	aead, err := backupCipher(secret, m.Salt)
	if err != nil {
		t.Fatal(err)
	}
	data := aead.Seal(nil, backupNonce(1), plain, nil)
	hash := sha256.Sum256(data)
	m.Files[0].Size, m.Files[0].SHA256 = int64(len(data)), hex.EncodeToString(hash[:])
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(raw)
	m.Seal = hex.EncodeToString(aead.Seal(nil, backupNonce(0), nil, digest[:]))
	if err := os.WriteFile(payload, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := writeDatabaseBackupJSON(filepath.Join(path, databaseBackupManifestName), m); err != nil {
		t.Fatal(err)
	}
	if _, err := s.VerifyDatabaseBackupWithPassphrase(ctx, path, secret); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(p.Directory, "restored.sqlite3")
	if err := s.RestoreSQLiteBackup(ctx, path, secret, m.Files[0].SHA256, dst); err != nil {
		t.Fatal(err)
	}
	checkSQLiteArchive(t, dst)
}

func TestSQLiteArchiveOptionsAndCancel(t *testing.T) {
	s, p := retentionFixture(t)
	const ws = directDatabaseWorkspaceID
	ctx := t.Context()
	input := DatabaseBackupInput{Path: filepath.Join(p.Directory, "sample.tfbackup"), CompressionLevel: 10}
	if _, err := s.CreateDatabaseBackup(ctx, ws, p.ProfileID, input, nil); err == nil {
		t.Fatal("invalid compression level accepted")
	}
	const secret = "  口令/opaque-095  "
	input.Note = "private-inventory-description"
	input.Passphrase = secret
	input.CompressionLevel = 0
	raw, err := json.Marshal(input)
	if err != nil || bytes.Contains(raw, []byte(secret)) {
		t.Fatal("preset input exposes secret", err)
	}
	p.Input = input
	if _, err := s.SaveDatabaseBackupPreset(ws, p); err == nil {
		t.Fatal("passphrase preset accepted")
	}
	first, err := s.CreateDatabaseBackup(ctx, ws, p.ProfileID, input, nil)
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(input.Path, databaseBackupManifestName)
	originalManifest, err := os.ReadFile(manifestPath)
	if err != nil || bytes.Contains(originalManifest, []byte(secret)) ||
		bytes.Contains(originalManifest, []byte(input.Note)) || bytes.Contains(originalManifest, []byte("inventory")) {
		t.Fatal("encrypted manifest leaked plaintext", err)
	}
	jobs, err := s.ListDatabaseBackupJobs()
	if err != nil || len(jobs) == 0 || jobs[0].Note != "" {
		t.Fatal("encrypted note in backup history", err)
	}
	if _, err := s.VerifyDatabaseBackup(ctx, input.Path); err == nil {
		t.Fatal("missing password accepted")
	}
	destination := filepath.Join(p.Directory, "restored.sqlite3")
	restore := func(key, digest string) error {
		return s.RestoreSQLiteBackup(ctx, input.Path, key, digest, destination)
	}
	if restore("bad", first.Manifest.Files[0].SHA256) == nil || restore(secret, "stale") == nil {
		t.Fatal("invalid restore accepted")
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatal("target created")
	}
	// Exercise the file restore path as well as native database restores.
	// A failed check must leave neither the destination nor a plaintext draft.
	record := first.Manifest.Files[0]
	for _, data := range [][]byte{append(bytes.Clone(originalManifest), ' '), originalManifest[:len(originalManifest)/2]} {
		if err := os.WriteFile(manifestPath, data, 0600); err != nil {
			t.Fatal(err)
		}
		if restore(secret, record.SHA256) == nil {
			t.Fatal("corrupt manifest accepted")
		}
		if _, err := os.Lstat(destination); !os.IsNotExist(err) {
			t.Fatal("corrupt manifest created target")
		}
	}
	if err := os.WriteFile(manifestPath, originalManifest, 0600); err != nil {
		t.Fatal(err)
	}
	payload := filepath.Join(input.Path, record.Name)
	original, err := os.ReadFile(payload)
	if err != nil {
		t.Fatal(err)
	}
	tampered := bytes.Clone(original)
	tampered[len(tampered)-1] ^= 1
	for label, data := range map[string][]byte{"tampered": tampered, "truncated": original[:len(original)-1]} {
		if err := os.WriteFile(payload, data, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.VerifyDatabaseBackupWithPassphrase(ctx, input.Path, secret); err == nil {
			t.Fatalf("%s archive passed verification", label)
		}
		if restore(secret, record.SHA256) == nil {
			t.Fatalf("%s archive restored", label)
		}
		if _, err := os.Lstat(destination); !os.IsNotExist(err) {
			t.Fatalf("%s archive created destination", label)
		}
		if files, err := filepath.Glob(filepath.Join(p.Directory, ".termferry-restore-*")); err != nil || len(files) != 0 {
			t.Fatalf("%s archive left a restore draft: %v %v", label, files, err)
		}
	}
	if err := os.WriteFile(payload, original, 0600); err != nil {
		t.Fatal(err)
	}
	input.Overwrite = true
	input.CompressionLevel = 6
	for _, stage := range []string{"packing", "validating", "publishing"} {
		cancelCtx, cancel := context.WithCancel(ctx)
		_, err := s.CreateDatabaseBackup(cancelCtx, ws, p.ProfileID, input, func(progress DatabaseBackupProgress) {
			if progress.Stage == stage {
				cancel()
			}
		})
		cancel()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel %s: %v", stage, err)
		}
		actual, err := s.VerifyDatabaseBackupWithPassphrase(ctx, input.Path, secret)
		if err != nil || actual.Note != input.Note || actual.Files[0] != first.Manifest.Files[0] || actual.Seal != first.Manifest.Seal {
			t.Fatal(stage, err)
		}
		t.Log("original verified after cancellation during", stage)
	}
	if err := restore(secret, first.Manifest.Files[0].SHA256); err != nil {
		t.Fatal(err)
	}
	if err := restore(secret, first.Manifest.Files[0].SHA256); err == nil {
		t.Fatal("overwrote existing destination")
	}
	checkSQLiteArchive(t, destination)
	p.Input = DatabaseBackupInput{CompressionLevel: 6}
	p.RetentionMode, p.RetentionValue = "count", 1
	p = saveRetention(t, s, p)
	old := retentionBackup(t, s, p)
	next := retentionBackup(t, s, p)
	assertExpired(t, old)
	assertArchives(t, s, next)
}

func checkSQLiteArchive(t *testing.T, path string) {
	t.Helper()
	db, err := openSQLiteDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var id int
	if err := db.QueryRow("SELECT id FROM inventory").Scan(&id); err != nil || id != 1 {
		t.Fatalf("inventory %d: %v", id, err)
	}
}

// Run alone with TERMFERRY_ARCHIVE_LARGE=1 to compare levels on the same
// real SQLite source and sample Go heap throughout create, verify and restore.
func TestLargeSQLiteArchive(t *testing.T) {
	if os.Getenv("TERMFERRY_ARCHIVE_LARGE") != "1" {
		t.Skip("opt-in disk and memory benchmark")
	}
	s, p := retentionFixture(t)
	const ws = directDatabaseWorkspaceID
	src, _, _, err := s.DatabaseSession(ws, p.ProfileID, "main")
	if err != nil {
		t.Fatal(err)
	}
	var path string
	var seq int
	var name string
	if err := src.QueryRow("PRAGMA database_list").Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	writer, err := sql.Open("sqlite", sqliteDatabaseURI(path, "rw"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = writer.Exec(`CREATE TABLE samples(val TEXT);
 WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<65536)
 INSERT INTO samples SELECT printf('%08d:%s:%s',i,hex(randomblob(64)),hex(zeroblob(1400))) FROM n`)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	for _, level := range []int{0, 1, 6, 9} {
		t.Run(fmt.Sprint(level), func(t *testing.T) {
			ctx := t.Context()
			input := DatabaseBackupInput{Path: filepath.Join(t.TempDir(), "big.tfbackup"), CompressionLevel: level, Passphrase: "sample-key"}
			runtime.GC()
			var mem runtime.MemStats
			runtime.ReadMemStats(&mem)
			baseline := mem.HeapAlloc
			var peak atomic.Uint64
			peak.Store(baseline)
			go func() {
				ticker := time.NewTicker(5 * time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case <-ticker.C:
						runtime.ReadMemStats(&mem)
						peak.Store(max(peak.Load(), mem.HeapAlloc))
					}
				}
			}()
			started := time.Now()
			result, err := s.CreateDatabaseBackup(ctx, ws, p.ProfileID, input, nil)
			if err != nil {
				t.Fatal(err)
			}
			elapsed := time.Since(started)
			metadata, err := os.Stat(filepath.Join(input.Path, databaseBackupManifestName))
			if err != nil {
				t.Fatal(err)
			}
			m, err := s.VerifyDatabaseBackupWithPassphrase(ctx, input.Path, input.Passphrase)
			if err != nil || m.Files[0] != result.Manifest.Files[0] {
				t.Fatal(err)
			}
			dst := filepath.Join(t.TempDir(), "restored.sqlite3")
			if err := s.RestoreSQLiteBackup(ctx, input.Path, input.Passphrase, m.Files[0].SHA256, dst); err != nil {
				t.Fatal(err)
			}
			checkSQLiteArchive(t, dst)
			db, err := openSQLiteDatabase(dst)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var count int
			if err := db.QueryRow("SELECT count(*) FROM samples").Scan(&count); err != nil || count != 65536 {
				t.Fatal(count, err)
			}
			delta := peak.Load() - baseline
			t.Logf("level=%d source=%d stored=%d total=%d create+validate=%v peakHeapDelta=%d rows=%d",
				level, m.PlainSize, m.Files[0].Size, m.Files[0].Size+metadata.Size(), elapsed, delta, count)
			if delta > 64<<20 {
				t.Fatal("excessive heap use")
			}
		})
	}
}
