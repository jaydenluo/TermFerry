package database

import (
	"context"
	"sync"

	"termferry/internal/desktop/native"
	"termferry/internal/service"
)

type Database struct {
	ctx              func() context.Context
	svc              *service.Service
	dialogs          *native.Native
	databaseRequests sync.Map
}

func New(svc *service.Service, ctx func() context.Context, dialogs *native.Native) *Database {
	return &Database{svc: svc, ctx: ctx, dialogs: dialogs}
}
