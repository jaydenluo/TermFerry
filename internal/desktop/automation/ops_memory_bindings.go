package automation

import (
	"termferry/internal/service"
	"termferry/internal/store"
)

func (a *Automation) SearchOpsMemories(scope store.OpsMemoryScope, query string) ([]store.OpsMemory, error) {
	return a.svc.SearchOpsMemories(scope, query)
}

func (a *Automation) SaveOpsMemory(scope store.OpsMemoryScope, entry store.OpsMemory) (store.OpsMemory, error) {
	return a.svc.SaveOpsMemory(scope, entry)
}

func (a *Automation) DeleteOpsMemory(scope store.OpsMemoryScope, id string, revision int) error {
	return a.svc.DeleteOpsMemory(scope, id, revision)
}

func (a *Automation) GetOpsReleaseBackupRule(serverID string) (*store.OpsReleaseBackupRule, error) {
	return a.svc.GetOpsReleaseBackupRule(serverID)
}

func (a *Automation) PreviewOpsReleaseBackupRule(scope store.OpsMemoryScope, enable bool) (service.OpsReleaseBackupPreview, error) {
	return a.svc.PreviewOpsReleaseBackupRule(scope, enable)
}

func (a *Automation) ConfirmOpsReleaseBackupRule(scope store.OpsMemoryScope, token string) (*store.OpsReleaseBackupRule, error) {
	return a.svc.ConfirmOpsReleaseBackupRule(scope, token)
}

func (a *Automation) ProjectLocalOnly(scope store.OpsMemoryScope) (bool, error) {
	return a.svc.ProjectLocalOnly(scope)
}

func (a *Automation) SetProjectLocalOnly(scope store.OpsMemoryScope, enabled bool) error {
	return a.svc.SetProjectLocalOnly(scope, enabled)
}
