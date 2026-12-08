package filesync

import (
	"io"
	"io/fs"
	"os"
	"path"
	"time"

	"github.com/pkg/sftp"
)

// RemoteTree 将同步的相对路径解析到远程 SFTP 根目录。
type RemoteTree struct {
	Client *sftp.Client
	Root   string
}

func (t RemoteTree) Lstat(p string) (fs.FileInfo, error) { return t.Client.Lstat(path.Join(t.Root, p)) }
func (t RemoteTree) ReadDir(p string) ([]fs.FileInfo, error) {
	return t.Client.ReadDir(path.Join(t.Root, p))
}
func (t RemoteTree) Open(p string) (io.ReadCloser, error) { return t.Client.Open(path.Join(t.Root, p)) }
func (t RemoteTree) Create(p string, mode fs.FileMode) (io.WriteCloser, error) {
	p = path.Join(t.Root, p)
	file, err := t.Client.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return nil, err
	}
	if err := file.Chmod(mode); err != nil {
		_ = file.Close()
		_ = t.Client.Remove(p)
		return nil, err
	}
	return file, nil
}
func (t RemoteTree) Mkdir(p string) error { return t.Client.Mkdir(path.Join(t.Root, p)) }
func (t RemoteTree) Replace(old, new string, exists bool) error {
	old, new = path.Join(t.Root, old), path.Join(t.Root, new)
	if exists {
		return t.Client.PosixRename(old, new)
	}
	return t.Client.Rename(old, new)
}
func (t RemoteTree) Remove(p string) error { return t.Client.Remove(path.Join(t.Root, p)) }
func (t RemoteTree) SetTime(p string, m time.Time) error {
	return t.Client.Chtimes(path.Join(t.Root, p), m, m)
}
