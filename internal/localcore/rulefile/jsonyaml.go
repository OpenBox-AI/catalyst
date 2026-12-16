package rulefile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// The backend loads rule files with js-yaml's JSON schema and then inspects
// plain JavaScript values. This file reproduces that value model so the
// validation that follows can be a line-for-line port:
//
//   - scalars are string, float64 (every JSON number), bool or nil;
//   - lists are []any;
//   - mappings are *object, whose key order is JavaScript's Object.keys
//     order (array-index keys ascending, then insertion order), because
//     error messages list keys in that order.
//
// Only the JSON schema's tags are admitted. An implicit timestamp or merge
// key is a plain string, as it is under that schema; an explicit custom,
// timestamp or binary tag is refused, as js-yaml refuses it.

// object is a decoded YAML mapping.
type object struct {
	keys []string
	vals map[string]any
	// Keep the integer token for monetary policy, which cannot tolerate JS rounding.
	threshold *yaml.Node
}

func (o *object) get(k string) (any, bool) {
	v, ok := o.vals[k]
	return v, ok
}

// orderedKeys returns the keys in Object.keys order.
func (o *object) orderedKeys() []string {
	var idx, rest []string
	for _, k := range o.keys {
		if isArrayIndex(k) {
			idx = append(idx, k)
		} else {
			rest = append(rest, k)
		}
	}
	sort.Slice(idx, func(i, j int) bool {
		a, _ := strconv.ParseUint(idx[i], 10, 32)
		b, _ := strconv.ParseUint(idx[j], 10, 32)
		return a < b
	})
	return append(idx, rest...)
}

func isArrayIndex(k string) bool {
	if k == "" || (len(k) > 1 && k[0] == '0') {
		return false
	}
	n, err := strconv.ParseUint(k, 10, 32)
	return err == nil && n < math.MaxUint32
}

// maxNodes bounds alias expansion: a file is at most 256 KiB, so a document
// that expands past this many values is an alias bomb, never a rule file.
const maxNodes = 200_000

var errNotSingleDocument = errors.New("expected a single document in the stream")

// loadJSONYAML decodes text as one YAML document under the JSON schema. An
// empty stream decodes to nil, as js-yaml returns undefined for it.
func loadJSONYAML(text []byte) (any, error) {
	dec := yaml.NewDecoder(bytes.NewReader(text))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		return nil, err
	}
	var next yaml.Node
	if err := dec.Decode(&next); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, err
		}
		return nil, errNotSingleDocument
	}
	l := &loader{budget: maxNodes}
	return l.value(&doc)
}

type loader struct{ budget int }

func (l *loader) value(n *yaml.Node) (any, error) {
	l.budget--
	if l.budget < 0 {
		return nil, errors.New("document expands to too many values")
	}
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil, nil
		}
		return l.value(n.Content[0])
	case yaml.AliasNode:
		if n.Alias == nil {
			return nil, errors.New("unidentified alias")
		}
		return l.value(n.Alias)
	case yaml.ScalarNode:
		return scalar(n)
	case yaml.SequenceNode:
		if err := explicitTag(n, "!!seq"); err != nil {
			return nil, err
		}
		out := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			v, err := l.value(c)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case yaml.MappingNode:
		if err := explicitTag(n, "!!map"); err != nil {
			return nil, err
		}
		o := &object{vals: make(map[string]any, len(n.Content)/2)}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, err := l.key(n.Content[i])
			if err != nil {
				return nil, err
			}
			if _, dup := o.vals[k]; dup {
				return nil, fmt.Errorf("line %d: duplicated mapping key %q", n.Content[i].Line, k)
			}
			v, err := l.value(n.Content[i+1])
			if err != nil {
				return nil, err
			}
			o.keys = append(o.keys, k)
			o.vals[k] = v
			if k == "review_above_pence" {
				o.threshold = n.Content[i+1]
			}
		}
		return o, nil
	}
	return nil, fmt.Errorf("line %d: unsupported node", n.Line)
}

// key converts a mapping key the way JavaScript property keys are formed:
// String(value). A non-scalar key has no faithful property name.
func (l *loader) key(n *yaml.Node) (string, error) {
	for n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	if n.Kind != yaml.ScalarNode {
		return "", fmt.Errorf("line %d: a mapping key must be a scalar", n.Line)
	}
	v, err := l.value(n)
	if err != nil {
		return "", err
	}
	return jsString(v), nil
}

// explicitTag refuses a collection carrying a tag other than its own.
func explicitTag(n *yaml.Node, want string) error {
	if n.Style&yaml.TaggedStyle != 0 && n.ShortTag() != want {
		return fmt.Errorf("line %d: unknown tag %s", n.Line, n.Tag)
	}
	return nil
}

func scalar(n *yaml.Node) (any, error) {
	tag := n.ShortTag()
	if n.Style&yaml.TaggedStyle == 0 {
		switch tag {
		case "!!timestamp", "!!merge":
			// Not types of the JSON schema: the plain text is the value.
			return n.Value, nil
		}
	}
	switch tag {
	case "!!str":
		return n.Value, nil
	case "!!null":
		return nil, nil
	case "!!bool":
		var b bool
		if err := n.Decode(&b); err != nil {
			return nil, err
		}
		return b, nil
	case "!!int", "!!float":
		var v any
		if err := n.Decode(&v); err != nil {
			return nil, err
		}
		switch t := v.(type) {
		case int:
			return float64(t), nil
		case int64:
			return float64(t), nil
		case uint64:
			return float64(t), nil
		case float64:
			return t, nil
		}
		return nil, fmt.Errorf("line %d: cannot resolve %q as a number", n.Line, n.Value)
	}
	return nil, fmt.Errorf("line %d: unknown tag %s", n.Line, n.Tag)
}

// jsString is JavaScript's String(v) for the decoded value model, used where
// the backend interpolates a value into a message or forms a property key.
func jsString(v any) string {
	switch t := v.(type) {
	case nil:
		return "null"
	case bool:
		return strconv.FormatBool(t)
	case string:
		return t
	case float64:
		switch {
		case math.IsNaN(t):
			return "NaN"
		case math.IsInf(t, 1):
			return "Infinity"
		case math.IsInf(t, -1):
			return "-Infinity"
		case t == math.Trunc(t) && math.Abs(t) < 1e21:
			return strconv.FormatFloat(t, 'f', -1, 64)
		}
		return strconv.FormatFloat(t, 'g', -1, 64)
	case []any:
		parts := make([]string, len(t))
		for i, e := range t {
			if e != nil {
				parts[i] = jsString(e)
			}
		}
		return strings.Join(parts, ",")
	case *object:
		return "[object Object]"
	}
	return fmt.Sprint(v)
}
