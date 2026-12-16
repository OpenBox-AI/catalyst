package atr

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// valueKind is the JavaScript type a YAML node becomes under js-yaml's default
// schema, which is what the TypeScript engine and its test harness read.
type valueKind int

const (
	kindNull valueKind = iota
	kindString
	kindNumber
	kindBool
	kindObject
	kindArray
)

// Value is a parsed YAML value with JavaScript semantics: insertion-ordered
// object keys, and the coercions buildEventFromTestCase applies (String(),
// JSON.stringify, truthiness). A nil *Value is JavaScript's undefined.
type Value struct {
	kind valueKind
	str  string
	num  float64
	b    bool
	keys []string
	obj  map[string]*Value
	list []*Value
}

// Get returns the property named key, or nil (undefined) when v is not an
// object or has no such key.
func (v *Value) Get(key string) *Value {
	if v == nil || v.kind != kindObject {
		return nil
	}
	return v.obj[key]
}

// Str returns the string when v is a string, and "" otherwise.
func (v *Value) Str() string {
	if v == nil || v.kind != kindString {
		return ""
	}
	return v.str
}

// IsString reports whether v is a string.
func (v *Value) IsString() bool { return v != nil && v.kind == kindString }

// IsObject reports whether v is a plain object (not an array, not null).
func (v *Value) IsObject() bool { return v != nil && v.kind == kindObject }

// Items returns the elements of an array, or nil.
func (v *Value) Items() []*Value {
	if v == nil || v.kind != kindArray {
		return nil
	}
	return v.list
}

// Keys returns an object's keys in JavaScript property order.
func (v *Value) Keys() []string {
	if v == nil || v.kind != kindObject {
		return nil
	}
	return v.keys
}

// Truthy is JavaScript's ToBoolean.
func (v *Value) Truthy() bool {
	if v == nil {
		return false
	}
	switch v.kind {
	case kindNull:
		return false
	case kindString:
		return v.str != ""
	case kindNumber:
		return v.num != 0 && !math.IsNaN(v.num)
	case kindBool:
		return v.b
	}
	return true
}

// IsTrue is `=== true`.
func (v *Value) IsTrue() bool { return v != nil && v.kind == kindBool && v.b }

// nullish reports whether v is null or undefined, for `??`.
func (v *Value) nullish() bool { return v == nil || v.kind == kindNull }

// coalesce is JavaScript's `a ?? b ?? ...`.
func coalesce(vs ...*Value) *Value {
	for _, v := range vs {
		if !v.nullish() {
			return v
		}
	}
	if len(vs) == 0 {
		return nil
	}
	return vs[len(vs)-1]
}

// JSString is JavaScript's String(v).
func (v *Value) JSString() string {
	if v == nil {
		return "undefined"
	}
	switch v.kind {
	case kindNull:
		return "null"
	case kindString:
		return v.str
	case kindNumber:
		return jsNumber(v.num)
	case kindBool:
		return strconv.FormatBool(v.b)
	case kindArray:
		parts := make([]string, len(v.list))
		for i, e := range v.list {
			if !e.nullish() {
				parts[i] = e.JSString()
			}
		}
		return strings.Join(parts, ",")
	}
	return "[object Object]"
}

// jsStr is the `str` helper in buildEventFromTestCase: "" for undefined and
// null, a string as is, anything else as JSON.stringify.
func jsStr(v *Value) string {
	if v.nullish() {
		return ""
	}
	if v.kind == kindString {
		return v.str
	}
	return v.JSONStringify()
}

// JSONStringify is JavaScript's JSON.stringify, which escapes less than
// encoding/json (no HTML or U+2028/U+2029 escapes) and orders keys by
// property order.
func (v *Value) JSONStringify() string {
	var b strings.Builder
	v.writeJSON(&b)
	return b.String()
}

func (v *Value) writeJSON(b *strings.Builder) {
	if v == nil || v.kind == kindNull {
		b.WriteString("null")
		return
	}
	switch v.kind {
	case kindString:
		writeJSONString(b, v.str)
	case kindNumber:
		if math.IsNaN(v.num) || math.IsInf(v.num, 0) {
			b.WriteString("null")
		} else {
			b.WriteString(jsNumber(v.num))
		}
	case kindBool:
		b.WriteString(strconv.FormatBool(v.b))
	case kindArray:
		b.WriteByte('[')
		for i, e := range v.list {
			if i > 0 {
				b.WriteByte(',')
			}
			e.writeJSON(b)
		}
		b.WriteByte(']')
	case kindObject:
		b.WriteByte('{')
		for i, k := range v.keys {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJSONString(b, k)
			b.WriteByte(':')
			v.obj[k].writeJSON(b)
		}
		b.WriteByte('}')
	}
}

func writeJSONString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

// jsNumber formats a number as JavaScript's Number.prototype.toString does for
// the values YAML produces (integers and ordinary decimals).
func jsNumber(f float64) string {
	if f == math.Trunc(f) && math.Abs(f) < 1e21 {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if strings.Contains(s, "e") {
		mant, exp, _ := strings.Cut(s, "e")
		if exp[0] == '+' {
			exp = exp[1:]
			return mant + "e+" + strings.TrimLeft(exp, "0")
		}
		return mant + "e-" + strings.TrimLeft(exp[1:], "0")
	}
	return s
}

// valueFromNode converts a yaml.v3 node to a Value with js-yaml's default
// schema: null, bool, int, float, timestamp (as its string form; no test case
// uses one), merge keys and aliases.
func valueFromNode(n *yaml.Node) (*Value, error) {
	return convertNode(n, 0)
}

func convertNode(n *yaml.Node, depth int) (*Value, error) {
	if depth > 64 {
		return nil, fmt.Errorf("yaml nesting deeper than 64 at line %d", n.Line)
	}
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return &Value{kind: kindNull}, nil
		}
		return convertNode(n.Content[0], depth+1)
	case yaml.AliasNode:
		return convertNode(n.Alias, depth+1)
	case yaml.SequenceNode:
		v := &Value{kind: kindArray}
		for _, c := range n.Content {
			e, err := convertNode(c, depth+1)
			if err != nil {
				return nil, err
			}
			v.list = append(v.list, e)
		}
		return v, nil
	case yaml.MappingNode:
		v := &Value{kind: kindObject, obj: map[string]*Value{}}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, val := n.Content[i], n.Content[i+1]
			if k.ShortTag() == "!!merge" {
				src, err := convertNode(val, depth+1)
				if err != nil {
					return nil, err
				}
				for _, s := range append([]*Value{src}, src.Items()...) {
					for _, sk := range s.Keys() {
						if _, has := v.obj[sk]; !has {
							v.set(sk, s.obj[sk])
						}
					}
				}
				continue
			}
			kv, err := convertNode(k, depth+1)
			if err != nil {
				return nil, err
			}
			ev, err := convertNode(val, depth+1)
			if err != nil {
				return nil, err
			}
			v.set(kv.JSString(), ev)
		}
		v.orderKeys()
		return v, nil
	case yaml.ScalarNode:
		switch n.ShortTag() {
		case "!!null":
			return &Value{kind: kindNull}, nil
		case "!!bool":
			var b bool
			if err := n.Decode(&b); err != nil {
				return nil, err
			}
			return &Value{kind: kindBool, b: b}, nil
		case "!!int", "!!float":
			var f float64
			if err := n.Decode(&f); err != nil {
				return &Value{kind: kindString, str: n.Value}, nil
			}
			return &Value{kind: kindNumber, num: f}, nil
		}
		return &Value{kind: kindString, str: n.Value}, nil
	}
	return nil, fmt.Errorf("unsupported yaml node kind %d at line %d", n.Kind, n.Line)
}

func (v *Value) set(k string, e *Value) {
	if _, has := v.obj[k]; !has {
		v.keys = append(v.keys, k)
	}
	v.obj[k] = e
}

// orderKeys applies JavaScript's own-property order: integer-like keys
// ascending first, then the rest in insertion order.
func (v *Value) orderKeys() {
	var ints, rest []string
	for _, k := range v.keys {
		if isArrayIndex(k) {
			ints = append(ints, k)
		} else {
			rest = append(rest, k)
		}
	}
	if len(ints) == 0 {
		return
	}
	for i := 1; i < len(ints); i++ {
		for j := i; j > 0; j-- {
			a, _ := strconv.ParseUint(ints[j-1], 10, 32)
			b, _ := strconv.ParseUint(ints[j], 10, 32)
			if a <= b {
				break
			}
			ints[j-1], ints[j] = ints[j], ints[j-1]
		}
	}
	v.keys = append(ints, rest...)
}

func isArrayIndex(k string) bool {
	if k == "" || (len(k) > 1 && k[0] == '0') {
		return false
	}
	n, err := strconv.ParseUint(k, 10, 32)
	return err == nil && n < math.MaxUint32
}

// newStringValue builds a string Value (the harness substitutes held-out text).
func newStringValue(s string) *Value { return &Value{kind: kindString, str: s} }

// withField returns a shallow copy of an object with key set to e, keeping
// the key's position, as `{ ...tc, [field]: text }` does.
func (v *Value) withField(key string, e *Value) *Value {
	c := &Value{kind: kindObject, obj: make(map[string]*Value, len(v.obj)+1)}
	for _, k := range v.keys {
		c.set(k, v.obj[k])
	}
	c.set(key, e)
	return c
}
