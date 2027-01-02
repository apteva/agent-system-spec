package agentsystem

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// MaxBytes is the largest document that a reader must accept.
const MaxBytes = 2 << 20

// decode reads one YAML or JSON document without any guessing: no aliases, no
// tags, no repeated keys, no unknown fields and no conversion between types.
func decode(data []byte, dst any) error {
	if len(data) > MaxBytes {
		return errors.New("the document exceeds 2 MiB")
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		return fmt.Errorf("not valid YAML or JSON: %w", err)
	}
	if len(doc.Content) != 1 || dec.Decode(&yaml.Node{}) != io.EOF {
		return errors.New("expected one YAML or JSON document")
	}
	var visit func(*yaml.Node, int) error
	visit = func(n *yaml.Node, depth int) error {
		if depth > 40 || n.Kind == yaml.AliasNode || n.Anchor != "" || n.Style&yaml.TaggedStyle != 0 {
			return fmt.Errorf("line %d: aliases, tags and more than 40 levels are not allowed", n.Line)
		}
		for i, c := range n.Content {
			if n.Kind == yaml.MappingNode && i%2 == 0 && c.ShortTag() != "!!str" {
				return fmt.Errorf("line %d: a key must be text", c.Line)
			}
			if err := visit(c, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit(doc.Content[0], 0); err != nil {
		return err
	}
	var raw any
	if err := doc.Decode(&raw); err != nil {
		return fmt.Errorf("not a valid document: %w", err)
	}
	if err := shape(reflect.TypeOf(dst).Elem(), raw, "", ""); err != nil {
		return err
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

// shape compares a value with a Go type and its field tags. The JSON schema
// comes from the same types and tags.
func shape(t reflect.Type, v any, path string, tag reflect.StructTag) error {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	fail := func(format string, args ...any) error {
		if path == "" {
			return fmt.Errorf(format, args...)
		}
		return fmt.Errorf(path+": "+format, args...)
	}
	join := func(k string) string { return strings.TrimPrefix(path+"."+k, ".") }
	switch t.Kind() {
	case reflect.Interface:
		return nil
	case reflect.Struct:
		m, ok := v.(map[string]any)
		if !ok {
			return fail("expected fields")
		}
		known := map[string]bool{}
		for i := range t.NumField() {
			f := t.Field(i)
			k, optional := strings.CutSuffix(f.Tag.Get("json"), ",omitempty")
			if k == "-" {
				continue
			}
			known[k] = true
			x, has := m[k]
			if !has {
				if optional {
					continue
				}
				return fail("%s is required", k)
			}
			if err := shape(f.Type, x, join(k), f.Tag); err != nil {
				return err
			}
		}
		for _, k := range slices.Sorted(maps.Keys(m)) {
			if !known[k] {
				return fail("unknown field %q", k)
			}
		}
	case reflect.Map:
		m, ok := v.(map[string]any)
		if !ok {
			return fail("expected fields")
		}
		if t.Elem().Kind() == reflect.Interface {
			return nil
		}
		for _, k := range slices.Sorted(maps.Keys(m)) {
			if !patterns[keyPattern(t, tag)].MatchString(k) {
				return fail("invalid name %q", k)
			}
			if err := shape(t.Elem(), m[k], join(k), tag); err != nil {
				return err
			}
		}
	case reflect.Slice:
		a, ok := v.([]any)
		if !ok {
			return fail("expected a list")
		}
		for i, x := range a {
			if s, ok := x.(string); ok && t.Elem().Kind() == reflect.String && slices.Contains(a[:i], any(s)) {
				return fail("%q is listed twice", s)
			}
			if err := shape(t.Elem(), x, fmt.Sprintf("%s[%d]", path, i), tag); err != nil {
				return err
			}
		}
	case reflect.String:
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" || strings.ContainsRune(s, 0) {
			return fail("expected text")
		}
		if choices := tag.Get("enum"); choices != "" && !slices.Contains(strings.Split(choices, ","), s) {
			return fail("expected one of %s", strings.ReplaceAll(choices, ",", ", "))
		}
		if p := patterns[tag.Get("pattern")]; p != nil && !p.MatchString(s) {
			return fail("invalid value %q", s)
		}
	case reflect.Float64:
		n, ok := number(v)
		if !ok || n < 0 {
			return fail("expected a number from 0")
		}
	case reflect.Int:
		n, ok := v.(int)
		if !ok || n < 0 || n > math.MaxInt32 || tag.Get("max") == "100" && n > 100 {
			return fail("expected a whole number from 0")
		}
	case reflect.Bool:
		if _, ok := v.(bool); !ok {
			return fail("expected true or false")
		}
	}
	return nil
}

func keyPattern(t reflect.Type, tag reflect.StructTag) string {
	if t == reflect.TypeFor[Extensions]() {
		return "vendor"
	}
	if k := tag.Get("keys"); k != "" {
		return k
	}
	return "key"
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	}
	return 0, false
}

// Marshal writes a document as YAML.
func Marshal(doc any) ([]byte, error) { return yaml.Marshal(doc) }

var placeholder = regexp.MustCompile(`\\?\{\{([^{}]*)\}\}`)

// placeholders checks that text only names declared parameters.
func (sys System) placeholders(texts ...string) error {
	for _, text := range texts {
		for _, m := range placeholder.FindAllStringSubmatch(text, -1) {
			if _, ok := sys.Parameters[m[1]]; !ok && m[0][0] != '\\' {
				return fmt.Errorf("unknown parameter %s, write \\%s for plain text", m[0], m[0])
			}
		}
	}
	return nil
}

func fill(text string, values map[string]any) string {
	return placeholder.ReplaceAllStringFunc(text, func(m string) string {
		if m[0] == '\\' {
			return m[1:]
		}
		return fmt.Sprint(values[m[2:len(m)-2]])
	})
}

func (p Parameter) check() error {
	for _, v := range p.Options {
		if !p.fits(v) {
			return fmt.Errorf("option %v is not a %s", v, p.Type)
		}
	}
	if p.Default != nil {
		return p.accepts(p.Default)
	}
	return nil
}
func (p Parameter) fits(v any) bool {
	switch p.Type {
	case "string":
		_, ok := v.(string)
		return ok
	case "boolean":
		_, ok := v.(bool)
		return ok
	}
	n, ok := number(v)
	return ok && (p.Type == "number" || n == math.Trunc(n))
}
func (p Parameter) accepts(v any) error {
	if !p.fits(v) {
		return fmt.Errorf("%v is not a %s", v, p.Type)
	}
	if len(p.Options) > 0 && !slices.ContainsFunc(p.Options, func(o any) bool { return fmt.Sprint(o) == fmt.Sprint(v) }) {
		return fmt.Errorf("%v is not one of the options", v)
	}
	return nil
}

// The part of JSON Schema that every runtime and model provider understands.
var schemaTypes = []string{"object", "array", "string", "number", "integer", "boolean"}
var schemaKeywords = map[string]string{ // keyword: type it belongs to
	"type": "", "description": "", "enum": "", "properties": "object", "required": "object", "additionalProperties": "object",
	"items": "array", "minItems": "array", "maxItems": "array", "minLength": "string", "maxLength": "string", "minimum": "number", "maximum": "number",
}

// check reports what is wrong with a schema. The top must be an object where
// a runtime needs named fields.
func (s Schema) check(object bool) error {
	if s == nil {
		return nil
	}
	kind, _ := s["type"].(string)
	if !slices.Contains(schemaTypes, kind) {
		return errors.New("a schema needs one type: " + strings.Join(schemaTypes, ", "))
	}
	if object && kind != "object" {
		return errors.New("the schema must describe an object")
	}
	for _, k := range slices.Sorted(maps.Keys(s)) {
		owner, ok := schemaKeywords[k]
		if !ok || owner != "" && owner != kind && !(owner == "number" && kind == "integer") {
			return fmt.Errorf("%q cannot be used for %s", k, kind)
		}
		switch k {
		case "description":
			if _, ok := s[k].(string); !ok {
				return errors.New("description must be text")
			}
		case "enum":
			if a, ok := s[k].([]any); !ok || len(a) == 0 {
				return errors.New("enum must list values")
			}
		case "minimum", "maximum", "minItems", "maxItems", "minLength", "maxLength":
			if n, ok := number(s[k]); !ok || !strings.HasSuffix(k, "imum") && (n < 0 || n != math.Trunc(n)) {
				return fmt.Errorf("%s must be a number", k)
			}
		case "additionalProperties":
			if _, ok := s[k].(bool); !ok {
				return errors.New("additionalProperties must be true or false")
			}
		case "items":
			if err := subschema(s[k]); err != nil {
				return fmt.Errorf("items: %w", err)
			}
		}
	}
	fields, ok := s["properties"].(map[string]any)
	if s["properties"] != nil && !ok {
		return errors.New("properties must hold schemas")
	}
	for k, v := range fields {
		if err := subschema(v); err != nil {
			return fmt.Errorf("%s: %w", k, err)
		}
	}
	required, ok := s["required"].([]any)
	if s["required"] != nil && !ok {
		return errors.New("required must be a list")
	}
	for _, k := range required {
		name, _ := k.(string)
		if _, ok := fields[name]; !ok {
			return fmt.Errorf("required names the unknown field %v", k)
		}
	}
	return nil
}
func subschema(v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		return errors.New("expected a schema")
	}
	return Schema(m).check(false)
}

// Accepts checks a JSON value against a schema.
func (s Schema) Accepts(v any) error {
	if s == nil {
		return nil
	}
	kind, _ := s["type"].(string)
	wrong := fmt.Errorf("expected %s", kind)
	limit := func(k string, n float64, low bool) error {
		if x, ok := number(s[k]); ok && (low && n < x || !low && n > x) {
			return fmt.Errorf("does not meet %s %v", k, s[k])
		}
		return nil
	}
	switch kind {
	case "object":
		m, ok := v.(map[string]any)
		if !ok {
			return wrong
		}
		fields, _ := s["properties"].(map[string]any)
		required, _ := s["required"].([]any)
		for _, k := range required {
			if _, ok := m[k.(string)]; !ok {
				return fmt.Errorf("%v is missing", k)
			}
		}
		for _, k := range slices.Sorted(maps.Keys(m)) {
			sub, ok := fields[k].(map[string]any)
			if !ok {
				if s["additionalProperties"] == false {
					return fmt.Errorf("unknown field %q", k)
				}
				continue
			}
			if err := Schema(sub).Accepts(m[k]); err != nil {
				return fmt.Errorf("%s: %w", k, err)
			}
		}
	case "array":
		a, ok := v.([]any)
		if !ok {
			return wrong
		}
		sub, _ := s["items"].(map[string]any)
		for i, x := range a {
			if sub != nil {
				if err := Schema(sub).Accepts(x); err != nil {
					return fmt.Errorf("%d: %w", i, err)
				}
			}
		}
		if err := errors.Join(limit("minItems", float64(len(a)), true), limit("maxItems", float64(len(a)), false)); err != nil {
			return err
		}
	case "string":
		x, ok := v.(string)
		if !ok {
			return wrong
		}
		n := float64(len([]rune(x)))
		if err := errors.Join(limit("minLength", n, true), limit("maxLength", n, false)); err != nil {
			return err
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return wrong
		}
	default:
		n, ok := number(v)
		if !ok || kind == "integer" && n != math.Trunc(n) {
			return wrong
		}
		if err := errors.Join(limit("minimum", n, true), limit("maximum", n, false)); err != nil {
			return err
		}
	}
	if options, ok := s["enum"].([]any); ok && !slices.ContainsFunc(options, func(o any) bool { return same(o, v) }) {
		return errors.New("is not one of the listed values")
	}
	return nil
}

func same(a, b any) bool {
	x, ok := number(a)
	y, both := number(b)
	if ok && both {
		return x == y
	}
	return reflect.DeepEqual(a, b)
}
