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
	"flag"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
)

// TestMain sets up the per-device memo of set directives for the package's
// tests, depending on UTILS_DEVICE_MEMO:
//   - unset: every renderDeviceConfigs call renders with and without the memo
//     and panics if the results or errors differ (see compareDeviceMemo), so
//     that every render test is also a differential test of the memo;
//   - "on": with the memo only;
//   - "off": without the memo.
//
// Benchmarks (-test.bench) render with the memo only, unless it is "off".
func TestMain(m *testing.M) {
	flag.Parse()
	bench := flag.Lookup("test.bench")
	switch mode := os.Getenv("UTILS_DEVICE_MEMO"); {
	case mode == "off":
		deviceMemoEnabled = false
	case mode == "on" || (bench != nil && bench.Value.String() != ""):
	default:
		deviceMemoCheck = compareDeviceMemo
	}
	code := m.Run()
	if deviceMemoCheck != nil && testing.Verbose() {
		fmt.Printf("device memo: %d renders compared with and without memo\n", deviceMemoComparisons.n)
	}
	os.Exit(code)
}

// deviceMemoComparisons counts the renders compared by compareDeviceMemo.
var deviceMemoComparisons struct {
	sync.Mutex
	n int
}

// compareDeviceMemo renders without and with the memo of set directives and
// panics if the results or the error texts differ.
func compareDeviceMemo(render func(memo bool) (map[string]any, error)) (map[string]any, error) {
	plain, plainErr := render(false)
	memo, memoErr := render(true)
	if errorText(plainErr) != errorText(memoErr) {
		panic(fmt.Sprintf("device memo changes the error:\nwithout memo: %s\nwith memo:    %s", errorText(plainErr), errorText(memoErr)))
	}
	if !reflect.DeepEqual(plain, memo) {
		panic(fmt.Sprintf("device memo changes the result:\nwithout memo: %#v\nwith memo:    %#v", plain, memo))
	}
	deviceMemoComparisons.Lock()
	deviceMemoComparisons.n++
	deviceMemoComparisons.Unlock()
	return memo, memoErr
}

func errorText(err error) string {
	if err == nil {
		return "<nil>"
	}
	return err.Error()
}

// renderBoth renders with and without the memo, failing the test if the
// results or errors differ, and returns the result and error with the memo.
func renderBoth(t *testing.T, model map[string]any, files map[string]string) (map[string]any, error) {
	t.Helper()
	plain, plainErr := renderDeviceConfigsMemo(model, files, nil, nil, nil, false, false)
	memo, memoErr := renderDeviceConfigsMemo(model, files, nil, nil, nil, false, true)
	if errorText(plainErr) != errorText(memoErr) {
		t.Fatalf("error differs:\nwithout memo: %s\nwith memo:    %s", errorText(plainErr), errorText(memoErr))
	}
	if !reflect.DeepEqual(plain, memo) {
		t.Fatalf("result differs:\nwithout memo: %#v\nwith memo:    %#v", plain, memo)
	}
	return memo, memoErr
}

// The differential check of TestMain is active and compares renders.
func TestDeviceMemo_DifferentialCheckActive(t *testing.T) {
	if os.Getenv("UTILS_DEVICE_MEMO") != "" {
		t.Skip("UTILS_DEVICE_MEMO is set")
	}
	if deviceMemoCheck == nil {
		t.Fatal("deviceMemoCheck is not set")
	}
	deviceMemoComparisons.Lock()
	before := deviceMemoComparisons.n
	deviceMemoComparisons.Unlock()
	if _, err := renderDeviceConfigs(mustYamlModel(t, "nxos:\n  devices:\n    - name: leaf1\n"), nil, nil, nil, nil, false); err != nil {
		t.Fatal(err)
	}
	deviceMemoComparisons.Lock()
	defer deviceMemoComparisons.Unlock()
	if deviceMemoComparisons.n != before+1 {
		t.Errorf("comparisons = %d, want %d", deviceMemoComparisons.n, before+1)
	}
}

// parseUnannotated parses a template like parseTemplateUncached, without
// wrapping the expressions of set directives.
func parseUnannotated(t *testing.T, src string) hclsyntax.Expression {
	t.Helper()
	rewritten, _, _, err := rewriteSetDirectives([]byte(src), "template")
	if err != nil {
		t.Fatal(err)
	}
	expr, diags := hclsyntax.ParseTemplate(rewritten, "template", templateStartPos)
	if diags.HasErrors() {
		t.Fatal(diags.Error())
	}
	return expr
}

// memoizedSets returns the names of the set directives of a parsed template
// whose expressions are wrapped, as name@line, sorted.
func memoizedSets(expr hclsyntax.Expression) []string {
	found := []string{}
	_ = hclsyntax.VisitAll(expr, func(n hclsyntax.Node) hcl.Diagnostics {
		if f, ok := n.(*hclsyntax.ForExpr); ok {
			if coll, ok := f.CollExpr.(*hclsyntax.TupleConsExpr); ok && len(coll.Exprs) == 1 {
				if _, ok := coll.Exprs[0].(*memoExpr); ok {
					found = append(found, fmt.Sprintf("%s@%d", f.ValVar, coll.SrcRange.Start.Line))
				}
			}
		}
		return nil
	})
	sort.Strings(found)
	return found
}

// variableNames returns the variable references of a parsed template with
// their positions, sorted.
func variableNames(expr hclsyntax.Expression) []string {
	names := []string{}
	for _, tr := range hclsyntax.Variables(expr) {
		names = append(names, fmt.Sprintf("%s@%s", tr.RootName(), tr.SourceRange()))
	}
	sort.Strings(names)
	return names
}

func TestAnnotateDeviceMemo(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want []string
	}{
		{"built-ins only", `%{ set a = keys(GLOBAL) }${a[0]}`, []string{"a@1"}},
		{"all built-ins", `%{ set a = [length(GLOBAL), length(DEVICES), DEVICE.name, length(ITEMS)] }`, []string{"a@1"}},
		{"earlier memoized set", "%{ set a = keys(GLOBAL) }\n%{ set b = length(a) }", []string{"a@1", "b@2"}},
		{"template variable", `%{ set a = upper(vrf) }`, nil},
		{"earlier non-memoized set", "%{ set a = upper(vrf) }\n%{ set b = length(a) }", nil},
		{"mixed", "%{ set a = upper(vrf) }\n%{ set b = length(DEVICES) }\n%{ set c = [a, b] }\n%{ set d = b + 1 }", []string{"b@2"}},
		{"bare reference not wrapped", "%{ set a = DEVICES }\n%{ set b = DEVICE.name }\n%{ set c = length(a) }", []string{"c@3"}},
		{"literals not wrapped", "%{ set a = 5 }\n%{ set b = \"x\" }\n%{ set c = [a, b] }\n%{ set d = a + 1 }", nil},
		{"splat", `%{ set a = DEVICES[*].name }`, []string{"a@1"}},
		{"computed index", `%{ set a = DEVICES[length(DEVICES) - 1] }`, []string{"a@1"}},
		{"for expression locals", `%{ set a = [for DEVICE in DEVICES : DEVICE.name] }`, []string{"a@1"}},
		{"for expression over template variable", `%{ set a = [for d in DEVICES : d.name if d.name != vrf] }`, nil},
		{"conditional with template variable", `%{ set a = length(DEVICES) > 0 ? "x" : vrf }`, nil},
		{
			"for directive variable",
			"%{ for d in DEVICES }\n%{ set a = upper(d.name) }\n%{ set b = length(DEVICES) }\n%{ endfor }",
			[]string{"b@3"},
		},
		{
			"for directive key variable",
			"%{ for i, d in DEVICES }\n%{ set a = i + length(DEVICES) }\n%{ endfor }",
			nil,
		},
		{
			"for directive shadows built-in",
			"%{ for DEVICE in DEVICES }\n%{ set x = upper(DEVICE.name) }\n%{ endfor }\n%{ set y = upper(DEVICE.name) }",
			[]string{"y@4"},
		},
		{
			"non-memoized set shadows built-in",
			"%{ set DEVICE = lookup(DEVICES, vrf) }\n%{ set y = upper(DEVICE.name) }",
			nil,
		},
		{
			"device-invariant set shadows built-in",
			"%{ set DEVICE = DEVICES[0] }\n%{ set y = upper(DEVICE.name) }",
			[]string{"y@2"},
		},
		{
			"same name in if and else",
			"%{ if c }\n%{ set a = upper(vrf) }\n%{ set b = length(a) }\n%{ else }\n%{ set a = keys(GLOBAL) }\n%{ set b = length(a) }\n%{ endif }",
			[]string{"a@5", "b@6"},
		},
		{
			"set out of scope after endif",
			"%{ if c }\n%{ set a = keys(GLOBAL) }\n%{ endif }\n%{ set b = length(a) }",
			[]string{"a@2"},
		},
		{
			"set within for directive scoped to the body",
			"%{ for d in DEVICES }\n%{ set a = keys(GLOBAL) }\n%{ endfor }\n%{ set b = length(a) }",
			[]string{"a@2"},
		},
		{
			"redefined set",
			"%{ set a = keys(GLOBAL) }\n%{ set a = upper(vrf) }\n%{ set b = length(a) }",
			[]string{"a@1"},
		},
		{
			"set referencing itself",
			"%{ set a = upper(vrf) }\n%{ set a = length(a) }",
			nil,
		},
		{
			"strip markers",
			"%{~ set a = keys(GLOBAL) ~}\n%{~ set b = length(a) ~}",
			[]string{"a@1", "b@2"},
		},
		{"set in string template not rewritten", `${"%{ for x in [keys(GLOBAL)] }${x[0]}%{ endfor }"}`, nil},
		{"no set directive", `%{ for x in [keys(GLOBAL)] }${x[0]}%{ endfor }`, nil},
		{
			"bare set with variable schema reference",
			"%{ set ds = DEVICES }\n%{ set n = length(ds) }\n${vlan}",
			[]string{"n@2"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpl, err := parseTemplateUncached(tt.src, "template")
			if err != nil {
				t.Fatal(err)
			}
			want := tt.want
			if want == nil {
				want = []string{}
			}
			if got := memoizedSets(tmpl.expr); !reflect.DeepEqual(got, want) {
				t.Errorf("memoized sets = %v, want %v", got, want)
			}
			// The variable schema check (undeclaredReferences) sees the same
			// references on the annotated syntax tree
			plain := parseUnannotated(t, tt.src)
			if got, want := variableNames(tmpl.expr), variableNames(plain); !reflect.DeepEqual(got, want) {
				t.Errorf("variables = %v, want %v", got, want)
			}
		})
	}
}

// memoCounter is a template function counting its evaluations by name:
// memo_count(name, value) returns value.
type memoCounter struct {
	sync.Mutex
	counts map[string]int
}

func (c *memoCounter) get(name string) int {
	c.Lock()
	defer c.Unlock()
	return c.counts[name]
}

// installMemoCounter adds memo_count to deviceTemplateFunctions for the test.
func installMemoCounter(t *testing.T) *memoCounter {
	t.Helper()
	c := &memoCounter{counts: map[string]int{}}
	deviceTemplateFunctions["memo_count"] = function.New(&function.Spec{
		Params: []function.Parameter{
			{Name: "name", Type: cty.String},
			{Name: "value", Type: cty.DynamicPseudoType, AllowNull: true},
		},
		Type: func(args []cty.Value) (cty.Type, error) { return args[1].Type(), nil },
		Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
			c.Lock()
			c.counts[args[0].AsString()]++
			c.Unlock()
			return args[1], nil
		},
	})
	t.Cleanup(func() { delete(deviceTemplateFunctions, "memo_count") })
	return c
}

const memoCountModel = `
nxos:
  templates:
    - name: network
      type: file
      file: templates/network.tftpl
    - name: network_copy
      type: file
      file: templates/network.tftpl
    - name: other
      type: file
      file: templates/other.tftpl
    - name: banner
      type: cli
      content: '%{ set c = memo_count("cli", length(DEVICES)) }banner ${DEVICE.name} ${c}'
    - name: desc
      type: model
      configuration:
        system:
          description: '%{ set m = memo_count("model", DEVICE.name) }${m}-desc'
  global:
    templates: [other, banner, desc]
  devices:
    - name: leaf1
    - name: leaf2
  template_instances:
    - name: NETS
      template: network
      devices: [leaf1, leaf2]
      items:
        - variables: {vlan: 10}
        - variables: {vlan: 20}
        - variables: {vlan: 30}
    - name: NETS_COPY
      template: network_copy
      devices: [leaf1, leaf2]
      items:
        - variables: {vlan: 40}
`

var memoCountTemplates = map[string]string{
	"templates/network.tftpl": `%{ set dev = memo_count("network", upper(DEVICE.name)) ~}
%{ set n = memo_count("derived", length(dev)) ~}
%{ set item = memo_count("item", vlan + 0) ~}
%{ if false ~}
%{ set never = memo_count("untaken", length(DEVICES)) ~}
%{ endif ~}
%{ for d in DEVICES ~}
%{ set inloop = memo_count("loop", length(DEVICES)) ~}
%{ endfor ~}
vlan:
  vlans:
    - id: ${vlan}
      name: ${dev}-${n}
`,
	"templates/other.tftpl": `%{ set o = memo_count("other", DEVICE.name) ~}
system:
  hostname: ${o}
`,
}

// A device-invariant set is evaluated once per device, across template
// instance items, templates sharing a file, CLI templates and model
// templates, and other sets per render. Sets in untaken if branches are
// evaluated too, as HCL evaluates both results of a conditional (and drops
// the diagnostics of the one not taken), with and without memo.
func TestDeviceMemo_EvaluationCount(t *testing.T) {
	model := mustYamlModel(t, memoCountModel)
	for _, memo := range []bool{true, false} {
		t.Run(fmt.Sprintf("memo=%v", memo), func(t *testing.T) {
			c := installMemoCounter(t)
			result, err := renderDeviceConfigsMemo(model, memoCountTemplates, nil, nil, nil, false, memo)
			if err != nil {
				t.Fatal(err)
			}
			const devices, items = 2, 4 // items of both instances
			perDevice := func(n int) int {
				if memo {
					return devices
				}
				return n * devices
			}
			want := map[string]int{
				"network": perDevice(items), // shared by the two templates using the file
				"derived": perDevice(items),
				"item":    items * devices,
				"untaken": perDevice(items),           // HCL evaluates both results of a conditional
				"loop":    perDevice(items * devices), // once per iteration without memo
				"other":   devices,
				"cli":     devices,
				"model":   devices,
			}
			for name, n := range want {
				if got := c.get(name); got != n {
					t.Errorf("evaluations of %q = %d, want %d", name, got, n)
				}
			}
			// No value crosses devices
			for _, name := range []string{"leaf1", "leaf2"} {
				cfg := getMapVal(renderedDevice(t, result, name), "configuration")
				for _, v := range getSliceVal(getMapVal(cfg, "vlan"), "vlans") {
					if got, want := getStringVal(toMapStringAny(v), "name", ""), strings.ToUpper(name)+"-5"; got != want {
						t.Errorf("%s: vlan name = %q, want %q", name, got, want)
					}
				}
				if got := getStringVal(getMapVal(cfg, "system"), "hostname", ""); got != name {
					t.Errorf("%s: hostname = %q", name, got)
				}
				if got := getStringVal(getMapVal(cfg, "system"), "description", ""); got != name+"-desc" {
					t.Errorf("%s: description = %q", name, got)
				}
			}
		})
	}
}

// A render whose variables replace a built-in variable neither uses nor fills
// the memo; the other renders on the device do.
func TestDeviceMemo_ShadowedBuiltin(t *testing.T) {
	for _, level := range []string{"item", "instance", "device", "global", "group", "default"} {
		t.Run(level, func(t *testing.T) {
			itemVars := map[string]string{"item": "{n: 1}", "instance": "{n: 1}"}
			shadow := "{DEVICES: [{name: shadow}]}"
			instanceVars, deviceVars, globalVars, groupVars, defaultVars := "{}", "{}", "{}", "{}", "{}"
			switch level {
			case "item":
				itemVars["item"] = "{n: 1, DEVICES: [{name: shadow}]}"
			case "instance":
				instanceVars = shadow
			case "device":
				deviceVars = shadow
			case "global":
				globalVars = shadow
			case "group":
				groupVars = shadow
			case "default":
				defaultVars = shadow
			}
			model := mustYamlModel(t, fmt.Sprintf(`
nxos:
  templates:
    - name: list
      type: file
      file: list.tftpl
    - name: shadowed
      type: file
      file: list.tftpl
      variables: %s
  global:
    variables: %s
  device_groups:
    - name: G
      devices: [leaf1]
      variables: %s
  devices:
    - name: leaf1
      variables: %s
  template_instances:
    - name: A
      template: list
      devices: [leaf1]
      items:
        - variables: {n: 0}
        - variables: %s
        - variables: {n: 2}
    - name: B
      template: shadowed
      devices: [leaf1]
      variables: %s
      items:
        - variables: {n: 3}
`, defaultVars, globalVars, groupVars, deviceVars, itemVars["item"], instanceVars))
			files := map[string]string{"list.tftpl": `%{ set names = memo_count("names", join(",", [for d in DEVICES : d.name])) ~}
vlan:
  vlans:
    - id: ${n + 10}
      name: "${names}"
`}
			c := installMemoCounter(t)
			result, err := renderBoth(t, model, files)
			if err != nil {
				t.Fatal(err)
			}
			want := map[int]string{10: "leaf1", 11: "leaf1", 12: "leaf1", 13: "leaf1"}
			shadowed := map[string][]int{"item": {11}, "instance": {13}, "default": {13}}[level]
			if shadowed == nil {
				shadowed = []int{10, 11, 12, 13} // all renders on the device
			}
			for _, id := range shadowed {
				want[id] = "shadow"
			}
			got := map[int]string{}
			for _, v := range getSliceVal(getMapVal(getMapVal(renderedDevice(t, result, "leaf1"), "configuration"), "vlan"), "vlans") {
				m := toMapStringAny(v)
				got[getIntVal(m, "id", 0)] = getStringVal(m, "name", "")
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("names = %v, want %v", got, want)
			}
			// renderBoth renders twice: once without memo (4 evaluations),
			// once with: one for the unshadowed renders, one per shadowed
			wantCount := 4 + len(shadowed)
			if len(shadowed) < 4 {
				wantCount++
			}
			if got := c.get("names"); got != wantCount {
				t.Errorf("evaluations = %d, want %d", got, wantCount)
			}
		})
	}
}

// Errors of memoized sets are those without memo: text and position, for the
// first render reaching the set.
func TestDeviceMemo_Diagnostics(t *testing.T) {
	model := mustYamlModel(t, `
nxos:
  templates:
    - name: net
      type: file
      file: net.tftpl
  devices:
    - name: leaf1
  template_instances:
    - name: NETS
      template: net
      devices: [leaf1]
      items:
        - name: first
          variables: {vlan: 10}
        - name: second
          variables: {vlan: 20}
`)
	tests := []struct {
		name string
		src  string
		want []string
	}{
		{"fail", "vlan: ${vlan}\n%{ set x = fail(\"boom ${length(DEVICES)}\") }", []string{`items[name=first]`, "net", "template:2,", "boom 1"}},
		{"type error", "vlan: ${vlan}\n  %{ set x = length(DEVICES) + \"a\" }", []string{`items[name=first]`, "template:2,", "Unsuitable value for right operand"}},
		{"unknown variable near memo key", "%{ set x = length(DEVICES) }${device_memo}", []string{`There is no variable named "device_memo".`}},
		{"unknown function", "%{ set x = lenght(DEVICES) }", []string{"template:1,", `There is no function named "lenght". Did you mean "length"?`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := renderBoth(t, model, map[string]string{"net.tftpl": tt.src})
			if err == nil {
				t.Fatal("expected an error")
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not contain %q", err, w)
				}
			}
			if strings.Contains(err.Error(), "Did you mean \"\\x00") {
				t.Errorf("error suggests the memo key: %s", err)
			}
		})
	}
}

// The memo of a device belongs to the variables of the device: variables
// derived from them share it, the variables of other devices have their own,
// and it is dropped with them once the device is rendered.
func TestDeviceMemo_PerDeviceVariables(t *testing.T) {
	model := mustYamlModel(t, memoCountModel)
	rctx, err := extractRenderContext(model, "nxos", memoCountTemplates, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	leaf1 := newTemplateVars(rctx, "test", map[string]any{}, "leaf1")
	derived := leaf1.derive("derived", map[string]any{"x": 1})
	other := newTemplateVars(rctx, "test", map[string]any{}, "leaf1")
	if _, err := renderDeviceTemplate("%{ set x = length(DEVICES) }${x}", leaf1); err != nil {
		t.Fatal(err)
	}
	if _, err := derived.get(); err != nil {
		t.Fatal(err)
	}
	if _, err := other.get(); err != nil {
		t.Fatal(err)
	}
	if m := leaf1.memo(); m == nil || len(m.entries) != 1 {
		t.Errorf("memo of leaf1 = %v, want one entry", m)
	}
	if derived.memo() != leaf1.memo() {
		t.Errorf("derived variables have their own memo")
	}
	if other.memo() == leaf1.memo() {
		t.Errorf("variables of another render of leaf1 share the memo")
	}
}

// Without a memo (other functions such as render_meraki_model), memoized
// expressions evaluate normally, also in templates shared with device renders.
func TestDeviceMemo_NoMemo(t *testing.T) {
	src := "%{ set a = keys(GLOBAL) }%{ set b = length(a) }${b}-${x}"
	vars := map[string]cty.Value{"GLOBAL": cty.ObjectVal(map[string]cty.Value{"p": cty.True, "q": cty.True})}
	for i, x := range []string{"one", "two"} {
		vars["x"] = cty.StringVal(x)
		got, err := renderHCLTemplate(src, vars)
		if err != nil {
			t.Fatal(err)
		}
		if want := "2-" + x; got != want {
			t.Errorf("render %d = %q, want %q", i, got, want)
		}
	}
	vars["GLOBAL"] = cty.EmptyObjectVal
	if got, err := renderHCLTemplate(src, vars); err != nil || got != "0-two" {
		t.Errorf("render with other GLOBAL = %q, %v", got, err)
	}
}

// pureTemplateFunctions are the reviewed functions of deviceTemplateFunctions.
// Each returns the same result (or error) for the same arguments and has no
// side effects, which the per-device memo relies on (see device_memo.go): no
// function may read the clock, randomness, files, the environment or state
// kept between calls. Add a function here only after checking that.
var pureTemplateFunctions = []string{
	// go-cty stdlib
	"abs", "ceil", "floor", "log", "max", "min", "parseint", "pow", "signum",
	"chomp", "format", "formatlist", "indent", "join", "lower", "regex", "regexall", "sort", "split",
	"substr", "title", "trim", "trimprefix", "trimsuffix", "trimspace", "upper",
	"chunklist", "compact", "concat", "contains", "distinct", "element", "flatten", "keys", "merge",
	"range", "reverse", "setintersection", "setproduct", "setsubtract", "setunion", "slice", "values", "zipmap",
	"csvdecode", "jsondecode", "jsonencode",
	"formatdate", "timeadd", // of their arguments only, not the clock
	"coalescelist",
	// IP networks
	"cidrcontains", "cidrhost", "cidrnetmask", "cidrsubnet", "cidrsubnets",
	// Terraform-compatible
	"coalesce", "index", "length", "lookup", "replace",
	// HCL try/can: evaluate their argument expressions in the caller's context
	"try", "can",
	// Manually implemented
	"tostring", "tonumber", "tobool", "startswith", "endswith", "strcontains", "alltrue", "anytrue",
	"one", "sum", "base64encode", "base64decode", "fail",
	// Device data models
	"parse_vlans", "expand_interfaces",
}

// Every template function of render_device_configs is a reviewed pure
// function.
func TestDeviceTemplateFunctionsArePure(t *testing.T) {
	reviewed := toStringSet(pureTemplateFunctions)
	for name := range deviceTemplateFunctions {
		if !reviewed[name] {
			t.Errorf("template function %q is not in pureTemplateFunctions: check that it is pure (the per-device memo of set directives relies on it) and add it", name)
		}
	}
	for _, name := range pureTemplateFunctions {
		if _, ok := deviceTemplateFunctions[name]; !ok {
			t.Errorf("pureTemplateFunctions lists %q, which is not a template function", name)
		}
	}
}

// Concurrent renders of the same templates have their own memos (run with
// -race).
func TestDeviceMemo_ConcurrentRenders(t *testing.T) {
	models := []map[string]any{lookupModel(t, 3, 30, 6), lookupModel(t, 4, 20, 5)}
	want := make([]map[string]any, len(models))
	for i, m := range models {
		var err error
		if want[i], err = renderDeviceConfigsMemo(m, placementTemplates, nil, nil, nil, false, false); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			i := g % len(models)
			got, err := renderDeviceConfigsMemo(models[i], placementTemplates, nil, nil, nil, false, true)
			if err != nil {
				errs <- err
				return
			}
			if !reflect.DeepEqual(got, want[i]) {
				errs <- fmt.Errorf("goroutine %d: result differs", g)
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

// placementTemplates render the networks used by the endpoints of a device,
// as nac-nxos-terraform does: a network item renders its VLAN only on devices
// with an endpoint using it, from a device-wide set of the networks used.
var placementTemplates = map[string]string{
	"templates/network.yaml.tftpl": `%{ set used = distinct(flatten([for e in ITEMS.endpoint : e.variables.vlans if contains(e.devices, DEVICE.name)])) ~}
%{ set names = [for n in ITEMS.network : n.variables.name] ~}
%{ if length([for n in names : n if n == name]) > 1 ~}
${fail("network ${name} is not unique")}
%{ endif ~}
%{ if contains(used, name) ~}
vlan:
  vlans:
    - id: ${vlan_id}
%{ endif ~}
`,
	"templates/endpoint.yaml.tftpl": `%{ set nets = {for n in ITEMS.network : n.variables.name => n.variables.vlan_id if contains(n.devices, DEVICE.name)} ~}
interfaces:
  ethernets:
    - id: "${port}"
      description: "${join(",", [for v in vlans : tostring(nets[v])])}"
`,
}

// The placement templates render the same networks as the lookup templates.
func TestDeviceMemo_PlacementMatchesLookups(t *testing.T) {
	model := lookupModel(t, 4, 40, 10)
	placement, err := renderBoth(t, model, placementTemplates)
	if err != nil {
		t.Fatal(err)
	}
	items, err := renderDeviceConfigs(model, lookupTemplatesItems, nil, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(placement, items) {
		t.Errorf("placement and lookup templates render different configurations")
	}
}

// 200 network items on 4 devices, each placed by the networks used by the 80
// endpoint items (20 per device).
func BenchmarkRenderDeviceConfigs_Placement(b *testing.B) {
	model := lookupModel(b, 4, 200, 20)
	for _, memo := range []bool{true, false} {
		name := "memo"
		if !memo {
			name = "no_memo"
		}
		b.Run(name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				if _, err := renderDeviceConfigsMemo(model, placementTemplates, nil, nil, nil, false, memo); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
