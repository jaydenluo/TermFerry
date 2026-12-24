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
	gptName         = regexp.MustCompile(`^gpt-[a-z0-9][a-z0-9._-]*$`)
	errDesktopModel = errors.New("请检查模型名称和供应商，Ollama 仅允许本机地址")
)

func desktopModelAllowed(c aimodel.Config) bool {
	switch c.Provider {
	case "openai", "custom":
		return validGPTName(c.Model)
	case "anthropic", "deepseek", "qwen", "glm", "minimax":
		return validModelName(c.Model)
	case "ollama":
		return c.Local() && validModelName(c.Model)
	}
	return false
}

func validGPTName(name string) bool { return len(name) <= 256 && gptName.MatchString(name) }

func validModelName(name string) bool {
	return len(name) > 0 && len(name) <= 256 && !strings.ContainsAny(name, "\r\n\x00")
}

func gptProvider(provider string) bool {
	return provider == "openai" || provider == "custom"
}

func (s *Service) requestPolicy() (AIPolicy, error) {
	if s.models.desktop {
		return s.GetAIPolicy()
	}
	return s.readAIPolicy()
}

// The caller holds the models lock. Use the oldest saved configuration by
// default, and only consider loopback models for sensitive requests.
func (s *Service) automaticDesktopPolicy() (AIPolicy, error) {
	models, err := s.listAIModels()
	if err != nil {
		return AIPolicy{}, err
	}
	p := AIPolicy{Automatic: true, Routes: []AIRoute{}, Rates: []AIRate{}}
	for _, c := range models {
		r := AIRate{ID: c.ID, Local: c.Local(), Fingerprint: modelFingerprint(c)}
		if r.Local {
			r.Input, r.Output = "0", "0"
		}
		p.Rates = append(p.Rates, r)
	}
	if len(models) == 0 {
		return p, nil
	}
	for _, purpose := range []string{"qa", "logs", "complex"} {
		primary := models[0]
		if purpose == "complex" && !primary.Tools {
			for _, c := range models {
				if c.Tools && c.BaseURL == primary.BaseURL && c.Provider == primary.Provider {
					primary = c
					break
				}
			}
		}
		p.Routes = append(p.Routes, AIRoute{Purpose: purpose, Primary: primary.ID})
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
	draft.BaseURL = strings.TrimRight(strings.TrimSpace(draft.BaseURL), "/")
	switch draft.Provider {
	case "openai", "custom", "anthropic", "deepseek", "qwen", "glm", "minimax":
	case "ollama":
		if !draft.Local() {
			return nil, errDesktopModel
		}
	default:
		return nil, errDesktopModel
	}
	key = strings.TrimSpace(key)
	if useSavedKey && key == "" {
		var err error
		key, err = s.savedCatalogKey(draft)
		if err != nil {
			return nil, err
		}
	}
	if key == "" && draft.Provider != "custom" && draft.Provider != "ollama" {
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
		return !validModelName(id) || gptProvider(draft.Provider) && !validGPTName(id) || (key != "" && strings.Contains(id, key))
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
