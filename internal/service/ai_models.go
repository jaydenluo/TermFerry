package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/google/uuid"

	"termferry/internal/aimodel"
	"termferry/internal/vault"
)

type modelKeyStore interface {
	Store(string, string) error
	Retrieve(string) (string, error)
	Delete(string) error
}

type modelState struct {
	sync.Mutex
	keys    modelKeyStore
	probes  map[string]context.CancelFunc
	closed  bool
	desktop bool
}

const modelPrefix = "ai.model."

var (
	errModelMissing = errors.New("找不到模型配置")
	errModelBusy    = errors.New("该模型正在测试，请先取消或等待完成")
	errModelVault   = errors.New("本地凭据库不可用，请检查数据目录权限")
	errModelKey     = errors.New("模型凭据缺失或地址不匹配，请重新输入 API Key")
	errModelStorage = errors.New("模型配置读写失败")
)

func (s *Service) ListAIModels() ([]aimodel.Config, error) {
	s.models.Lock()
	defer s.models.Unlock()
	return s.listAIModels()
}

func (s *Service) listAIModels() ([]aimodel.Config, error) {
	rows, err := s.db.SQL().Query("SELECT v FROM settings WHERE k GLOB ? ORDER BY rowid", modelPrefix+"*")
	if err != nil {
		return nil, errModelStorage
	}
	defer rows.Close()
	list := []aimodel.Config{}
	for rows.Next() {
		var raw string
		var c aimodel.Config
		if rows.Scan(&raw) != nil || json.Unmarshal([]byte(raw), &c) != nil || c.Validate() != nil {
			return nil, errModelStorage
		}
		if !s.models.desktop || desktopModelAllowed(c) {
			list = append(list, c)
		}
	}
	if rows.Err() != nil {
		return nil, errModelStorage
	}
	return list, nil
}

func (s *Service) readModel(id string) (aimodel.Config, error) {
	var c aimodel.Config
	var raw string
	err := s.db.SQL().QueryRow("SELECT v FROM settings WHERE k=?", modelPrefix+id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return c, errModelMissing
	}
	if err != nil || json.Unmarshal([]byte(raw), &c) != nil || c.ID != id || c.Validate() != nil {
		return aimodel.Config{}, errModelStorage
	}
	if s.models.desktop && !desktopModelAllowed(c) {
		return aimodel.Config{}, errDesktopModel
	}
	return c, nil
}

// Bind every stored secret to the configured destination, even if a local
// SQLite backup is restored with the same model ID and another endpoint.
func modelBinding(c aimodel.Config) string {
	return fmt.Sprintf("%x:", sha256.Sum256([]byte(c.Provider+"\x00"+c.BaseURL)))
}

func (s *Service) modelCredential(c aimodel.Config) (string, error) {
	if !c.HasKey {
		return "", nil
	}
	raw, err := s.models.keys.Retrieve(c.ID)
	var missing *vault.ErrNotFound
	if errors.As(err, &missing) {
		return "", errModelKey
	}
	if err != nil {
		return "", errModelVault
	}
	key, ok := strings.CutPrefix(raw, modelBinding(c))
	if !ok || key == "" {
		return "", errModelKey
	}
	return key, nil
}

// The key is write-only at the Wails boundary. Never trust caller-supplied
// capability or credential flags.
func (s *Service) RevealAIModelKey(id string) (string, error) {
	s.models.Lock()
	defer s.models.Unlock()
	config, err := s.readModel(id)
	if err != nil {
		return "", err
	}
	return s.modelCredential(config)
}

func (s *Service) SaveAIModel(c aimodel.Config, key string, clearKey bool) (aimodel.Config, error) {
	s.models.Lock()
	defer s.models.Unlock()
	return s.saveAIModel(c, key, clearKey)
}

func (s *Service) saveAIModel(c aimodel.Config, key string, clearKey bool) (aimodel.Config, error) {
	var old aimodel.Config
	var err error
	if c.ID == "" {
		c.ID = uuid.NewString()
	} else {
		if s.models.probes[c.ID] != nil {
			return aimodel.Config{}, errModelBusy
		}
		old, err = s.readModel(c.ID)
		if err != nil {
			return aimodel.Config{}, err
		}
	}
	c.BaseURL = strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	c.Model = strings.TrimSpace(c.Model)
	c.Tools = false
	c.EffortLevels = 0
	key = strings.TrimSpace(key)
	c.HasKey = key != "" || old.HasKey && !clearKey
	if s.models.desktop && !desktopModelAllowed(c) {
		return aimodel.Config{}, errDesktopModel
	}
	if err = c.Validate(); err != nil {
		return aimodel.Config{}, err
	}
	if clearKey && key != "" || len(key) > 2048 || strings.ContainsAny(key, "\r\n\x00") {
		return aimodel.Config{}, errors.New("无效的模型 API Key")
	}
	if old.HasKey && !clearKey && key == "" && modelBinding(c) != modelBinding(old) {
		return aimodel.Config{}, errModelKey
	}
	if err = s.writeModel(old, c, key); err != nil {
		return aimodel.Config{}, err
	}
	return c, nil
}

func (s *Service) DeleteAIModel(id string) error {
	s.models.Lock()
	defer s.models.Unlock()
	if s.models.probes[id] != nil {
		return errModelBusy
	}
	old, err := s.readModel(id)
	if err != nil {
		return err
	}
	return s.writeModel(old, aimodel.Config{}, "")
}

// Stage SQLite first; a failed vault operation rolls it back. If the final
// commit fails, restore the prior credential (including a missing entry).
func (s *Service) writeModel(old, next aimodel.Config, key string) error {
	id := next.ID
	if id == "" {
		id = old.ID
	}
	var before, after string
	if old.HasKey {
		raw, err := s.models.keys.Retrieve(id)
		var missing *vault.ErrNotFound
		if err != nil && !errors.As(err, &missing) {
			return errModelVault
		}
		if err == nil {
			before = raw
		}
	}
	_, previousKey, _ := strings.Cut(before, ":")
	if next.HasKey {
		if key == "" {
			if !strings.HasPrefix(before, modelBinding(next)) || previousKey == "" {
				return errModelKey
			}
			key = previousKey
		}
		after = modelBinding(next) + key
	}
	for _, secret := range []string{key, previousKey} {
		if secret != "" && (strings.Contains(next.BaseURL, secret) || strings.Contains(next.Model, secret)) {
			return errors.New("地址和模型名称中不得包含 API Key")
		}
	}
	tx, err := s.db.SQL().Begin()
	if err != nil {
		return errModelStorage
	}
	defer tx.Rollback()
	if next.ID == "" {
		_, err = tx.Exec("DELETE FROM settings WHERE k=?", modelPrefix+id)
	} else {
		raw, _ := json.Marshal(next)
		_, err = tx.Exec("INSERT INTO settings(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v", modelPrefix+id, string(raw))
	}
	if err != nil {
		return errModelStorage
	}
	put := func(value string) error {
		if value == "" {
			return s.models.keys.Delete(id)
		}
		return s.models.keys.Store(id, value)
	}
	if before != after && put(after) != nil {
		return errModelVault
	}
	if tx.Commit() != nil {
		if before != after && put(before) != nil {
			return errors.New("模型配置保存失败，无法恢复本地凭据，请重新设置 API Key")
		}
		return errModelStorage
	}
	return nil
}

// ResolveAIModel is the backend capability gate. Only the synthetic probe
// may request tools before this exact configuration has passed a round trip.
func (s *Service) ResolveAIModel(id string, tools bool) (aimodel.Config, error) {
	s.models.Lock()
	defer s.models.Unlock()
	c, err := s.readModel(id)
	if err != nil {
		return aimodel.Config{}, err
	}
	if tools && !c.Tools {
		return aimodel.Config{}, aimodel.ErrTools
	}
	return c, nil
}

func (s *Service) TestAIModel(parent context.Context, id string, tools bool) error {
	s.models.Lock()
	if s.models.closed || s.models.probes[id] != nil {
		s.models.Unlock()
		return errModelBusy
	}
	c, err := s.readModel(id)
	if err != nil {
		s.models.Unlock()
		return err
	}
	// Revoke before re-testing so even cancellation or a failed write leaves
	// the model in question-only mode.
	setTools := func(enabled bool) error {
		c.Tools = enabled
		raw, _ := json.Marshal(c)
		if s.settings.Set(modelPrefix+id, string(raw)) != nil {
			return errModelStorage
		}
		return nil
	}
	if tools && c.Tools {
		if err = setTools(false); err != nil {
			s.models.Unlock()
			return err
		}
	}
	ctx, cancel := context.WithCancel(parent)
	s.models.probes[id] = cancel
	s.models.Unlock()
	defer cancel()
	key, err := s.modelCredential(c)
	if err == nil {
		err = aimodel.ProbeWithMeter(ctx, c, key, tools, s.modelMeter(c, "probe-"+uuid.NewString(), AIRoute{}, ""))
	}
	s.models.Lock()
	defer s.models.Unlock()
	delete(s.models.probes, id)
	if ctx.Err() != nil {
		return errors.New("模型测试已取消")
	}
	if err == nil && tools {
		return setTools(true)
	}
	return err
}

func (s *Service) CancelAIModelTest(id string) {
	s.models.Lock()
	defer s.models.Unlock()
	if cancel := s.models.probes[id]; cancel != nil {
		cancel()
	}
}

func (s *Service) closeModelTests() {
	s.models.Lock()
	defer s.models.Unlock()
	s.models.closed = true
	for _, cancel := range s.models.probes {
		cancel()
	}
}
