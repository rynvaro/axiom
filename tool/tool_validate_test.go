package tool_test

import (
	"errors"
	"strings"
	"sync"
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

func TestValidateArgumentsNumericRegression(t *testing.T) {
	// Regression tests for review 6145084819 (PR #20): the numeric
	// cases the float64 implementation got wrong. JSON Schema
	// numeric equality is mathematical: adjacent large integers are
	// distinct, equivalent spellings of the same value are equal,
	// and a near-integer or tiny fraction is not an integer. These
	// run through the public validation path.
	intSchema := calculatorDef(`{"type": "object", "properties": {"a": {"type": "integer"}}, "required": ["a"], "additionalProperties": false}`)
	enumSchema := calculatorDef(`{"type": "object", "properties": {"n": {"enum": [9007199254740992]}}, "required": ["n"], "additionalProperties": false}`)
	enumZeroSchema := calculatorDef(`{"type": "object", "properties": {"n": {"enum": [0]}}, "required": ["n"], "additionalProperties": false}`)
	nestedEnumSchema := calculatorDef(`{"type": "object", "properties": {"o": {"type": "object", "properties": {"n": {"enum": [9007199254740992]}}, "required": ["n"], "additionalProperties": false}}, "required": ["o"], "additionalProperties": false}`)
	cases := []struct {
		name    string
		def     domain.ToolDefinition
		args    string
		wantErr bool
	}{
		{"enum adjacent large integers are distinct", enumSchema, `{"n": 9007199254740993}`, true},
		{"enum exact large integer", enumSchema, `{"n": 9007199254740992}`, false},
		{"enum equivalent spelling float", enumSchema, `{"n": 9007199254740992.0}`, false},
		{"enum equivalent spelling exponent", enumSchema, `{"n": 9.007199254740992e15}`, false},
		{"nested enum adjacent large integers are distinct", nestedEnumSchema, `{"o": {"n": 9007199254740993}}`, true},
		{"nested enum exact large integer", nestedEnumSchema, `{"o": {"n": 9007199254740992}}`, false},
		{"near-integer is not an integer", intSchema, `{"a": 1.00000000000000001}`, true},
		{"tiny fraction is not an integer", intSchema, `{"a": 1e-400}`, true},
		{"1.0 is an integer", intSchema, `{"a": 1.0}`, false},
		{"1e0 is an integer", intSchema, `{"a": 1e0}`, false},
		{"1 is an integer", intSchema, `{"a": 1}`, false},
		{"tiny fraction does not equal enum 0", enumZeroSchema, `{"n": 1e-400}`, true},
		{"0 equals enum 0", enumZeroSchema, `{"n": 0}`, false},
		{"negative integer", intSchema, `{"a": -5}`, false},
		{"negative fraction is not an integer", intSchema, `{"a": -5.5}`, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := tool.ValidateArguments(c.def, c.args)
			if c.wantErr && err == nil {
				t.Errorf("ValidateArguments(%s) should fail", c.args)
			}
			if !c.wantErr && err != nil {
				t.Errorf("ValidateArguments(%s) should pass: %v", c.args, err)
			}
		})
	}
}

func TestValidateInvalidUTF8(t *testing.T) {
	// Malformed UTF-8 inside a JSON string is rejected through the
	// public path, in both a schema and arguments. A validly
	// encoded U+FFFD is data and must pass.
	badSchema := domain.ToolDefinition{
		Name:        "calculator",
		InputSchema: []byte("{\"type\": \"object\", \"description\": \"x\xffy\"}"),
	}
	if err := tool.ValidateDefinition(badSchema); err == nil {
		t.Error("ValidateDefinition should reject invalid UTF-8 in a schema")
	}
	def := calculatorDef(`{"type": "object", "properties": {"a": {"type": "string"}}}`)
	if err := tool.ValidateArguments(def, "{\"a\": \"x\xffy\"}"); err == nil {
		t.Error("ValidateArguments should reject invalid UTF-8 in arguments")
	}
	if err := tool.ValidateArguments(def, `{"a": "�"}`); err != nil {
		t.Errorf("ValidateArguments should accept a validly encoded U+FFFD: %v", err)
	}
}

func TestValidateResourceLimits(t *testing.T) {
	// The resource bounds are enforced through the public path and
	// reported as resource-limit failures, never as validation
	// mismatches.
	oversizedSchema := calculatorDef(`{"type": "object", "description": "` + strings.Repeat("x", 70*1024) + `"}`)
	if err := tool.ValidateDefinition(oversizedSchema); !errors.Is(err, tool.ErrResourceLimit) {
		t.Errorf("oversized schema error = %v, want a resource-limit error", err)
	}
	// The size bound is checked before the schema is parsed at
	// all: an oversized schema is a resource-limit failure even
	// when it is also malformed, not an invalid-input error from
	// the domain validation that would otherwise unmarshal it
	// first.
	oversizedInvalidSchema := calculatorDef(`{"type": "object", "description": "` + strings.Repeat("x", 70*1024))
	if err := tool.ValidateDefinition(oversizedInvalidSchema); !errors.Is(err, tool.ErrResourceLimit) {
		t.Errorf("oversized malformed schema error = %v, want a resource-limit error", err)
	}
	def := calculatorDef(`{"type": "object", "properties": {"a": {"type": "string"}}}`)
	oversizedArgs := `{"a": "` + strings.Repeat("x", 1024*1024+1) + `"}`
	if err := tool.ValidateArguments(def, oversizedArgs); !errors.Is(err, tool.ErrResourceLimit) {
		t.Errorf("oversized arguments error = %v, want a resource-limit error", err)
	}
	// Nesting beyond the depth bound fails closed as a resource
	// limit; nesting inside it validates normally.
	deepDef := calculatorDef(`{"type": "object", "properties": {"a": {"type": "array", "items": {}}}}`)
	deepArgs := `{"a": ` + strings.Repeat("[", 1000) + strings.Repeat("]", 1000) + `}`
	if err := tool.ValidateArguments(deepDef, deepArgs); !errors.Is(err, tool.ErrResourceLimit) {
		t.Errorf("over-deep arguments error = %v, want a resource-limit error", err)
	}
	shallowArgs := `{"a": ` + strings.Repeat("[", 999) + strings.Repeat("]", 999) + `}`
	if err := tool.ValidateArguments(deepDef, shallowArgs); err != nil {
		t.Errorf("arguments at depth 1000 should validate: %v", err)
	}
	// An exponent beyond the bound is a resource-limit failure,
	// not a type mismatch: the value is unrepresentable within the
	// bound, not the wrong kind. A large but in-bound exponent is
	// a valid integer.
	intDef := calculatorDef(`{"type": "object", "properties": {"a": {"type": "integer"}}, "required": ["a"]}`)
	if err := tool.ValidateArguments(intDef, `{"a": 1e1001}`); !errors.Is(err, tool.ErrResourceLimit) {
		t.Errorf("over-exponent arguments error = %v, want a resource-limit error", err)
	}
	if err := tool.ValidateArguments(intDef, `{"a": 1e308}`); err != nil {
		t.Errorf("1e308 should validate as an integer: %v", err)
	}
	// A number literal beyond the digit bound is a resource-limit
	// failure, including exponent-free integers and fractions; a
	// literal at the bound is a valid integer.
	if err := tool.ValidateArguments(intDef, `{"a": `+strings.Repeat("9", 100)+`}`); err != nil {
		t.Errorf("100-digit integer should validate: %v", err)
	}
	if err := tool.ValidateArguments(intDef, `{"a": `+strings.Repeat("9", 1000)+`}`); !errors.Is(err, tool.ErrResourceLimit) {
		t.Errorf("overlong integer error = %v, want a resource-limit error", err)
	}
	if err := tool.ValidateArguments(intDef, `{"a": 0.`+strings.Repeat("0", 1000)+`1}`); !errors.Is(err, tool.ErrResourceLimit) {
		t.Errorf("overlong fraction error = %v, want a resource-limit error", err)
	}
}

func TestValidateArgumentsLongDuplicateKey(t *testing.T) {
	// A parse failure must never echo untrusted input: a long
	// duplicate key is reported with a fixed bounded message, not
	// with the key itself. The same holds on the definition path.
	longKey := strings.Repeat("k", 10*1024)
	def := calculatorDef(`{"type": "object"}`)
	args := `{"` + longKey + `": 1, "` + longKey + `": 2}`
	err := tool.ValidateArguments(def, args)
	if err == nil {
		t.Fatal("duplicate long key should fail")
	}
	if errors.Is(err, tool.ErrResourceLimit) {
		t.Errorf("duplicate-key error = %v, want a parse failure, not a resource-limit error", err)
	}
	if len(err.Error()) > 200 {
		t.Errorf("duplicate-key error is %d bytes, want a bounded message", len(err.Error()))
	}
	if strings.Contains(err.Error(), longKey[:100]) {
		t.Error("duplicate-key error echoes the key")
	}
	badSchema := calculatorDef(`{"type": "object", "` + longKey + `": "x", "` + longKey + `": "y"}`)
	err = tool.ValidateDefinition(badSchema)
	if err == nil {
		t.Fatal("duplicate long key in a schema should fail")
	}
	if len(err.Error()) > 200 {
		t.Errorf("duplicate-key error is %d bytes, want a bounded message", len(err.Error()))
	}
	if strings.Contains(err.Error(), longKey[:100]) {
		t.Error("duplicate-key error echoes the key")
	}
}

func TestPrepareReuse(t *testing.T) {
	// Prepare once, validate many calls: the prepared validator is
	// reused for every call, and Definition returns an owned copy.
	def := calculatorDef(`{"type": "object", "properties": {"a": {"type": "number"}}, "required": ["a"]}`)
	prepared, err := tool.Prepare(def)
	if err != nil {
		t.Fatalf("Prepare should not fail: %v", err)
	}
	if err := prepared.ValidateArguments(`{"a": 1}`); err != nil {
		t.Errorf("valid arguments should pass: %v", err)
	}
	if err := prepared.ValidateArguments(`{"a": "x"}`); err == nil {
		t.Error("invalid arguments should fail")
	}
	if err := prepared.ValidateArguments(`{"a": 2}`); err != nil {
		t.Errorf("a second valid call should pass: %v", err)
	}
	definition := prepared.Definition()
	if definition.Name != "calculator" {
		t.Errorf("prepared definition name = %q, want %q", definition.Name, "calculator")
	}
	definition.InputSchema[0] = 'X'
	again := prepared.Definition()
	if string(again.InputSchema) != `{"type": "object", "properties": {"a": {"type": "number"}}, "required": ["a"]}` {
		t.Errorf("mutating a returned definition must not affect the validator: %q", again.InputSchema)
	}
	// Mutating the definition the validator was prepared from
	// must not affect it either: the validator holds its own copy
	// of the schema bytes, not an alias of the caller's slice.
	def.InputSchema[0] = 'X'
	if err := prepared.ValidateArguments(`{"a": 3}`); err != nil {
		t.Errorf("mutating the original definition must not affect the validator: %v", err)
	}
	if again := prepared.Definition(); string(again.InputSchema) != `{"type": "object", "properties": {"a": {"type": "number"}}, "required": ["a"]}` {
		t.Errorf("mutating the original definition must not affect Definition(): %q", again.InputSchema)
	}
}

func TestPreparedValidatorConcurrentValidate(t *testing.T) {
	// The prepared validator is safe for concurrent use through
	// the public path: many goroutines validating at once must all
	// see correct results, with no data race.
	def := calculatorDef(`{"type": "object", "properties": {"a": {"type": "number"}}, "required": ["a"]}`)
	prepared, err := tool.Prepare(def)
	if err != nil {
		t.Fatalf("Prepare should not fail: %v", err)
	}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				if err := prepared.ValidateArguments(`{"a": 1}`); err != nil {
					t.Errorf("valid arguments should pass: %v", err)
					return
				}
				if err := prepared.ValidateArguments(`{"a": "x"}`); err == nil {
					t.Error("invalid arguments should fail")
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestPrepareCustomRegistryDefinition(t *testing.T) {
	// A host-supplied custom Registry returns definitions the
	// kernel never validated at registration. The Engine prepares
	// the validator from the resolved definition itself, so the
	// same path covers built-in and custom registries.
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
			prepared, err := tool.Prepare(resolved)
			if c.wantErr {
				// The failure may come from preparation (invalid
				// definition) or from validation (bad args).
				if err == nil {
					err = prepared.ValidateArguments(c.args)
				}
				if err == nil {
					t.Error("Prepare/ValidateArguments should fail")
				}
				return
			}
			if err != nil {
				t.Fatalf("Prepare should not fail: %v", err)
			}
			if err := prepared.ValidateArguments(c.args); err != nil {
				t.Errorf("ValidateArguments should pass: %v", err)
			}
		})
	}
}
