package automation

import (
	"termferry/internal/service"
	"termferry/internal/store"
)

func (a *Automation) GetAIPolicy() (service.AIPolicy, error) { return a.svc.GetAIPolicy() }
func (a *Automation) SaveAIPolicy(p service.AIPolicy) error  { return a.svc.SaveAIPolicy(p) }
func (a *Automation) AIUsage() ([]store.AIUsage, error)      { return a.svc.AIUsage() }
func (a *Automation) TestAIRoute(purpose string) (service.AIReply, error) {
	return a.svc.TestAIRoute(a.ctx(), purpose)
}
