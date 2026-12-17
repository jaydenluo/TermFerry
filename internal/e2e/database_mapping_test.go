package e2e

import (
	"context"
	"strings"
	"testing"

	"termferry/internal/service"
)

func savedDatabaseMapping(t *testing.T, ctx context.Context, svc *service.Service, mode string, source, target service.DatabaseCompareEndpoint,
	create bool, override func(*service.DatabaseMappingRule)) service.DatabaseMappingRule {
	t.Helper()
	input := service.DatabaseMappingInput{
		Source: source, Target: target, Mode: mode, CreateTarget: create, Action: "suggest",
		Rules: []service.DatabaseMappingRule{{Source: source.Table, Target: target.Table}},
	}
	suggested, err := svc.ConfigureDatabaseMapping(ctx, input)
	if err != nil || len(suggested.Rules) != 1 || len(suggested.Rules[0].Fields) == 0 {
		t.Fatalf("suggest %s mapping: %+v / %v", mode, suggested, err)
	}
	if override != nil {
		override(&suggested.Rules[0])
	}
	input.Action, input.Rules = "save", suggested.Rules
	if _, err := svc.ConfigureDatabaseMapping(ctx, input); err != nil {
		t.Fatalf("save %s mapping: %v", mode, err)
	}
	input.Action, input.Rules = "load", nil
	loaded, err := svc.ConfigureDatabaseMapping(ctx, input)
	if err != nil || len(loaded.Rules) != 1 || loaded.Rules[0].Stamp != suggested.Rules[0].Stamp {
		t.Fatalf("reload %s mapping: %+v / %v", mode, loaded, err)
	}
	return loaded.Rules[0]
}

func assertStaleDatabaseMapping(t *testing.T, ctx context.Context, svc *service.Service, source, target service.DatabaseCompareEndpoint) {
	t.Helper()
	result, err := svc.ConfigureDatabaseMapping(ctx, service.DatabaseMappingInput{Source: source, Target: target, Mode: "difference", Action: "load"})
	if err == nil || !strings.Contains(err.Error(), "重新选择") || len(result.Rules) != 0 {
		t.Fatalf("expected stale mapping, got %+v / %v", result, err)
	}
}
