// Copyright © 2022 Cisco Systems, Inc. and its affiliates.
// All rights reserved.
//
// Licensed under the Mozilla Public License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     https://mozilla.org/MPL/2.0/
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// checkSchema parses a variable schema and checks values against it, returning
// the problems in nac-validate's format (without the template and the hint).
func checkSchema(t *testing.T, schema any, values map[string]any, unknown func(string) bool) (map[string]any, []string) {
	t.Helper()
	parsed, err := parseVariableSchema(schema)
	if err != nil {
		t.Fatalf("parsing schema: %v", err)
	}
	lookup := func(k string) (any, bool) {
		v, ok := values[k]
		return v, ok
	}
	changed, problems := checkVariables(parsed.declarations("t"), lookup, false, &vsCheck{unknown: unknown}, "HINT")
	for i, p := range problems {
		p = strings.TrimPrefix(p, `template "t": `)
		problems[i] = strings.TrimSuffix(p, ", set it in HINT")
	}
	sort.Strings(problems)
	return changed, problems
}

// The variable schema cases shared with nac-validate, which keeps an identical
// copy of testdata/variable_schema.yaml (tests/unit/fixtures), so that the
// renderer's subset of Yamale gives the same results as Yamale.
func TestVariableSchema_SharedFixtures(t *testing.T) {
	content, err := os.ReadFile("testdata/variable_schema.yaml")
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := yamlDecode(string(content))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range getSliceVal(orderedMapToPlainMap(decoded).(map[string]any), "cases") {
		tc := c.(map[string]any)
		t.Run(getStringVal(tc, "name", ""), func(t *testing.T) {
			_, problems := checkSchema(t, tc["schema"], getMapVal(tc, "values"), nil)
			want := getStringSlice(tc, "problems")
			sort.Strings(want)
			if len(problems) == 0 && len(want) == 0 {
				return
			}
			if !reflect.DeepEqual(problems, want) {
				t.Errorf("problems:\n  %s\nwant:\n  %s", strings.Join(problems, "\n  "), strings.Join(want, "\n  "))
			}
		})
	}
}

// Strings are converted to a declared int, num or bool, also within
// structured values, and the converted values are checked; any() tries the
// alternatives without conversion first.
func TestVariableSchema_Conversion(t *testing.T) {
	schema := map[string]any{
		"port":    "int(max=65535)",
		"ratio":   "num()",
		"enabled": "bool()",
		"either":  "any(int(), str())",
		"peers":   "list(include('peer'))",
		"peer":    map[string]any{"asn": "int()"},
		"plain":   "int()",
	}
	changed, problems := checkSchema(t, schema, map[string]any{
		"port":    "8080",
		"ratio":   " 1.5 ",
		"enabled": "True",
		"either":  "1",
		"peers":   []any{map[string]any{"asn": "65000"}},
		"plain":   7,
	}, nil)
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	want := map[string]any{
		"port":    8080,
		"ratio":   1.5,
		"enabled": true,
		"peers":   []any{map[string]any{"asn": 65000}},
	}
	if !reflect.DeepEqual(changed, want) {
		t.Errorf("converted %#v, want %#v", changed, want)
	}

	// Converted values are checked; strings that don't convert are type errors
	_, problems = checkSchema(t, schema, map[string]any{
		"port": "80000", "ratio": "x", "enabled": "yes", "either": "1",
		"peers": []any{map[string]any{"asn": "1.5"}}, "plain": "5.0",
	}, nil)
	wantProblems := []string{
		`variable "enabled": 'yes' is not a bool.`,
		`variable "peers.0.asn": '1.5' is not a int.`,
		`variable "port": 80000 is greater than 65535`,
		`variable "ratio": 'x' is not a num.`,
	}
	if !reflect.DeepEqual(problems, wantProblems) {
		t.Errorf("problems %v, want %v", problems, wantProblems)
	}

	// Floats are not ints, unlike strings that convert to one
	_, problems = checkSchema(t, map[string]any{"vlan_id": "int()"}, map[string]any{"vlan_id": 5.0}, nil)
	if want := []string{`variable "vlan_id": '5.0' is not a int.`}; !reflect.DeepEqual(problems, want) {
		t.Errorf("problems %v, want %v", problems, want)
	}
}

// Values only known later are not checked.
func TestVariableSchema_UnknownValues(t *testing.T) {
	_, problems := checkSchema(t, map[string]any{"port": "int()", "name": "str(min=10)"},
		map[string]any{"port": "!env PORT", "name": "${x}"}, deviceModelUnknown)
	if len(problems) > 0 {
		t.Errorf("problems: %v", problems)
	}
}

// What the renderer cannot check is skipped, as nac validate checks it: the
// values of day, timestamp and subset (but not whether they are required or
// null), and
// regular expressions Go cannot compile (but not the other constraints).
func TestVariableSchema_Skipped(t *testing.T) {
	schema := mustYamlValue(t, `
date: day()
stamp: timestamp(required=False)
tags: subset(int(), str())
either: any(day(), int())
name: str(matches='(?!default$)', min=3)
pattern: regex('(?=x)', '^y')
compiled: regex('(?<=a)b', '^y')
lookbehind: regex('(?<=a)b')
`)
	_, problems := checkSchema(t, schema, map[string]any{
		"tags":       "anything",
		"either":     "x",
		"name":       "default",
		"pattern":    "z",
		"compiled":   "y1",
		"lookbehind": 5,
	}, nil)
	want := []string{
		`variable "date" is required`,
		`variable "lookbehind": '5' is not a regex match.`,
	}
	if !reflect.DeepEqual(problems, want) {
		t.Errorf("problems %v, want %v", problems, want)
	}

	_, problems = checkSchema(t, schema, map[string]any{
		"date": "2024-01-01", "stamp": 1, "tags": []any{1}, "either": 1,
		"name": "ab", "pattern": "z", "compiled": "y", "lookbehind": "x",
	}, nil)
	if want := []string{`variable "name": Length of ab is less than 3`}; !reflect.DeepEqual(problems, want) {
		t.Errorf("problems %v, want %v", problems, want)
	}
}

// Missing and null values of the validators whose values are not checked give
// the results of Yamale 6.1 (checked against nac-validate): a subset is
// optional and nullable only with allow_empty, whatever its required and none
// keywords say, and null is not a day, timestamp or subset otherwise.
func TestVariableSchema_UncheckedRequiredAndNull(t *testing.T) {
	tests := []struct {
		schema        string
		missing, null string // the problem, or "" if none
	}{
		{"subset(int())", `variable "a" is required`, `variable "a": 'subset' may not be an empty set.`},
		{"Subset(int())", `variable "a" is required`, `variable "a": 'subset' may not be an empty set.`},
		{"subset(int(), required=False)", `variable "a" is required`, `variable "a": 'subset' may not be an empty set.`},
		{"subset(int(), required=False, none=False)", `variable "a" is required`, `variable "a": 'subset' may not be an empty set.`},
		{"subset(int(), allow_empty=True)", "", ""},
		{"subset(int(), allow_empty=True, required=True)", "", ""},
		{"subset(int(), allow_empty=True, none=False)", "", ""},
		{"day()", `variable "a" is required`, `variable "a": 'None' is not a day.`},
		{"Day()", `variable "a" is required`, `variable "a": 'None' is not a day.`},
		{"timestamp()", `variable "a" is required`, `variable "a": 'None' is not a timestamp.`},
		{"day(required=False)", "", ""},
		{"day(required=False, none=False)", "", `variable "a": 'None' is not a day.`},
		{"any(day(), null())", `variable "a" is required`, ""},
	}
	for _, tt := range tests {
		schema := map[string]any{"a": tt.schema}
		for _, c := range []struct {
			values map[string]any
			want   string
		}{{map[string]any{}, tt.missing}, {map[string]any{"a": nil}, tt.null}} {
			_, problems := checkSchema(t, schema, c.values, nil)
			var want []string
			if c.want != "" {
				want = []string{c.want}
			}
			if !reflect.DeepEqual(problems, want) {
				t.Errorf("%s with %v: problems %v, want %v", tt.schema, c.values, problems, want)
			}
		}
	}
}

func TestVariableSchema_ParseErrors(t *testing.T) {
	for schema, want := range map[string]string{
		`{vlan: int(}`:                         `vlan: invalid schema expression "int(": unexpected end of expression`,
		`{vlan: integer()}`:                    `vlan: invalid schema expression "integer()": not a registered validator: "integer"`,
		`{vlan: int}`:                          `vlan: invalid schema expression "int": schema expressions must be enclosed by a validator`,
		`{vlan: "int(min=x)"}`:                 `vlan: invalid schema expression "int(min=x)": argument values must either be constant literals, or else reference other validators`,
		`{vlan: "int(min='x')"}`:               `vlan: invalid schema expression "int(min='x')": min must be a number`,
		`{vlan: "subset(integer())"}`:          `vlan: invalid schema expression "subset(integer())": not a registered validator: "integer"`,
		`{peer: include('p')}`:                 `peer: include "p" is not defined in the variable_schema`,
		`{peer: include('vlan'), vlan: int()}`: `peer: "vlan" is a variable, not an include`,
		`{DEVICE: str()}`:                      `"DEVICE" is a built-in variable and cannot be declared`,
		`{ITEMS: {name: str()}}`:               `"ITEMS" is a built-in variable and cannot be declared`,
		`{GLOBAL: 1}`:                          `"GLOBAL" is a built-in variable and cannot be declared`,
		`{vlan: 1}`:                            `vlan: must be a Yamale expression (a variable) or a map (an include)`,
		`[a]`:                                  `must be a map of variables and includes`,
	} {
		_, err := parseVariableSchema(mustYamlValue(t, schema))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want %q", schema, err, want)
		}
	}
}

func TestVariableSchema_Expressions(t *testing.T) {
	for _, expr := range []string{
		`int(min=-5, max=+5)`,
		`str(matches=r'^\d+$')`,
		`str(description="a " 'b', required=False,)`,
		`list(str, str())`,
		`Integer(min=0x10)`,
		`regex("^.*[\$\%]\{.*$")`,
		`num(min=1e3, max=1_000_000.5)`,
		`enum(None, True, 'x', 1.5)`,
		`map(key=str(), min=1)`,
		`ip(version=4)`,
		`include('p', strict=False)`,
	} {
		if _, err := parseVSExpression(expr); err != nil {
			t.Errorf("%s: %v", expr, err)
		}
	}
	v, err := parseVSExpression(`regex("^.*[\$\%]\{.*$")`)
	if err != nil {
		t.Fatal(err)
	}
	if !v.regexes[0].MatchString("x${a}") || v.regexes[0].MatchString("plain") {
		t.Errorf("regex %v", v.regexes[0])
	}
	v, err = parseVSExpression(`int(min=-5, required=0)`)
	if err != nil {
		t.Fatal(err)
	}
	if *v.min != -5 || v.required {
		t.Errorf("min %v, required %v", *v.min, v.required)
	}
}

func TestVariableSchema_IPInterface(t *testing.T) {
	for s, want := range map[string]int{
		"10.0.0.1": 4, "10.0.0.1/24": 4, "10.0.0.1/255.255.255.0": 4, "10.0.0.1/0.0.0.255": 4,
		"2001:db8::1": 6, "2001:db8::/64": 6,
		"10.0.0.1/33": 0, "10.0.0.1/255.0.255.0": 0, "x": 0, "2001:db8::/129": 0, "10.0.0.1/": 0,
	} {
		got, ok := ipInterfaceVersion(s)
		if !ok {
			got = 0
		}
		if got != want {
			t.Errorf("%s: version %d, want %d", s, got, want)
		}
	}
}

func mustYamlValue(t *testing.T, s string) any {
	t.Helper()
	decoded, err := yamlDecode(s)
	if err != nil {
		t.Fatal(err)
	}
	return orderedMapToPlainMap(decoded)
}
