package filesync

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func inspectDisk(_ context.Context, dir string) diskInfo {
	var stat unix.Stat_t
	if unix.Stat(dir, &stat) != nil {
		return diskInfo{}
	}
	dev := fmt.Sprintf("%d:%d", unix.Major(stat.Dev), unix.Minor(stat.Dev))
	d := diskInfo{volume: dev}
	node, err := filepath.EvalSymlinks("/sys/dev/block/" + dev)
	if err != nil || strings.Contains(node, "/virtual/") {
		return d
	}
	if _, err := os.Stat(filepath.Join(node, "partition")); err == nil {
		node = filepath.Dir(node)
	}
	d.device = node
	data, _ := os.ReadFile(filepath.Join(node, "queue/rotational"))
	switch strings.TrimSpace(string(data)) {
	case "0":
		d.kind = solidState
	case "1":
		d.kind = rotatingDisk
	}
	return d
}

func cloneToFile(input, output *os.File) bool {
	return unix.IoctlFileClone(int(output.Fd()), int(input.Fd())) == nil
}
