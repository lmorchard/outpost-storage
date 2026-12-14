// Package schema compiles and validates the JSON Schema a namespace declares for
// its record values.
//
// Two deliberate restrictions:
//
//   - Validation failure messages name a field and a rule, never the submitted
//     value. A schema violation is not a reason to put a delivery address in a log
//     or a response body.
//   - A schema that fails to compile is a startup error, not a request error. A
//     namespace whose schema is broken must not silently accept everything.
package schema

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v5"
)

// ErrEmptySchema is returned when a namespace declares no schema at all.
var ErrEmptySchema = errors.New("schema: a namespace must declare a schema")

// Validator validates record values against one compiled schema.
type Validator struct {
	schema *jsonschema.Schema
	// raw is kept for round-tripping (namespace show) and for stable tests.
	raw []byte
}

// Compile builds a Validator from a JSON Schema document.
//
// The document must be valid JSON and must compile as a draft-07 (or later)
// schema. Compilation resolves no external references: a $ref pointing at a URL
// would make startup depend on the network, so it is rejected rather than
// fetched.
func Compile(document []byte) (*Validator, error) {
	trimmed := strings.TrimSpace(string(document))
	if trimmed == "" || trimmed == "null" {
		return nil, ErrEmptySchema
	}
	if !json.Valid(document) {
		return nil, fmt.Errorf("schema: not valid JSON")
	}

	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat = true
	// No network access during compilation, by construction: LoadURL is left at
	// its default, which reads only registered documents.
	if err := compiler.AddResource("memory://schema.json", strings.NewReader(trimmed)); err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}

	compiled, err := compiler.Compile("memory://schema.json")
	if err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}

	return &Validator{schema: compiled, raw: append([]byte(nil), document...)}, nil
}

// Raw returns the schema document as declared.
func (v *Validator) Raw() []byte { return append([]byte(nil), v.raw...) }

// FieldError is one validation failure, with the value deliberately omitted.
type FieldError struct {
	// Path is the location in the document, e.g. "size" or "*[0].kind".
	Path string `json:"path"`
	// Rule is the schema keyword that rejected it, e.g. "minLength".
	Rule string `json:"rule"`
}

func (e FieldError) String() string {
	if e.Path == "" {
		return e.Rule
	}
	return e.Path + ": " + e.Rule
}

// ValidationError is the full set of failures for one value.
type ValidationError struct {
	Fields []FieldError `json:"fields"`
}

func (e *ValidationError) Error() string {
	if len(e.Fields) == 0 {
		return "schema: value does not match"
	}
	parts := make([]string, 0, len(e.Fields))
	for _, f := range e.Fields {
		parts = append(parts, f.String())
	}
	return "schema: " + strings.Join(parts, "; ")
}

// Validate checks a decoded value. A nil result means the value conforms.
func (v *Validator) Validate(value any) error {
	if v == nil || v.schema == nil {
		return errors.New("schema: validator is not initialized")
	}
	if err := v.schema.Validate(value); err != nil {
		var ve *jsonschema.ValidationError
		if errors.As(err, &ve) {
			return toValidationError(ve)
		}
		return fmt.Errorf("schema: %w", err)
	}
	return nil
}

// ValidateJSON validates raw JSON bytes.
func (v *Validator) ValidateJSON(document []byte) error {
	var value any
	decoder := json.NewDecoder(strings.NewReader(string(document)))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return &ValidationError{Fields: []FieldError{{Path: "", Rule: "must be valid JSON"}}}
	}
	return v.Validate(value)
}

// toValidationError flattens the library's tree into leaf failures.
//
// Only Location and Keyword are carried across. The library also exposes the
// offending instance value, which is deliberately dropped: a message that quotes
// the rejected value turns an error response into a disclosure.
func toValidationError(ve *jsonschema.ValidationError) *ValidationError {
	leaves := collectLeaves(ve, nil)

	// Deduplicate and sort for a stable response, so a test can assert on it and
	// a client can diff two failures.
	seen := map[string]bool{}
	out := make([]FieldError, 0, len(leaves))
	for _, leaf := range leaves {
		key := leaf.String()
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, leaf)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return out[i].Rule < out[j].Rule
	})

	if len(out) == 0 {
		// A failure with no leaves should not happen, but returning an empty
		// FieldError list would render as success. Say "does not match" instead.
		return &ValidationError{Fields: []FieldError{{Rule: "value does not match the schema"}}}
	}
	return &ValidationError{Fields: out}
}

// collectLeaves walks the error tree, keeping only nodes with no children: the
// top of the tree only says "does not validate against subschema".
func collectLeaves(ve *jsonschema.ValidationError, trail []string) []FieldError {
	path := trail
	if ve.InstanceLocation != "" {
		path = append(path, ve.InstanceLocation)
	}
	if len(ve.Causes) == 0 {
		loc := strings.TrimPrefix(strings.Join(path, "."), ".")
		if loc == "" {
			loc = "(value)"
		}
		rule := ve.KeywordLocation
		if i := strings.LastIndex(rule, "/"); i >= 0 && i < len(rule)-1 {
			rule = rule[i+1:]
		}
		if rule == "" {
			rule = "invalid"
		}
		return []FieldError{{Path: loc, Rule: rule}}
	}

	var out []FieldError
	for _, cause := range ve.Causes {
		out = append(out, collectLeaves(cause, path)...)
	}
	return out
}
