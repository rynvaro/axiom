package tool

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// jsonValue is one parsed JSON value. It is the input to schema
// compilation and argument validation, and the only JSON
// representation the tool package uses: schemas and arguments are
// never validated from encoding/json values directly, because
// encoding/json accepts duplicate object keys and silently keeps
// the last one.
//
// Numbers are float64: JSON Schema numeric equality is mathematical,
// and float64 covers every value a tool argument realistically
// carries. A number outside float64 range is rejected as invalid
// JSON; that precision boundary is an explicit v0.0.1 limitation.
type jsonValue struct {
	kind    jsonValueKind
	boolean bool
	number  float64
	str     string
	array   []jsonValue
	object  map[string]jsonValue
}

type jsonValueKind int

const (
	jsonNull jsonValueKind = iota
	jsonBool
	jsonNumber
	jsonString
	jsonArray
	jsonObject
)

// equal reports JSON Schema equality: numbers compare mathematically,
// objects compare by key set regardless of order, arrays compare
// element by element.
func (v jsonValue) equal(other jsonValue) bool {
	if v.kind != other.kind {
		return false
	}
	switch v.kind {
	case jsonNull:
		return true
	case jsonBool:
		return v.boolean == other.boolean
	case jsonNumber:
		return v.number == other.number
	case jsonString:
		return v.str == other.str
	case jsonArray:
		if len(v.array) != len(other.array) {
			return false
		}
		for i := range v.array {
			if !v.array[i].equal(other.array[i]) {
				return false
			}
		}
		return true
	case jsonObject:
		if len(v.object) != len(other.object) {
			return false
		}
		for key, value := range v.object {
			otherValue, ok := other.object[key]
			if !ok || !value.equal(otherValue) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// parseStrictJSON parses exactly one JSON value, rejecting malformed
// JSON, trailing values, and duplicate object keys at any depth. It
// is built on json.Decoder tokens so the JSON grammar itself stays
// the standard library's; the duplicate-key tracking is the part
// encoding/json does not provide.
func parseStrictJSON(data []byte) (jsonValue, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	value, err := parseStrictValue(dec)
	if err != nil {
		return jsonValue{}, err
	}
	// Exactly one top-level value: anything but EOF afterwards is a
	// trailing value or a syntax error.
	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			return jsonValue{}, fmt.Errorf("tool: trailing JSON value")
		}
		return jsonValue{}, fmt.Errorf("tool: invalid JSON: %w", err)
	}
	return value, nil
}

func parseStrictValue(dec *json.Decoder) (jsonValue, error) {
	tok, err := dec.Token()
	if err != nil {
		return jsonValue{}, fmt.Errorf("tool: invalid JSON: %w", err)
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			return parseStrictObject(dec)
		case '[':
			return parseStrictArray(dec)
		default:
			return jsonValue{}, fmt.Errorf("tool: invalid JSON: unexpected delimiter %q", t)
		}
	case nil:
		return jsonValue{kind: jsonNull}, nil
	case bool:
		return jsonValue{kind: jsonBool, boolean: t}, nil
	case float64:
		return jsonValue{kind: jsonNumber, number: t}, nil
	case string:
		return jsonValue{kind: jsonString, str: t}, nil
	default:
		return jsonValue{}, fmt.Errorf("tool: invalid JSON: unexpected token %T", tok)
	}
}

func parseStrictObject(dec *json.Decoder) (jsonValue, error) {
	object := make(map[string]jsonValue)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return jsonValue{}, fmt.Errorf("tool: invalid JSON: %w", err)
		}
		key, ok := keyTok.(string)
		if !ok {
			return jsonValue{}, fmt.Errorf("tool: invalid JSON: object key must be a string")
		}
		if _, duplicate := object[key]; duplicate {
			return jsonValue{}, fmt.Errorf("tool: duplicate object key %q", key)
		}
		value, err := parseStrictValue(dec)
		if err != nil {
			return jsonValue{}, err
		}
		object[key] = value
	}
	endTok, err := dec.Token()
	if err != nil {
		return jsonValue{}, fmt.Errorf("tool: invalid JSON: %w", err)
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return jsonValue{}, fmt.Errorf("tool: invalid JSON: expected object close")
	}
	return jsonValue{kind: jsonObject, object: object}, nil
}

func parseStrictArray(dec *json.Decoder) (jsonValue, error) {
	var array []jsonValue
	for dec.More() {
		value, err := parseStrictValue(dec)
		if err != nil {
			return jsonValue{}, err
		}
		array = append(array, value)
	}
	endTok, err := dec.Token()
	if err != nil {
		return jsonValue{}, fmt.Errorf("tool: invalid JSON: %w", err)
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != ']' {
		return jsonValue{}, fmt.Errorf("tool: invalid JSON: expected array close")
	}
	return jsonValue{kind: jsonArray, array: array}, nil
}
