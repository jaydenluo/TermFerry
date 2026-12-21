package service

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const diagnosticScanEntries = 10000

func validDiagnosticDirectory(directory string) bool {
	return len(directory) <= 4096 && utf8.ValidString(directory) &&
		strings.HasPrefix(directory, "/") && path.Clean(directory) == directory &&
		!strings.ContainsAny(directory, "\x00\r\n")
}

func diagnosticDiskCommand(directory string) string {
	const scan = `LC_ALL=C find -P . -xdev -printf '%D\t%i\t%b\t%s\t%y\t%p\0' | head -z -n 10001`
	return "root=" + quoteUserCommand(directory) + `
unset CDPATH
cd -P -- "$root" || exit 43
[ "$(pwd -P; printf .)" = "$(printf '%s\n.' "$root")" ] || exit 43
exec timeout -k 1s 6s bash -o pipefail -c ` + quoteUserCommand(scan)
}

type diagnosticFile struct {
	Path string `json:"path"`
	Size uint64 `json:"sizeBytes"`
}

type diagnosticDiskUsage struct {
	Directory      string           `json:"directory"`
	AllocatedBytes uint64           `json:"allocatedBytes"`
	EntriesScanned int              `json:"entriesScanned"`
	LargestFiles   []diagnosticFile `json:"largestFiles"`
	SkippedMounts  []string         `json:"skippedMounts,omitempty"`
}

func (s *Service) scanDiagnosticDisk(ctx context.Context, target ToolTarget, _ struct{}) (ToolOutput, error) {
	directory := target.ResourceID
	evidence := newDiagnosticEvidence("remote filesystem (single device)", nil)
	raw, clipped, runErr := s.runDiagnostic(ctx, target.workspace.conn, diagnosticDiskCommand(directory), 2<<20)
	evidence.Time = time.Now().UTC()
	usage, incomplete := parseDiagnosticDisk(directory, raw)
	evidence.Truncated = clipped || incomplete || runErr != nil
	for _, mount := range usage.SkippedMounts {
		evidence.Missing = append(evidence.Missing, mount+": contents on another device")
	}
	if evidence.Truncated {
		reason := "entry or byte limit reached"
		if runErr != nil {
			reason = runErr.Error()
		}
		evidence.Missing = append(evidence.Missing, fmt.Sprintf("%s: entries after the %d returned records and inaccessible entries are unverified (%s)", directory, usage.EntriesScanned, reason))
	}
	evidence.Data = usage
	return ToolOutput{Content: evidence, Truncated: evidence.Truncated}, runErr
}

func parseDiagnosticDisk(directory string, raw []byte) (diagnosticDiskUsage, bool) {
	result := diagnosticDiskUsage{Directory: directory, LargestFiles: []diagnosticFile{}}
	seen := make(map[[2]uint64]struct{})
	incomplete := false
	var rootDevice uint64
	for len(raw) > 0 {
		record, rest, complete := bytes.Cut(raw, []byte{0})
		if !complete || result.EntriesScanned == diagnosticScanEntries {
			incomplete = true
			break
		}
		raw = rest
		fields := bytes.SplitN(record, []byte{'\t'}, 6)
		if len(fields) != 6 {
			incomplete = true
			continue
		}
		device, deviceErr := strconv.ParseUint(string(fields[0]), 10, 64)
		inode, inodeErr := strconv.ParseUint(string(fields[1]), 10, 64)
		blocks, blocksErr := strconv.ParseUint(string(fields[2]), 10, 64)
		size, sizeErr := strconv.ParseUint(string(fields[3]), 10, 64)
		name := string(fields[5])
		relative, child := strings.CutPrefix(name, "./")
		if deviceErr != nil || inodeErr != nil || blocksErr != nil || sizeErr != nil ||
			(name != "." && (!child || path.IsAbs(relative) || relative == ".." ||
				strings.HasPrefix(relative, "../") || path.Clean(relative) != relative)) {
			incomplete = true
			continue
		}
		result.EntriesScanned++
		if name == "." {
			rootDevice = device
		} else if device != rootDevice {
			if len(result.SkippedMounts) < 20 {
				result.SkippedMounts = append(result.SkippedMounts, path.Join(directory, relative))
			} else {
				incomplete = true
			}
			continue
		}
		key := [2]uint64{device, inode}
		if _, duplicate := seen[key]; !duplicate {
			seen[key] = struct{}{}
			result.AllocatedBytes += blocks * 512
		}
		if string(fields[4]) != "f" {
			continue
		}
		result.LargestFiles = append(result.LargestFiles, diagnosticFile{Path: path.Join(directory, relative), Size: size})
		slices.SortFunc(result.LargestFiles, func(a, b diagnosticFile) int {
			switch {
			case a.Size > b.Size:
				return -1
			case a.Size < b.Size:
				return 1
			default:
				return strings.Compare(a.Path, b.Path)
			}
		})
		result.LargestFiles = result.LargestFiles[:min(20, len(result.LargestFiles))]
	}
	return result, incomplete
}
