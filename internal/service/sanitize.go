package service

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
)

var sensitivePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?is)-----BEGIN [^-]+-----.*?(?:-----END [^-]+-----|\z)`),
	regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+[A-Za-z0-9._~+/=-]+`),
	// Logs frequently contain inline JSON, shell assignments or quoted
	// configuration values. Consume the whole quoted value, including spaces.
	regexp.MustCompile(`(?i)(?:password|passphrase|token|secret|(?:api|private)[_ -]?key|authorization)["']?\s*[:=]\s*(?:"(?:\\.|[^"\\])*(?:"|\z)|'[^']*(?:'|\z)|[^\s,"'}]+)`),
	regexp.MustCompile(`\bsk-[A-Za-z0-9][A-Za-z0-9_-]{8,}`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`),
}

var sensitiveField = regexp.MustCompile(`(?i)^(?:password|passphrase|secret|token|(?:access|refresh|auth|session)[_ -]?token|api[_ -]?key|private[_ -]?key|client[_ -]?secret|authorization)$`)

// SanitizeText is the single boundary filter for values shown to a client,
// sent to an external model, or persisted in operational history.
func SanitizeText(value string, extra ...string) string {
	for _, secret := range extra {
		if strings.TrimSpace(secret) != "" {
			value = strings.ReplaceAll(value, secret, "[redacted]")
		}
	}
	for _, pattern := range sensitivePatterns {
		value = pattern.ReplaceAllString(value, "[redacted]")
	}
	return value
}

func SanitizeValue(value any, extra ...string) any {
	if fragments, ok := value.(ToolTextFragments); ok {
		return SanitizeText(strings.Join(fragments, ""), extra...)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return SanitizeText("", extra...)
	}
	var decoded any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&decoded) != nil {
		return nil
	}
	clean := sanitizeJSON(decoded, extra...)
	if result, err := json.Marshal(clean); err == nil && bytes.Equal(raw, result) {
		return value
	}
	return clean
}

func sanitizeJSON(value any, extra ...string) any {
	switch v := value.(type) {
	case string:
		return SanitizeText(v, extra...)
	case []any:
		for i := range v {
			v[i] = sanitizeJSON(v[i], extra...)
		}
	case map[string]any:
		clean := make(map[string]any, len(v))
		for key, item := range v {
			if sensitiveField.MatchString(key) && item != nil {
				item = "[redacted]"
			}
			clean[SanitizeText(key, extra...)] = sanitizeJSON(item, extra...)
		}
		return clean
	}
	return value
}

func sanitizeAuditDetail(detail string) string {
	if json.Valid([]byte(detail)) {
		if clean, err := json.Marshal(SanitizeValue(json.RawMessage(detail))); err == nil {
			return string(clean)
		}
	}
	return SanitizeText(detail)
}
