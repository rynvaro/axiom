package tool_test

import (
	"testing"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/tool"
)

func calculatorDef(schema string) domain.ToolDefinition {
	return domain.ToolDefinition{
		Name:        "calculator",
		Description: "Adds numbers.",
		InputSchema: []byte(schema),
	}
}

func TestValidateDefinitionValid(t *testing.T) {
	cases := []struct {
		name   string
		schema string
	}{
		{"minimal object", `{"type": "object"}`},
		{"root $schema", `{"$schema": "https://json-schema.org/draft/2020-12/schema", "type": "object"}`},
		{"all keywords", `{
			"type": "object",
			"description": "Add two numbers.",
			"properties": {
				"a": {"type": "number"},
				"b": {"type": "integer"},
				"tags": {"type": "array", "items": {"type": "string"}},
				"mode": {"enum": ["fast", "slow"]},
				"nested": {"type": "object", "properties": {"x": {"type": "boolean"}}, "required": ["x"]}
			},
			"required": ["a", "b"],
			"additionalProperties": false
		}`},
		{"additionalProperties schema", `{"type": "object", "additionalProperties": {"type": "string"}}`},
		{"additionalProperties true", `{"type": "object", "additionalProperties": true}`},
		{"nested additionalProperties boolean", `{"type": "object", "properties": {"a": {"type": "object", "additionalProperties": false}}}`},
		{"empty required", `{"type": "object", "required": []}`},
		{"empty properties", `{"type": "object", "properties": {}}`},
		{"nested schema without type", `{"type": "object", "properties": {"a": {}}}`},
		{"description only nested", `{"type": "object", "properties": {"a": {"description": "anything"}}}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := tool.ValidateDefinition(calculatorDef(c.schema)); err != nil {
				t.Errorf("ValidateDefinition should pass: %v", err)
			}
		})
	}
}

func TestValidateDefinitionInvalid(t *testing.T) {
	cases := []struct {
		name string
		def  domain.ToolDefinition
	}{
		{"empty name", domain.ToolDefinition{Name: "", InputSchema: []byte(`{"type": "object"}`)}},
		{"empty schema", calculatorDef(``)},
		{"malformed schema JSON", calculatorDef(`{"type": "object"`)},
		{"trailing value in schema", calculatorDef(`{"type": "object"} {}`)},
		{"duplicate key in schema", calculatorDef(`{"type": "object", "type": "object"}`)},
		{"duplicate key nested", calculatorDef(`{"type": "object", "properties": {"a": {"type": "string", "type": "string"}}}`)},
		{"type missing", calculatorDef(`{"properties": {}}`)},
		{"type not object", calculatorDef(`{"type": "string"}`)},
		{"type array", calculatorDef(`{"type": ["object", "null"]}`)},
		{"type unknown", calculatorDef(`{"type": "date"}`)},
		{"type not a string", calculatorDef(`{"type": 1}`)},
		{"wrong $schema value", calculatorDef(`{"$schema": "http://json-schema.org/draft-07/schema#", "type": "object"}`)},
		{"$schema nested", calculatorDef(`{"type": "object", "properties": {"a": {"$schema": "https://json-schema.org/draft/2020-12/schema", "type": "string"}}}`)},
		{"$ref", calculatorDef(`{"type": "object", "$ref": "#/$defs/x"}`)},
		{"allOf", calculatorDef(`{"type": "object", "allOf": [{"type": "object"}]}`)},
		{"anyOf", calculatorDef(`{"type": "object", "anyOf": [{"type": "object"}]}`)},
		{"oneOf", calculatorDef(`{"type": "object", "oneOf": [{"type": "object"}]}`)},
		{"not", calculatorDef(`{"type": "object", "not": {"type": "string"}}`)},
		{"if", calculatorDef(`{"type": "object", "if": {"type": "object"}}`)},
		{"format", calculatorDef(`{"type": "object", "properties": {"a": {"type": "string", "format": "email"}}}`)},
		{"minimum", calculatorDef(`{"type": "object", "properties": {"a": {"type": "number", "minimum": 0}}}`)},
		{"maximum", calculatorDef(`{"type": "object", "properties": {"a": {"type": "number", "maximum": 10}}}`)},
		{"pattern", calculatorDef(`{"type": "object", "properties": {"a": {"type": "string", "pattern": "^a+$"}}}`)},
		{"const", calculatorDef(`{"type": "object", "properties": {"a": {"const": 1}}}`)},
		{"unknown keyword", calculatorDef(`{"type": "object", "examples": []}`)},
		{"boolean schema at root", calculatorDef(`true`)},
		{"boolean schema nested", calculatorDef(`{"type": "object", "properties": {"a": true}}`)},
		{"boolean schema in items", calculatorDef(`{"type": "object", "properties": {"a": {"type": "array", "items": false}}}`)},
		{"properties not an object", calculatorDef(`{"type": "object", "properties": []}`)},
		{"required not an array", calculatorDef(`{"type": "object", "required": "a"}`)},
		{"required with duplicates", calculatorDef(`{"type": "object", "required": ["a", "a"]}`)},
		{"required non-string", calculatorDef(`{"type": "object", "required": [1]}`)},
		{"additionalProperties wrong type", calculatorDef(`{"type": "object", "additionalProperties": "no"}`)},
		{"items not a schema", calculatorDef(`{"type": "object", "properties": {"a": {"type": "array", "items": "string"}}}`)},
		{"enum empty", calculatorDef(`{"type": "object", "properties": {"a": {"enum": []}}}`)},
		{"enum not an array", calculatorDef(`{"type": "object", "properties": {"a": {"enum": "x"}}}`)},
		{"description not a string", calculatorDef(`{"type": "object", "description": 1}`)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := tool.ValidateDefinition(c.def); err == nil {
				t.Errorf("ValidateDefinition should fail for %s", c.name)
			}
		})
	}
}

func TestValidateArgumentsValid(t *testing.T) {
	def := calculatorDef(`{
		"type": "object",
		"description": "Add two numbers.",
		"properties": {
			"a": {"type": "number"},
			"b": {"type": "integer"},
			"tags": {"type": "array", "items": {"type": "string"}},
			"mode": {"enum": ["fast", "slow"]},
			"nested": {"type": "object", "properties": {"x": {"type": "boolean"}}, "required": ["x"]},
			"any": {}
		},
		"required": ["a", "b"]
	}`)
	cases := []struct {
		name string
		args string
	}{
		{"minimal required", `{"a": 1.5, "b": 2}`},
		{"integer as 1.0", `{"a": 1, "b": 1.0}`},
		{"all properties", `{"a": 1, "b": 2, "tags": ["x"], "mode": "fast", "nested": {"x": true}, "any": [1, {"z": null}]}`},
		{"additional allowed when absent", `{"a": 1, "b": 2, "extra": "anything"}`},
		{"enum object value", `{"a": 1, "b": 2, "mode": "slow"}`},
		{"empty object with no required", `{"a": 1, "b": 2}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := tool.ValidateArguments(def, c.args); err != nil {
				t.Errorf("ValidateArguments(%s) should pass: %v", c.args, err)
			}
		})
	}
}

func TestValidateArgumentsInvalid(t *testing.T) {
	def := calculatorDef(`{
		"type": "object",
		"properties": {
			"a": {"type": "number"},
			"b": {"type": "integer"},
			"tags": {"type": "array", "items": {"type": "string"}},
			"mode": {"enum": ["fast", "slow"]}
		},
		"required": ["a", "b"],
		"additionalProperties": false
	}`)
	cases := []struct {
		name string
		args string
	}{
		{"empty arguments", ``},
		{"malformed JSON", `{"a": 1`},
		{"trailing value", `{"a": 1, "b": 2} {}`},
		{"duplicate key", `{"a": 1, "a": 2, "b": 2}`},
		{"duplicate key nested", `{"a": 1, "b": 2, "tags": ["x", "x"], "mode": "fast", "nested": {"x": 1, "x": 2}}`},
		{"not an object", `[1, 2]`},
		{"string instead of object", `"hello"`},
		{"missing required a", `{"b": 2}`},
		{"missing required b", `{"a": 1}`},
		{"wrong type for a", `{"a": "one", "b": 2}`},
		{"non-integer b", `{"a": 1, "b": 2.5}`},
		{"array item wrong type", `{"a": 1, "b": 2, "tags": ["x", 3]}`},
		{"enum mismatch", `{"a": 1, "b": 2, "mode": "medium"}`},
		{"additional property forbidden", `{"a": 1, "b": 2, "extra": 1}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := tool.ValidateArguments(def, c.args); err == nil {
				t.Errorf("ValidateArguments(%s) should fail for %s", c.args, c.name)
			}
		})
	}
}

func TestValidateArgumentsAdditionalPropertiesSchema(t *testing.T) {
	def := calculatorDef(`{
		"type": "object",
		"properties": {"a": {"type": "number"}},
		"additionalProperties": {"type": "string"}
	}`)
	if err := tool.ValidateArguments(def, `{"a": 1, "extra": "ok"}`); err != nil {
		t.Errorf("string additional property should pass: %v", err)
	}
	if err := tool.ValidateArguments(def, `{"a": 1, "extra": 2}`); err == nil {
		t.Error("number additional property should fail against a string schema")
	}
}

func TestValidateArgumentsEnumEquality(t *testing.T) {
	def := calculatorDef(`{
		"type": "object",
		"properties": {
			"n": {"enum": [1, 2]},
			"o": {"enum": [{"x": 1, "y": 2}]},
			"arr": {"enum": [[1, 2]]}
		}
	}`)
	// 1.0 equals the enum value 1: numeric equality is mathematical.
	if err := tool.ValidateArguments(def, `{"n": 1.0}`); err != nil {
		t.Errorf("1.0 should match enum 1: %v", err)
	}
	// Object equality ignores key order.
	if err := tool.ValidateArguments(def, `{"o": {"y": 2, "x": 1}}`); err != nil {
		t.Errorf("reordered object should match enum: %v", err)
	}
	if err := tool.ValidateArguments(def, `{"arr": [1, 2]}`); err != nil {
		t.Errorf("array should match enum: %v", err)
	}
	if err := tool.ValidateArguments(def, `{"arr": [2, 1]}`); err == nil {
		t.Error("reordered array should not match enum")
	}
	if err := tool.ValidateArguments(def, `{"n": "1"}`); err == nil {
		t.Error("string should not match numeric enum")
	}
}

func TestValidateArgumentsNestedApplicators(t *testing.T) {
	// Applicator keywords apply only to instances of their kind:
	// properties/required on a non-object and items on a non-array
	// are ignored, while type and enum always apply.
	def := calculatorDef(`{
		"type": "object",
		"properties": {
			"a": {"type": "object", "properties": {"x": {"type": "string"}}, "required": ["x"]},
			"b": {"type": "array", "items": {"type": "number"}}
		}
	}`)
	if err := tool.ValidateArguments(def, `{"a": {"x": "ok"}, "b": [1, 2.5]}`); err != nil {
		t.Errorf("valid nested values should pass: %v", err)
	}
	if err := tool.ValidateArguments(def, `{"a": {"y": 1}}`); err == nil {
		t.Error("missing nested required x should fail")
	}
	if err := tool.ValidateArguments(def, `{"a": {"x": 1}}`); err == nil {
		t.Error("wrong nested property type should fail")
	}
	if err := tool.ValidateArguments(def, `{"b": ["x"]}`); err == nil {
		t.Error("wrong array item type should fail")
	}
}

func TestValidateArgumentsRejectsInvalidDefinition(t *testing.T) {
	// The definition is validated first: an invalid schema fails
	// even when the arguments themselves are a valid object.
	def := calculatorDef(`{"type": "object", "$ref": "#/$defs/x"}`)
	if err := tool.ValidateArguments(def, `{"a": 1}`); err == nil {
		t.Error("ValidateArguments should reject an invalid definition")
	}
}

func TestValidateArgumentsCustomRegistryDefinition(t *testing.T) {
	// A host-supplied custom Registry returns definitions the
	// kernel never validated at registration. The Engine must be
	// able to apply the same validation to them: Resolve the
	// definition from the custom registry and validate the call
	// against it.
	good := calculatorDef(`{"type": "object", "properties": {"a": {"type": "number"}}, "required": ["a"]}`)
	bad := calculatorDef(`{"type": "object", "properties": {"a": {"type": "string", "format": "email"}}}`)
	for _, c := range []struct {
		name    string
		def     domain.ToolDefinition
		args    string
		wantErr bool
	}{
		{"custom registry valid definition and args", good, `{"a": 1}`, false},
		{"custom registry valid definition, bad args", good, `{"a": "x"}`, true},
		{"custom registry invalid definition", bad, `{"a": "x@y.z"}`, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			registry := &customRegistry{definition: c.def, executor: newFakeExecutor("ok", nil)}
			resolved, _, ok := registry.Resolve(c.def.Name)
			if !ok {
				t.Fatal("custom registry should resolve the tool")
			}
			err := tool.ValidateArguments(resolved, c.args)
			if c.wantErr && err == nil {
				t.Error("ValidateArguments should fail")
			}
			if !c.wantErr && err != nil {
				t.Errorf("ValidateArguments should pass: %v", err)
			}
		})
	}
}
