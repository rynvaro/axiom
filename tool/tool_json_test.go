// The strict parser is an internal mechanism of the tool package,
// so its tests live in package tool (internal), not tool_test. The
// public validation behavior built on it is covered from the outside
// in tool_validate_test.go.

package tool

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestParseStrictJSONValues(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  jsonValue
	}{
		{"null", `null`, jsonValue{kind: jsonNull}},
		{"bool", `true`, jsonValue{kind: jsonBool, boolean: true}},
		{"number", `42`, jsonValue{kind: jsonNumber, number: json.Number("42")}},
		{"negative float", `-1.5`, jsonValue{kind: jsonNumber, number: json.Number("-1.5")}},
		{"string", `"hi"`, jsonValue{kind: jsonString, str: "hi"}},
		{"empty object", `{}`, jsonValue{kind: jsonObject, object: map[string]jsonValue{}}},
		{"empty array", `[]`, jsonValue{kind: jsonArray, array: nil}},
		{
			"nested",
			`{"a": [1, {"b": "x"}], "c": null}`,
			jsonValue{kind: jsonObject, object: map[string]jsonValue{
				"a": {kind: jsonArray, array: []jsonValue{
					{kind: jsonNumber, number: json.Number("1")},
					{kind: jsonObject, object: map[string]jsonValue{
						"b": {kind: jsonString, str: "x"},
					}},
				}},
				"c": {kind: jsonNull},
			}},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseStrictJSON([]byte(c.input))
			if err != nil {
				t.Fatalf("parseStrictJSON(%q) error = %v", c.input, err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("parseStrictJSON(%q) = %+v, want %+v", c.input, got, c.want)
			}
		})
	}
}

func TestParseStrictJSONRejects(t *testing.T) {
	cases := []struct {
		name  string
		input string
	}{
		{"empty input", ``},
		{"whitespace only", "  \n\t "},
		{"truncated object", `{"a": 1`},
		{"truncated array", `[1, 2`},
		{"bad syntax", `{a: 1}`},
		{"single quotes", `{'a': 1}`},
		{"trailing comma in object", `{"a": 1,}`},
		{"trailing comma in array", `[1, 2,]`},
		{"trailing value", `{} {}`},
		{"trailing number", `1 2`},
		{"trailing garbage", `{} x`},
		{"trailing close", `{"a": 1]`},
		{"leading garbage", `x {}`},
		{"duplicate key at top level", `{"a": 1, "a": 2}`},
		{"duplicate key nested in object", `{"a": {"b": 1, "b": 2}}`},
		{"duplicate key inside array", `[{"a": 1, "a": 2}]`},
		{"duplicate key deep", `{"a": {"b": {"c": 1, "c": 2}}}`},
		{"invalid UTF-8 in string", "{\"a\": \"x\xffy\"}"},
		{"unmatched close", `}`},
		{"bare word", `hello`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := parseStrictJSON([]byte(c.input)); err == nil {
				t.Errorf("parseStrictJSON(%q) should fail", c.input)
			}
		})
	}
}

func TestParseStrictJSONValidUTF8(t *testing.T) {
	// A validly encoded U+FFFD is data, not malformed input: it
	// must parse, unlike a raw invalid byte (see the rejects
	// table). The string survives intact.
	got, err := parseStrictJSON([]byte("{\"a\": \"�\"}"))
	if err != nil {
		t.Fatalf("parseStrictJSON should accept a validly encoded U+FFFD: %v", err)
	}
	if got.object["a"].str != "�" {
		t.Errorf("parsed string = %q, want the U+FFFD character", got.object["a"].str)
	}
}

func TestParseStrictJSONNumbersAreExact(t *testing.T) {
	// Numbers keep their exact literal: a large integer must not
	// be rounded to its float64 neighbour.
	got, err := parseStrictJSON([]byte(`{"n": 9007199254740993}`))
	if err != nil {
		t.Fatalf("parseStrictJSON error = %v", err)
	}
	if got.object["n"].number.String() != "9007199254740993" {
		t.Errorf("parsed number = %q, want the exact literal", got.object["n"].number.String())
	}
	got, err = parseStrictJSON([]byte(`{"n": 9.007199254740992e15}`))
	if err != nil {
		t.Fatalf("parseStrictJSON error = %v", err)
	}
	if got.object["n"].number.String() != "9.007199254740992e15" {
		t.Errorf("parsed number = %q, want the exact literal", got.object["n"].number.String())
	}
}

func TestParseStrictJSONDepthLimit(t *testing.T) {
	// nestedArrays builds {"a": [[...]]} with n arrays inside the
	// object: the innermost array sits at depth 1+n.
	nestedArrays := func(n int) string {
		return `{"a": ` + strings.Repeat("[", n) + strings.Repeat("]", n) + `}`
	}
	if _, err := parseStrictJSON([]byte(nestedArrays(999))); err != nil {
		t.Errorf("depth 1000 should parse: %v", err)
	}
	_, err := parseStrictJSON([]byte(nestedArrays(1000)))
	if err == nil {
		t.Fatal("depth 1001 should fail")
	}
	if !errors.Is(err, ErrResourceLimit) {
		t.Errorf("depth failure = %v, want a resource-limit error", err)
	}
}

func TestParseStrictJSONExponentLimit(t *testing.T) {
	// An exponent inside the bound parses; beyond it the literal
	// is a resource-limit failure, not invalid JSON and not a type
	// mismatch. 1e308 (the largest finite float64) is well inside.
	for _, input := range []string{`{"a": 1e1000}`, `{"a": 1e308}`, `{"a": 1e-1000}`} {
		if _, err := parseStrictJSON([]byte(input)); err != nil {
			t.Errorf("parseStrictJSON(%q) should pass: %v", input, err)
		}
	}
	for _, input := range []string{`{"a": 1e1001}`, `{"a": 1e-1001}`, `{"a": 1e1000000}`} {
		_, err := parseStrictJSON([]byte(input))
		if err == nil {
			t.Errorf("parseStrictJSON(%q) should fail", input)
			continue
		}
		if !errors.Is(err, ErrResourceLimit) {
			t.Errorf("parseStrictJSON(%q) error = %v, want a resource-limit error", input, err)
		}
	}
}

func TestParseStrictJSONNumberDigitLimit(t *testing.T) {
	// A literal at the digit bound parses; beyond it the literal
	// is a resource-limit failure. The exponent bound alone does
	// not cover this: an exponent-free literal with hundreds of
	// thousands of digits is inside the argument size bound yet
	// costs the validator exact-arithmetic work proportional to
	// its length. The digit count includes every digit character
	// in the literal, so "1." + 99 digits is 100 digits and
	// "0." + 98 zeros + "1" is 100 digits.
	for _, input := range []string{
		`{"a": ` + strings.Repeat("9", 100) + `}`,
		`{"a": 1.` + strings.Repeat("9", 99) + `}`,
		`{"a": 0.` + strings.Repeat("0", 98) + `1}`,
	} {
		if _, err := parseStrictJSON([]byte(input)); err != nil {
			t.Errorf("parseStrictJSON(%q) should pass: %v", input, err)
		}
	}
	for _, input := range []string{
		`{"a": ` + strings.Repeat("9", 101) + `}`,
		`{"a": 0.` + strings.Repeat("0", 1000) + `1}`,
	} {
		_, err := parseStrictJSON([]byte(input))
		if err == nil {
			t.Errorf("parseStrictJSON(%q) should fail", input)
			continue
		}
		if !errors.Is(err, ErrResourceLimit) {
			t.Errorf("parseStrictJSON(%q) error = %v, want a resource-limit error", input, err)
		}
	}
}
