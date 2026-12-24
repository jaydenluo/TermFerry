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

func inspectDisks(ctx context.Context, left, right string, count int) (diskInfo, diskInfo) {
	var a, b unix.Statfs_t
	if unix.Statfs(left, &a) != nil || unix.Statfs(right, &b) != nil {
		return diskInfo{}, diskInfo{}
	}
	src, dst := unix.ByteSliceToString(a.Mntfromname[:]), unix.ByteSliceToString(b.Mntfromname[:])
	if src == dst {
		// On APFS, cloning a file can be much faster than launching diskutil.
		// For short queues avoid that overhead and keep conservative concurrency.
		if count <= 64 && unix.ByteSliceToString(a.Fstypename[:]) == "apfs" {
			d := diskInfo{volume: src}
			return d, d
		}
		d := inspectDisk(ctx, src)
		return d, d
	}
	return inspectDisk(ctx, src), inspectDisk(ctx, dst)
}

func inspectDisk(ctx context.Context, node string) diskInfo {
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
		value = strings.TrimSpace(value)
		switch {
		case strings.HasPrefix(value, "<true/>"):
			d.kind = solidState
		case strings.HasPrefix(value, "<false/>"):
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
