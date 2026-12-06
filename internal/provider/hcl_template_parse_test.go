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
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/zclconf/go-cty/cty"
)

func renderSetTemplate(t *testing.T, src string, vars map[string]cty.Value) (string, error) {
	t.Helper()
	if vars == nil {
		vars = map[string]cty.Value{}
	}
	return renderHCLTemplateWithFunctions(src, vars, deviceTemplateFunctions)
}

func TestSetDirective(t *testing.T) {
	vars := map[string]cty.Value{
		"x":   cty.StringVal("outer"),
		"set": cty.StringVal("var"),
		"on":  cty.True,
		"off": cty.False,
	}
	for _, tc := range []struct {
		name, src, want string
	}{
		{"top level", `%{ set n = 2 }${n * 3}`, "6"},
		{"typed list", `%{ set l = [for i in range(3) : i * 2] }${join(",", l)}`, "0,2,4"},
		{"object with braces and strings", `%{ set o = {a = "}", b = "${1}%{ if true }!%{ endif }"} }${o.a}${o.b}`, "}1!"},
		{"chained", `%{ set a = 1 }%{ set b = a + 1 }${a}${b}`, "12"},
		{"set again", `%{ set n = 1 }${n}%{ set n = n + 1 }${n}`, "12"},
		{"shadows variable within block", `%{ if on }%{ set x = "inner" }${x}%{ endif }-${x}`, "inner-outer"},
		{"if branch", `%{ if on }%{ set y = "a" }${y}%{ else }%{ set y = "b" }${y}%{ endif }`, "a"},
		{"else branch", `%{ if off }%{ set y = "a" }${y}%{ else }%{ set y = "b" }${y}%{ endif }`, "b"},
		{"per iteration", `%{ for i in [1, 2] }%{ set d = i * 10 }${d},%{ endfor }`, "10,20,"},
		{"nested blocks", `%{ for i in [1, 2] }%{ set a = i }%{ if a > 1 }%{ set b = a * 2 }${b}%{ endif }%{ endfor }${x}`, "4outer"},
		{"escaped", `%%{ set n = 1 }${x}`, "%{ set n = 1 }outer"},
		{"variable named set", `%{ for set in [1] }${set}%{ endfor }${set}`, "1var"},
		{"set in text", `reset offset ${x}`, "reset offset outer"},
		{"without blank", `%{set n=5}${n}`, "5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := renderSetTemplate(t, tc.src, vars)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// Set directives strip whitespace like the for directives they replace,
// written by hand with the endfor directives before the end of their block.
func TestSetDirectiveStripMarkers(t *testing.T) {
	setSrc := "a\n%{~ set x = 1 ~}\n  b${x}\n%{~ if true ~}\n  %{~ set y = 2 }\n  c${y}\n%{~ endif }\nd\n  %{~ for i in [1] }\n  %{ set z = i }\n  e${z}\n  %{~ endfor ~}\n  f\n"
	forSrc := "a\n%{~ for x in [1] ~}\n  b${x}\n%{~ if true ~}\n  %{~ for y in [2] }\n  c${y}\n%{~ endfor }%{~ endif }\nd\n  %{~ for i in [1] }\n  %{ for z in [i] }\n  e${z}\n  %{~ endfor }%{~ endfor ~}\n  f\n%{ endfor }"
	got, err := renderSetTemplate(t, setSrc, nil)
	if err != nil {
		t.Fatal(err)
	}
	want, err := renderSetTemplate(t, forSrc, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSetDirectiveErrors(t *testing.T) {
	for _, tc := range []struct {
		name, src, want string
	}{
		{"missing name", `%{ set }`, `invalid set directive at template:1,1-9: expected %{ set name = expression }`},
		{"missing equals", `%{ set x }`, `invalid set directive at template:1,1-11: expected %{ set name = expression }`},
		{"comparison", `%{ set x == 1 }`, `expected %{ set name = expression }`},
		{"two names", `%{ set a, b = 1 }`, `expected %{ set name = expression }`},
		{"missing expression", "a\n%{ set x = ~}", `invalid set directive at template:2,1-14: missing expression after =`},
		{"invalid expression", `%{ set x = 1 + }`, `invalid set directive at template:1,1-17: template:1,16-16: Missing expression`},
		{"extra tokens", `%{ set x = 1 2 }`, `invalid set directive at template:1,1-17:`},
		{"unclosed block", `%{ if true }%{ set x = 1 }${x}`, `endif`},
		{"in string template", `${"%{ set x = 1 }${x}"}`, `"set" is not a valid template control keyword`},
		{"line numbers kept", "a\n%{ set x = 1 }\nb ${x + \"a\"}", `template:3,9-12:`},
		{"reserved name", `%{ set in = 1 }`, `invalid set directive at template:1,1-16: "in" is a reserved word and cannot be set`},
		{"reserved literal", `%{ set null = 1 }`, `"null" is a reserved word`},
		{"unclosed interpolation", `%{ set x = 1 }${x`, `Unclosed template interpolation sequence`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := renderSetTemplate(t, tc.src, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

// Errors are reported at the positions of the template as written, not of
// the rewritten template.
func TestSetDirectiveErrorPositions(t *testing.T) {
	for _, tc := range []struct {
		name, src, at string // at is the text the error must point to
		line          int
	}{
		{"after set", `%{ set x = 1 }${x + "a"}`, `"a"`, 1},
		{"in set expression", `%{ set x = 1 + "a" }${x}`, `"a"`, 1},
		{"after endfor added before else", `%{ if true }a%{ else }%{ set y = 2 }%{ endif }${y}`, `y}`, 1},
		{"after inserted endfor and set", `%{ for i in [1] }%{ set a = i }%{ endfor }${a}`, `a}`, 1},
		{"parse error", `%{ set x = 1 }${x +}`, `}`, 1},
		{"next line", "%{ set x = 1 }\n  ${x + \"a\"}", `"a"`, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := renderSetTemplate(t, tc.src, nil)
			if err == nil {
				t.Fatal("expected an error")
			}
			at := strings.LastIndex(tc.src, tc.at)
			column := at - strings.LastIndex(tc.src[:at], "\n")
			want := fmt.Sprintf("template:%d,%d-", tc.line, column)
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error = %v, want position %q", err, want)
			}
		})
	}
}

// A template consisting of one interpolation keeps the type of its value, a
// template with a set directive is a string.
func TestSetDirectiveValue(t *testing.T) {
	got, err := renderHCLTemplateValueWithFunctions(`%{ set l = [1, 2] }${join("-", l)}`, nil, deviceTemplateFunctions)
	if err != nil {
		t.Fatal(err)
	}
	if got != "1-2" {
		t.Errorf("got %#v", got)
	}
}

func TestParseTemplateCache(t *testing.T) {
	src := fmt.Sprintf("cached %d ${x}", len(t.Name()))
	first, err := parseTemplate(src, "template")
	if err != nil {
		t.Fatal(err)
	}
	second, err := parseTemplate(src, "template")
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Error("expected the cached template")
	}
	if other, _ := parseTemplate(src, "variable"); other == first {
		t.Error("expected templates of other names to be parsed separately")
	}

	_, err1 := parseTemplate("${", "template")
	_, err2 := parseTemplate("${", "template")
	if err1 == nil || err2 == nil || err1.Error() != err2.Error() || !strings.HasPrefix(err1.Error(), "parsing template: ") {
		t.Errorf("errors %v and %v", err1, err2)
	}

	// A full cache is emptied before the next template is added
	templateCache.Lock()
	templateCache.entries = make(map[templateCacheKey]cachedTemplate)
	templateCache.Unlock()
	if first, err = parseTemplate(src, "template"); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < templateCacheLimit; i++ {
		if _, err := parseTemplate(fmt.Sprintf("limit %d", i), "template"); err != nil {
			t.Fatal(err)
		}
	}
	templateCache.Lock()
	full := len(templateCache.entries)
	templateCache.Unlock()
	if again, _ := parseTemplate(src, "template"); again != first || full != templateCacheLimit {
		t.Fatalf("expected a full cache (%d of %d templates) with the first template", full, templateCacheLimit)
	}
	if _, err := parseTemplate("limit overflow", "template"); err != nil {
		t.Fatal(err)
	}
	templateCache.Lock()
	size := len(templateCache.entries)
	templateCache.Unlock()
	if size != 1 {
		t.Errorf("cache holds %d templates after it was full, want 1", size)
	}
	if again, _ := parseTemplate(src, "template"); again == first {
		t.Error("expected the first template to be parsed again after the cache was emptied")
	}
}

// Cached templates are shared by concurrent renders (run with -race).
func TestParseTemplateConcurrent(t *testing.T) {
	src := `%{ set l = [for i in range(n) : i * 2] }%{ for v in l }${v},%{ endfor }`
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 8; i++ {
				n := (g+i)%4 + 1
				got, err := renderHCLTemplateWithFunctions(src, map[string]cty.Value{"n": cty.NumberIntVal(int64(n))}, deviceTemplateFunctions)
				if err != nil {
					errs <- err
					return
				}
				want := ""
				for v := 0; v < n; v++ {
					want += fmt.Sprintf("%d,", v*2)
				}
				if got != want {
					errs <- fmt.Errorf("n=%d: got %q, want %q", n, got, want)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

// Set directives work in file, model and CLI templates and template
// instances, and their names count as declared by a variable schema.
func TestRenderDeviceConfigs_SetDirective(t *testing.T) {
	model := mustYamlModel(t, `
nxos:
  templates:
    - name: file_tmpl
      type: file
      file: t.yaml.tftpl
      variable_schema:
        prefix: str()
    - name: model_tmpl
      type: model
      configuration:
        system:
          location: '%{ set leafs = [for d in DEVICES : d.name if contains(d.device_groups, "LEAFS")] }${join(",", leafs)}'
    - name: cli_tmpl
      type: cli
      content: "%{ set id = DEVICE.variables.id ~}\nhostname ${upper(DEVICE.name)}-${id}"
    - name: inst_tmpl
      type: model
      configuration:
        system:
          contact: '%{ set v = vlan + 1000 }${v}'
  template_instances:
    - name: inst
      template: inst_tmpl
      devices: [leaf1]
      variables: {vlan: 10}
  device_groups:
    - name: LEAFS
      devices: [leaf1, leaf2]
  devices:
    - name: leaf1
      templates: [file_tmpl, model_tmpl, cli_tmpl]
      variables: {prefix: lf, id: 1}
    - name: leaf2
      variables: {prefix: lf, id: 2}
`)
	files := map[string]string{"t.yaml.tftpl": `%{~ set name = "${prefix}-${DEVICE.name}" }
system:
  hostname: ${name}
`}
	result, err := renderDeviceConfigs(model, files, nil, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	for attr, want := range map[string]string{"hostname": "lf-leaf1", "location": "leaf1,leaf2", "contact": "1010"} {
		if got := renderedSystem(t, result, "leaf1", attr); got != want {
			t.Errorf("%s = %q, want %q", attr, got, want)
		}
	}
	if got := renderedCli(t, result, "leaf1", "cli_tmpl"); got != "hostname LEAF1-1" {
		t.Errorf("cli = %q", got)
	}
}

// Values with directives but without interpolations are rendered, in model
// templates, configuration values and interface group configurations, and
// count as template sources of a variable schema.
func TestRenderDeviceConfigs_DirectiveOnlyValues(t *testing.T) {
	result := mustRenderDeviceConfigs(t, `
nxos:
  templates:
    - name: t
      type: model
      variable_schema:
        enabled: bool()
      configuration:
        system:
          location: '%{ if enabled }on%{ else }off%{ endif }'
          contact: '%{ set n = DEVICE.name }%{ for c in split("", n) }%{ if c == "1" }one%{ endif }%{ endfor }'
  devices:
    - name: leaf1
      templates: [t]
      variables: {enabled: false, label: x}
      configuration:
        system:
          hostname: '%{ if label == "x" }device-x%{ endif }'
          literal: '%%{ not a directive }'
`)
	for attr, want := range map[string]string{"location": "off", "contact": "one", "hostname": "device-x", "literal": "%{ not a directive }"} {
		if got := renderedSystem(t, result, "leaf1", attr); got != want {
			t.Errorf("%s = %q, want %q", attr, got, want)
		}
	}

	err := renderDeviceConfigsError(t, `
nxos:
  templates:
    - name: t
      type: model
      variable_schema:
        enabled: bool()
      configuration:
        system:
          location: '%{ if undeclared }on%{ endif }'
  devices:
    - name: leaf1
      templates: [t]
      variables: {enabled: true}
`)
	assertErrorContains(t, err, `template "t" uses variable "undeclared", which its variable_schema does not declare`)
}

// The expressions of set directives may only reference declared variables.
func TestRenderDeviceConfigs_SetDirectiveVariableSchema(t *testing.T) {
	model := mustYamlModel(t, `
nxos:
  templates:
    - name: t
      type: file
      file: t.tftpl
      variable_schema:
        prefix: str()
  devices:
    - name: leaf1
      templates: [t]
      variables: {prefix: lf}
`)
	files := map[string]string{"t.tftpl": "%{ set a = prefix }%{ set b = missing }${a}${b}"}
	_, err := renderDeviceConfigs(model, files, nil, nil, nil, false)
	assertErrorContains(t, err, `template "t" uses variable "missing", which its variable_schema does not declare`)
	for _, name := range []string{`"a"`, `"b"`} {
		if strings.Contains(err.Error(), name) {
			t.Errorf("set name %s reported in %q", name, err.Error())
		}
	}
}

// Set directives work in Meraki templates and computed variables.
func TestRenderMerakiModel_SetDirective(t *testing.T) {
	model := mustYamlModel(t, `
meraki:
  templates:
    networks:
      - name: vlans
        type: file
        file: vlans.yaml.tftpl
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [vlans]
              variables:
                base: 10
                vlans: '%{ set n = base * 2 }${n}'
`)
	files := map[string]string{
		"vlans.yaml.tftpl": "%{ set ids = [base, tonumber(vlans)] ~}\nappliance:\n  vlans:\n%{ for v in ids ~}\n    - vlan_id: ${v}\n%{ endfor ~}\n",
	}
	result, err := renderMerakiModel(model, files, false)
	if err != nil {
		t.Fatal(err)
	}
	vlans := getSliceVal(getMapVal(firstNetwork(t, result), "appliance"), "vlans")
	var ids []string
	for _, v := range vlans {
		ids = append(ids, fmt.Sprint(toMapStringAny(v)["vlan_id"]))
	}
	if got := strings.Join(ids, ","); got != "10,20" {
		t.Errorf("vlan ids %q", got)
	}
}
