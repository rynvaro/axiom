package tool

import (
	"fmt"
	"math"

	"github.com/rynvaro/axiom/domain"
)

// ValidateDefinition checks that def is a valid tool definition for
// registration: the domain structural invariants (nonempty name, a
// JSON object schema with type "object", a root $schema that, when
// present, names Draft 2020-12) plus the strict schema rules of this
// package — the input schema must be strictly parsed JSON (no
// malformed input, trailing values, or duplicate object keys) and
// use only the agreed Draft 2020-12 subset keywords. It is the
// registration-time check and the check the Engine applies to every
// resolved allowed definition, including definitions from a
// host-supplied custom Registry. A successful result does not prove
// the definition is registered anywhere.
func ValidateDefinition(def domain.ToolDefinition) error {
	_, err := compileDefinition(def)
	return err
}

// ValidateArguments validates one complete JSON arguments object
// against def's schema. The definition itself is validated first, so
// a definition from a custom Registry that fails the subset is
// rejected here rather than trusted. The arguments must be a single
// JSON object: malformed JSON, trailing values, and duplicate object
// keys are rejected, and the object is validated against the compiled
// schema. The returned error is a plain error with a safe message;
// the Engine maps it to a tool_rejected result and never invokes the
// executor for the call.
func ValidateArguments(def domain.ToolDefinition, args string) error {
	schema, err := compileDefinition(def)
	if err != nil {
		return err
	}
	value, err := parseStrictJSON([]byte(args))
	if err != nil {
		return err
	}
	if value.kind != jsonObject {
		return fmt.Errorf("tool: arguments must be a JSON object")
	}
	return schema.validate(value, "$")
}

// compileDefinition validates def and compiles its input schema into
// the form argument validation applies. It is the single place where
// a definition's schema is checked, so registration and the Engine
// cannot disagree about what is valid.
func compileDefinition(def domain.ToolDefinition) (*compiledSchema, error) {
	if err := def.Validate(); err != nil {
		return nil, fmt.Errorf("tool: invalid definition: %w", err)
	}
	value, err := parseStrictJSON(def.InputSchema)
	if err != nil {
		return nil, err
	}
	return compileSchema(value, true)
}

// compiledSchema is a schema in the agreed Draft 2020-12 subset,
// compiled once from a ToolDefinition's InputSchema so argument
// validation can apply it without re-parsing. Only the keywords in
// the subset exist here: type, properties, required,
// additionalProperties, items, enum, and description (an annotation,
// not stored). A root $schema is checked at compile time and not
// stored.
type compiledSchema struct {
	// typ is "" when the schema declares no type: nested schemas may
	// omit it, and then they constrain nothing about the value's
	// kind. The root always has typ "object".
	typ string
	// properties maps declared property names to their subschemas.
	properties map[string]*compiledSchema
	// required lists required property names, in declaration order.
	required []string
	// requiredSet is the same set, for lookup.
	requiredSet map[string]struct{}
	// additional is nil when additionalProperties is absent: extra
	// properties are allowed.
	additional *additionalPropertiesRule
	// items validates every array element, when present.
	items *compiledSchema
	// enum is nil when the schema declares no enum.
	enum []jsonValue
}

// additionalPropertiesRule is the compiled form of
// additionalProperties: either a schema every additional property
// must satisfy, or a boolean saying whether additional properties
// are allowed at all.
type additionalPropertiesRule struct {
	// schema is non-nil for the schema form.
	schema *compiledSchema
	// allowed is the boolean form's value; meaningful only when
	// schema is nil.
	allowed bool
}

// compileSchema compiles one schema value. isRoot marks the schema
// root: only the root may carry $schema, and only the root must
// declare type "object". Boolean schemas are rejected at every
// schema position; the additionalProperties boolean form is handled
// by its own case before recursing, so it never reaches here as a
// schema value.
func compileSchema(value jsonValue, isRoot bool) (*compiledSchema, error) {
	if value.kind != jsonObject {
		return nil, fmt.Errorf("tool: schema must be a JSON object")
	}
	compiled := &compiledSchema{}
	for key, keyword := range value.object {
		switch key {
		case "$schema":
			if !isRoot {
				return nil, fmt.Errorf("tool: $schema is allowed only at the schema root")
			}
			if keyword.kind != jsonString || keyword.str != domain.JSONSchemaDraft202012 {
				return nil, fmt.Errorf("tool: $schema must be %q", domain.JSONSchemaDraft202012)
			}
		case "type":
			if keyword.kind != jsonString {
				return nil, fmt.Errorf("tool: schema type must be a single string")
			}
			switch keyword.str {
			case "object", "array", "string", "number", "integer", "boolean", "null":
				compiled.typ = keyword.str
			default:
				return nil, fmt.Errorf("tool: unsupported schema type %q", keyword.str)
			}
		case "properties":
			if keyword.kind != jsonObject {
				return nil, fmt.Errorf("tool: schema properties must be an object")
			}
			compiled.properties = make(map[string]*compiledSchema, len(keyword.object))
			for name, subschema := range keyword.object {
				sub, err := compileSchema(subschema, false)
				if err != nil {
					return nil, err
				}
				compiled.properties[name] = sub
			}
		case "required":
			if keyword.kind != jsonArray {
				return nil, fmt.Errorf("tool: schema required must be an array")
			}
			compiled.requiredSet = make(map[string]struct{}, len(keyword.array))
			for _, item := range keyword.array {
				if item.kind != jsonString {
					return nil, fmt.Errorf("tool: schema required entries must be strings")
				}
				if _, duplicate := compiled.requiredSet[item.str]; duplicate {
					return nil, fmt.Errorf("tool: schema required repeats %q", item.str)
				}
				compiled.requiredSet[item.str] = struct{}{}
				compiled.required = append(compiled.required, item.str)
			}
		case "additionalProperties":
			rule := &additionalPropertiesRule{}
			switch keyword.kind {
			case jsonBool:
				rule.allowed = keyword.boolean
			case jsonObject:
				sub, err := compileSchema(keyword, false)
				if err != nil {
					return nil, err
				}
				rule.schema = sub
			default:
				return nil, fmt.Errorf("tool: schema additionalProperties must be a boolean or a schema")
			}
			compiled.additional = rule
		case "items":
			sub, err := compileSchema(keyword, false)
			if err != nil {
				return nil, err
			}
			compiled.items = sub
		case "enum":
			if keyword.kind != jsonArray || len(keyword.array) == 0 {
				return nil, fmt.Errorf("tool: schema enum must be a nonempty array")
			}
			compiled.enum = keyword.array
		case "description":
			if keyword.kind != jsonString {
				return nil, fmt.Errorf("tool: schema description must be a string")
			}
			// Annotation only; it constrains nothing.
		default:
			return nil, fmt.Errorf("tool: unsupported schema keyword %q", key)
		}
	}
	if isRoot && compiled.typ != "object" {
		return nil, fmt.Errorf("tool: schema type must be \"object\"")
	}
	return compiled, nil
}

// validate reports the first violation of the schema by value, with
// a dotted path (root "$") for a useful message. Applicator keywords
// (properties, required, additionalProperties, items) apply only to
// instances of the kind they govern; type and enum always apply.
func (s *compiledSchema) validate(value jsonValue, path string) error {
	if s.typ != "" {
		if err := checkJSONType(s.typ, value, path); err != nil {
			return err
		}
	}
	if s.enum != nil {
		matched := false
		for _, candidate := range s.enum {
			if value.equal(candidate) {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("tool: %s: value does not match enum", path)
		}
	}
	switch value.kind {
	case jsonObject:
		for _, name := range s.required {
			if _, ok := value.object[name]; !ok {
				return fmt.Errorf("tool: %s: missing required property %q", path, name)
			}
		}
		for name, property := range value.object {
			if subschema, ok := s.properties[name]; ok {
				if err := subschema.validate(property, path+"."+name); err != nil {
					return err
				}
				continue
			}
			// An additional property: absent additionalProperties
			// means allowed.
			if s.additional == nil {
				continue
			}
			if s.additional.schema != nil {
				if err := s.additional.schema.validate(property, path+"."+name); err != nil {
					return err
				}
				continue
			}
			if !s.additional.allowed {
				return fmt.Errorf("tool: %s: additional property %q is not allowed", path, name)
			}
		}
	case jsonArray:
		if s.items != nil {
			for i, element := range value.array {
				if err := s.items.validate(element, fmt.Sprintf("%s[%d]", path, i)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// checkJSONType reports whether value has the declared JSON Schema
// type. An integer is a JSON number with an integral value, so 1.0
// is an integer; a number is any JSON number.
func checkJSONType(typ string, value jsonValue, path string) error {
	switch typ {
	case "object":
		if value.kind != jsonObject {
			return fmt.Errorf("tool: %s: expected object", path)
		}
	case "array":
		if value.kind != jsonArray {
			return fmt.Errorf("tool: %s: expected array", path)
		}
	case "string":
		if value.kind != jsonString {
			return fmt.Errorf("tool: %s: expected string", path)
		}
	case "number":
		if value.kind != jsonNumber {
			return fmt.Errorf("tool: %s: expected number", path)
		}
	case "integer":
		if value.kind != jsonNumber || math.Trunc(value.number) != value.number {
			return fmt.Errorf("tool: %s: expected integer", path)
		}
	case "boolean":
		if value.kind != jsonBool {
			return fmt.Errorf("tool: %s: expected boolean", path)
		}
	case "null":
		if value.kind != jsonNull {
			return fmt.Errorf("tool: %s: expected null", path)
		}
	}
	return nil
}
