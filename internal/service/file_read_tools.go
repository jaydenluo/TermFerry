package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"termferry/internal/sshx"
)

type toolFilePath struct {
	Path string `json:"path"`
}
type toolFilePage struct {
	toolFilePath
	Contains  string `json:"contains"`
	FirstLine int64  `json:"firstLine"`
	Limit     int    `json:"limit"`
	Cursor    string `json:"cursor"`
}
type toolFileCursor struct {
	Version string `json:"version,omitempty"`
	Offset  int64  `json:"offset,omitempty"`
	Number  int64  `json:"start,omitempty"`
}
type toolFileLine struct {
	Number int64  `json:"number"`
	Text   string `json:"text"`
}
type toolFileResponse struct {
	Lines   []toolFileLine `json:"lines"`
	Paths   []string       `json:"paths"`
	More    bool           `json:"more"`
	Skipped int            `json:"skipped"`
	Offset  int64          `json:"offset"`
	Number  int64          `json:"number"`
	Version string         `json:"version"`
}
type toolFileEntry struct {
	Kind   string `json:"kind"`
	Size   int64  `json:"size,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
}
type toolFileManifest struct {
	Entries map[string]toolFileEntry `json:"entries"`
	Skipped int                      `json:"skipped"`
}
type toolFileComparison struct {
	LocalPath  string `json:"localPath"`
	RemotePath string `json:"remotePath"`
}
type toolFileDifference struct {
	Path   string         `json:"path"`
	Kind   string         `json:"kind"`
	Source *toolFileEntry `json:"source,omitempty"`
	Target *toolFileEntry `json:"target,omitempty"`
}

func validToolFilePath(path string) bool {
	if path == "" || path == "." {
		return true
	}
	if len(path) > 2048 || !fs.ValidPath(path) || strings.ContainsAny(path, "\x00\\:\r\n") {
		return false
	}
	return len(strings.Split(path, "/")) <= 32
}

func (s *Service) registerFileReadTools() error {
	return errors.Join(
		registerTool(s, "files.search", ToolDirectoryResource, 0, func(input toolFilePage) error {
			if input.FirstLine != 0 {
				return ErrToolArguments
			}
			return validateToolFilePage(input)
		}, s.readToolFilePage("search")),
		registerTool(s, "files.read_lines", ToolDirectoryResource, 0, func(input toolFilePage) error {
			if input.Path == "" || input.Path == "." {
				return ErrToolArguments
			}
			return validateToolFilePage(input)
		}, s.readToolFilePage("lines")),
		registerPairedTool(s, "files.compare", ToolDirectoryResource, ToolLocalDirectoryResource, 0, func(input toolFileComparison) error {
			if !validToolFilePath(input.LocalPath) || !validToolFilePath(input.RemotePath) {
				return ErrToolArguments
			}
			return nil
		}, s.compareToolFiles),
	)
}

func validateToolFilePage(input toolFilePage) error {
	if !validToolFilePath(input.Path) || len(input.Contains) > 1024 || len(input.Cursor) > 12000 || input.Limit < 0 || input.Limit > 100 || input.FirstLine < 0 {
		return ErrToolArguments
	}
	return nil
}

func (s *Service) remoteToolFiles(ctx context.Context, target ToolTarget, operation string, arguments any, output any) error {
	command, err := sshx.ReadOnlyFileCommand(target.ResourceID, operation, arguments)
	if err != nil {
		return err
	}
	raw, truncated, err := s.runDiagnostic(ctx, target.workspace.conn, command, 8<<20)
	if err != nil {
		return err
	}
	if truncated {
		return errors.New("remote file output exceeds response limit")
	}
	return json.Unmarshal(raw, output)
}

func normalizedToolFilePath(value string) string {
	if value == "" {
		return "."
	}
	return value
}

func (s *Service) readToolFilePage(operation string) func(context.Context, ToolTarget, toolFilePage) (ToolOutput, error) {
	return func(ctx context.Context, target ToolTarget, input toolFilePage) (ToolOutput, error) {
		path := normalizedToolFilePath(input.Path)
		// Bind the cursor to its request without putting paths or filter text
		// into a reversible client-visible token. Each grant has its own key.
		sign := func(data []byte) []byte {
			mac := hmac.New(sha256.New, target.grant.cursorKey[:])
			_ = json.NewEncoder(mac).Encode([]any{operation, path, input.Contains, input.FirstLine})
			_, _ = mac.Write(data)
			return mac.Sum(nil)
		}
		var cursor toolFileCursor
		if input.Cursor != "" {
			signature, payload, ok := strings.Cut(input.Cursor, ".")
			decoded, err := base64.RawURLEncoding.Strict().DecodeString(payload)
			tag, tagErr := base64.RawURLEncoding.Strict().DecodeString(signature)
			if !ok || err != nil || tagErr != nil || !hmac.Equal(tag, sign(decoded)) || json.Unmarshal(decoded, &cursor) != nil {
				return ToolOutput{}, ErrToolArguments
			}
		}
		limit := input.Limit
		if limit == 0 {
			limit = 20
		}
		if operation == "lines" && limit > 20 {
			limit = 20
		}
		arguments := map[string]any{"path": path, "contains": input.Contains, "limit": limit,
			"offset": cursor.Offset, "start": cursor.Number, "first_line": input.FirstLine}
		if cursor.Version != "" {
			arguments["version"] = cursor.Version
		}
		var response toolFileResponse
		if err := s.remoteToolFiles(ctx, target, operation, arguments, &response); err != nil {
			return ToolOutput{}, err
		}
		output := ToolOutput{Content: map[string]any{"path": path, "paths": response.Paths, "lines": response.Lines, "skipped": response.Skipped}, Truncated: response.More}
		if response.More {
			cursor.Version, cursor.Offset, cursor.Number = response.Version, response.Offset, response.Number
			encoded, err := json.Marshal(cursor)
			if err != nil {
				return ToolOutput{}, err
			}
			output.NextCursor = base64.RawURLEncoding.EncodeToString(sign(encoded)) +
				"." + base64.RawURLEncoding.EncodeToString(encoded)
		}
		return output, nil
	}
}

// Open one component at a time and check the identity of the opened
// directory. A rename or symlink swap must not redirect a later traversal.
func openToolChild(parent *os.Root, name string) (*os.Root, error) {
	before, err := parent.Lstat(name)
	if err != nil || !before.IsDir() {
		return nil, ErrToolDenied
	}
	child, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	after, err := child.Stat(".")
	if err != nil || !os.SameFile(before, after) {
		child.Close()
		return nil, ErrToolDenied
	}
	return child, nil
}

func openLocalToolRoot(absolute string) (*os.Root, error) {
	volume := filepath.VolumeName(absolute)
	if !filepath.IsAbs(absolute) || len(volume) > 2 || len(absolute) <= len(volume) {
		return nil, ErrToolDenied
	}
	root, err := os.OpenRoot(volume + string(filepath.Separator))
	if err != nil {
		return nil, err
	}
	for part := range strings.SplitSeq(absolute[len(volume)+1:], string(filepath.Separator)) {
		if part == "" {
			continue
		}
		next, err := openToolChild(root, part)
		root.Close()
		if err != nil {
			return nil, err
		}
		root = next
	}
	return root, nil
}

func readLocalToolManifest(ctx context.Context, target ToolTarget, path string) (toolFileManifest, error) {
	manifest := toolFileManifest{Entries: make(map[string]toolFileEntry)}
	root, err := openLocalToolRoot(target.ResourceID)
	if err != nil {
		return manifest, err
	}
	defer func() { root.Close() }()
	info, err := root.Stat(".")
	if err != nil || !os.SameFile(info, target.grant.localInfo) {
		return manifest, ErrToolDenied
	}
	if path != "." {
		for part := range strings.SplitSeq(path, "/") {
			child, err := openToolChild(root, part)
			if err != nil {
				return manifest, err
			}
			root.Close()
			root = child
		}
	}
	budget := int64(64 << 20)
	visited := 0
	var walk func(*os.Root, string) error
	walk = func(dir *os.Root, prefix string) error {
		stream, err := dir.Open(".")
		if err != nil {
			return err
		}
		defer stream.Close()
		// WalkDir would materialize every entry before enforcing the cap.
		for {
			entries, err := stream.ReadDir(64)
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			for _, entry := range entries {
				if err := ctx.Err(); err != nil {
					return err
				}
				visited++
				name := entry.Name()
				relative := prefix + name
				if visited > 2000 || !validToolFilePath(relative) {
					return errors.New("directory exceeds comparison limits")
				}
				switch {
				case entry.IsDir():
					child, err := openToolChild(dir, name)
					if err != nil {
						return err
					}
					manifest.Entries[relative] = toolFileEntry{Kind: "directory"}
					err = walk(child, relative+"/")
					child.Close()
					if err != nil {
						return err
					}
				case entry.Type().IsRegular():
					value, err := hashLocalToolFile(ctx, dir, name, budget)
					if err != nil {
						return err
					}
					budget -= value.Size
					manifest.Entries[relative] = value
				default:
					manifest.Skipped++
				}
			}
		}
	}
	err = walk(root, "")
	return manifest, err
}

func hashLocalToolFile(ctx context.Context, root *os.Root, name string, budget int64) (toolFileEntry, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return toolFileEntry{}, err
	}
	if !before.Mode().IsRegular() {
		return toolFileEntry{}, ErrToolDenied
	}
	file, err := openLocalToolFile(root, name)
	if err != nil {
		return toolFileEntry{}, err
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !os.SameFile(before, actual) || !singleLinkToolFile(file, actual) {
		return toolFileEntry{}, ErrToolDenied
	}
	if actual.Size() > budget {
		return toolFileEntry{}, errors.New("directory comparison exceeds 64 MiB")
	}
	hash := sha256.New()
	buffer := make([]byte, 64<<10)
	remaining := actual.Size()
	for remaining > 0 {
		if err := ctx.Err(); err != nil {
			return toolFileEntry{}, err
		}
		count, err := io.ReadFull(file, buffer[:min(remaining, int64(len(buffer)))])
		if err != nil {
			return toolFileEntry{}, err
		}
		_, _ = hash.Write(buffer[:count])
		remaining -= int64(count)
	}
	after, err := file.Stat()
	if err != nil || actual.Size() != after.Size() || !actual.ModTime().Equal(after.ModTime()) || !singleLinkToolFile(file, after) {
		return toolFileEntry{}, errors.New("file changed while hashing")
	}
	return toolFileEntry{Kind: "file", Size: actual.Size(), SHA256: hex.EncodeToString(hash.Sum(nil))}, nil
}

func (s *Service) compareToolFiles(ctx context.Context, target ToolTarget, input toolFileComparison) (ToolOutput, error) {
	localPath, remotePath := normalizedToolFilePath(input.LocalPath), normalizedToolFilePath(input.RemotePath)
	local, err := readLocalToolManifest(ctx, *target.peer, localPath)
	if err != nil {
		return ToolOutput{}, fmt.Errorf("local: %w", err)
	}
	var remote toolFileManifest
	if err := s.remoteToolFiles(ctx, target, "manifest", map[string]string{"path": remotePath}, &remote); err != nil {
		return ToolOutput{}, fmt.Errorf("remote: %w", err)
	}
	paths := make([]string, 0, len(local.Entries)+len(remote.Entries))
	for path := range local.Entries {
		paths = append(paths, path)
	}
	for path := range remote.Entries {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	changes := make([]toolFileDifference, 0)
	for _, path := range slices.Compact(paths) {
		from, inLocal := local.Entries[path]
		to, inRemote := remote.Entries[path]
		if inLocal && inRemote && from == to {
			continue
		}
		diff := toolFileDifference{Path: path, Kind: differenceKind(inLocal, inRemote)}
		if inLocal {
			diff.Source = &from
		}
		if inRemote {
			diff.Target = &to
		}
		changes = append(changes, diff)
	}
	return ToolOutput{Content: map[string]any{"direction": "local_to_remote",
		"source": target.peer.ToolResource, "sourcePath": localPath, "target": target.ToolResource, "targetPath": remotePath,
		"sourceSkipped": local.Skipped, "targetSkipped": remote.Skipped, "changes": changes}}, nil
}
