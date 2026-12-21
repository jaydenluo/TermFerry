package filesync

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

type GitUploadFile struct {
	Path   string `json:"path"`
	Status string `json:"status"`
}

// ListGitUploadFiles reads the working tree status for the configured source subtree.
func ListGitUploadFiles(ctx context.Context, task Task, source Tree, root string) ([]GitUploadFile, error) {
	rules, err := makeFilter(task)
	if err != nil {
		return nil, err
	}
	runGit := func(args ...string) ([]byte, error) {
		args = append([]string{"--no-optional-locks", "-c", "core.fsmonitor=false"}, args...)
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = root
		for _, variable := range os.Environ() {
			if !strings.HasPrefix(strings.ToUpper(variable), "GIT_") {
				cmd.Env = append(cmd.Env, variable)
			}
		}
		return cmd.Output()
	}
	prefix, err := runGit("rev-parse", "--show-prefix")
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, errors.New("请先在本机安装 Git")
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var gitErr *exec.ExitError
		if errors.As(err, &gitErr) {
			return nil, fmt.Errorf("无法识别本机 Git 工作区: %s", strings.TrimSpace(string(gitErr.Stderr)))
		}
		return nil, err
	}
	status, err := runGit("status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames", "--ignore-submodules=all", "--", ".")
	if err != nil {
		var gitErr *exec.ExitError
		if errors.As(err, &gitErr) {
			return nil, fmt.Errorf("读取 Git 改动失败: %s", strings.TrimSpace(string(gitErr.Stderr)))
		}
		return nil, err
	}
	base := string(bytes.TrimSuffix(prefix, []byte("\n")))
	files := []GitUploadFile{}
	for _, record := range bytes.Split(status, []byte{0}) {
		if len(record) < 4 || record[2] != ' ' {
			continue
		}
		code := string(record[:2])
		if code == "DD" || code == "AU" || code == "UD" || code == "UA" || code == "DU" || code == "AA" || code == "UU" {
			continue
		}
		name, ok := strings.CutPrefix(string(record[3:]), base)
		if !ok {
			continue
		}
		// Only present regular files can be uploaded. Deletions and exclusions have no remote effect.
		item, err := uploadFileStamp(source, name, rules)
		if err == nil && item.Exists {
			files = append(files, GitUploadFile{Path: name, Status: code})
		}
	}
	return files, nil
}
