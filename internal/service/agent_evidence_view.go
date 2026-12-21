package service

import "encoding/json"

// AgentEvidenceView is a desktop-only replay of the authorized tool call.
// It is excluded from model prompts and never interpreted as an executable action.
type AgentEvidenceView struct {
	WorkspaceID     string        `json:"workspaceId"`
	PeerWorkspaceID string        `json:"peerWorkspaceId,omitempty"`
	PeerSource      *ToolResource `json:"peerSource,omitempty"`
	Arguments       string        `json:"arguments,omitempty"`
	Snapshot        string        `json:"snapshot,omitempty"`
	SnapshotOmitted bool          `json:"snapshotOmitted,omitempty"`
}

func makeAgentEvidenceView(action agentAction, result ToolResult, peer ToolResource) *AgentEvidenceView {
	switch action.Name {
	case diagnosticHostTool, diagnosticDiskTool, "files.search", "files.read_lines", "files.compare",
		"database.catalog", "database.structure", "database.query", "database.explain", "database.slow_queries", "database.compare":
	default:
		return nil
	}
	view := &AgentEvidenceView{WorkspaceID: result.workspaceID, PeerWorkspaceID: result.peerWorkspaceID}
	if peer.Handle != "" {
		view.PeerSource = &peer
	}
	// Arguments only accompany a successfully authorized and validated read.
	// Do not reconstruct navigation from a model's natural-language response.
	if result.Status == ToolSucceeded && SanitizeText(string(action.Arguments)) == string(action.Arguments) {
		view.Arguments = string(action.Arguments)
	}
	if result.Content != nil {
		snapshot, err := json.Marshal(SanitizeValue(result.Content))
		if err == nil && len(snapshot) <= 2<<20 {
			view.Snapshot = string(snapshot)
		} else {
			view.SnapshotOmitted = true
		}
	}
	return view
}
