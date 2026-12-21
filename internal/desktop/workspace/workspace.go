package workspace

import (
	"context"
	"sync"

	"termferry/internal/service"
	"termferry/internal/terminal"
)

type Workspace struct {
	ctx             func() context.Context
	svc             *service.Service
	cancelCodex     func(string) bool
	authReplies     sync.Map
	connectionTests sync.Map
	rsyncInstalls   sync.Map
	transfers       workspaceTransferQueue
	termServer      *terminal.Server
}

func New(svc *service.Service, ctx func() context.Context, cancelCodex func(string) bool) *Workspace {
	return &Workspace{svc: svc, ctx: ctx, cancelCodex: cancelCodex}
}
