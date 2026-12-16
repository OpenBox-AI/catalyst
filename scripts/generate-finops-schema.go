//go:build ignore

// Regenerate with: go run scripts/generate-finops-schema.go
package main

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/finops"
)

var definitions = map[string]any{}
var timeType = reflect.TypeOf(time.Time{})

func schema(t reflect.Type) map[string]any {
	if t.Kind() == reflect.Pointer {
		return map[string]any{"anyOf": []any{schema(t.Elem()), map[string]any{"type": "null"}}}
	}
	if t == timeType {
		return map[string]any{"type": "string", "format": "date-time"}
	}
	switch t.Kind() {
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Int, reflect.Int64, reflect.Uint64:
		return map[string]any{"type": "integer", "minimum": 0, "maximum": 9007199254740991}
	case reflect.Slice:
		return map[string]any{"type": "array", "items": schema(t.Elem())}
	case reflect.Map:
		return map[string]any{"type": "object", "additionalProperties": schema(t.Elem())}
	case reflect.Struct:
		name := t.Name()
		if _, ok := definitions[name]; !ok {
			definitions[name] = nil
			props := map[string]any{}
			required := []string{}
			var fields func(reflect.Type)
			fields = func(typ reflect.Type) {
				for i := 0; i < typ.NumField(); i++ {
					f := typ.Field(i)
					if f.Anonymous {
						fields(f.Type)
						continue
					}
					tag := strings.Split(f.Tag.Get("json"), ",")
					if tag[0] == "-" || tag[0] == "" {
						continue
					}
					props[tag[0]] = schema(f.Type)
					optional := false
					for _, flag := range tag[1:] {
						if flag == "omitempty" {
							optional = true
						}
					}
					if !optional {
						required = append(required, tag[0])
					}
				}
			}
			fields(t)
			definitions[name] = map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
		}
		return map[string]any{"$ref": "#/$defs/" + name}
	}
	panic(t.String())
}
func main() {
	kinds := []struct {
		name  string
		value any
	}{{"status", finops.Status{}}, {"settings", finops.Status{}}, {"summary", finops.Summary{}}, {"items", finops.Items{}}, {"receipt", finops.Receipt{}}, {"mutate", finops.MutationResult{}}, {"rates", finops.PriceListReport{}}, {"outcome", finops.Outcome{}}}
	variants := []any{}
	for _, kind := range kinds {
		variants = append(variants, map[string]any{"type": "object", "required": []string{"schema_version", "finops_version", "kind", "data"}, "additionalProperties": false, "properties": map[string]any{"schema_version": map[string]any{"const": 1}, "finops_version": map[string]any{"const": finops.Version}, "kind": map[string]any{"const": kind.name}, "data": schema(reflect.TypeOf(kind.value))}})
	}
	for _, request := range []any{finops.Query{}, finops.Mutation{}, finops.SettingsRequest{}} {
		_ = schema(reflect.TypeOf(request))
	}
	doc := map[string]any{"$schema": "https://json-schema.org/draft/2020-12/schema", "$id": "https://openbox.ai/schemas/finops.v1.schema.json", "title": "Local FinOps machine documents", "description": "Generated from internal/finops/types.go by scripts/generate-finops-schema.go. Error envelopes use the shared machine protocol.", "oneOf": variants, "$defs": definitions}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		panic(err)
	}
	if err = os.WriteFile("api/finops.v1.schema.json", append(data, '\n'), 0644); err != nil {
		panic(err)
	}
}
