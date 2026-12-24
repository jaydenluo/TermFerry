package service

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
)

const aiHistoryKey = "ai.history.v1"

func (s *Service) LoadAIHistory() (string, error) {
	var raw string
	err := s.db.SQL().QueryRow("SELECT v FROM settings WHERE k=?", aiHistoryKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "{}", nil
	}
	if err != nil {
		return "", errModelStorage
	}
	data, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return "", errModelStorage
	}
	return s.credentials.OpenAIHistory(data)
}

func (s *Service) SaveAIHistory(history string) error {
	if len(history) > 4<<20 || !json.Valid([]byte(history)) || history[0] != '{' {
		return errAgentInput
	}
	return s.settings.Set(aiHistoryKey, base64.StdEncoding.EncodeToString(s.credentials.SealAIHistory(cleanAgentText(history))))
}
