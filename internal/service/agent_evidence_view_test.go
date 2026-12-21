package service

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestB05EvidenceReplayOnlyForKnownReads(t *testing.T) {
	action := agentAction{Name: "database.compare", Arguments: json.RawMessage(`{"sourceTable":"orders","targetTable":"orders_copy"}`)}
	result := ToolResult{Status: ToolSucceeded, workspaceID: "east", peerWorkspaceID: "west",
		ToolOutput: ToolOutput{Content: map[string]any{"changes": []string{"fixture column"}, "value": "[redacted]"}}}
	peer := ToolResource{Handle: "peer", Kind: ToolDatabaseResource, ResourceID: "profile/shop/public"}
	view := makeAgentEvidenceView(action, result, peer)
	if view == nil || view.WorkspaceID != "east" || view.PeerWorkspaceID != "west" ||
		view.PeerSource.ResourceID != peer.ResourceID || !strings.Contains(view.Snapshot, "fixture column") {
		t.Fatalf("missing replay provenance: %#v", view)
	}
	if !json.Valid([]byte(view.Arguments)) || !json.Valid([]byte(view.Snapshot)) {
		t.Fatal("snapshot and arguments must remain complete JSON")
	}
	evidence := AgentEvidence{ID: "E1", Status: ToolSucceeded, Content: "bounded", View: view, At: time.Now()}
	prompt := agentPrompt("goal", "selected", nil, AgentRunResult{Mode: AgentDiagnose, Evidence: []AgentEvidence{evidence}}, nil)
	if strings.Contains(prompt, "fixture column") || strings.Contains(prompt, "peerWorkspaceId") {
		t.Fatal("desktop replay leaked into the model prompt")
	}
	result.Status = ToolFailed
	if failed := makeAgentEvidenceView(action, result, peer); failed == nil || failed.Arguments != "" {
		t.Fatal("failed read must not enable navigation")
	}
	action.Name = "write.file"
	if makeAgentEvidenceView(action, result, peer) != nil {
		t.Fatal("unknown or mutating tool received a navigation view")
	}
	action.Name = "disk.scan"
	result.ToolOutput.Content = strings.Repeat("x", 2<<20)
	if omitted := makeAgentEvidenceView(action, result, ToolResource{}); !omitted.SnapshotOmitted || omitted.Snapshot != "" {
		t.Fatal("oversized snapshot must be explicitly omitted")
	}
}
