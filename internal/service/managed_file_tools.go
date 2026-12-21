package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"termferry/internal/sshx"
)

const managedFileLimit = 4 << 20

type managedPatch struct {
	Offset int    `json:"offset"`
	Before string `json:"before"`
	After  string `json:"after"`
}

type managedFileInput struct {
	Path    string        `json:"path"`
	Content *string       `json:"content,omitempty"`
	Patch   *managedPatch `json:"patch,omitempty"`
}

type managedTransfer struct {
	LocalPath  string `json:"localPath"`
	RemotePath string `json:"remotePath"`
	Delete     bool   `json:"delete,omitempty"`
}

type managedSync struct {
	Direction string            `json:"direction"`
	Files     []managedTransfer `json:"files"`
}

type managedFileState struct {
	Stamp []json.Number `json:"stamp"`
	Hash  string        `json:"sha256"`
}
type managedSnapshot struct {
	Root  []json.Number `json:"root"`
	Files []struct {
		Parent []json.Number `json:"parent"`
		File   *struct {
			managedFileState
			Data []byte `json:"data"`
		} `json:"file"`
	} `json:"files"`
}
type managedEntry struct {
	Path       string            `json:"path"`
	Parent     []json.Number     `json:"parent"`
	Before     *managedFileState `json:"before"`
	Data       *string           `json:"data,omitempty"`
	Hash       string            `json:"hash,omitempty"`
	Executable bool              `json:"executable,omitempty"`
}
type managedBackup struct {
	Directory      string        `json:"backup"`
	Root           []json.Number `json:"rootIdentity"`
	Digest         string        `json:"journalHash,omitempty"`
	ServiceRelease bool          `json:"serviceRelease,omitempty"`
}
type managedPlan struct {
	target   ToolTarget
	entries  []managedEntry
	backup   managedBackup
	preview  ToolChangePreview
	release  *managedRelease
	observed string
}

func managedPath(path string) bool {
	if path == "" || path == "." || !validToolFilePath(path) {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if strings.HasPrefix(part, ".termferry-change-") {
			return false
		}
	}
	return true
}

func validateManagedFile(input managedFileInput) error {
	if !managedPath(input.Path) || (input.Content == nil) == (input.Patch == nil) {
		return ErrToolArguments
	}
	if input.Content != nil && len(*input.Content) > managedFileLimit {
		return ErrToolArguments
	}
	if patch := input.Patch; patch != nil && (patch.Offset < 0 || patch.Before == "" ||
		len(patch.Before)+len(patch.After) > managedFileLimit) {
		return ErrToolArguments
	}
	return nil
}

func validateManagedSync(input managedSync) error {
	if (input.Direction != "upload" && input.Direction != "download") || len(input.Files) == 0 || len(input.Files) > 32 {
		return ErrToolArguments
	}
	paths := make(map[string]bool)
	for _, file := range input.Files {
		destination, source := file.RemotePath, file.LocalPath
		if input.Direction == "download" {
			destination, source = source, destination
		}
		if !managedPath(destination) || paths[destination] || (file.Delete && source != "") || (!file.Delete && !managedPath(source)) {
			return ErrToolArguments
		}
		paths[destination] = true
	}
	return nil
}

func (s *Service) managedFileOperation(ctx context.Context, target ToolTarget, args map[string]any, output any) error {
	var raw []byte
	if target.Kind == ToolLocalDirectoryResource {
		if runtime.GOOS == "windows" {
			return errors.New("managed local transfers require a POSIX filesystem and Python 3")
		}
		root, err := openLocalToolRoot(target.ResourceID)
		if err != nil {
			return err
		}
		defer root.Close()
		anchor, err := root.Open(".")
		if err != nil {
			return err
		}
		defer anchor.Close()
		info, err := anchor.Stat()
		if err != nil || !os.SameFile(info, target.grant.localInfo) {
			return ErrToolDenied
		}
		args["root"] = ""
		payload, err := json.Marshal(args)
		if err != nil {
			return err
		}
		command := exec.CommandContext(ctx, "python3", "-I", "-c", sshx.ManagedFileProgram())
		command.ExtraFiles = []*os.File{anchor}
		command.Stdin = bytes.NewReader(payload)
		raw, err = command.Output()
		if err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return fmt.Errorf("local file operation: %w: %s", err, strings.TrimSpace(string(exit.Stderr)))
			}
			return err
		}
	} else {
		if target.ResourceID == "/" {
			return ErrToolDenied
		}
		args["root"] = target.ResourceID
		payload, err := json.Marshal(args)
		if err != nil {
			return err
		}
		var truncated bool
		timeout := 8 * time.Second
		if enabled, _ := args["serviceRelease"].(bool); enabled {
			timeout = 24 * time.Second
		}
		raw, truncated, err = s.runDiagnosticInput(ctx, target.workspace.conn, sshx.ManagedFileCommand(), 6<<20, bytes.NewReader(payload), timeout)
		if err != nil {
			return err
		}
		if truncated {
			return errors.New("managed file response exceeds limit")
		}
	}
	return json.Unmarshal(raw, output)
}

func (s *Service) managedSnapshot(ctx context.Context, target ToolTarget, paths []string) (managedSnapshot, error) {
	var snapshot managedSnapshot
	err := s.managedFileOperation(ctx, target, map[string]any{"operation": "snapshot", "paths": paths}, &snapshot)
	if err != nil {
		return snapshot, err
	}
	if len(snapshot.Files) != len(paths) || len(snapshot.Root) != 2 {
		return snapshot, errors.New("invalid file snapshot")
	}
	for _, entry := range snapshot.Files {
		if len(entry.Parent) != 2 || entry.File != nil && (len(entry.File.Stamp) != 8 || managedChecksum(entry.File.Data) != entry.File.Hash) {
			return snapshot, errors.New("invalid file snapshot metadata or checksum")
		}
	}
	return snapshot, err
}

func managedChecksum(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func setManagedData(entry *managedEntry, data []byte) {
	encoded := base64.StdEncoding.EncodeToString(data)
	entry.Data = &encoded
	entry.Hash = managedChecksum(data)
}

func managedPreview(target ToolTarget, snapshot managedSnapshot, entries []managedEntry, source *managedSnapshot, direction, diff string, deletes bool) (managedPlan, error) {
	// Include identities, original contents, the exact staged bytes and source
	// state so modifications during approval invalidate the whole operation.
	version, err := json.Marshal([]any{snapshot, entries, source})
	if err != nil {
		return managedPlan{}, err
	}
	risk := "medium"
	if deletes {
		risk = "high"
	}
	return managedPlan{target: target, entries: entries, backup: managedBackup{Root: snapshot.Root},
		preview: ToolChangePreview{Version: managedChecksum(version), Difference: diff, Risk: risk,
			Impact: direction, Verification: "Verify destination SHA-256 or confirmed deletion for each file.",
			Recovery: "Restore only files changed by this operation from the verified backup."}}, nil
}

func (s *Service) editManagedFile(ctx context.Context, target ToolTarget, input managedFileInput) (managedPlan, error) {
	snapshot, err := s.managedSnapshot(ctx, target, []string{input.Path})
	if err != nil {
		return managedPlan{}, err
	}
	file := snapshot.Files[0]
	entry := managedEntry{Path: input.Path, Parent: file.Parent}
	var old []byte
	if file.File != nil {
		entry.Before = &file.File.managedFileState
		old = file.File.Data
	}
	var data []byte
	var diff string
	if patch := input.Patch; patch != nil {
		if file.File == nil || patch.Offset > len(old) || !bytes.HasPrefix(old[patch.Offset:], []byte(patch.Before)) {
			return managedPlan{}, errors.New("exact patch did not match the original bytes")
		}
		data = bytes.Join([][]byte{old[:patch.Offset], []byte(patch.After), old[patch.Offset+len(patch.Before):]}, nil)
		diff = fmt.Sprintf("%s at byte %d\n- %s\n+ %s", input.Path, patch.Offset, managedExcerpt([]byte(patch.Before)), managedExcerpt([]byte(patch.After)))
	} else {
		data = []byte(*input.Content)
		diff = fmt.Sprintf("%s\n- %s\n+ %s", input.Path, managedExcerpt(old), managedExcerpt(data))
	}
	if len(data) > managedFileLimit {
		return managedPlan{}, ErrToolArguments
	}
	setManagedData(&entry, data)
	diff += fmt.Sprintf("\nSHA-256 %s → %s", managedChecksum(old), entry.Hash)
	return managedPreview(target, snapshot, []managedEntry{entry}, nil, "Write remote file. No deletion.", diff, false)
}

func managedExcerpt(data []byte) string {
	if !utf8.Valid(data) || bytes.ContainsRune(data, 0) {
		return fmt.Sprintf("binary, %d bytes", len(data))
	}
	if len(data) <= 2048 {
		return fmt.Sprintf("%q", string(data))
	}
	end := 2048
	for !utf8.RuneStart(data[end]) {
		end--
	}
	return fmt.Sprintf("%q … (%d bytes total)", string(data[:end]), len(data))
}

func (s *Service) planManagedSync(ctx context.Context, target ToolTarget, input managedSync) (managedPlan, error) {
	source, destination := *target.peer, target
	direction := "Local → remote"
	if input.Direction == "download" {
		source, destination = destination, source
		direction = "Remote → local"
	}
	var sourcePaths []string
	destPaths := make([]string, 0, len(input.Files))
	for _, file := range input.Files {
		from, to := file.LocalPath, file.RemotePath
		if input.Direction == "download" {
			from, to = to, from
		}
		if !file.Delete && !(target.releaseBuild != nil && input.Direction == "upload" && file.LocalPath == target.releaseBuild.outputPath) {
			sourcePaths = append(sourcePaths, from)
		}
		destPaths = append(destPaths, to)
	}
	sourcePaths = append([]string{}, sourcePaths...)
	from, err := s.managedSnapshot(ctx, source, sourcePaths)
	if err != nil {
		return managedPlan{}, err
	}
	if target.releaseBuild != nil && input.Direction == "upload" {
		total := len(target.releaseBuild.data)
		for _, entry := range from.Files {
			if entry.File != nil {
				total += len(entry.File.Data)
			}
		}
		if total > managedFileLimit {
			return managedPlan{}, errors.New("release artifacts exceed 4 MiB")
		}
		// The artifact path may coincide with a source path (the existing Go
		// recipe uses main.go). Re-check the original source snapshot separately
		// and never read a user-provided output file as the artifact.
		sourceSnapshot, err := s.managedSnapshot(ctx, source, target.releaseBuild.sourcePaths)
		if err != nil || len(sourceSnapshot.Files) != len(target.releaseBuild.sourcePaths) {
			return managedPlan{}, ErrToolDenied
		}
		for i, path := range target.releaseBuild.sourcePaths {
			file := sourceSnapshot.Files[i].File
			if file == nil || file.Hash != target.releaseBuild.sourceHashes[path] {
				return managedPlan{}, ErrToolDenied
			}
		}
	}
	to, err := s.managedSnapshot(ctx, destination, destPaths)
	if err != nil {
		return managedPlan{}, err
	}
	var diff strings.Builder
	entries := make([]managedEntry, 0, len(destPaths))
	sourceIndex, deletes := 0, false
	for index, requested := range input.Files {
		file := to.Files[index]
		entry := managedEntry{Path: destPaths[index], Parent: file.Parent}
		oldHash := "absent"
		if file.File != nil {
			entry.Before = &file.File.managedFileState
			oldHash = entry.Before.Hash
		}
		if requested.Delete {
			if entry.Before == nil {
				continue
			}
			deletes = true
			fmt.Fprintf(&diff, "DELETE %q (%s)\n", entry.Path, oldHash)
		} else {
			var data []byte
			var sourceHash, path string
			built := target.releaseBuild != nil && input.Direction == "upload" && requested.LocalPath == target.releaseBuild.outputPath
			if built {
				if managedChecksum(target.releaseBuild.data) != target.releaseBuild.hash {
					return managedPlan{}, ErrToolDenied
				}
				data, sourceHash, path = target.releaseBuild.data, target.releaseBuild.hash, "built artifact"
				if target.releaseBuild.recipe == goReleaseRecipe && entry.Before != nil {
					mode, err := entry.Before.Stamp[3].Int64()
					if err != nil || mode&0100 == 0 {
						return managedPlan{}, ErrToolDenied
					}
				}
			} else {
				if sourceIndex >= len(from.Files) || from.Files[sourceIndex].File == nil {
					return managedPlan{}, errors.New("source file missing or transfer checksum mismatch")
				}
				sourceFile := from.Files[sourceIndex].File
				if managedChecksum(sourceFile.Data) != sourceFile.Hash {
					return managedPlan{}, errors.New("source file missing or transfer checksum mismatch")
				}
				data, sourceHash, path = sourceFile.Data, sourceFile.Hash, sourcePaths[sourceIndex]
				sourceIndex++
			}
			if sourceHash == oldHash {
				continue
			}
			setManagedData(&entry, data)
			entry.Executable = built && target.releaseBuild.recipe == goReleaseRecipe
			if !built {
				mode, err := from.Files[sourceIndex-1].File.Stamp[3].Int64()
				if err != nil {
					return managedPlan{}, err
				}
				entry.Executable = mode&0100 != 0
			}
			fmt.Fprintf(&diff, "COPY %q → %q (%s → %s, %d bytes)\n", path, entry.Path, oldHash, entry.Hash, len(data))
		}
		entries = append(entries, entry)
	}
	if !deletes {
		direction += ". No deletion."
	} else {
		direction += ". Explicitly listed destination files will be deleted."
	}
	if len(entries) == 0 {
		diff.WriteString("Selected files already match.")
	}
	return managedPreview(destination, to, entries, &from, direction, diff.String(), deletes)
}

func registerManagedFiles[P any](s *Service, name, peer string, permission ToolPermission, validate func(P) error, plan func(context.Context, ToolTarget, P) (managedPlan, error), destination func(ToolTarget, P) ToolTarget) error {
	readPlan := func(ctx context.Context, target ToolTarget, raw json.RawMessage) (managedPlan, error) {
		var input P
		if err := json.Unmarshal(raw, &input); err != nil {
			return managedPlan{}, err
		}
		return plan(ctx, target, input)
	}
	run := func(ctx context.Context, target ToolTarget, raw json.RawMessage, operation, receipt string) error {
		var input P
		var backup managedBackup
		if json.Unmarshal(raw, &input) != nil || json.Unmarshal([]byte(receipt), &backup) != nil {
			return ErrToolArguments
		}
		return s.runManagedBackup(ctx, destination(target, input), backup, operation, nil, nil)
	}
	execute := func(ctx context.Context, target ToolTarget, input P) (ToolOutput, error) {
		if name == "files.release" {
			if err := s.checkOpsReleaseBackup(target); err != nil {
				return ToolOutput{}, err
			}
		}
		var backup managedBackup
		if err := json.Unmarshal([]byte(target.changeBackup), &backup); err != nil {
			return ToolOutput{}, err
		}
		if err := s.runManagedBackup(ctx, destination(target, input), backup, "apply", nil, nil); err != nil {
			return ToolOutput{}, err
		}
		return ToolOutput{Content: map[string]any{"backup": backup.Directory, "serverId": target.ServerID, "verified": true}}, nil
	}
	if err := registerPairedTool(s, name, ToolDirectoryResource, peer, permission, validate, execute); err != nil {
		return err
	}
	return s.configureToolChange(name, toolChangePolicy{
		inspect: func(ctx context.Context, target ToolTarget, raw json.RawMessage) (ToolChangePreview, error) {
			change, err := readPlan(ctx, target, raw)
			return change.preview, err
		},
		backup: func(ctx context.Context, target ToolTarget, raw json.RawMessage, version string) (string, error) {
			change, err := readPlan(ctx, target, raw)
			if err != nil || change.preview.Version != version {
				return "", errors.New("file version changed before backup")
			}
			if change.backup.Directory == "" {
				change.backup.Directory = ".termferry-change-" + uuid.NewString()
			}
			var response struct {
				Digest string `json:"journalHash"`
			}
			err = s.runManagedBackup(ctx, change.target, change.backup, "backup", &change, &response)
			if err != nil {
				return "", err
			}
			if len(response.Digest) != 64 {
				return "", errors.New("backup journal checksum missing")
			}
			change.backup.Digest = response.Digest
			receipt, err := json.Marshal(change.backup)
			return string(receipt), err
		},
		verifyBackup: func(ctx context.Context, target ToolTarget, raw json.RawMessage, _, receipt string) error {
			return run(ctx, target, raw, "verify_backup", receipt)
		},
		reconcile: func(ctx context.Context, target ToolTarget, raw json.RawMessage) (any, error) {
			if target.changeBackup == "" {
				return nil, ErrToolRecoveryRequired
			}
			if err := run(ctx, target, raw, "inspect_applied", target.changeBackup); err != nil {
				return nil, err
			}
			return map[string]string{"result": "verified"}, nil
		},
		verify: func(ctx context.Context, target ToolTarget, raw json.RawMessage) error {
			return run(ctx, target, raw, "verify", target.changeBackup)
		},
		restore: func(ctx context.Context, target ToolTarget, raw json.RawMessage, receipt string) error {
			return run(ctx, target, raw, "restore", receipt)
		},
		verifyRestored: func(ctx context.Context, target ToolTarget, raw json.RawMessage, _ string) error {
			return run(ctx, target, raw, "verify_restored", target.changeBackup)
		},
	})
}

func (s *Service) runManagedBackup(ctx context.Context, target ToolTarget, backup managedBackup, operation string, change *managedPlan, output any) error {
	args := map[string]any{"operation": operation, "rootIdentity": backup.Root, "backup": backup.Directory, "journalHash": backup.Digest, "serviceRelease": backup.ServiceRelease}
	if operation == "backup" {
		args["entries"] = change.entries
		args["release"] = change.release
		args["observed"] = change.observed
	}
	if output == nil {
		output = &struct{}{}
	}
	return s.managedFileOperation(ctx, target, args, output)
}

func (s *Service) registerManagedFileTools() error {
	syncDestination := func(target ToolTarget, input managedSync) ToolTarget {
		if input.Direction == "download" {
			return *target.peer
		}
		return target
	}
	return errors.Join(
		registerManagedFiles(s, "files.write", "", ToolWrite, validateManagedFile, s.editManagedFile, func(target ToolTarget, _ managedFileInput) ToolTarget { return target }),
		registerManagedFiles(s, "files.sync", ToolLocalDirectoryResource, ToolWrite, validateManagedSync, s.planManagedSync, syncDestination),
		s.registerManagedReleaseTools(),
	)
}
