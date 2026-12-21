package team

import (
	"termferry/internal/service"
)

type Team struct {
	svc *service.Service
}

func New(svc *service.Service) *Team {
	return &Team{svc: svc}
}
