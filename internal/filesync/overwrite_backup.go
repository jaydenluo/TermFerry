package filesync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"time"

	"github.com/google/uuid"
)

type OverwriteBackup struct {
	Path             string      `json:"path"`
	Bytes            int64       `json:"bytes"`
	Mode             fs.FileMode `json:"mode"`
	Modified         time.Time   `json:"modified"`
	OriginalDigest   string      `json:"originalDigest"`
	UploadedDigest   string      `json:"uploadedDigest"`
	UploadedModified time.Time   `json:"uploadedModified"`
	UploadedMode     fs.FileMode `json:"uploadedMode"`
}

// SaveOverwriteBackup copies the old target into an already-private local file.
func SaveOverwriteBackup(ctx context.Context, target Tree, name, staged string, output *os.File) (OverwriteBackup, error) {
	old, err := checkedPath(target, name, false)
	if err != nil {
		return OverwriteBackup{}, err
	}
	uploaded, err := checkedPath(target, staged, false)
	if err != nil {
		return OverwriteBackup{}, err
	}
	if !old.Mode.IsRegular() || !old.Exists || !uploaded.Mode.IsRegular() || !uploaded.Exists {
		return OverwriteBackup{}, errors.New("备份时文件类型已变更")
	}
	uploadedDigest, err := checkedDigest(ctx, target, staged, uploaded)
	if err != nil {
		return OverwriteBackup{}, err
	}
	input, err := target.Open(name)
	if err != nil {
		return OverwriteBackup{}, err
	}
	hash := sha256.New()
	written, err := io.Copy(progressWriter{ctx, io.MultiWriter(output, hash), func(int64) {}}, input)
	if err := errors.Join(err, input.Close()); err != nil {
		return OverwriteBackup{}, err
	}
	originalDigest := hex.EncodeToString(hash.Sum(nil))
	currentDigest, err := checkedDigest(ctx, target, name, old)
	if err != nil {
		return OverwriteBackup{}, err
	}
	if written != old.Size || currentDigest != originalDigest {
		return OverwriteBackup{}, errors.New("备份期间远程文件已变更")
	}
	return OverwriteBackup{
		Path: name, Bytes: old.Size, Mode: old.Mode.Perm(), Modified: old.Time,
		OriginalDigest: originalDigest, UploadedDigest: uploadedDigest,
		UploadedMode: uploaded.Mode.Perm(), UploadedModified: uploaded.Time,
	}, nil
}

// RestoreOverwriteBackup stages the prior contents and checks that the uploaded version is still current.
func RestoreOverwriteBackup(ctx context.Context, source, target Tree, backup OverwriteBackup) error {
	if !validSyncPath(backup.Path) || backup.Path == "." {
		return errors.New("备份文件路径无效")
	}
	current, err := checkedPath(target, backup.Path, false)
	if err != nil {
		return err
	}
	if !current.Exists || !current.Mode.IsRegular() || !current.Time.Equal(backup.UploadedModified) ||
		current.Mode.Perm() != backup.UploadedMode {
		return errors.New("同步后远程文件已变更，无法恢复此版本")
	}
	digest, err := checkedDigest(ctx, target, backup.Path, current)
	if err != nil {
		return err
	}
	if digest != backup.UploadedDigest {
		return errors.New("同步后远程文件已变更，无法恢复此版本")
	}
	temporary := path.Join(path.Dir(backup.Path), ".termferry-sync-"+uuid.NewString())
	old := stamp{Exists: true, Size: backup.Bytes, Mode: backup.Mode, Time: backup.Modified}
	info, err := source.Lstat("data")
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != backup.Bytes {
		return errors.New("备份文件校验失败")
	}
	if err := streamFile(ctx, source, target, "data", temporary, old, func(int64) {}); err != nil {
		return err
	}
	defer target.Remove(temporary)
	restoredDigest, err := digestFile(ctx, target, temporary, backup.Bytes)
	if err != nil {
		return err
	}
	if restoredDigest != backup.OriginalDigest {
		return errors.New("备份文件校验失败")
	}
	if err := target.SetTime(temporary, backup.Modified); err != nil {
		return err
	}
	digest, err = checkedDigest(ctx, target, backup.Path, current)
	if err != nil {
		return err
	}
	if digest != backup.UploadedDigest {
		return errors.New("同步后远程文件已变更，无法恢复此版本")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return target.Replace(temporary, backup.Path, true)
}
