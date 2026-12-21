package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

var (
	pythonEntryPoint   = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*(\.[a-zA-Z_][a-zA-Z0-9_]*)*:[a-zA-Z_][a-zA-Z0-9_]*$`)
	releaseContainerID = regexp.MustCompile(`^[a-f0-9]{64}$`)
	releaseHealthPath  = regexp.MustCompile(`^/[A-Za-z0-9._~/%-]{0,255}$`)
)

type managedRelease struct {
	Build        string               `json:"build,omitempty"`
	ID           string               `json:"id"`
	Files        []managedTransfer    `json:"files"`
	Sources      []string             `json:"sources,omitempty"`
	EntryPoint   string               `json:"entryPoint,omitempty"`
	Nginx        bool                 `json:"nginx"`
	ContainerID  string               `json:"containerId,omitempty"`
	HealthPort   int                  `json:"healthPort"`
	HealthPath   string               `json:"healthPath"`
	HealthChecks []managedHealthCheck `json:"healthChecks,omitempty"`
}

type managedHealthCheck struct {
	Port int    `json:"port"`
	Path string `json:"path"`
}

type releaseReference struct {
	ID string `json:"id"`
}

func validateReleaseID(id string) error {
	parsed, err := uuid.Parse(id)
	if err != nil || parsed == uuid.Nil || parsed.String() != id {
		return ErrToolArguments
	}
	return nil
}

func validateManagedRelease(release managedRelease) error {
	if validateReleaseID(release.ID) != nil || (!release.Nginx && release.ContainerID == "") ||
		(release.ContainerID != "" && !releaseContainerID.MatchString(release.ContainerID)) {
		return ErrToolArguments
	}
	checks := release.HealthChecks
	if len(checks) == 0 {
		checks = []managedHealthCheck{{Port: release.HealthPort, Path: release.HealthPath}}
	}
	if len(checks) > 8 || len(release.HealthChecks) > 0 && (release.HealthPort != 0 || release.HealthPath != "") {
		return ErrToolArguments
	}
	seenChecks := make(map[string]bool, len(checks))
	for _, check := range checks {
		if check.Port < 1 || check.Port > 65535 || !releaseHealthPath.MatchString(check.Path) {
			return ErrToolArguments
		}
		key := fmt.Sprintf("%d:%s", check.Port, check.Path)
		if seenChecks[key] {
			return ErrToolArguments
		}
		seenChecks[key] = true
	}
	if release.Build == "" {
		if len(release.Sources) != 0 || release.EntryPoint != "" {
			return ErrToolArguments
		}
	} else {
		if len(release.Files) == 0 || len(release.Sources) > 32 {
			return ErrToolArguments
		}
		// Only the first mapping names the in-memory build. The remaining
		// mappings are existing files covered by the same backup and rollback.
		for _, companion := range release.Files[1:] {
			if companion.LocalPath == release.Files[0].LocalPath {
				return ErrToolArguments
			}
		}
		if err := validateBuildSources(release.Build, releaseSourcePaths(release), release.EntryPoint); err != nil {
			return err
		}
	}
	for _, file := range release.Files {
		if file.Delete {
			return ErrToolArguments
		}
	}
	return validateManagedSync(managedSync{Direction: "upload", Files: release.Files})
}

func validateBuildSources(recipe string, sources []string, entry string) error {
	if recipe != pythonReleaseRecipe && entry != "" {
		return ErrToolArguments
	}
	seen := make(map[string]bool, len(sources))
	for _, path := range sources {
		if !managedPath(path) || seen[path] {
			return ErrToolArguments
		}
		seen[path] = true
		switch recipe {
		case goReleaseRecipe:
			if path != "main.go" {
				return ErrToolArguments
			}
		case nodeReleaseRecipe:
			for _, part := range strings.Split(path, "/") {
				if strings.EqualFold(part, ".npmrc") || strings.EqualFold(part, "node_modules") {
					return ErrToolArguments
				}
			}
		case javaReleaseRecipe:
			if !strings.HasSuffix(path, ".java") {
				return ErrToolArguments
			}
		case pythonReleaseRecipe:
			if !strings.HasSuffix(path, ".py") {
				return ErrToolArguments
			}
		default:
			return ErrToolArguments
		}
	}
	if len(seen) == 0 || recipe == nodeReleaseRecipe && !seen["package.json"] {
		return ErrToolArguments
	}
	if entry != "" {
		module, _, _ := strings.Cut(entry, ":")
		module = strings.ReplaceAll(module, ".", "/")
		if !pythonEntryPoint.MatchString(entry) || seen["__main__.py"] || (!seen[module+".py"] && !seen[module+"/__init__.py"]) {
			return ErrToolArguments
		}
	}
	return nil
}

func (s *Service) releaseStatus(ctx context.Context, target ToolTarget, reference releaseReference) (ToolOutput, error) {
	var result struct {
		Status string `json:"status"`
	}
	backup := ".termferry-change-" + reference.ID
	err := s.managedFileOperation(ctx, target, map[string]any{"operation": "release_status", "backup": backup}, &result)
	if err != nil {
		return ToolOutput{}, err
	}
	return ToolOutput{Content: map[string]any{"releaseId": reference.ID, "serverId": target.ServerID, "status": result.Status}}, nil
}

func (s *Service) planManagedRelease(ctx context.Context, target ToolTarget, release managedRelease) (managedPlan, error) {
	if release.Build != "" && target.releaseBuild == nil {
		return managedPlan{}, ErrToolDenied
	}
	rule, err := s.GetOpsReleaseBackupRule(target.ServerID)
	if err != nil {
		return managedPlan{}, err
	}
	status, err := s.releaseStatus(ctx, target, releaseReference{ID: release.ID})
	if err != nil {
		return managedPlan{}, err
	}
	if state := status.Content.(map[string]any)["status"]; state != "absent" && state != "prepared" {
		return managedPlan{}, fmt.Errorf("release %s already exists on %s (%s)", release.ID, target.ServerID, state)
	}
	plan, err := s.planManagedSync(ctx, target, managedSync{Direction: "upload", Files: release.Files})
	if err != nil {
		return plan, err
	}
	var observed struct {
		Container string `json:"container"`
	}
	err = s.managedFileOperation(ctx, target, map[string]any{
		"operation": "inspect_release", "serviceRelease": true, "release": release,
	}, &observed)
	if err != nil {
		return managedPlan{}, err
	}
	version, err := json.Marshal([]any{plan.preview.Version, release, observed.Container})
	if err != nil {
		return managedPlan{}, err
	}
	plan.release, plan.observed = &release, observed.Container
	plan.backup.Directory, plan.backup.ServiceRelease = ".termferry-change-"+release.ID, true
	plan.preview.Version = managedChecksum(version)
	plan.preview.Risk = "high"
	plan.preview.Impact = "Publish local build artifacts to this host. Restore application files and service activation if verification fails. Database operations are outside this release."
	if rule != nil {
		plan.preview.Impact += " Production host rule requires a verified backup before applying the release."
	}
	plan.preview.Command = fmt.Sprintf("Release %s on %s", release.ID, target.ServerID)
	if build := target.releaseBuild; build != nil {
		plan.preview.Command += fmt.Sprintf("\nPublish %s from %q (source SHA-256 %s), artifact SHA-256 %s", release.Build, target.peer.ResourceID, build.sourceHash, build.hash)
	}
	if release.Nginx {
		plan.preview.Command += "\nnginx -t\nnginx -s reload"
	}
	if release.ContainerID != "" {
		plan.preview.Command += "\ndocker restart " + release.ContainerID
	}
	if len(release.HealthChecks) == 0 {
		plan.preview.Verification = fmt.Sprintf("Verify the published files and HTTP 2xx from 127.0.0.1:%d%s.", release.HealthPort, release.HealthPath)
	} else {
		plan.preview.Verification = "Verify the published files and HTTP 2xx from every endpoint:"
		for _, check := range release.HealthChecks {
			plan.preview.Verification += fmt.Sprintf("\nGET http://127.0.0.1:%d%s", check.Port, check.Path)
		}
	}
	return plan, nil
}

func (s *Service) registerManagedReleaseTools() error {
	return errors.Join(
		registerTool(s, "files.release_status", ToolDirectoryResource, 0, func(ref releaseReference) error {
			return validateReleaseID(ref.ID)
		}, s.releaseStatus),
		registerManagedFiles(s, "files.release", ToolLocalDirectoryResource, ToolWrite|toolRelease, validateManagedRelease,
			s.planManagedRelease, func(target ToolTarget, _ managedRelease) ToolTarget { return target }),
	)
}
