package inspection

import (
	"context"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"termferry/internal/inspectionnotify"
	"termferry/internal/service"
)

type Inspection struct {
	ctx              func() context.Context
	svc              *service.Service
	inspectionAlerts *inspectionnotify.Center
}

// New creates the notification center before Wails starts the window.
func New(svc *service.Service, ctx func() context.Context) *Inspection {
	return &Inspection{svc: svc, ctx: ctx, inspectionAlerts: inspectionnotify.New()}
}

func Start(a *Inspection, ctx context.Context) {
	changed := func() { wailsruntime.EventsEmit(ctx, "inspection:changed") }
	a.inspectionAlerts.Bind(changed, func() {
		if wailsruntime.WindowIsMinimised(ctx) {
			wailsruntime.WindowUnminimise(ctx)
		}
		wailsruntime.WindowShow(ctx)
		changed()
	})
	a.svc.StartInspections(ctx, func(notices []service.InspectionNotice) {
		for _, notice := range notices {
			a.inspectionAlerts.Post(notice.ID, notice.Kind)
		}
		changed()
	})
}

func Close(a *Inspection) {
	if a.inspectionAlerts != nil {
		a.inspectionAlerts.Close()
	}
}
