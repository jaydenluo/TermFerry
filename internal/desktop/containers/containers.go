package containers

import (
	"context"
	"sync"

	"termferry/internal/service"
)

type Containers struct {
	ctx           func() context.Context
	svc           *service.Service
	dockerQueries sync.Map
}

func New(svc *service.Service, ctx func() context.Context) *Containers {
	return &Containers{svc: svc, ctx: ctx}
}
