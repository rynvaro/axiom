package tool

import (
	"fmt"

	santhosh "github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/rynvaro/axiom/domain"
)

// toolSchemaURL is the fixed in-memory URL the compiled schema is
// registered under with the JSON Schema compiler. Nothing is ever
// fetched from it: no loader is configured, compilation stays
// offline, and the schema-position allowlist below rejects $ref and
// $dynamicRef before the library sees the schema, so external
// resource loading is unreachable by construction. The .invalid
// suffix guarantees the URL can never resolve to a real host.
const toolSchemaURL = "https://axiom.invalid/tool-schema"

// Prepare validates def and compiles its input schema into a
// PreparedValidator, so the Engine can validate many calls against
// one definition without re-parsing or re-compiling it. The size
// bound is checked first, before any validation that parses the
// schema, so an oversized schema is a resource-limit failure even
// when it is also malformed, and never incurs the parsing work the
// bound exists to prevent. The definition is then validated
// (domain invariants, strict parsing, the subset allowlist) and
// compiled once by the JSON Schema library; the returned validator
// is used for every call of that Run. The PreparedValidator holds
// the compiled schema and an owned copy of the definition; it must
// not be stored in a snapshot, shared across Runs through a global
// cache, or retained after the Run ends. The library's types and
// errors never escape this package: compilation and validation
// failures are reported as fixed safe messages, and only a
// resource-limit failure is distinguishable with errors.Is.
func Prepare(def domain.ToolDefinition) (*PreparedValidator, error) {
	if err := checkSize(len(def.InputSchema), maxSchemaSize, "tool schema"); err != nil {
		return nil, err
	}
	if err := def.Validate(); err != nil {
		return nil, fmt.Errorf("tool: invalid definition: %w", err)
	}
	value, err := parseStrictJSON(def.InputSchema)
	if err != nil {
		return nil, err
	}
	if err := checkSubset(value, true); err != nil {
		return nil, err
	}
	compiler := santhosh.NewCompiler()
	compiler.DefaultDraft(santhosh.Draft2020)
	if err := compiler.AddResource(toolSchemaURL, value.toAny()); err != nil {
		return nil, fmt.Errorf("tool: invalid definition: schema cannot be compiled")
	}
	schema, err := compiler.Compile(toolSchemaURL)
	if err != nil {
		return nil, fmt.Errorf("tool: invalid definition: schema cannot be compiled")
	}
	definition := def
	definition.InputSchema = append([]byte(nil), def.InputSchema...)
	return &PreparedValidator{definition: definition, schema: schema}, nil
}

// PreparedValidator is one tool definition's compiled schema,
// ready to validate complete argument objects repeatedly. It is
// safe for concurrent use: the compiled schema is read-only after
// preparation, and the definition it holds is an owned copy.
type PreparedValidator struct {
	definition domain.ToolDefinition
	schema     *santhosh.Schema
}

// Definition returns an owned copy of the definition this validator
// was prepared from.
func (p *PreparedValidator) Definition() domain.ToolDefinition {
	definition := p.definition
	definition.InputSchema = append([]byte(nil), p.definition.InputSchema...)
	return definition
}

// ValidateArguments validates one complete JSON arguments object
// against the prepared schema. The arguments must be a single JSON
// object: malformed JSON, invalid UTF-8, trailing values, and
// duplicate object keys are rejected, as are values that exceed the
// resource bounds. The returned error is a plain error with a safe
// message: a validation failure never carries argument-derived
// content (no raw values, property names, or library error text),
// and a resource-limit failure is distinguishable with errors.Is
// against ErrResourceLimit. The Engine maps the error to a
// tool_rejected result and never invokes the executor for the call.
func (p *PreparedValidator) ValidateArguments(args string) error {
	if err := checkSize(len(args), maxArgumentsSize, "tool arguments"); err != nil {
		return err
	}
	value, err := parseStrictJSON([]byte(args))
	if err != nil {
		return err
	}
	if value.kind != jsonObject {
		return fmt.Errorf("tool: arguments must be a JSON object")
	}
	if err := p.schema.Validate(value.toAny()); err != nil {
		return fmt.Errorf("tool: arguments do not match the tool schema")
	}
	return nil
}

// ValidateDefinition checks that def is a valid tool definition for
// registration: the domain structural invariants (nonempty name, a
// JSON object schema with type "object", a root $schema that, when
// present, names Draft 2020-12) plus the strict schema rules of this
// package — the input schema must be strictly parsed JSON (no
// malformed input, invalid UTF-8, trailing values, or duplicate
// object keys), use only the agreed Draft 2020-12 subset keywords,
// and stay within the resource bounds — and it must compile with
// the JSON Schema library. It is the registration-time check and the
// check the Engine applies to every resolved allowed definition,
// including definitions from a host-supplied custom Registry. A
// successful result does not prove the definition is registered
// anywhere.
func ValidateDefinition(def domain.ToolDefinition) error {
	_, err := Prepare(def)
	return err
}

// ValidateArguments validates one complete JSON arguments object
// against def's schema. The definition itself is validated first, so
// a definition from a custom Registry that fails the subset is
// rejected here rather than trusted. This is a one-shot convenience
// for a single call; the Engine prepares the validator once per Run
// and reuses it instead. See PreparedValidator.ValidateArguments
// for the error contract.
func ValidateArguments(def domain.ToolDefinition, args string) error {
	prepared, err := Prepare(def)
	if err != nil {
		return err
	}
	return prepared.ValidateArguments(args)
}

// checkSubset enforces the agreed Draft 2020-12 subset on one
// schema value: only the keywords type, properties, required,
// additionalProperties, items, enum, and description (an annotation)
// may appear. isRoot marks the schema root: only the root may carry
// $schema, and only the root must declare type "object". Boolean
// schemas are rejected at every schema position; the
// additionalProperties boolean form is handled by its own case
// before recursing, so it never reaches here as a schema value.
// The subset is a contract boundary, not a limitation of the
// library: the library supports more keywords, but supporting one
// does not authorize it in v0.0.1.
func checkSubset(value jsonValue, isRoot bool) error {
	if value.kind != jsonObject {
		return fmt.Errorf("tool: schema must be a JSON object")
	}
	var typ string
	for key, keyword := range value.object {
		switch key {
		case "$schema":
			if !isRoot {
				return fmt.Errorf("tool: $schema is allowed only at the schema root")
			}
			if keyword.kind != jsonString || keyword.str != domain.JSONSchemaDraft202012 {
				return fmt.Errorf("tool: $schema must be %q", domain.JSONSchemaDraft202012)
			}
		case "type":
			if keyword.kind != jsonString {
				return fmt.Errorf("tool: schema type must be a single string")
			}
			switch keyword.str {
			case "object", "array", "string", "number", "integer", "boolean", "null":
				typ = keyword.str
			default:
				return fmt.Errorf("tool: unsupported schema type %q", keyword.str)
			}
		case "properties":
			if keyword.kind != jsonObject {
				return fmt.Errorf("tool: schema properties must be an object")
			}
			for _, subschema := range keyword.object {
				if err := checkSubset(subschema, false); err != nil {
					return err
				}
			}
		case "required":
			if keyword.kind != jsonArray {
				return fmt.Errorf("tool: schema required must be an array")
			}
			seen := make(map[string]struct{}, len(keyword.array))
			for _, item := range keyword.array {
				if item.kind != jsonString {
					return fmt.Errorf("tool: schema required entries must be strings")
				}
				if _, duplicate := seen[item.str]; duplicate {
					return fmt.Errorf("tool: schema required repeats %q", item.str)
				}
				seen[item.str] = struct{}{}
			}
		case "additionalProperties":
			switch keyword.kind {
			case jsonBool:
				// Boolean form: allowed or forbidden, nothing to check.
			case jsonObject:
				if err := checkSubset(keyword, false); err != nil {
					return err
				}
			default:
				return fmt.Errorf("tool: schema additionalProperties must be a boolean or a schema")
			}
		case "items":
			if err := checkSubset(keyword, false); err != nil {
				return err
			}
		case "enum":
			if keyword.kind != jsonArray || len(keyword.array) == 0 {
				return fmt.Errorf("tool: schema enum must be a nonempty array")
			}
		case "description":
			if keyword.kind != jsonString {
				return fmt.Errorf("tool: schema description must be a string")
			}
			// Annotation only; it constrains nothing.
		default:
			return fmt.Errorf("tool: unsupported schema keyword %q", key)
		}
	}
	if isRoot && typ != "object" {
		return fmt.Errorf("tool: schema type must be \"object\"")
	}
	return nil
}
