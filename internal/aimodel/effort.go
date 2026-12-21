package aimodel

import (
	"slices"
	"strings"
)

var efforts = []string{"low", "medium", "high", "xhigh", "max"}

func ValidEffort(value string) bool {
	return value == "" || slices.Contains(efforts, value)
}

// Only advertise known Chat Completions capabilities. Compatible gateways
// may implement a subset, so the user can also omit the field entirely.
func (c Config) EffortCount() int {
	if c.Provider != "openai" && c.Provider != "custom" {
		return 0
	}
	name := c.Model
	switch {
	case strings.HasPrefix(name, "gpt-6.3-astra"):
		return 5
	case strings.HasPrefix(name, "gpt-6"), strings.HasPrefix(name, "gpt-5.2"), strings.HasPrefix(name, "gpt-5.3"), strings.HasPrefix(name, "gpt-5.4"), strings.HasPrefix(name, "gpt-5.5"):
		return 4
	case strings.HasPrefix(name, "gpt-5") && !strings.Contains(name, "chat") && !strings.Contains(name, "pro"):
		return 3
	}
	return 0
}

// Re-evaluate against the actual destination after privacy routing or fallback.
// Do not apply an unsupported effort to a backup model.
func (c Config) WithEffort(value string) Config {
	c.effort = ""
	if slices.Contains(efforts[:c.EffortCount()], value) {
		c.effort = value
	}
	return c
}
