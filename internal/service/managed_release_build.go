package service

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

const (
	goReleaseRecipe     = "go-linux-amd64"
	nodeReleaseRecipe   = "node-tar"
	javaReleaseRecipe   = "java-jar"
	pythonReleaseRecipe = "python-zip"
)

// A release build is kept only for one invocation. Source hashes are checked
// again while planning the upload, so approval cannot publish stale bytes.
type releaseBuild struct {
	sourceHash   string
	sourcePaths  []string
	sourceHashes map[string]string
	outputPath   string
	hash         string
	data         []byte
	recipe       string
}

func (s *Service) prepareReleaseBuild(ctx context.Context, target ToolTarget, raw json.RawMessage, approve func(ToolChangePreview) error) (*releaseBuild, error) {
	var r managedRelease
	if json.Unmarshal(raw, &r) != nil || validateManagedRelease(r) != nil || target.peer == nil {
		return nil, ErrToolArguments
	}
	if r.Build == "" {
		return nil, nil
	}
	status, err := s.releaseStatus(ctx, target, releaseReference{ID: r.ID})
	if err != nil || status.Content.(map[string]any)["status"] != "absent" {
		return nil, ErrToolDenied
	}
	sources := releaseSourcePaths(r)
	snap, err := s.managedSnapshot(ctx, *target.peer, sources)
	if err != nil || len(snap.Files) != len(sources) {
		return nil, ErrToolDenied
	}
	files := make(map[string][]byte, len(sources))
	hashes := make(map[string]string, len(sources))
	for i, source := range sources {
		if snap.Files[i].File == nil {
			return nil, fmt.Errorf("release source %q is missing", source)
		}
		files[source] = bytes.Clone(snap.Files[i].File.Data)
		hashes[source] = snap.Files[i].File.Hash
	}
	sourceVersion := releaseSourceVersion(hashes)
	if r.Build == goReleaseRecipe && len(sources) == 1 && sources[0] == "main.go" {
		sourceVersion = hashes["main.go"]
	}
	preview := ToolChangePreview{
		Risk: "high", Version: sourceVersion,
		Command:      releaseBuildCommand(r, target.peer.ResourceID),
		Difference:   fmt.Sprintf("%s source SHA-256 %s → %q for release %s", r.Build, sourceVersion, r.Files[0].RemotePath, r.ID),
		Impact:       "Build only the approved snapshot offline, with no project scripts. Publishing requires separate approval and may restart services.",
		Verification: "Check the generated artifact type, size and SHA-256 before upload.",
		Recovery:     "Discard temporary build files. No remote writes.",
	}
	if err := approve(preview); err != nil {
		return nil, err
	}
	current, err := s.managedSnapshot(ctx, *target.peer, sources)
	if err != nil || len(current.Files) != len(sources) {
		return nil, ErrToolDenied
	}
	for i, source := range sources {
		if current.Files[i].File == nil || current.Files[i].File.Hash != hashes[source] {
			return nil, ErrToolDenied
		}
	}
	artifact, err := buildReleaseArtifact(ctx, r.Build, files, r.EntryPoint)
	if err != nil {
		return nil, err
	}
	if err := validateReleaseArtifact(artifact); err != nil {
		return nil, err
	}
	return &releaseBuild{
		sourceHash: sourceVersion, sourcePaths: sources, sourceHashes: hashes,
		outputPath: r.Files[0].LocalPath, hash: managedChecksum(artifact), data: artifact, recipe: r.Build,
	}, nil
}

func releaseSourcePaths(r managedRelease) []string {
	if len(r.Sources) > 0 {
		return append([]string(nil), r.Sources...)
	}
	if r.Build == goReleaseRecipe {
		return []string{"main.go"}
	}
	return []string{r.Files[0].LocalPath}
}

func releaseSourceVersion(hashes map[string]string) string {
	paths := make([]string, 0, len(hashes))
	for path := range hashes {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	var b strings.Builder
	for _, path := range paths {
		fmt.Fprintf(&b, "%s:%s\n", path, hashes[path])
	}
	return managedChecksum([]byte(b.String()))
}

func releaseBuildCommand(r managedRelease, resource string) string {
	if r.Build == goReleaseRecipe {
		return fmt.Sprintf("Local build %s from %q in a private temporary directory: CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -ldflags='-s -w' -o app main.go", r.Build, resource)
	}
	var tool string
	switch r.Build {
	case nodeReleaseRecipe:
		tool = "in-memory npm-compatible tar.gz (explicit files only, no lifecycle scripts)"
	case javaReleaseRecipe:
		tool = "javac -proc:none + jar"
	case pythonReleaseRecipe:
		tool = "in-memory Python ZIP"
		if r.EntryPoint != "" {
			tool += " with entry point " + r.EntryPoint
		}
	}
	return fmt.Sprintf("Local build %s from %q in %q using %s", r.Build, releaseSourcePaths(r), resource, tool)
}

func compileRelease(ctx context.Context, compiler string, source []byte) (*releaseBuild, error) {
	artifact, err := buildGoArtifact(ctx, compiler, source)
	if err != nil {
		return nil, err
	}
	hash := managedChecksum(source)
	return &releaseBuild{sourceHash: hash, sourcePaths: []string{"main.go"}, sourceHashes: map[string]string{"main.go": hash}, outputPath: "main.go", hash: managedChecksum(artifact), data: artifact, recipe: goReleaseRecipe}, nil
}

func buildReleaseArtifact(ctx context.Context, recipe string, files map[string][]byte, entryPoint string) ([]byte, error) {
	paths := make([]string, 0, len(files))
	for path := range files {
		paths = append(paths, path)
	}
	if err := validateBuildSources(recipe, paths, entryPoint); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	switch recipe {
	case goReleaseRecipe:
		source, ok := files["main.go"]
		if !ok {
			return nil, errors.New("Go release requires main.go")
		}
		compiler, err := exec.LookPath("go")
		if err != nil || !filepath.IsAbs(compiler) {
			return nil, errors.New("local Go toolchain unavailable")
		}
		return buildGoArtifact(ctx, compiler, source)
	case nodeReleaseRecipe:
		return buildNodeArtifact(paths, files)
	case javaReleaseRecipe:
		return buildJavaArtifact(ctx, files)
	case pythonReleaseRecipe:
		return buildPythonArtifact(paths, files, entryPoint)
	default:
		return nil, fmt.Errorf("unsupported managed release recipe %q", recipe)
	}
}

func buildGoArtifact(ctx context.Context, compiler string, source []byte) ([]byte, error) {
	dir, err := os.MkdirTemp("", "termferry-build-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	src := filepath.Join(dir, "src")
	if err = os.Mkdir(src, 0700); err != nil {
		return nil, err
	}
	if err = os.WriteFile(filepath.Join(src, "main.go"), source, 0600); err != nil {
		return nil, err
	}
	if err = os.WriteFile(filepath.Join(src, "go.mod"), []byte("module example.invalid/release\n\ngo 1.20\n"), 0600); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, compiler, "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w", "-o", "app", "main.go")
	cmd.Dir = src
	cmd.Env = []string{"HOME=" + dir, "TMPDIR=" + dir, "GOCACHE=" + filepath.Join(dir, "cache"), "GOENV=off", "GOTOOLCHAIN=local", "GOWORK=off", "GO111MODULE=on", "GOPATH=" + filepath.Join(dir, "gopath"), "GOPROXY=off", "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64"}
	if err = cmd.Run(); err != nil {
		return nil, fmt.Errorf("offline Go build failed: %w", err)
	}
	path := filepath.Join(src, "app")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&0100 == 0 || info.Size() < 1 || info.Size() > managedFileLimit {
		return nil, errors.New("invalid local build output")
	}
	data, err := os.ReadFile(path)
	if err != nil || int64(len(data)) != info.Size() {
		return nil, errors.New("incomplete local build output")
	}
	binary, err := elf.NewFile(bytes.NewReader(data))
	if err != nil || binary.Machine != elf.EM_X86_64 || binary.Type != elf.ET_EXEC || binary.Class != elf.ELFCLASS64 {
		return nil, errors.New("unexpected local build format")
	}
	return data, nil
}

func writeBuildSources(root string, files map[string][]byte) error {
	for path, data := range files {
		if !managedPath(path) {
			return fmt.Errorf("invalid build source path %q", path)
		}
		full := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			return err
		}
		if err := os.WriteFile(full, data, 0600); err != nil {
			return err
		}
	}
	return nil
}

func readBuildOutput(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > managedFileLimit {
		return nil, errors.New("invalid local build output")
	}
	return os.ReadFile(path)
}

// Use npm's package/ layout without running npm or evaluating project
// configuration. Only the approved snapshot can contribute archive entries.
func buildNodeArtifact(paths []string, files map[string][]byte) ([]byte, error) {
	var manifest struct{ Name, Version string }
	if json.Unmarshal(files["package.json"], &manifest) != nil || strings.TrimSpace(manifest.Name) == "" || strings.TrimSpace(manifest.Version) == "" {
		return nil, errors.New("invalid Node.js package name or version")
	}
	var buffer bytes.Buffer
	compressed := gzip.NewWriter(&buffer)
	archive := tar.NewWriter(compressed)
	sort.Strings(paths)
	for _, path := range paths {
		data := files[path]
		header := &tar.Header{Name: "package/" + path, Mode: 0644, Size: int64(len(data)), Typeflag: tar.TypeReg}
		if err := archive.WriteHeader(header); err != nil {
			return nil, err
		}
		if _, err := archive.Write(data); err != nil {
			return nil, err
		}
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	if err := compressed.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// Use one JDK for compilation and packaging. On macOS /usr/bin/javac can
// be a launcher with no registered JDK even when Homebrew installed one.
func releaseJavaBin(ctx context.Context) (string, error) {
	javac, err := exec.LookPath("javac")
	if err != nil || !filepath.IsAbs(javac) {
		return "", errors.New("local Java compiler unavailable")
	}
	bin := filepath.Dir(javac)
	if runtime.GOOS == "darwin" && javac == "/usr/bin/javac" {
		probe := exec.CommandContext(ctx, "/usr/libexec/java_home", "-F")
		probe.Env = []string{"PATH=/usr/bin:/bin"}
		if probe.Run() != nil {
			bin = ""
			for _, candidate := range []string{"/opt/homebrew/opt/openjdk/bin", "/usr/local/opt/openjdk/bin"} {
				if _, err := exec.LookPath(filepath.Join(candidate, "javac")); err == nil {
					bin = candidate
					break
				}
			}
			if bin == "" {
				return "", errors.New("no registered JDK or Homebrew OpenJDK found")
			}
		}
	}
	if _, err := exec.LookPath(filepath.Join(bin, "jar")); err != nil {
		return "", errors.New("jar unavailable alongside javac")
	}
	return bin, nil
}

func buildJavaArtifact(ctx context.Context, files map[string][]byte) ([]byte, error) {
	dir, err := os.MkdirTemp("", "termferry-java-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	src, classes := filepath.Join(dir, "src"), filepath.Join(dir, "classes")
	if err := os.MkdirAll(src, 0700); err != nil {
		return nil, err
	}
	if err := os.Mkdir(classes, 0700); err != nil {
		return nil, err
	}
	if err := writeBuildSources(src, files); err != nil {
		return nil, err
	}
	var sources []string
	for path := range files {
		if strings.HasSuffix(path, ".java") {
			sources = append(sources, filepath.Join(src, filepath.FromSlash(path)))
		}
	}
	if len(sources) == 0 {
		return nil, errors.New("Java release requires .java sources")
	}
	sort.Strings(sources)
	bin, err := releaseJavaBin(ctx)
	if err != nil {
		return nil, err
	}
	args := append([]string{"-encoding", "UTF-8", "-proc:none", "-classpath", classes, "-d", classes}, sources...)
	compile := exec.CommandContext(ctx, filepath.Join(bin, "javac"), args...)
	compile.Dir = dir
	compile.Env = []string{"HOME=" + dir, "TMPDIR=" + dir, "PATH=" + bin + ":/usr/bin:/bin"}
	if err := compile.Run(); err != nil {
		return nil, fmt.Errorf("Java compile failed: %w", err)
	}
	artifact := filepath.Join(dir, "app.jar")
	packageJar := exec.CommandContext(ctx, filepath.Join(bin, "jar"), "cf", artifact, "-C", classes, ".")
	packageJar.Dir = dir
	packageJar.Env = compile.Env
	if output, err := packageJar.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("Java jar packaging failed: %w: %s", err, strings.TrimSpace(string(output)))
	}
	data, err := readBuildOutput(artifact)
	if err != nil {
		return nil, err
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	for _, item := range archive.File {
		if strings.HasSuffix(item.Name, ".class") && item.UncompressedSize64 > 4 {
			return data, nil
		}
	}
	return nil, errors.New("Java archive has no classes")
}

// Build the zipapp in memory so neither the output nor host Python modules
// can become part of the source tree. No project code runs during packaging.
func buildPythonArtifact(paths []string, files map[string][]byte, entryPoint string) ([]byte, error) {
	var buffer bytes.Buffer
	zw := zip.NewWriter(&buffer)
	if entryPoint != "" {
		module, function, _ := strings.Cut(entryPoint, ":")
		main, err := zw.Create("__main__.py")
		if err != nil {
			return nil, err
		}
		if _, err = fmt.Fprintf(main, "from %s import %s\n%s()\n", module, function, function); err != nil {
			return nil, err
		}
	}
	sort.Strings(paths)
	for _, path := range paths {
		header := &zip.FileHeader{Name: filepath.ToSlash(path), Method: zip.Deflate}
		header.SetModTime(time.Unix(0, 0))
		writer, err := zw.CreateHeader(header)
		if err != nil {
			return nil, err
		}
		if _, err := writer.Write(files[path]); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func validateReleaseArtifact(data []byte) error {
	if len(data) == 0 || len(data) > managedFileLimit {
		return errors.New("invalid local build output")
	}
	return nil
}
