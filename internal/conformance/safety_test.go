package conformance

import (
	"regexp"
	"strings"
	"testing"
)

// safetyObjects are the three metadata objects the safety check pillar adds.
// None carries free text: every string leaf is bounded, enumerated or a
// fixed-width identifier, so nothing in them needs the content gate.
var safetyObjects = []string{"openbox_safety", "openbox_safety_outcome", "openbox_safety_posture"}

// fixedWidthPattern accepts an anchored pattern whose only quantifiers are
// exact counts, such as `^[0-9a-f]{16}$`: a value matching it has one length.
var fixedWidthPattern = regexp.MustCompile(`^\^(\[[^\]]+\]\{[0-9]+\})+\$$`)

func metadataProperty(t *testing.T, schema map[string]any, name string) map[string]any {
	t.Helper()
	props, _ := schema["properties"].(map[string]any)
	meta, _ := props["metadata"].(map[string]any)
	mprops, _ := meta["properties"].(map[string]any)
	obj, ok := mprops[name].(map[string]any)
	if !ok {
		t.Fatalf("metadata.properties.%s is not declared", name)
	}
	return obj
}

// TestSafetyObjectsAreClosedAndBounded: the three safety objects are closed at
// every level, `openbox_safety` has exactly its 14 structural keys, and every
// string leaf is bounded at 128 characters or less, enumerated, or a fixed-width
// anchored pattern. A key that could carry free text fails here.
func TestSafetyObjectsAreClosedAndBounded(t *testing.T) {
	schema, err := LoadSchema()
	if err != nil {
		t.Fatalf("load schema: %v", err)
	}

	var walk func(node map[string]any, path string)
	walk = func(node map[string]any, path string) {
		switch node["type"] {
		case "object":
			if node["additionalProperties"] != false {
				t.Errorf("%s: object is not closed (additionalProperties must be false)", path)
			}
			props, _ := node["properties"].(map[string]any)
			if len(props) == 0 {
				t.Errorf("%s: closed object declares no properties", path)
			}
			for name, sub := range props {
				s, ok := sub.(map[string]any)
				if !ok {
					t.Errorf("%s.%s: property schema is not an object", path, name)
					continue
				}
				walk(s, path+"."+name)
			}
		case "string":
			if _, ok := node["enum"]; ok {
				return
			}
			if p, _ := node["pattern"].(string); fixedWidthPattern.MatchString(p) {
				return
			}
			max, ok := node["maxLength"].(float64)
			if !ok || max > 128 {
				t.Errorf("%s: string leaf is unbounded (maxLength %v); bound it at 128 or less, enumerate it, or give it a fixed-width pattern", path, node["maxLength"])
			}
		case "integer":
			if min, ok := node["minimum"].(float64); !ok || min != 0 {
				t.Errorf("%s: integer leaf must declare minimum 0", path)
			}
		case "boolean":
		default:
			t.Errorf("%s: unexpected or missing type %v", path, node["type"])
		}
	}

	for _, name := range safetyObjects {
		walk(metadataProperty(t, schema, name), "metadata."+name)
	}

	finding := metadataProperty(t, schema, "openbox_safety")
	props, _ := finding["properties"].(map[string]any)
	want := strings.Fields("finding_id rule_id corpus_version category severity checkpoint mode outcome fingerprint key_id tool path truncated source")
	if len(props) != len(want) {
		t.Errorf("openbox_safety declares %d properties, want %d", len(props), len(want))
	}
	for _, k := range want {
		if _, ok := props[k]; !ok {
			t.Errorf("openbox_safety is missing %q", k)
		}
	}
	if _, ok := props["reason"]; ok {
		t.Error("openbox_safety declares `reason`; free text stays in the local feedback log and never rides the wire")
	}
}
