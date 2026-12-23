package sshx

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// FileEntry 远程文件或目录的条目。
type FileEntry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsDir   bool   `json:"isDir"`
	IsLink  bool   `json:"isLink"`
	Size    int64  `json:"size"`
	Mode    string `json:"mode"`
	ModTime string `json:"modTime"`
	Owner   string `json:"owner"`
	Group   string `json:"group"`
}

// SFTPClient 是基于 SFTP 子系统的远程文件操作客户端。
type SFTPClient struct {
	sftp *sftp.Client
}

// NewSFTPClient 基于已建立的 SSH 连接创建 SFTP 客户端。
func NewSFTPClient(conn *ssh.Client) (*SFTPClient, error) {
	if conn == nil {
		return nil, fmt.Errorf("SSH 连接为空")
	}
	cl, err := sftp.NewClient(conn)
	if err != nil {
		return nil, fmt.Errorf("打开 SFTP 子系统失败: %w", err)
	}
	return &SFTPClient{sftp: cl}, nil
}

// Close 关闭 SFTP 通道。
func (c *SFTPClient) Close() error {
	if c == nil || c.sftp == nil {
		return nil
	}
	return c.sftp.Close()
}

// ListDir 列出目录内容，目录优先、同类按名称排序。
func (c *SFTPClient) ListDir(dir string) ([]FileEntry, error) {
	dir = normalizeRemotePath(dir)
	infos, err := c.sftp.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("读取目录 %s 失败: %w", dir, err)
	}
	entries := make([]FileEntry, 0, len(infos))
	for _, fi := range infos {
		e := FileEntry{
			Name:    fi.Name(),
			Path:    path.Join(dir, fi.Name()),
			IsDir:   fi.IsDir(),
			IsLink:  fi.Mode()&os.ModeSymlink != 0,
			Size:    fi.Size(),
			Mode:    fi.Mode().String(),
			ModTime: fi.ModTime().Format("2006-01-02 15:04:05"),
		}
		if st, ok := fi.Sys().(*sftp.FileStat); ok {
			e.Owner = strconv.FormatUint(uint64(st.UID), 10)
			e.Group = strconv.FormatUint(uint64(st.GID), 10)
		}
		// 软链接指向目录时，按目录处理，避免展开时无法进入
		if e.IsLink {
			if resolved, err := c.sftp.Stat(e.Path); err == nil && resolved.IsDir() {
				e.IsDir = true
			}
		}
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	return entries, nil
}

// ReadFile 读取远程文件内容。
func (c *SFTPClient) ReadFile(p string) ([]byte, error) {
	return c.readFile(p, 0)
}

// ReadTextFile checks the bytes before passing them through the JSON bridge.
func (c *SFTPClient) ReadTextFile(p string) ([]byte, error) {
	f, err := c.sftp.Open(normalizeRemotePath(p))
	if err != nil {
		return nil, fmt.Errorf("打开文件 %s 失败: %w", p, err)
	}
	defer f.Close()
	return readEditorText(f)
}

func readEditorText(reader io.Reader) ([]byte, error) {
	var data bytes.Buffer
	for {
		start := data.Len()
		_, err := io.CopyN(&data, reader, 32*1024)
		if err != nil && err != io.EOF {
			return nil, err
		}
		chunk := data.Bytes()[start:]
		if bytes.IndexByte(chunk, 0) >= 0 || (start == 0 && (bytes.HasPrefix(chunk, []byte("%PDF-")) || bytes.HasPrefix(chunk, []byte("PK\x03\x04")))) || (err == io.EOF && !utf8.Valid(data.Bytes())) {
			return nil, fmt.Errorf("仅支持打开 UTF-8 文本文件，请下载后查看")
		}
		if err == io.EOF {
			return data.Bytes(), nil
		}
	}
}

// ReadFileLimited rejects files larger than the preview limit.
func (c *SFTPClient) ReadFileLimited(p string, limit int64) ([]byte, error) {
	return c.readFile(p, limit)
}

func (c *SFTPClient) readFile(p string, limit int64) ([]byte, error) {
	p = normalizeRemotePath(p)
	f, err := c.sftp.Open(p)
	if err != nil {
		return nil, fmt.Errorf("打开文件 %s 失败: %w", p, err)
	}
	defer f.Close()
	var reader io.Reader = f
	if limit > 0 {
		reader = io.LimitReader(f, limit+1)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("读取文件 %s 失败: %w", p, err)
	}
	if limit > 0 && int64(len(data)) > limit {
		return nil, fmt.Errorf("文件太大，无法预览，请下载后打开")
	}
	return data, nil
}

// WriteFile 写回远程文件。
//
// backup 为 true 时，先把原文件复制成 <name>.bak，
// 避免一次误操作就丢掉线上配置。
func (c *SFTPClient) WriteFile(p string, data []byte, backup bool) error {
	p = normalizeRemotePath(p)
	if backup {
		if _, err := c.sftp.Stat(p); err == nil {
			_ = c.sftp.Remove(p + ".bak")
			if err := c.copyFile(p, p+".bak"); err != nil {
				return fmt.Errorf("备份原文件失败: %w", err)
			}
		}
	}
	f, err := c.sftp.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return fmt.Errorf("写入文件 %s 失败: %w", p, err)
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		return fmt.Errorf("写入文件 %s 失败: %w", p, err)
	}
	return nil
}

// copyFile 在服务器端复制文件。
func (c *SFTPClient) copyFile(src, dst string) error {
	in, err := c.sftp.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := c.sftp.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

// Upload 把本机文件上传到远端目录。
//
// 采用流式传输（不把整个文件读进内存），大文件也不会撑爆内存。
// 远端已存在同名文件时直接覆盖。
func (c *SFTPClient) Upload(localPath, remoteDir string) (string, error) {
	localPath = strings.TrimSpace(localPath)
	if localPath == "" {
		return "", fmt.Errorf("本地文件路径为空")
	}
	info, err := os.Stat(localPath)
	if err != nil {
		return "", fmt.Errorf("读取本地文件失败: %w", err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("暂不支持上传目录，请上传单个文件")
	}

	in, err := os.Open(localPath)
	if err != nil {
		return "", fmt.Errorf("打开本地文件失败: %w", err)
	}
	defer in.Close()

	remotePath := path.Join(normalizeRemotePath(remoteDir), filepath.Base(localPath))
	out, err := c.sftp.Create(remotePath)
	if err != nil {
		return "", fmt.Errorf("创建远程文件失败: %w", err)
	}
	defer out.Close()

	if _, err := io.Copy(out, in); err != nil {
		return "", fmt.Errorf("上传失败: %w", err)
	}
	return remotePath, nil
}

// Download 把远端文件下载到本机。
func (c *SFTPClient) Download(remotePath, localPath string) error {
	remotePath = normalizeRemotePath(remotePath)
	localPath = strings.TrimSpace(localPath)
	if localPath == "" {
		return fmt.Errorf("本地保存路径为空")
	}

	in, err := c.sftp.Open(remotePath)
	if err != nil {
		return fmt.Errorf("打开远程文件失败: %w", err)
	}
	defer in.Close()

	if dir := filepath.Dir(localPath); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("创建本地目录失败: %w", err)
		}
	}
	out, err := os.Create(localPath)
	if err != nil {
		return fmt.Errorf("创建本地文件失败: %w", err)
	}
	defer out.Close()

	if _, err := io.Copy(out, in); err != nil {
		return fmt.Errorf("下载失败: %w", err)
	}
	return nil
}

// Stat 获取文件信息。
func (c *SFTPClient) Stat(p string) (FileEntry, error) {
	p = normalizeRemotePath(p)
	fi, err := c.sftp.Stat(p)
	if err != nil {
		return FileEntry{}, fmt.Errorf("读取 %s 失败: %w", p, err)
	}
	e := FileEntry{
		Name:    fi.Name(),
		Path:    p,
		IsDir:   fi.IsDir(),
		IsLink:  fi.Mode()&os.ModeSymlink != 0,
		Size:    fi.Size(),
		Mode:    fi.Mode().String(),
		ModTime: fi.ModTime().Format("2006-01-02 15:04:05"),
	}
	if st, ok := fi.Sys().(*sftp.FileStat); ok {
		e.Owner = strconv.FormatUint(uint64(st.UID), 10)
		e.Group = strconv.FormatUint(uint64(st.GID), 10)
	}
	return e, nil
}

// Mkdir 创建目录（含父目录）。
func (c *SFTPClient) Mkdir(p string) error {
	p = normalizeRemotePath(p)
	return c.sftp.MkdirAll(p)
}

// Remove 删除文件或目录。
func (c *SFTPClient) Remove(p string) error {
	p = normalizeRemotePath(p)
	return c.sftp.RemoveAll(p)
}

// HomeDir 返回远端用户的家目录。
func (c *SFTPClient) HomeDir() string {
	dir, err := c.sftp.Getwd()
	if err != nil || dir == "" {
		return "/"
	}
	return dir
}

// normalizeRemotePath 规范化远程路径。
func normalizeRemotePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "."
	}
	if !strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "~") {
		p = "/" + p
	}
	return path.Clean(p)
}
