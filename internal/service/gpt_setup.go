package service

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"

	"termferry/internal/aimodel"
)

const defaultGPTEndpoint = "https://www.tokenfls.com/v1"

var (
	gptName    = regexp.MustCompile(`^gpt-[a-z0-9][a-z0-9._-]*$`)
	errGPTOnly = errors.New("仅支持 GPT 模型，可使用 OpenAI 官方接口或兼容地址")
)

func officialGPT(c aimodel.Config) bool {
	return gptProvider(c.Provider) && validGPTName(c.Model)
}

func validGPTName(name string) bool { return len(name) <= 256 && gptName.MatchString(name) }

func gptProvider(provider string) bool {
	return provider == "openai" || provider == "custom"
}

func (s *Service) requestPolicy() (AIPolicy, error) {
	if s.models.gptOnly {
		return s.GetAIPolicy()
	}
	return s.readAIPolicy()
}

// The caller holds the models lock. Use the oldest saved configuration by
// default, and only consider loopback models for sensitive requests.
func (s *Service) automaticGPTPolicy() (AIPolicy, error) {
	models, err := s.listAIModels()
	if err != nil {
		return AIPolicy{}, err
	}
	p := AIPolicy{Automatic: true, Routes: []AIRoute{}, Rates: []AIRate{}}
	if len(models) == 0 {
		return p, nil
	}
	for _, purpose := range []string{"qa", "logs", "complex"} {
		p.Routes = append(p.Routes, AIRoute{Purpose: purpose, Primary: models[0].ID})
	}
	for _, c := range models {
		if c.Local() {
			p.Routes = append(p.Routes, AIRoute{Purpose: "sensitive", Primary: c.ID})
			break
		}
	}
	return p, nil
}

// DiscoverGPTModels uses the draft key or resolves a saved key for the same
// destination inside the service. Discovery is allowed before saving a model.
func (s *Service) DiscoverGPTModels(ctx context.Context, draft aimodel.Config, key string, useSavedKey bool) ([]string, error) {
	if !gptProvider(draft.Provider) {
		return nil, errGPTOnly
	}
	draft.BaseURL = strings.TrimRight(strings.TrimSpace(draft.BaseURL), "/")
	key = strings.TrimSpace(key)
	if useSavedKey && key == "" {
		var err error
		key, err = s.savedCatalogKey(draft)
		if err != nil {
			return nil, err
		}
	}
	if key == "" && draft.Provider == "openai" {
		return nil, errors.New("请先设置模型 API Key")
	}
	if len(key) > 2048 || strings.ContainsAny(key, "\r\n\x00") {
		return nil, errors.New("无效的模型 API Key")
	}
	if key != "" && strings.Contains(draft.BaseURL, key) {
		return nil, errors.New("地址和模型名称中不得包含 API Key")
	}
	ids, err := aimodel.FetchModelIDs(ctx, draft, key)
	if err != nil {
		return nil, err
	}
	ids = slices.DeleteFunc(ids, func(id string) bool {
		return !validGPTName(id) || (key != "" && strings.Contains(id, key))
	})
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// ConversationModelCatalog discovers other models available with a saved
// connection. The credential remains within the service.
func (s *Service) ConversationModelCatalog(ctx context.Context, id string) ([]aimodel.Config, error) {
	s.models.Lock()
	config, err := s.readModel(id)
	s.models.Unlock()
	if err != nil {
		return nil, err
	}
	names, err := s.DiscoverGPTModels(ctx, config, "", true)
	if err != nil {
		return nil, err
	}
	items := make([]aimodel.Config, 0, len(names))
	for _, name := range names {
		item := config
		item.Model = name
		item.Tools = name == config.Model && config.Tools
		item.EffortLevels = item.EffortCount()
		items = append(items, item)
	}
	return items, nil
}

func (s *Service) savedCatalogKey(draft aimodel.Config) (string, error) {
	s.models.Lock()
	defer s.models.Unlock()
	saved, err := s.readModel(draft.ID)
	if err != nil {
		return "", err
	}
	if draft.Provider != saved.Provider || draft.BaseURL != saved.BaseURL {
		return "", errModelKey
	}
	return s.modelCredential(saved)
}
