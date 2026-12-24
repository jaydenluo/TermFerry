package service

import (
	"reflect"
	"strings"
	"time"

	"termferry/internal/aimodel"
)

// Mirror the registered Go parameters. Constraints such as relative paths,
// pairing and operation-specific required fields are checked at dispatch.
func parameterSchema(t reflect.Type, depth int) map[string]any {
	if depth > 6 {
		return map[string]any{}
	}
	if t == reflect.TypeFor[time.Time]() {
		return map[string]any{"type": "string", "format": "date-time"}
	}
	switch t.Kind() {
	case reflect.Pointer:
		return parameterSchema(t.Elem(), depth+1)
	case reflect.Slice, reflect.Array:
		return map[string]any{"type": "array", "items": parameterSchema(t.Elem(), depth+1)}
	case reflect.Struct:
		fields := map[string]any{}
		for i := 0; i < t.NumField(); i++ {
			field := t.Field(i)
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if field.Anonymous && name == "" {
				embedded, _ := parameterSchema(field.Type, depth+1)["properties"].(map[string]any)
				for k, v := range embedded {
					fields[k] = v
				}
				continue
			}
			if name == "-" || !field.IsExported() {
				continue
			}
			if name == "" {
				name = field.Name
			}
			fields[name] = parameterSchema(field.Type, depth+1)
		}
		return map[string]any{"type": "object", "properties": fields, "additionalProperties": false}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Int, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	}
	return map[string]any{}
}

func (scope agentScope) catalog() aimodel.AgentCatalog {
	result := aimodel.AgentCatalog{}
	for handle, resource := range scope.resources {
		for name, tool := range resource.tools {
			entry := result[name]
			entry.Handles = append(entry.Handles, handle)
			entry.Parameters = tool.parameters
			result[name] = entry
		}
	}
	return result
}
