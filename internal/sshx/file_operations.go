package sshx

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/pkg/sftp"
)

// FileAction executes a file-tree operation through the existing SFTP session.
func (c *SFTPClient) FileAction(action, target, value string) error {
	if !path.IsAbs(target) || strings.ContainsRune(target, 0) {
		return fmt.Errorf("需要有效的远程绝对路径")
	}
	target = path.Clean(target)
	switch action {
	case "createFile", "createFolder", "rename":
		if !validName(value) {
			return fmt.Errorf("请输入有效的文件或文件夹名称")
		}
		if action == "createFile" {
			f, err := c.sftp.OpenFile(path.Join(target, value), os.O_WRONLY|os.O_CREATE|os.O_EXCL)
			if err != nil {
				return err
			}
			return f.Close()
		}
		if action == "createFolder" {
			return c.sftp.Mkdir(path.Join(target, value))
		}
		if target == "/" {
			return fmt.Errorf("不能重命名根目录")
		}
		if path.Base(target) == value {
			return nil
		}
		return c.sftp.Rename(target, path.Join(path.Dir(target), value))
	case "chmod":
		mode, err := strconv.ParseUint(value, 8, 12)
		if err != nil {
			return fmt.Errorf("请输入八进制权限，例如 755 或 0644")
		}
		permissions := os.FileMode(mode & 0777)
		if mode&04000 != 0 {
			permissions |= os.ModeSetuid
		}
		if mode&02000 != 0 {
			permissions |= os.ModeSetgid
		}
		if mode&01000 != 0 {
			permissions |= os.ModeSticky
		}
		return c.sftp.Chmod(target, permissions)
	case "delete":
		if target == "/" {
			return fmt.Errorf("不能删除根目录")
		}
		return c.sftp.RemoveAll(target)
	case "copy":
		return c.copyEntry(target, value)
	case "uploadFolder":
		return c.uploadFolder(value, target)
	case "downloadFolder":
		return transferTree(remoteTree(c.sftp), localTree(), target, value)
	default:
		return fmt.Errorf("未知文件操作")
	}
}

func validName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\x00")
}

func (c *SFTPClient) copyEntry(src, directory string) error {
	if !path.IsAbs(directory) || src == "/" {
		return fmt.Errorf("复制需要有效的文件或目录")
	}
	// 解析链接，避免经由目录别名把目录复制到自身内部。
	parent, err := c.sftp.RealPath(directory)
	if err != nil {
		return err
	}
	srcParent, err := c.sftp.RealPath(path.Dir(src))
	if err != nil {
		return err
	}
	src = path.Join(srcParent, path.Base(src))
	if parent == src || strings.HasPrefix(parent, src+"/") {
		return fmt.Errorf("不能将目录复制到自身或其子目录")
	}
	tree := remoteTree(c.sftp)
	if parent != srcParent {
		return transferTree(tree, tree, src, path.Join(parent, path.Base(src)))
	}
	name := path.Base(src)
	for n := 1; ; n++ {
		suffix := "（副本）"
		if n > 1 {
			suffix = fmt.Sprintf("（副本 %d）", n)
		}
		ext := path.Ext(name)
		if ext == name {
			ext = ""
		}
		dst := path.Join(parent, strings.TrimSuffix(name, ext)+suffix+ext)
		if _, err := c.sftp.Lstat(dst); os.IsNotExist(err) {
			return transferTree(tree, tree, src, dst)
		} else if err != nil {
			return err
		}
	}
}

func (c *SFTPClient) uploadFolder(local, remoteDir string) error {
	local = filepath.Clean(local)
	fi, err := os.Lstat(local)
	if err != nil {
		return err
	}
	name := filepath.Base(local)
	if !fi.IsDir() || !validName(name) {
		return fmt.Errorf("请选择一个本地文件夹")
	}
	return transferTree(localTree(), remoteTree(c.sftp), local, path.Join(remoteDir, name))
}

// transferFS holds the operations shared by local and SFTP directory transfers.
type transferFS struct {
	lstat    func(string) (os.FileInfo, error)
	names    func(string) ([]string, error)
	open     func(string) (io.ReadCloser, error)
	create   func(string) (io.WriteCloser, error)
	mkdir    func(string) error
	chmod    func(string, os.FileMode) error
	remove   func(string) error
	readlink func(string) (string, error)
	symlink  func(string, string) error
	join     func(string, string) string
	local    bool
}

func remoteTree(c *sftp.Client) transferFS {
	return transferFS{
		lstat: c.Lstat,
		names: func(dir string) ([]string, error) {
			entries, err := c.ReadDir(dir)
			names := make([]string, 0, len(entries))
			for _, entry := range entries {
				names = append(names, entry.Name())
			}
			return names, err
		},
		open: func(p string) (io.ReadCloser, error) { return c.Open(p) },
		create: func(p string) (io.WriteCloser, error) {
			return c.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
		},
		mkdir: c.Mkdir, chmod: c.Chmod, remove: c.RemoveAll,
		readlink: c.ReadLink, symlink: c.Symlink, join: func(dir, name string) string { return path.Join(dir, name) },
	}
}

func localTree() transferFS {
	return transferFS{
		lstat: os.Lstat,
		names: func(dir string) ([]string, error) {
			entries, err := os.ReadDir(dir)
			names := make([]string, 0, len(entries))
			for _, entry := range entries {
				names = append(names, entry.Name())
			}
			return names, err
		},
		open: func(p string) (io.ReadCloser, error) { return os.Open(p) },
		create: func(p string) (io.WriteCloser, error) {
			return os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		},
		mkdir: func(p string) error { return os.Mkdir(p, 0700) },
		chmod: os.Chmod, remove: os.RemoveAll, join: func(dir, name string) string { return filepath.Join(dir, name) }, local: true,
	}
}

func transferTree(source, destination transferFS, src, dst string) error {
	return transferTreeProgress(context.Background(), source, destination, src, dst, nil)
}

func transferTreeProgress(ctx context.Context, source, destination transferFS, src, dst string, progress func(int)) error {
	created, err := transferEntry(ctx, source, destination, src, dst, progress)
	if created && err != nil {
		if cleanup := destination.remove(dst); cleanup != nil {
			return fmt.Errorf("%w；清理未完成的副本 %s 失败: %v", err, dst, cleanup)
		}
	}
	return err
}

func transferEntry(ctx context.Context, source, destination transferFS, src, dst string, progress func(int)) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	info, err := source.lstat(src)
	if err != nil {
		return false, err
	}
	mode := info.Mode()
	switch {
	case mode&os.ModeSymlink != 0:
		if source.readlink == nil || destination.symlink == nil {
			return false, fmt.Errorf("文件夹传输遇到符号链接 %s", src)
		}
		link, err := source.readlink(src)
		if err != nil {
			return false, err
		}
		err = destination.symlink(link, dst)
		return err == nil, err
	case mode.IsDir():
		if err := destination.mkdir(dst); err != nil {
			return false, err
		}
		names, err := source.names(src)
		if err != nil {
			return true, err
		}
		for _, name := range names {
			if !validName(name) || (destination.local && (!filepath.IsLocal(name) || filepath.Base(name) != name)) {
				return true, fmt.Errorf("无法传输文件名 %q", name)
			}
			if _, err := transferEntry(ctx, source, destination, source.join(src, name), destination.join(dst, name), progress); err != nil {
				return true, err
			}
		}
	case mode.IsRegular():
		in, err := source.open(src)
		if err != nil {
			return false, err
		}
		defer in.Close()
		out, err := destination.create(dst)
		if err != nil {
			return false, err
		}
		if progress == nil {
			_, err = io.Copy(out, in)
		} else {
			_, err = io.Copy(transferProgressWriter{ctx: ctx, writer: out, progress: progress}, in)
		}
		closeErr := out.Close()
		if err != nil {
			return true, err
		}
		if closeErr != nil {
			return true, closeErr
		}
	default:
		return false, fmt.Errorf("不支持复制特殊文件 %s", src)
	}
	if err := ctx.Err(); err != nil {
		return true, err
	}
	return true, destination.chmod(dst, mode.Perm())
}
