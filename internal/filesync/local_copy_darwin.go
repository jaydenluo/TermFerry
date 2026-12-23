package filesync

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path"
	"regexp"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

var diskNode = regexp.MustCompile(`^/dev/(disk[0-9]+)(s[0-9]+)*$`)
var physicalStore = regexp.MustCompile(`<key>APFSPhysicalStore</key>\s*<string>(disk[0-9]+)s[0-9]+</string>`)

func inspectDisk(ctx context.Context, dir string) diskInfo {
	var stat unix.Statfs_t
	if unix.Statfs(dir, &stat) != nil {
		return diskInfo{}
	}
	node := unix.ByteSliceToString(stat.Mntfromname[:])
	match := diskNode.FindStringSubmatch(node)
	if match == nil {
		return diskInfo{}
	}
	d := diskInfo{volume: node}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, "/usr/sbin/diskutil", "info", "-plist", node).Output()
	if err != nil {
		return d
	}
	// An APFS container's disk number is virtual. Only use a single known
	// physical store, never infer separate hardware from two APFS volumes.
	if stores := physicalStore.FindAllSubmatch(data, -1); len(stores) == 1 {
		d.device = string(stores[0][1])
	} else if !bytes.Contains(data, []byte("<key>APFSContainerReference</key>")) {
		d.device = match[1]
	}
	if _, value, ok := strings.Cut(string(data), "<key>SolidState</key>"); ok {
		switch strings.Fields(value)[0] {
		case "<true/>":
			d.kind = solidState
		case "<false/>":
			d.kind = rotatingDisk
		}
	}
	return d
}

func cloneToPath(input *os.File, target *LocalTree, name string) bool {
	parent, err := target.root.Open(path.Dir(name))
	if err != nil {
		return false
	}
	defer parent.Close()
	return unix.Fclonefileat(int(input.Fd()), int(parent.Fd()), path.Base(name), unix.CLONE_NOOWNERCOPY) == nil
}
