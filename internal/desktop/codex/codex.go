package codex

import (
	"context"
	"sync"

	"termferry/internal/service"
)

type Codex struct {
	ctx           func() context.Context
	svc           *service.Service
	codexInstalls sync.Map
}

func New(svc *service.Service, ctx func() context.Context) *Codex {
	return &Codex{svc: svc, ctx: ctx}
}
