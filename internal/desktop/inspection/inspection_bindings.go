package inspection

import (
	"termferry/internal/inspectionhost"
	"termferry/internal/inspectionnotify"
	"termferry/internal/service"
)

func (a *Inspection) GetInspectionNotificationStatus() inspectionnotify.Status {
	if a.inspectionAlerts == nil {
		return inspectionnotify.Status{Permission: "unavailable"}
	}
	return a.inspectionAlerts.Status()
}

func (a *Inspection) RequestInspectionNotifications() {
	if a.inspectionAlerts != nil {
		a.inspectionAlerts.RequestPermission()
	}
}

func (a *Inspection) GetInspections() (service.InspectionState, error) {
	return a.svc.GetInspections()
}

func (a *Inspection) AddInspection(rule service.InspectionRule) error {
	return a.svc.AddInspection(rule)
}

func (a *Inspection) AddInspections(rules []service.InspectionRule) error {
	return a.svc.AddInspections(rules)
}

func (a *Inspection) EditInspection(original service.InspectionRule, interval int, threshold float64) error {
	return a.svc.EditInspection(original, interval, threshold)
}

func (a *Inspection) RemoveInspection(id string) error {
	return a.svc.RemoveInspection(id)
}

func (a *Inspection) DiagnoseInspection(id string) (service.InspectionSample, error) {
	return a.svc.DiagnoseInspection(a.ctx(), id)
}

func (a *Inspection) IgnoreInspectionEvent(id string) error {
	return a.svc.IgnoreInspectionEvent(id)
}

func (a *Inspection) SetInspectionAutoRepair(enabled bool) error {
	return a.svc.SetInspectionAutoRepair(enabled)
}

func (a *Inspection) AuthorizeInspectionStart(id string, cooldownMinutes, validMinutes int) error {
	return a.svc.AuthorizeInspectionStart(id, cooldownMinutes, validMinutes)
}

func (a *Inspection) RevokeInspectionStart(id string) error {
	return a.svc.RevokeInspectionStart(id)
}

func (a *Inspection) GetInspectionBackground() (service.InspectionBackground, error) {
	return a.svc.InspectionBackground()
}

func (a *Inspection) ConfigureInspectionBackground(action string) error {
	host, err := inspectionhost.New(a.svc.DataDir())
	if err != nil {
		return err
	}
	return a.svc.ConfigureInspectionBackground(host, action)
}
