package agent

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"sort"
	"strings"
)

// inputSchema validates a tool input against the JSON Schema NewTool
// generated for its In type. It checks what encoding/json/v2 cannot say
// on its own before decoding: every object level has its required members,
// and a null value appears only where the schema allows null. Unknown
// members are left to json.Unmarshal's RejectUnknownMembers, which works
// at every level.
type inputSchema struct {
	root jsontext.Value
}

// rawSchema holds the schema keywords the validator walks. $defs stays in
// the root document and $ref resolves into it.
type rawSchema struct {
	Ref        jsontext.Value            `json:"$ref"`
	Type       jsontext.Value            `json:"type"`
	Properties map[string]jsontext.Value `json:"properties"`
	Required   []string                  `json:"required"`
	Items      jsontext.Value            `json:"items"`
	Additional jsontext.Value            `json:"additionalProperties"`
	AnyOf      []jsontext.Value          `json:"anyOf"`
	AllOf      []jsontext.Value          `json:"allOf"`
	Enum       []jsontext.Value          `json:"enum"`
}

func newInputSchema(sch jsontext.Value) (*inputSchema, error) {
	root := bytes.TrimSpace(sch)
	if _, err := parseRawSchema(root); err != nil {
		return nil, err
	}
	return &inputSchema{root: root}, nil
}

func parseRawSchema(v jsontext.Value) (rawSchema, error) {
	var r rawSchema
	if err := json.Unmarshal(v, &r); err != nil {
		return rawSchema{}, err
	}
	return r, nil
}

// deref follows a local $ref (#/... JSON pointer) to its schema.
func (s *inputSchema) deref(sch jsontext.Value) (jsontext.Value, error) {
	for {
		raw, err := parseRawSchema(bytes.TrimSpace(sch))
		if err != nil {
			return nil, err
		}
		r := bytes.TrimSpace(raw.Ref)
		if len(r) == 0 {
			return bytes.TrimSpace(sch), nil
		}
		var ref string
		if err := json.Unmarshal(r, &ref); err != nil {
			return nil, fmt.Errorf("$ref is not a string: %w", err)
		}
		next, err := s.lookup(ref)
		if err != nil {
			return nil, err
		}
		sch = next
	}
}

func (s *inputSchema) lookup(ref string) (jsontext.Value, error) {
	if ref == "#" || ref == "" {
		return s.root, nil
	}
	if !strings.HasPrefix(ref, "#/") {
		return nil, fmt.Errorf("unsupported $ref %q", ref)
	}
	cur := s.root
	for _, part := range strings.Split(ref[2:], "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		var obj map[string]jsontext.Value
		if err := json.Unmarshal(cur, &obj); err != nil {
			return nil, fmt.Errorf("$ref %q: %w", ref, err)
		}
		next, ok := obj[part]
		if !ok {
			return nil, fmt.Errorf("$ref %q not found", ref)
		}
		cur = next
	}
	return cur, nil
}

// validate checks value against the root schema.
func (s *inputSchema) validate(value jsontext.Value) error {
	return s.check(bytes.TrimSpace(value), s.root, "")
}

func (s *inputSchema) check(value, sch jsontext.Value, path string) error {
	resolved, err := s.deref(sch)
	if err != nil {
		return fmt.Errorf("invalid input: %w", err)
	}
	raw, err := parseRawSchema(resolved)
	if err != nil {
		return fmt.Errorf("invalid input: schema: %w", err)
	}
	if value.Kind() == jsontext.KindNull {
		if s.allowsNull(resolved) {
			return nil
		}
		return fmt.Errorf("invalid input: %s must not be null", label(path))
	}
	if len(bytes.TrimSpace(raw.Type)) > 0 && !typeMatches(raw.Type, value.Kind()) {
		return fmt.Errorf("invalid input: %s: expected %s, got %s", label(path), schemaTypeNames(raw.Type), jsonTypeName(value.Kind()))
	}
	if len(raw.AnyOf) > 0 {
		var firstErr error
		matched := false
		for _, alt := range raw.AnyOf {
			altResolved, err := s.deref(alt)
			if err != nil {
				continue
			}
			altRaw, err := parseRawSchema(altResolved)
			if err != nil {
				continue
			}
			if len(bytes.TrimSpace(altRaw.Type)) > 0 && !typeMatches(altRaw.Type, value.Kind()) {
				continue
			}
			if err := s.check(value, altResolved, path); err == nil {
				matched = true
				break
			} else if firstErr == nil {
				firstErr = err
			}
		}
		if !matched {
			if firstErr != nil {
				return firstErr
			}
			return fmt.Errorf("invalid input: %s does not match any allowed form", label(path))
		}
	}
	for _, alt := range raw.AllOf {
		if err := s.check(value, alt, path); err != nil {
			return err
		}
	}
	switch value.Kind() {
	case jsontext.KindBeginObject:
		return s.checkObject(value, raw, path)
	case jsontext.KindBeginArray:
		items := bytes.TrimSpace(raw.Items)
		if len(items) == 0 || string(items) == "false" || string(items) == "true" {
			return nil
		}
		var elems []jsontext.Value
		if err := json.Unmarshal(value, &elems); err != nil {
			return fmt.Errorf("invalid input: %w", err)
		}
		for i, e := range elems {
			if err := s.check(e, raw.Items, indexPath(path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *inputSchema) checkObject(value jsontext.Value, raw rawSchema, path string) error {
	var members map[string]jsontext.Value
	if err := json.Unmarshal(value, &members); err != nil {
		return fmt.Errorf("invalid input: %w", err)
	}
	var missing []string
	for _, name := range raw.Required {
		// A member of a nullable type may be omitted: a Go pointer field is
		// listed as required for strict-mode providers, and omitted and
		// null both decode to nil.
		if _, ok := members[name]; !ok && !s.namesNull(raw.Properties[name]) {
			missing = append(missing, joinPath(path, name))
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("invalid input: missing required member(s) %s", strings.Join(missing, ", "))
	}
	names := make([]string, 0, len(members))
	for name := range members {
		names = append(names, name)
	}
	sort.Strings(names)
	additional := bytes.TrimSpace(raw.Additional)
	for _, name := range names {
		mv := members[name]
		child := joinPath(path, name)
		if prop, ok := raw.Properties[name]; ok {
			if err := s.check(mv, prop, child); err != nil {
				return err
			}
			continue
		}
		switch string(additional) {
		case "", "false", "true":
			// Absent or boolean additionalProperties: unknown members are
			// rejected by json.Unmarshal's RejectUnknownMembers.
		default:
			if err := s.check(mv, raw.Additional, child); err != nil {
				return err
			}
		}
	}
	return nil
}

// namesNull reports whether sch says null explicitly: type "null", a type
// list including it, or an anyOf with such a branch. An unconstrained
// schema permits null but does not name it.
func (s *inputSchema) namesNull(sch jsontext.Value) bool {
	return s.nullNamed(sch, 0)
}

// maxSchemaDepth bounds schema recursion. Schemas come from Go types and
// cannot loop, but a hand-written one passed through a hook could.
const maxSchemaDepth = 64

func (s *inputSchema) nullNamed(sch jsontext.Value, depth int) bool {
	if depth > maxSchemaDepth || len(bytes.TrimSpace(sch)) == 0 {
		return false
	}
	resolved, err := s.deref(sch)
	if err != nil {
		return false
	}
	raw, err := parseRawSchema(resolved)
	if err != nil {
		return false
	}
	if typeAllowsNull(raw.Type) {
		return true
	}
	for _, alt := range raw.AnyOf {
		if s.nullNamed(alt, depth+1) {
			return true
		}
	}
	return false
}

// allowsNull reports whether sch permits null: type "null", a type list
// including "null", an anyOf with a null branch, an allOf whose branches
// all permit null, an enum that lists null, or, as in JSON Schema, no
// constraint on the type at all ({}, a description alone). A type that
// leaves null out refuses it.
func (s *inputSchema) allowsNull(sch jsontext.Value) bool {
	return s.nullAllowed(sch, 0)
}

func (s *inputSchema) nullAllowed(sch jsontext.Value, depth int) bool {
	if depth > maxSchemaDepth {
		return false
	}
	resolved, err := s.deref(sch)
	if err != nil {
		return false
	}
	raw, err := parseRawSchema(resolved)
	if err != nil {
		return false
	}
	if len(bytes.TrimSpace(raw.Type)) > 0 {
		return typeAllowsNull(raw.Type)
	}
	if len(raw.AnyOf) > 0 {
		for _, alt := range raw.AnyOf {
			if s.nullAllowed(alt, depth+1) {
				return true
			}
		}
		return false
	}
	if len(raw.AllOf) > 0 {
		for _, alt := range raw.AllOf {
			if !s.nullAllowed(alt, depth+1) {
				return false
			}
		}
		return true
	}
	if len(raw.Enum) > 0 {
		for _, v := range raw.Enum {
			if v.Kind() == jsontext.KindNull {
				return true
			}
		}
		return false
	}
	return true
}

func schemaTypes(raw jsontext.Value) []string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}
	var one string
	if err := json.Unmarshal(raw, &one); err == nil {
		return []string{one}
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err == nil {
		return many
	}
	return nil
}

func typeAllowsNull(raw jsontext.Value) bool {
	for _, t := range schemaTypes(raw) {
		if t == "null" {
			return true
		}
	}
	return false
}

func typeMatches(raw jsontext.Value, kind jsontext.Kind) bool {
	got := jsonTypeName(kind)
	for _, t := range schemaTypes(raw) {
		if t == got || t == "integer" && got == "number" {
			return true
		}
	}
	return false
}

func schemaTypeNames(raw jsontext.Value) string {
	names := schemaTypes(raw)
	if len(names) == 1 {
		return names[0]
	}
	return strings.Join(names, " or ")
}

func jsonTypeName(kind jsontext.Kind) string {
	switch kind {
	case jsontext.KindNull:
		return "null"
	case jsontext.KindFalse, jsontext.KindTrue:
		return "boolean"
	case jsontext.KindString:
		return "string"
	case jsontext.KindNumber:
		return "number"
	case jsontext.KindBeginObject:
		return "object"
	case jsontext.KindBeginArray:
		return "array"
	default:
		return kind.String()
	}
}

func label(path string) string {
	if path == "" {
		return "input"
	}
	return path
}

func joinPath(path, name string) string {
	if path == "" {
		return name
	}
	return path + "." + name
}

func indexPath(path string, i int) string {
	return fmt.Sprintf("%s[%d]", label(path), i)
}
