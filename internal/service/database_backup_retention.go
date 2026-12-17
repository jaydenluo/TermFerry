package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/google/uuid"
)

type DatabaseArchiveIdentity struct {
	Parent    string `json:"parent"`
	Directory string `json:"directory"`
	Manifest  string `json:"manifest"`
	Payload   string `json:"payload"`
	Digest    string `json:"digest"`
}

type DatabaseRetentionReport struct {
	Mode    string   `json:"mode"`
	Value   int      `json:"value"`
	Removed int      `json:"removed"`
	Skipped int      `json:"skipped"`
	Error   string   `json:"error,omitempty"`
	Expired []string `json:"expired,omitempty"` // Preview only. Each deletion is recorded on its original job.
}

func (p DatabaseBackupPreset) validateRetention() error {
	if p.RetentionMode == "" && p.RetentionValue == 0 {
		return nil
	}
	if (p.RetentionMode != "count" && p.RetentionMode != "days") || p.RetentionValue < 1 || p.RetentionValue > 36500 {
		return errors.New("请选择保留份数或天数，范围为 1 到 36500")
	}
	return nil
}

// Renaming a preset or changing its schedule should not orphan backups.
// A different source, selection, snapshot type or destination must never inherit them.
func (r databaseBackupPresetRecord) archiveScope() string {
	i := r.Input
	return fmt.Sprintf("%x", databaseSyncFingerprint([]any{r.ID, r.ProfileID, r.Signature, r.SSH, r.Directory, i.Database, i.Schema, i.Tables, i.StructureOnly}))
}

func rootFileID(root *os.Root, name string) (string, error) {
	var f *os.File
	var err error
	if name == "." || filepath.Ext(name) == ".tfbackup" {
		if info, e := root.Lstat(name); e != nil || !info.IsDir() {
			return "", errors.New("备份目录已变化")
		}
		f, err = root.Open(name)
	} else {
		f, err = readDatabaseBackupFile(root, name)
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	return backupFileID(f)
}

func identifyBackupDraft(path string, m DatabaseBackupManifest) (*DatabaseArchiveIdentity, error) {
	parent, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	dir, err := parent.OpenRoot(filepath.Base(path))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	a := &DatabaseArchiveIdentity{}
	if a.Parent, err = rootFileID(parent, "."); err != nil {
		return nil, err
	}
	if a.Directory, err = rootFileID(dir, "."); err != nil {
		return nil, err
	}
	if a.Manifest, err = rootFileID(dir, databaseBackupManifestName); err != nil {
		return nil, err
	}
	if a.Payload, err = rootFileID(dir, m.Files[0].Name); err != nil {
		return nil, err
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	a.Digest = fmt.Sprintf("%x", sha256.Sum256(append(raw, '\n')))
	return a, nil
}

func (s *Service) retentionPreset(profileID, id string) (databaseBackupPresetRecord, error) {
	records, _, err := s.databaseBackupPresets()
	if err != nil {
		return databaseBackupPresetRecord{}, err
	}
	for _, p := range records {
		if p.ID == id && p.ProfileID == profileID && id != "" && p.RetentionMode != "" {
			return p, p.validateRetention()
		}
	}
	return databaseBackupPresetRecord{}, errBackupPresetsChanged
}

func (p databaseBackupPresetRecord) matchesBackupTarget(target databaseBackupTarget) bool {
	if databaseBackupProfileSignature(target.profile) != p.Signature {
		return false
	}
	if p.SSH == nil {
		return target.profile.ServerID == "" || target.profile.Transport == "local"
	}
	actual, saved := target.workspace.transferTarget, *p.SSH
	actual.Alias, saved.Alias = "", ""
	return actual == saved
}

func (s *Service) PreviewDatabaseBackupRetention(ctx context.Context, workspaceID, profileID, id string) (DatabaseRetentionReport, error) {
	p, err := s.retentionPreset(profileID, id)
	if err != nil {
		return DatabaseRetentionReport{}, err
	}
	target, err := s.databaseBackupTarget(workspaceID, profileID)
	if err != nil {
		return DatabaseRetentionReport{}, err
	}
	if !p.matchesBackupTarget(target) {
		return DatabaseRetentionReport{}, errBackupPresetsChanged
	}
	ctx, cancel := withDatabaseLifetime(ctx, target.lifetime)
	defer cancel()
	report, err := s.sweepDatabaseBackups(ctx, p, nil, time.Now())
	if err != nil {
		return DatabaseRetentionReport{}, err
	}
	if err = s.checkBackupPolicy(p); err != nil {
		return DatabaseRetentionReport{}, err
	}
	return report, ctx.Err()
}

func (p DatabaseBackupPreset) expired(finished, now time.Time, rank int) bool {
	if rank <= 1 {
		return false
	}
	if p.RetentionMode == "count" {
		return rank > p.RetentionValue
	}
	// Local calendar days including today, even across a DST change.
	cutoff := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, 1-p.RetentionValue)
	return finished.Before(cutoff)
}

type retainedArchive struct {
	root            *os.Root
	unlock          func()
	verified        map[string]retainedFile
	missingPayload  bool
	missingManifest bool
}

type retainedFile struct {
	os.FileInfo
	changed int64
}

// An in-place rewrite can preserve both length and modification time.
// Capture the change time from the same handle used to check for readers.
func retainedFileState(root *os.Root, name string) (retainedFile, error) {
	if name == "." {
		info, err := root.Lstat(name)
		return retainedFile{FileInfo: info}, err
	}
	file, err := readDatabaseBackupFile(root, name)
	if err != nil {
		return retainedFile{}, err
	}
	defer file.Close()
	if name != databaseBackupManifestName {
		if err := checkBackupPayloadLock(file); err != nil {
			return retainedFile{}, err
		}
	}
	info, err := file.Stat()
	if err != nil {
		return retainedFile{}, err
	}
	changed, err := backupChangeTime(file)
	return retainedFile{info, changed}, err
}

// Retention can hash many large packages between verifying the newest copy
// and deleting the oldest. Recheck the verified files and directory at each
// deletion without hashing the entire newest payload once per expired job.
func (a *retainedArchive) unchanged(parent *os.Root, j DatabaseBackupJob) bool {
	if !sameBackupID(parent, filepath.Base(j.Path), j.Archive.Directory) {
		return false
	}
	for name, before := range a.verified {
		now, err := retainedFileState(a.root, name)
		if err != nil || !os.SameFile(before.FileInfo, now.FileInfo) || before.changed != now.changed ||
			now.Size() != before.Size() || !now.ModTime().Equal(before.ModTime()) {
			return false
		}
	}
	return true
}

func (a *retainedArchive) close() {
	if a.root != nil {
		a.root.Close()
	}
	a.unlock()
}

func sameBackupID(root *os.Root, name, id string) bool {
	got, err := rootFileID(root, name)
	return err == nil && got == id
}

// Check the physical directory and both files, not just the name or even
// the payload checksum (a manually copied package may be byte-identical).
func openRetainedArchive(ctx context.Context, parent *os.Root, j DatabaseBackupJob, pinned bool) (*retainedArchive, error) {
	unlock := func() {}
	if !pinned {
		var err error
		unlock, err = lockDatabaseBackupPath(j.Path)
		if err != nil {
			return nil, err
		}
	}
	a := &retainedArchive{unlock: unlock, verified: make(map[string]retainedFile, 3)}
	valid := false
	defer func() {
		if !valid {
			a.close()
		}
	}()
	changed := errors.New("备份包已变化或包含其他文件")
	base := filepath.Base(j.Path)
	info, err := parent.Lstat(base)
	if errors.Is(err, os.ErrNotExist) && j.CleanupState == "removing" {
		// The last unlink may have completed before the final history write.
		valid = true
		return a, nil
	}
	if err != nil || !info.IsDir() {
		return nil, changed
	}
	a.root, err = parent.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	if !sameBackupID(a.root, ".", j.Archive.Directory) {
		return nil, changed
	}
	a.verified["."] = retainedFile{FileInfo: info}
	dir, err := a.root.Open(".")
	if err != nil {
		return nil, err
	}
	names, err := dir.Readdirnames(3)
	dir.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	payload := databaseBackupPayloadName(j.Engine)
	a.missingManifest, a.missingPayload = true, true
	for _, n := range names {
		switch n {
		case databaseBackupManifestName:
			a.missingManifest = false
		case payload:
			a.missingPayload = false
		default:
			return nil, changed
		}
		state, err := retainedFileState(a.root, n)
		if err != nil {
			return nil, err
		}
		a.verified[n] = state
	}
	if !a.missingManifest {
		f, err := readDatabaseBackupFile(a.root, databaseBackupManifestName)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		id, err := backupFileID(f)
		if err != nil || id != j.Archive.Manifest {
			return nil, changed
		}
		raw, err := io.ReadAll(io.LimitReader(f, databaseBackupManifestMax+1))
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(raw)) != j.Archive.Digest {
			return nil, changed
		}
	}
	if a.missingPayload {
		if j.CleanupState != "removing" {
			return nil, changed
		}
	} else {
		if a.missingManifest || !sameBackupID(a.root, payload, j.Archive.Payload) {
			return nil, changed
		}
		m, f, err := openDatabaseBackupRoot(ctx, a.root, nil, "")
		if err != nil {
			return nil, err
		}
		f.Close()
		if m.Engine != j.Engine || m.Database != j.Database {
			return nil, changed
		}
	}
	valid = true
	return a, nil
}

// A nil trigger is a read-only preview. Never use client-supplied paths or
// a previous preview as authority to delete an archive.
func (s *Service) sweepDatabaseBackups(ctx context.Context, p databaseBackupPresetRecord, trigger *DatabaseBackupJob, now time.Time) (DatabaseRetentionReport, error) {
	out := DatabaseRetentionReport{Mode: p.RetentionMode, Value: p.RetentionValue}
	if err := p.validateRetention(); err != nil || p.RetentionMode == "" {
		return out, err
	}
	parent, err := os.OpenRoot(p.Directory)
	if err != nil {
		return out, err
	}
	defer parent.Close()
	parentID, err := rootFileID(parent, ".")
	if err != nil {
		return out, err
	}
	jobs, err := s.ListDatabaseBackupJobs()
	if err != nil {
		return out, err
	}
	sort.Slice(jobs, func(i, j int) bool {
		if jobs[i].FinishedAt.Equal(jobs[j].FinishedAt) {
			return jobs[i].ID > jobs[j].ID
		}
		return jobs[i].FinishedAt.After(jobs[j].FinishedAt)
	})
	scope := p.archiveScope()
	// A partial directory has no payload to verify. Resume only when the
	// journal points to a confirmed backup from this same preset and folder.
	confirmed := make(map[string]bool)
	eligible := jobs[:0]
	for _, j := range jobs {
		if j.PresetID == p.ID && j.ProfileID == p.ProfileID && j.ArchiveScope == scope && j.Archive != nil && j.Archive.Parent == parentID &&
			j.Kind == "backup" && j.Status == "succeeded" && j.Stage == "done" && j.PartialPath == "" && !j.FinishedAt.IsZero() &&
			filepath.Dir(j.Path) == p.Directory && filepath.Clean(j.Path) == j.Path && filepath.Ext(j.Path) == ".tfbackup" && uuid.Validate(j.ID) == nil {
			if confirmed[j.ID] {
				return out, errors.New("备份记录重复，已停止清理")
			}
			confirmed[j.ID] = true
			eligible = append(eligible, j)
		}
	}
	rank := 0
	var newest *retainedArchive
	for _, j := range eligible {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if j.CleanupState != "" && j.CleanupState != "removing" {
			continue
		}
		if j.CleanupState == "removing" && (j.CleanupBy == j.ID || !confirmed[j.CleanupBy]) {
			out.Skipped++
			continue
		}
		if trigger != nil && rank == 0 && j.ID != trigger.ID {
			return out, errors.New("最新备份记录已变化，已停止清理")
		}
		pinned := trigger != nil && j.ID == trigger.ID
		if pinned && (j.Path != trigger.Path || trigger.Archive == nil || *j.Archive != *trigger.Archive || j.CleanupState != "") {
			return out, errors.New("新备份记录不匹配")
		}
		a, err := openRetainedArchive(ctx, parent, j, pinned)
		if err != nil {
			if trigger != nil && rank == 0 {
				return out, err
			}
			out.Skipped++
			continue
		}
		if a.root == nil {
			// Only reconcile an interrupted deletion on an actual run. There
			// is nothing to delete or charge to the new trigger.
			if trigger != nil {
				err = s.finishBackupRemoval(j)
			}
			a.close()
			if err != nil {
				return out, err
			}
			continue
		}
		if !a.missingPayload {
			rank++
		}
		if rank == 1 && !a.missingPayload {
			// Pin the newest verified archive through the entire sweep.
			newest = a
			defer a.close()
			continue
		}
		if !a.missingPayload && !p.expired(j.FinishedAt, now, rank) {
			a.close()
			continue
		}
		if trigger == nil {
			out.Expired = append(out.Expired, j.Path)
			a.close()
			continue
		}
		err = s.retireDatabaseBackup(ctx, p, parent, a, newest, j, *trigger)
		a.close()
		if err != nil {
			return out, fmt.Errorf("%s: %w", j.Path, err)
		}
		out.Removed++
	}
	return out, ctx.Err()
}

func (s *Service) checkBackupPolicy(p databaseBackupPresetRecord) error {
	current, err := s.retentionPreset(p.ProfileID, p.ID)
	if err != nil {
		return err
	}
	if current.archiveScope() != p.archiveScope() || current.RetentionMode != p.RetentionMode || current.RetentionValue != p.RetentionValue {
		return errBackupPresetsChanged
	}

	return nil
}

func (s *Service) finishBackupRemoval(j DatabaseBackupJob) error {
	j.CleanupState, j.CleanupAt = "removed", time.Now().UTC().Format(time.RFC3339Nano)
	return s.saveDatabaseBackupJob(j)
}

func (s *Service) retireDatabaseBackup(ctx context.Context, p databaseBackupPresetRecord, parent *os.Root, a, newest *retainedArchive, j, trigger DatabaseBackupJob) error {
	s.databaseBackupPresetMu.Lock()
	defer s.databaseBackupPresetMu.Unlock()
	if err := s.checkBackupPolicy(p); err != nil {
		return err
	}
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		// An open Root remains usable after the configured folder is moved.
		current, err := os.OpenRoot(p.Directory)
		if err != nil {
			return err
		}
		defer current.Close()
		if !sameBackupID(current, ".", j.Archive.Parent) || !newest.unchanged(current, trigger) || !a.unchanged(current, j) {
			return errors.New("备份路径或文件已变化，已停止清理")
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	// Journal before the first unlink. Only these two original files can be
	// removed, so an unexpected file is safe even after an interrupted run.
	j.CleanupState, j.CleanupBy = "removing", trigger.ID
	if err := s.saveDatabaseBackupJob(j); err != nil {
		return err
	}
	if err := check(); err != nil {
		return err
	}
	if !a.missingPayload {
		name := databaseBackupPayloadName(j.Engine)
		if !sameBackupID(a.root, name, j.Archive.Payload) {
			return errors.New("备份文件已变化")
		}
		if err := a.root.Remove(name); err != nil {
			return err
		}
	}
	// Windows cannot unlink the manifest while our lock handle is open.
	// Once the payload is gone, no new reader can use this archive.
	a.unlock()
	if !a.missingManifest {
		if !sameBackupID(a.root, databaseBackupManifestName, j.Archive.Manifest) {
			return errors.New("备份清单已变化")
		}
		if err := a.root.Remove(databaseBackupManifestName); err != nil {
			return err
		}
	}
	a.root.Close()
	a.root = nil
	if !sameBackupID(parent, filepath.Base(j.Path), j.Archive.Directory) {
		return errors.New("备份目录已变化")
	}
	if err := parent.Remove(filepath.Base(j.Path)); err != nil {
		return err
	}
	return s.finishBackupRemoval(j)
}
