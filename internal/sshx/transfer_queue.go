package sshx

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

type transferProgressWriter struct {
	ctx      context.Context
	writer   io.Writer
	progress func(int)
}

func (w transferProgressWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := w.writer.Write(p)
	w.progress(n)
	return n, err
}

func sumTransferSize(ctx context.Context, source transferFS, name string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	info, err := source.lstat(name)
	if err != nil {
		return 0, err
	}
	if !info.IsDir() {
		if info.Mode().IsRegular() {
			return info.Size(), nil
		}
		return 0, nil
	}
	names, err := source.names(name)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, child := range names {
		if !validName(child) {
			return 0, fmt.Errorf("无法传输文件名 %q", child)
		}
		size, err := sumTransferSize(ctx, source, source.join(name, child))
		if err != nil {
			return 0, err
		}
		total += size
	}
	return total, nil
}

// Transfer copies a file or directory through an open workbench SFTP session.
func (c *SFTPClient) Transfer(ctx context.Context, direction, localPath, remotePath string, folder bool, report func(int64, int64)) error {
	if !filepath.IsAbs(localPath) || !path.IsAbs(remotePath) || strings.ContainsRune(localPath, 0) || strings.ContainsRune(remotePath, 0) {
		return fmt.Errorf("传输需要有效的绝对路径")
	}
	localPath, remotePath = filepath.Clean(localPath), path.Clean(remotePath)
	local, remote := localTree(), remoteTree(c.sftp)
	source, target := local, remote
	src, dst := localPath, path.Join(remotePath, filepath.Base(localPath))
	var targetDir = path.Dir
	var targetRealPath = c.sftp.RealPath
	sourceStat := os.Stat
	commit := c.sftp.PosixRename
	if direction == "download" {
		source, target = remote, local
		src, dst = remotePath, localPath
		targetDir, targetRealPath = filepath.Dir, filepath.EvalSymlinks
		sourceStat = c.sftp.Stat
		commit = os.Rename
	} else if direction != "upload" || !validName(filepath.Base(localPath)) {
		return fmt.Errorf("无效的文件传输任务")
	}
	if !folder {
		source.lstat = sourceStat
	}
	info, err := source.lstat(src)
	if err != nil {
		return fmt.Errorf("读取 %s 失败: %w", src, err)
	}
	if folder != info.IsDir() || (!folder && !info.Mode().IsRegular()) {
		return fmt.Errorf("传输源类型已改变")
	}
	total, err := sumTransferSize(ctx, source, src)
	if err != nil {
		return err
	}
	if direction == "download" && !folder {
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			return err
		}
	}
	var written int64
	report(written, total)
	progress := func(n int) {
		written += int64(n)
		report(written, total)
	}
	if folder {
		return transferTreeProgress(ctx, source, target, src, dst, progress)
	}
	// Stage overwrites beside their destination so failed or cancelled copies leave the original file intact.
	fileMode := os.FileMode(0600)
	existing, statErr := target.lstat(dst)
	if statErr == nil && existing.Mode()&os.ModeSymlink != 0 {
		dst, err = targetRealPath(dst)
		if err != nil {
			return err
		}
		existing, statErr = target.lstat(dst)
	}
	if statErr == nil {
		if !existing.Mode().IsRegular() {
			return fmt.Errorf("传输目标不是普通文件")
		}
		fileMode = existing.Mode().Perm()
	} else if !os.IsNotExist(statErr) {
		return statErr
	} else if direction == "upload" {
		commit = c.sftp.Rename
	}
	temporary := target.join(targetDir(dst), ".termferry-transfer-"+uuid.NewString())
	stage := target
	stage.chmod = func(name string, _ os.FileMode) error { return target.chmod(name, fileMode) }
	if err := transferTreeProgress(ctx, source, stage, src, temporary, progress); err != nil {
		return fmt.Errorf("复制 %s 失败: %w", src, err)
	}
	defer target.remove(temporary)
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := commit(temporary, dst); err != nil {
		return fmt.Errorf("保存文件 %s 失败: %w", dst, err)
	}
	return nil
}
