package automation

import "termferry/internal/aimodel"

func (a *Automation) ListAIModels() ([]aimodel.Config, error) {
	items, err := a.svc.ListAIModels()
	for i := range items {
		items[i].EffortLevels = items[i].EffortCount()
	}
	return items, err
}
func (a *Automation) SaveAIModel(config aimodel.Config, key string, clearKey bool) (aimodel.Config, error) {
	return a.svc.SaveAIModel(config, key, clearKey)
}
func (a *Automation) DiscoverGPTModels(config aimodel.Config, key string, useSavedKey bool) ([]string, error) {
	return a.svc.DiscoverGPTModels(a.ctx(), config, key, useSavedKey)
}
func (a *Automation) ConversationModelCatalog(id string) ([]aimodel.Config, error) {
	return a.svc.ConversationModelCatalog(a.ctx(), id)
}
func (a *Automation) DeleteAIModel(id string) error { return a.svc.DeleteAIModel(id) }
func (a *Automation) TestAIModel(id string, tools bool) error {
	return a.svc.TestAIModel(a.ctx(), id, tools)
}
func (a *Automation) CancelAIModelTest(id string) { a.svc.CancelAIModelTest(id) }

func (a *Automation) RevealAIModelKey(id string) (string, error) { return a.svc.RevealAIModelKey(id) }
