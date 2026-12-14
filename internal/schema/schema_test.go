package schema

import (
	"errors"
	"strings"
	"testing"
)

const claimSchema = `{
  "$schema": "http://json-schema.org/draft-07/schema#",
  "type": "object",
  "properties": {
    "note":  {"type": "string", "maxLength": 500},
    "size":  {"type": "string", "enum": ["S", "M", "L"]},
    "qty":   {"type": "integer", "minimum": 1}
  },
  "required": ["size"],
  "additionalProperties": false
}`

func compile(t *testing.T, doc string) *Validator {
	t.Helper()
	v, err := Compile([]byte(doc))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	return v
}

func TestCompileRejectsEmpty(t *testing.T) {
	for _, doc := range []string{"", "   ", "null"} {
		if _, err := Compile([]byte(doc)); !errors.Is(err, ErrEmptySchema) {
			t.Errorf("Compile(%q): want ErrEmptySchema, got %v", doc, err)
		}
	}
}

func TestCompileRejectsMalformedJSON(t *testing.T) {
	if _, err := Compile([]byte(`{"type":`)); err == nil {
		t.Fatal("want an error for malformed JSON")
	}
}

func TestCompileRejectsInvalidSchema(t *testing.T) {
	// Valid JSON, invalid schema: "type" must be a string or array of strings.
	if _, err := Compile([]byte(`{"type": 42}`)); err == nil {
		t.Fatal("want an error for an invalid schema")
	}
}

func TestValidValues(t *testing.T) {
	v := compile(t, claimSchema)

	ok := []string{
		`{"size":"M"}`,
		`{"size":"S","note":"for the kitchen"}`,
		`{"size":"L","qty":2}`,
	}
	for _, doc := range ok {
		if err := v.ValidateJSON([]byte(doc)); err != nil {
			t.Errorf("ValidateJSON(%s): unexpected error: %v", doc, err)
		}
	}
}

func TestMissingRequired(t *testing.T) {
	v := compile(t, claimSchema)
	err := v.ValidateJSON([]byte(`{"note":"hello"}`))
	if err == nil {
		t.Fatal("want a validation error for a missing required field")
	}

	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("want *ValidationError, got %T", err)
	}
	if len(ve.Fields) == 0 {
		t.Fatal("no field errors reported")
	}
	joined := err.Error()
	if !strings.Contains(joined, "required") {
		t.Errorf("message %q does not mention the failed rule", joined)
	}
}

func TestWrongTypeAndEnum(t *testing.T) {
	v := compile(t, claimSchema)

	cases := []string{
		`{"size":"M","qty":"two"}`,
		`{"size":"XXL"}`,
		`{"size":"M","qty":0}`,
		`{"size":"M","note":"` + strings.Repeat("x", 501) + `"}`,
		`{"size":"M","unexpected":true}`,
	}
	for _, doc := range cases {
		if err := v.ValidateJSON([]byte(doc)); err == nil {
			t.Errorf("ValidateJSON(%.60s...): want a validation error", doc)
		}
	}
}

func TestMalformedValueIsAValidationError(t *testing.T) {
	v := compile(t, claimSchema)
	err := v.ValidateJSON([]byte(`{"size":`))
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("want *ValidationError for malformed JSON, got %T: %v", err, err)
	}
}

// The single most important property of this package: an error must never quote
// the value that failed. A rejected delivery address in a response body or a log
// line is a disclosure, and the record is per-user private data.
func TestErrorsNeverEchoTheValue(t *testing.T) {
	const secretValue = "1234 Secret Lane, Portland OR"

	// A schema that rejects long strings, fed a value that is both a violation and
	// a secret.
	v := compile(t, `{
		"type": "object",
		"properties": {"address": {"type": "string", "maxLength": 5}},
		"additionalProperties": false
	}`)

	doc := `{"address":"` + secretValue + `"}`
	err := v.ValidateJSON([]byte(doc))
	if err == nil {
		t.Fatal("want a validation error")
	}
	if strings.Contains(err.Error(), secretValue) {
		t.Fatalf("validation error leaked the rejected value: %q", err.Error())
	}
	if strings.Contains(err.Error(), "Secret Lane") {
		t.Fatalf("validation error leaked part of the rejected value: %q", err.Error())
	}
}

func TestErrorsAreStableAndSorted(t *testing.T) {
	v := compile(t, `{
		"type": "object",
		"properties": {
			"b": {"type": "integer"},
			"a": {"type": "integer"}
		},
		"required": ["a", "b"],
		"additionalProperties": false
	}`)

	first := v.ValidateJSON([]byte(`{"a":"x","b":"y"}`))
	if first == nil {
		t.Fatal("want a validation error")
	}
	second := v.ValidateJSON([]byte(`{"a":"x","b":"y"}`))
	if first.Error() != second.Error() {
		t.Fatalf("unstable message:\n%s\n%s", first.Error(), second.Error())
	}

	// Sorted by path, so "a" precedes "b".
	if strings.Index(first.Error(), "a:") > strings.Index(first.Error(), "b:") {
		t.Errorf("fields not sorted by path: %q", first.Error())
	}
}

func TestRawRoundTrips(t *testing.T) {
	v := compile(t, claimSchema)
	if string(v.Raw()) != claimSchema {
		t.Errorf("Raw() = %q, want the original document", string(v.Raw()))
	}
}

func TestNilValidatorIsAnError(t *testing.T) {
	var v *Validator
	if err := v.Validate(map[string]any{}); err == nil {
		t.Fatal("nil validator accepted a value")
	}
}
