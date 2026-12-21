package team

import (
	"context"

	"termferry/internal/service"
	"termferry/internal/team"
)

func (a *Team) GetTeamConnection(create bool) (service.TeamConnection, error) {
	return a.svc.TeamConnection(create)
}

func (a *Team) ConnectTeam(endpoint string) (service.TeamConnection, error) {
	return a.svc.ConnectTeam(context.Background(), endpoint)
}

func (a *Team) DisconnectTeam() error { return a.svc.DisconnectTeam() }

func (a *Team) TeamRequest(input team.Request) (team.Response, error) {
	return a.svc.TeamRequest(context.Background(), input)
}

func (a *Team) PreviewTeamText(value string) string { return service.SanitizeTeamText(value) }
