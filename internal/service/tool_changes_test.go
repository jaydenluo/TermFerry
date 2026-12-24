package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Existing permission/routing fixtures use an in-memory change policy.
// Actual recovery behavior is exercised against a temporary file below.
func allowFixtureChange(t *testing.T, s *Service, name string) {
	t.Helper()
	err := s.configureToolChange(name, toolChangePolicy{
		inspect: func(context.Context, ToolTarget, json.RawMessage) (ToolChangePreview, error) {
			return ToolChangePreview{Version: "fixture", Command: name, Impact: "fixture", Verification: "fixture", Recovery: "fixture", Risk: "low"}, nil
		},
		backup:         func(context.Context, ToolTarget, json.RawMessage, string) (string, error) { return "fixture", nil },
		verifyBackup:   func(context.Context, ToolTarget, json.RawMessage, string, string) error { return nil },
		verify:         func(context.Context, ToolTarget, json.RawMessage) error { return nil },
		restore:        func(context.Context, ToolTarget, json.RawMessage, string) error { return nil },
		verifyRestored: func(context.Context, ToolTarget, json.RawMessage, string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	s.SetToolApprovalHandler(func(context.Context, ToolApproval) bool { return true })
}

func TestManagedToolChange(t *testing.T) {
	for _, scenario := range []string{
		"approved", "rejected", "expired", "changed", "preview_changed", "prohibited",
		"backup_failure", "backup_unverified", "backup_changed", "backup_removed", "prohibited_during_backup_verification",
		"verify_failure", "restore_failure", "restore_unverified", "autonomous", "mcp_preapproved", "unlisted", "production", "concurrent",
	} {
		t.Run(scenario, func(t *testing.T) {
			s, spec := toolTestService(t)
			s.workspaces["ws"].transferTarget.Host = "isolated.example"
			path := filepath.Join(t.TempDir(), "config")
			artifact := path + ".backup"
			if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
				t.Fatal(err)
			}
			read := func() string {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Error(err)
				}
				return string(data)
			}
			var writes, approvals, backups, restores atomic.Int32
			prohibited := scenario == "prohibited"
			difference := "-before\n+after"
			if err := registerTool(s, "fixture.change", spec.Kind, ToolWrite, func(struct{}) error { return nil },
				func(ctx context.Context, target ToolTarget, _ struct{}) (ToolOutput, error) {
					if ctx.Err() != nil || target.changeVersion != read() || target.changeBackup != artifact {
						return ToolOutput{}, ErrToolDenied
					}
					writes.Add(1)
					return ToolOutput{}, os.WriteFile(path, []byte("after"), 0600)
				}); err != nil {
				t.Fatal(err)
			}
			policy := toolChangePolicy{
				inspect: func(context.Context, ToolTarget, json.RawMessage) (ToolChangePreview, error) {
					if scenario == "backup_removed" && backups.Load() == 1 {
						if err := os.Remove(artifact); err != nil {
							return ToolChangePreview{}, err
						}
					}
					return ToolChangePreview{Version: read(), Command: "replace config", Difference: difference, Impact: "config", Risk: "low", Verification: "read config", Recovery: "restore config backup", Prohibited: prohibited}, nil
				},
				backup: func(_ context.Context, _ ToolTarget, _ json.RawMessage, version string) (string, error) {
					backups.Add(1)
					if scenario == "backup_failure" {
						return "", errors.New("backup failed")
					}
					if scenario == "backup_changed" {
						_ = os.WriteFile(path, []byte("external"), 0600)
					}
					return artifact, os.WriteFile(artifact, []byte(version), 0600)
				},
				verifyBackup: func(_ context.Context, _ ToolTarget, _ json.RawMessage, version, backup string) error {
					data, err := os.ReadFile(backup)
					if err != nil || scenario == "backup_unverified" || version != string(data) {
						return errors.New("unverified backup")
					}
					if scenario == "prohibited_during_backup_verification" {
						prohibited = true
					}
					return nil
				},
				verify: func(context.Context, ToolTarget, json.RawMessage) error {
					if strings.Contains(scenario, "failure") || scenario == "restore_unverified" || read() != "after" {
						return errors.New("verification failure")
					}
					return nil
				},
				restore: func(_ context.Context, _ ToolTarget, _ json.RawMessage, backup string) error {
					restores.Add(1)
					if scenario == "restore_failure" {
						return errors.New("restore failed")
					}
					data, err := os.ReadFile(backup)
					if err != nil {
						return err
					}
					return os.WriteFile(path, data, 0600)
				},
				verifyRestored: func(_ context.Context, _ ToolTarget, _ json.RawMessage, version string) error {
					if scenario == "restore_unverified" || read() != version {
						return errors.New("restore unverified")
					}
					return nil
				},
			}
			if err := s.configureToolChange("fixture.change", policy); err != nil {
				t.Fatal(err)
			}
			s.SetToolApprovalHandler(func(ctx context.Context, approval ToolApproval) bool {
				n := approvals.Add(1)
				if approval.Caller != "external" || approval.Target.Account != "alice" || approval.Host != "isolated.example" || approval.Difference == "" || approval.Verification == "" || approval.Recovery == "" || approval.Command == "" || approval.ExpiresAt.IsZero() {
					t.Error("incomplete approval", approval)
				}
				switch scenario {
				case "rejected", "mcp_preapproved", "unlisted", "production":
					return false
				case "expired":
					<-ctx.Done()
					return true
				case "changed":
					_ = os.WriteFile(path, []byte("external"), 0600)
				case "preview_changed":
					difference = "-before\n+unexpected"
				case "concurrent":
					return n == 1
				}
				return true
			})
			open := s.OpenMCPToolSession
			if scenario == "autonomous" || scenario == "unlisted" || scenario == "production" {
				open = s.OpenAgentToolSession
			}
			session, err := open("external")
			if err != nil {
				t.Fatal(err)
			}
			rule := ToolRule{Mode: ToolAutonomous, Permissions: ToolWrite, ExpiresAt: time.Now().Add(time.Minute)}
			if scenario == "autonomous" || scenario == "mcp_preapproved" || scenario == "unlisted" || scenario == "production" {
				rule.NonProduction = scenario != "production"
				rule.AutonomousActions = []ToolActionAuthorization{{Name: "fixture.change", Arguments: json.RawMessage("{}")}}
				if scenario == "unlisted" {
					rule.AutonomousActions[0].Arguments = json.RawMessage("{ }")
				}
			}
			handle := toolTestGrant(t, s, session, spec, rule)
			ctx := t.Context()
			if scenario == "expired" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 30*time.Millisecond)
				defer cancel()
			}
			var phases []string
			if scenario != "concurrent" {
				ctx = context.WithValue(ctx, changeEventKey{}, func(phase string) { phases = append(phases, phase) })
			}
			request := ToolRequest{Name: "fixture.change", Resource: handle, Arguments: json.RawMessage("{}")}
			call, err := session.Start(ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "concurrent" {
				second, err := session.Start(ctx, request)
				if err != nil {
					t.Fatal(err)
				}
				<-second.Done
			}
			result := <-call.Done
			want := map[string]string{"approved": "inspecting approval rechecking backing_up applying verifying verified", "rejected": "inspecting approval", "verify_failure": "inspecting approval rechecking backing_up applying verifying restoring restored", "restore_failure": "inspecting approval rechecking backing_up applying verifying restoring recovery_required"}
			if sequence := want[scenario]; sequence != "" && (strings.Join(phases, " ") != sequence || result.changeState != phases[len(phases)-1]) {
				t.Fatalf("wrong action trail %v, outcome %s", phases, result.changeState)
			}
			switch scenario {
			case "approved", "autonomous", "concurrent":
				if read() != "after" || writes.Load() != 1 || backups.Load() != 1 {
					t.Fatalf("change count: %d %d %s", writes.Load(), backups.Load(), read())
				}
				if scenario == "autonomous" && approvals.Load() != 0 {
					t.Fatal("authorized action prompted")
				}
			case "verify_failure":
				if result.Status != ToolFailed || read() != "before" || restores.Load() != 1 {
					t.Fatalf("recovery: %+v, %s", result, read())
				}
			case "restore_failure", "restore_unverified":
				if !errors.Is(result.Err, ErrToolRecoveryRequired) || restores.Load() != 1 ||
					!strings.Contains(result.Err.Error(), artifact) || !strings.Contains(result.Err.Error(), "restore config backup") {
					t.Fatalf("manual action: %+v", result)
				}
				next, err := session.Start(ctx, request)
				if err != nil {
					t.Fatal(err)
				}
				if nextResult := <-next.Done; !errors.Is(nextResult.Err, ErrToolRecoveryRequired) || writes.Load() != 1 {
					t.Fatalf("blocked retry: %+v", nextResult)
				}
			default:
				if scenario == "mcp_preapproved" && (approvals.Load() != 1 || backups.Load() != 0 || read() != "before") {
					t.Fatal("MCP must always require fresh approval before backup and write")
				}
				if writes.Load() != 0 || result.Status == ToolSucceeded {
					t.Fatalf("unexpected change: %+v writes=%d", result, writes.Load())
				}
				if scenario == "preview_changed" && (backups.Load() != 0 || read() != "before") {
					t.Fatalf("approval survived a changed preview: %+v", result)
				}
				if scenario == "prohibited_during_backup_verification" && (!errors.Is(result.Err, ErrToolDenied) || backups.Load() != 1 || read() != "before") {
					t.Fatalf("updated policy did not block approved change: %+v", result)
				}
			}
		})
	}
}

func TestDatabaseChangeApprovalIdentityAndProtection(t *testing.T) {
	s, _ := toolTestService(t)
	ws := s.workspaces["ws"]
	ws.transferTarget.Host = "isolated-bastion.example"
	db := &toolDatabase{profile: DatabaseProfile{Host: "2001:db8::10", Port: 5432, Transport: "tcp", Environment: "test"}}
	grant := &toolGrant{database: db, nonProduction: true}
	target := ToolTarget{grant: grant, workspace: ws}
	if got := target.approvalHost(); got != "[2001:db8::10]:5432" {
		t.Fatalf("approval host = %q", got)
	}
	if grant.requiresInteractiveChange() {
		t.Fatal("explicitly classified test database requires protection")
	}
	for _, environment := range []string{"production", ""} {
		db.profile.Environment = environment
		if !grant.requiresInteractiveChange() {
			t.Fatalf("unexpected autonomous policy for %q environment", environment)
		}
	}

	db.profile.ReadOnly = true
	state := &toolSessionState{grants: make(map[string]*toolGrant)}
	spec := ToolResourceSpec{Kind: ToolDatabaseResource}
	handle, err := s.grantToolLocked(state, ws, spec, ToolRule{
		Mode: ToolAutonomous, Permissions: ToolWrite | ToolShell | ToolElevate, ExpiresAt: time.Now().Add(time.Minute),
	}, db, nil)
	if err != nil {
		t.Fatal(err)
	}
	if state.grants[handle].permissions != 0 {
		t.Fatal("read-only database grant retained mutation permissions")
	}
}

func TestUnmanagedChangeCannotExecute(t *testing.T) {
	s, spec := toolTestService(t)
	if err := registerTool(s, "unmanaged", spec.Kind, ToolWrite, func(struct{}) error { return nil },
		func(context.Context, ToolTarget, struct{}) (ToolOutput, error) {
			t.Error("unmanaged mutation executed")
			return ToolOutput{}, nil
		}); err != nil {
		t.Fatal(err)
	}
	session, err := s.OpenRemoteModelToolSession("model")
	if err != nil {
		t.Fatal(err)
	}
	handle := toolTestGrant(t, s, session, spec, ToolRule{Mode: ToolAutonomous, Permissions: ToolWrite, ExpiresAt: time.Now().Add(time.Minute)})
	toolTestDenied(t, session, handle, "unmanaged")
	allowFixtureChange(t, s, "unmanaged")
	s.SetToolApprovalHandler(nil)
	result := <-toolTestStart(t, session, handle, "unmanaged").Done
	if !errors.Is(result.Err, ErrToolDenied) {
		t.Fatal(result)
	}
}
