package filesync

import (
	"context"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// RemoteTree 将同步的相对路径解析到远程 SFTP 根目录。
type RemoteTree struct {
	Client          *sftp.Client
	Root            string
	SSH             *ssh.Client
	hashUnavailable *atomic.Bool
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

func NewRemoteTree(client *sftp.Client, root string, conn *ssh.Client) RemoteTree {
	return RemoteTree{Client: client, Root: root, SSH: conn, hashUnavailable: new(atomic.Bool)}
}

// Hash large files at the endpoint. The shell reads stdin by redirection so
// even names containing quotes or newlines cannot affect the output format.
func (t RemoteTree) remoteHash(ctx context.Context, name string) (string, bool) {
	if t.SSH == nil || t.hashUnavailable == nil || t.hashUnavailable.Load() {
		return "", false
	}
	session, err := t.SSH.NewSession()
	if err != nil {
		return "", false
	}
	defer session.Close()
	stop := context.AfterFunc(ctx, func() { _ = session.Close() })
	defer stop()
	var output commandOutput
	session.Stdout = &output
	err = session.Run("(if command -v sha256sum >/dev/null; then sha256sum; else shasum -a 256; fi) < " + shellQuote(path.Join(t.Root, name)))
	fields := strings.Fields(output.text.String())
	if err == nil && len(fields) == 2 && fields[1] == "-" && len(fields[0]) == 64 {
		if _, err := hex.DecodeString(fields[0]); err == nil {
			return strings.ToLower(fields[0]), true
		}
	}
	if ctx.Err() == nil {
		t.hashUnavailable.Store(true)
	}
	return "", false
}
