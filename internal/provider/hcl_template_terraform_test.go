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
	"reflect"
	"strings"
	"testing"

	"github.com/zclconf/go-cty/cty"
)

// The expected values and errors match Terraform 1.16 (checked against
// `terraform console`), which OpenTofu shares for these functions.
func TestTemplateTerraformFunctions(t *testing.T) {
	vars := map[string]cty.Value{
		"vlans": cty.TupleVal([]cty.Value{cty.NumberIntVal(10), cty.NumberIntVal(20)}),
		"ports": cty.ObjectVal(map[string]cty.Value{"uplink": cty.StringVal("e1/49")}),
		// A map, as tomap() gives in Terraform (tomap is not a template function)
		"labels": cty.MapVal(map[string]cty.Value{"a": cty.StringVal("x")}),
	}
	tests := []struct {
		expr string
		want any // nil if an error is expected
		err  string
	}{
		// index
		{`${index(["a", "b", "c"], "b")}`, int64(1), ""},
		{`${index(["a", "b", "a"], "a")}`, int64(0), ""},
		{`${index([1, 2, 3], 3)}`, int64(2), ""},
		{`${index(vlans, 20)}`, int64(1), ""},
		{`${index(["a"], "z")}`, nil, "item not found"},
		{`${index([], "a")}`, nil, "cannot search an empty list"},
		{`${index({a = 1}, "a")}`, nil, "argument must be a list or tuple"},
		{`${index(["1", "2"], 2)}`, nil, "item not found"},
		// length
		{`${length("leaf-101")}`, int64(8), ""},
		{`${length("")}`, int64(0), ""},
		{`${length("🙂é")}`, int64(2), ""},
		{`${length(["a", "b"])}`, int64(2), ""},
		{`${length({a = 1, b = 2})}`, int64(2), ""},
		{`${length(ports)}`, int64(1), ""},
		{`${length(5)}`, nil, "argument must be a string, a collection type, or a structural type"},
		// replace
		{`${replace("Ethernet1/1", "/^Eth/", "x")}`, "xernet1/1", ""},
		{`${replace("Ethernet1/1", "/^Ethernet([0-9])/", "eth$1")}`, "eth1/1", ""},
		{`${replace("a.b.c", ".", "-")}`, "a-b-c", ""},
		{`${replace("a/b", "/", "-")}`, "a-b", ""},
		{`${replace("hello", "/(/", "x")}`, nil, "missing closing )"},
		// coalesce
		{`${coalesce("", "b")}`, "b", ""},
		{`${coalesce(null, "", "c")}`, "c", ""},
		{`${coalesce(1, 2)}`, int64(1), ""},
		{`${coalesce(null, 2, "a")}`, "2", ""},
		{`${coalesce("", null)}`, nil, "no non-null, non-empty-string arguments"},
		// lookup
		{`${lookup({a = "x"}, "a")}`, "x", ""},
		{`${lookup({a = "x"}, "b", "d")}`, "d", ""},
		{`${lookup({a = 1, b = "s"}, "b")}`, "s", ""},
		{`${lookup(ports, "uplink")}`, "e1/49", ""},
		{`${lookup(labels, "b", "d")}`, "d", ""},
		{`${lookup({a = "x"}, "b")}`, nil, `the given object has no attribute "b"`},
		{`${lookup(labels, "b")}`, nil, `lookup failed to find key "b"`},
		{`${lookup({a = "x"}, "b", "c", "d")}`, nil, "lookup() takes two or three arguments, got 4"},
		{`${lookup("x", "a", "b")}`, nil, "lookup() requires a map as the first argument"},
	}
	for _, tt := range tests {
		got, err := renderHCLTemplateValue(tt.expr, vars)
		if tt.err != "" {
			if err == nil || !strings.Contains(err.Error(), tt.err) {
				t.Errorf("%s: error = %v, want %q", tt.expr, err, tt.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: unexpected error: %v", tt.expr, err)
			continue
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s = %#v (%T), want %#v (%T)", tt.expr, got, got, tt.want, tt.want)
		}
	}
}

// terraformTemplateExpr uses all functions of this file and renders to
// terraformTemplateWant.
const terraformTemplateExpr = `${index(["a", "b"], "b")} ${length("abc")} ${replace("eth1", "/[0-9]/", "X")} ${coalesce("", "c")} ${lookup({k = "v"}, "k")}`

const terraformTemplateWant = "1 3 ethX c v"

// The functions are available in the templates of both render functions.
func TestTemplateTerraformFunctions_RenderFunctions(t *testing.T) {
	t.Run("render_meraki_model", func(t *testing.T) {
		model := mustYamlModel(t, `
meraki:
  templates:
    networks:
      - name: model_tmpl
        type: model
        configuration:
          notes: '`+terraformTemplateExpr+`'
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [model_tmpl]
`)
		result, err := renderMerakiModel(model, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if got := getStringVal(firstNetwork(t, result), "notes", ""); got != terraformTemplateWant {
			t.Errorf("notes = %q, want %q", got, terraformTemplateWant)
		}
	})

	t.Run("render_device_configs", func(t *testing.T) {
		model := mustYamlModel(t, `
nxos:
  templates:
    - name: cli_tmpl
      type: cli
      content: '`+terraformTemplateExpr+`'
  devices:
    - name: leaf1
      templates: [cli_tmpl]
`)
		result, err := renderDeviceConfigs(model, nil, nil, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		cli := getSliceVal(renderedDevice(t, result, "leaf1"), "cli_templates")
		if len(cli) != 1 {
			t.Fatalf("cli_templates = %v, want 1 entry", cli)
		}
		if got := getStringVal(toMapStringAny(cli[0]), "content", ""); got != terraformTemplateWant {
			t.Errorf("content = %q, want %q", got, terraformTemplateWant)
		}
	})
}
