package tool

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

// jsonValue is one parsed JSON value. It is the input to schema
// compilation and argument validation, and the only JSON
// representation the tool package uses: schemas and arguments are
// never validated from encoding/json values directly, because
// encoding/json accepts duplicate object keys and silently keeps
// the last one, and replaces malformed UTF-8 inside strings with
// U+FFFD instead of rejecting it.
//
// Numbers keep their exact literal (json.Number): JSON Schema
// numeric equality is mathematical, and decoding through float64
// would merge distinct integers and round near-integers into each
// other. A number literal whose exponent exceeds maxNumberExponent
// or whose digit count exceeds maxNumberDigits is rejected as a
// resource-limit failure, not as invalid JSON.
type jsonValue struct {
	kind    jsonValueKind
	boolean bool
	number  json.Number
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

// toAny converts the parsed tree to the any representation the
// validator consumes. Numbers stay json.Number, so the validator
// sees the exact literal the caller sent.
func (v jsonValue) toAny() any {
	switch v.kind {
	case jsonNull:
		return nil
	case jsonBool:
		return v.boolean
	case jsonNumber:
		return v.number
	case jsonString:
		return v.str
	case jsonArray:
		out := make([]any, len(v.array))
		for i := range v.array {
			out[i] = v.array[i].toAny()
		}
		return out
	case jsonObject:
		out := make(map[string]any, len(v.object))
		for key, val := range v.object {
			out[key] = val.toAny()
		}
		return out
	default:
		return nil
	}
}

// parseStrictJSON parses exactly one JSON value, rejecting malformed
// JSON, invalid UTF-8, trailing values, duplicate object keys at
// any depth, nesting deeper than maxJSONDepth, and number literals
// beyond maxNumberExponent or maxNumberDigits. It is built on
// json.Decoder tokens so the JSON grammar itself stays the standard
// library's; the duplicate-key tracking, the UTF-8 check, and the
// resource bounds are the parts encoding/json does not provide.
//
// Parse failures are fixed messages with no input-derived content:
// the decoder's error text is not wrapped (it can echo input), and
// a duplicate key is reported without the key, which is untrusted
// input that may be large. A resource-limit failure is the one
// exception: it names the bound, never the input.
func parseStrictJSON(data []byte) (jsonValue, error) {
	if !utf8.Valid(data) {
		return jsonValue{}, fmt.Errorf("tool: invalid UTF-8 in JSON input")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	value, err := parseStrictValue(dec, 1)
	if err != nil {
		return jsonValue{}, err
	}
	// Exactly one top-level value: anything but EOF afterwards is a
	// trailing value or a syntax error.
	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			return jsonValue{}, fmt.Errorf("tool: trailing JSON value")
		}
		return jsonValue{}, fmt.Errorf("tool: invalid JSON")
	}
	return value, nil
}

// parseStrictValue parses one JSON value at the given nesting depth.
// The root value is depth 1; deeper values fail closed with a
// resource-limit error once the depth exceeds maxJSONDepth.
func parseStrictValue(dec *json.Decoder, depth int) (jsonValue, error) {
	if depth > maxJSONDepth {
		return jsonValue{}, fmt.Errorf("%w: JSON nesting depth exceeds %d", ErrResourceLimit, maxJSONDepth)
	}
	tok, err := dec.Token()
	if err != nil {
		return jsonValue{}, fmt.Errorf("tool: invalid JSON")
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			return parseStrictObject(dec, depth)
		case '[':
			return parseStrictArray(dec, depth)
		default:
			return jsonValue{}, fmt.Errorf("tool: invalid JSON")
		}
	case nil:
		return jsonValue{kind: jsonNull}, nil
	case bool:
		return jsonValue{kind: jsonBool, boolean: t}, nil
	case json.Number:
		if err := checkNumberLiteral(t); err != nil {
			return jsonValue{}, err
		}
		return jsonValue{kind: jsonNumber, number: t}, nil
	case string:
		return jsonValue{kind: jsonString, str: t}, nil
	default:
		return jsonValue{}, fmt.Errorf("tool: invalid JSON")
	}
}

// checkNumberLiteral rejects a number literal whose exponent exceeds
// maxNumberExponent in magnitude or whose digit count exceeds
// maxNumberDigits. Both checks run before the literal is used
// anywhere, so an extreme literal can never make exact-number work
// unbounded: the exponent bound covers exponent notation, and the
// digit bound covers the significand, which the exponent bound
// alone does not (a million-digit exponent-free fraction is inside
// the argument size bound yet costs the validator exact-arithmetic
// work proportional to its length). A literal without an exponent,
// or inside both bounds, always passes.
func checkNumberLiteral(number json.Number) error {
	literal := number.String()
	digits := 0
	for i := 0; i < len(literal); i++ {
		if literal[i] >= '0' && literal[i] <= '9' {
			digits++
		}
	}
	if digits > maxNumberDigits {
		return fmt.Errorf("%w: number literal exceeds %d digits", ErrResourceLimit, maxNumberDigits)
	}
	i := strings.IndexAny(literal, "eE")
	if i < 0 {
		return nil
	}
	exponent, err := strconv.Atoi(strings.TrimPrefix(literal[i+1:], "+"))
	if err != nil || exponent > maxNumberExponent || exponent < -maxNumberExponent {
		return fmt.Errorf("%w: number exponent exceeds %d", ErrResourceLimit, maxNumberExponent)
	}
	return nil
}

func parseStrictObject(dec *json.Decoder, depth int) (jsonValue, error) {
	object := make(map[string]jsonValue)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return jsonValue{}, fmt.Errorf("tool: invalid JSON")
		}
		key, ok := keyTok.(string)
		if !ok {
			return jsonValue{}, fmt.Errorf("tool: invalid JSON")
		}
		if _, duplicate := object[key]; duplicate {
			return jsonValue{}, fmt.Errorf("tool: duplicate object key")
		}
		value, err := parseStrictValue(dec, depth+1)
		if err != nil {
			return jsonValue{}, err
		}
		object[key] = value
	}
	endTok, err := dec.Token()
	if err != nil {
		return jsonValue{}, fmt.Errorf("tool: invalid JSON")
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return jsonValue{}, fmt.Errorf("tool: invalid JSON")
	}
	return jsonValue{kind: jsonObject, object: object}, nil
}

func parseStrictArray(dec *json.Decoder, depth int) (jsonValue, error) {
	var array []jsonValue
	for dec.More() {
		value, err := parseStrictValue(dec, depth+1)
		if err != nil {
			return jsonValue{}, err
		}
		array = append(array, value)
	}
	endTok, err := dec.Token()
	if err != nil {
		return jsonValue{}, fmt.Errorf("tool: invalid JSON")
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != ']' {
		return jsonValue{}, fmt.Errorf("tool: invalid JSON")
	}
	return jsonValue{kind: jsonArray, array: array}, nil
}
