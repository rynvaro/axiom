// The strict parser is an internal mechanism of the tool package,
// so its tests live in package tool (internal), not tool_test. The
// public validation behavior built on it is covered from the outside
// in tool_validate_test.go.

package tool

import (
	"reflect"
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
		{"number", `42`, jsonValue{kind: jsonNumber, number: 42}},
		{"negative float", `-1.5`, jsonValue{kind: jsonNumber, number: -1.5}},
		{"string", `"hi"`, jsonValue{kind: jsonString, str: "hi"}},
		{"empty object", `{}`, jsonValue{kind: jsonObject, object: map[string]jsonValue{}}},
		{"empty array", `[]`, jsonValue{kind: jsonArray, array: nil}},
		{
			"nested",
			`{"a": [1, {"b": "x"}], "c": null}`,
			jsonValue{kind: jsonObject, object: map[string]jsonValue{
				"a": {kind: jsonArray, array: []jsonValue{
					{kind: jsonNumber, number: 1},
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

func TestJSONValueEqual(t *testing.T) {
	cases := []struct {
		name  string
		a, b  string
		equal bool
	}{
		{"numbers 1 and 1.0", `1`, `1.0`, true},
		{"numbers 1 and 2", `1`, `2`, false},
		{"number and string", `1`, `"1"`, false},
		{"objects ignore key order", `{"a": 1, "b": 2}`, `{"b": 2, "a": 1}`, true},
		{"objects differ by value", `{"a": 1}`, `{"a": 2}`, false},
		{"objects differ by key", `{"a": 1}`, `{"b": 1}`, false},
		{"arrays in order", `[1, 2]`, `[1, 2]`, true},
		{"arrays out of order", `[1, 2]`, `[2, 1]`, false},
		{"nested enum values", `{"a": [1, {"b": null}]}`, `{"a": [1, {"b": null}]}`, true},
		{"null equals null", `null`, `null`, true},
		{"null and false", `null`, `false`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a, err := parseStrictJSON([]byte(c.a))
			if err != nil {
				t.Fatalf("parseStrictJSON(%q) error = %v", c.a, err)
			}
			b, err := parseStrictJSON([]byte(c.b))
			if err != nil {
				t.Fatalf("parseStrictJSON(%q) error = %v", c.b, err)
			}
			if got := a.equal(b); got != c.equal {
				t.Errorf("equal(%q, %q) = %v, want %v", c.a, c.b, got, c.equal)
			}
		})
	}
}
