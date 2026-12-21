package automation

import (
	"context"
	"sync"

	"github.com/google/uuid"
	"github.com/wailsapp/wails/v2/pkg/runtime"
	"termferry/internal/service"
)

// The desktop event channel is the trusted interaction boundary. The response
// topic is minted per request and never returned through ToolSession.
func (a *Automation) requestToolApproval(ctx context.Context, approval service.ToolApproval) bool {
	if a.ctx() == nil || a.ctx().Value("events") == nil || ctx.Err() != nil {
		return false
	}
	return awaitToolApproval(ctx, approval,
		func(name string, callback func(...interface{})) func() {
			runtime.EventsOn(a.ctx(), name, callback)
			return func() { runtime.EventsOff(a.ctx(), name) }
		},
		func(name string, data ...interface{}) { runtime.EventsEmit(a.ctx(), name, data...) })
}

func awaitToolApproval(ctx context.Context, approval service.ToolApproval, subscribe func(string, func(...interface{})) func(), emit func(string, ...interface{})) bool {
	replyEvent := "tool:approval:reply:" + uuid.NewString()
	decision := make(chan bool, 1)
	var once sync.Once
	stop := subscribe(replyEvent, func(data ...interface{}) {
		if len(data) != 1 {
			return
		}
		accepted, ok := data[0].(bool)
		if ok {
			once.Do(func() { decision <- accepted })
		}
	})
	defer func() {
		stop()
		emit("tool:approval:closed", replyEvent)
	}()
	emit("tool:approval", replyEvent, approval)
	select {
	case accepted := <-decision:
		return accepted && ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}
