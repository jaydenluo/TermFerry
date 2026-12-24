package automation

import (
	"context"
	"sync"

	"termferry/internal/desktop/native"
	"termferry/internal/service"
)

type Automation struct {
	ctx         func() context.Context
	svc         *service.Service
	dialogs     *native.Native
	mcp         desktopMCP
	agentMu     sync.Mutex
	hostRuns    map[string]hostRun
	agentRunID  string
	agentCancel context.CancelFunc
	agentTask   *service.AgentTask
}

func New(svc *service.Service, ctx func() context.Context, dialogs *native.Native) *Automation {
	return &Automation{svc: svc, ctx: ctx, dialogs: dialogs}
}

// These Go entry points take identities from the local Agent and MCP
// authenticator. Invocation capabilities stay inside their Go entry.
func (a *Automation) openAgentToolSession(localClientID string) (*service.ToolSession, error) {
	return a.svc.OpenAgentToolSession(localClientID)
}

func (a *Automation) openMCPToolSession(authenticatedClientID string) (*service.ToolSession, error) {
	return a.svc.OpenMCPToolSession(authenticatedClientID)
}

// Start registers the desktop approval handler.
func Start(a *Automation) {
	a.svc.SetToolApprovalHandler(a.requestToolApproval)
}

func Close(a *Automation) {
	a.agentMu.Lock()
	if a.agentCancel != nil {
		a.agentCancel()
	}
	for _, run := range a.hostRuns {
		run.cancel()
	}
	a.agentMu.Unlock()
	_ = a.SetMCPEnabled(false)
}
