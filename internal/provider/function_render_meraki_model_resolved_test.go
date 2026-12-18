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
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/function"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// runRenderMerakiModel runs the render_meraki_model function with the YAML
// strings and file templates (path, content pairs) and returns its outputs.
func runRenderMerakiModel(tb testing.TB, yamlStrings []string, fileTemplates ...string) map[string]attr.Value {
	tb.Helper()
	fileTemplatesValue := types.DynamicNull()
	if len(fileTemplates) > 0 {
		files := map[string]attr.Value{}
		for i := 0; i+1 < len(fileTemplates); i += 2 {
			files[fileTemplates[i]] = types.StringValue(fileTemplates[i+1])
		}
		fileTemplatesValue = types.DynamicValue(types.MapValueMust(types.StringType, files))
	}
	strs := make([]attr.Value, len(yamlStrings))
	for i, s := range yamlStrings {
		strs[i] = types.StringValue(s)
	}
	req := function.RunRequest{Arguments: function.NewArgumentsData([]attr.Value{
		types.ListValueMust(types.StringType, strs),
		types.DynamicNull(),
		types.StringValue(""),
		fileTemplatesValue,
	})}
	resp := &function.RunResponse{Result: function.NewResultData(types.ObjectUnknown(map[string]attr.Type{
		"raw": types.DynamicType, "resolved": types.DynamicType, "defaults": types.DynamicType,
	}))}
	NewRenderMerakiModelFunction().Run(context.Background(), req, resp)
	if resp.Error != nil {
		tb.Fatal(resp.Error)
	}
	result, ok := resp.Result.Value().(types.Object)
	if !ok {
		tb.Fatalf("result: got %T, want an object", resp.Result.Value())
	}
	return result.Attributes()
}

// merakiOutputNetwork returns the first network of an output of
// render_meraki_model.
func merakiOutputNetwork(tb testing.TB, outputs map[string]attr.Value, output string) map[string]any {
	tb.Helper()
	native, err := convertDynamicToNative(outputs[output].(types.Dynamic))
	if err != nil {
		tb.Fatal(err)
	}
	return firstNetwork(tb, native.(map[string]any))
}

const merakiTagsModel = `
meraki:
  templates:
    networks:
      - {name: snmp, type: file, file: snmp.yaml.tftpl}
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - {name: Net1, templates: [snmp], notes: NOTES}
`

// Without !env tags, the resolved output is the raw output.
func TestRenderMerakiModelFunction_ResolvedReusesRaw(t *testing.T) {
	outputs := runRenderMerakiModel(t, []string{merakiTagsModel}, "snmp.yaml.tftpl", "snmp:\n  community: public\n")
	if !outputs["raw"].Equal(outputs["resolved"]) {
		t.Error("resolved differs from raw for a model without tags")
	}
	if got := getMapVal(merakiOutputNetwork(t, outputs, "resolved"), "snmp")["community"]; got != "public" {
		t.Errorf("resolved: got %v, want the community", got)
	}
}

// A file template can add !env tags to a model without tags: the resolved
// output resolves them.
func TestRenderMerakiModelFunction_ResolvedWithTagsFromFileTemplates(t *testing.T) {
	t.Setenv("TF_ACC_RMM_TOKEN", "secret")
	outputs := runRenderMerakiModel(t, []string{merakiTagsModel}, "snmp.yaml.tftpl", "snmp:\n  community: !env TF_ACC_RMM_TOKEN\n")
	if got := getMapVal(merakiOutputNetwork(t, outputs, "raw"), "snmp")["community"]; got != "!env TF_ACC_RMM_TOKEN" {
		t.Errorf("raw: got %v, want the tag", got)
	}
	if got := getMapVal(merakiOutputNetwork(t, outputs, "resolved"), "snmp")["community"]; got != "secret" {
		t.Errorf("resolved: got %v, want the value of the variable", got)
	}
}

// !env tags in the model are kept in the raw output and resolved in the
// resolved output.
func TestRenderMerakiModelFunction_ResolvedWithTagsInModel(t *testing.T) {
	t.Setenv("TF_ACC_RMM_NOTES", "secret notes")
	model := `
meraki:
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - {name: Net1, notes: !env TF_ACC_RMM_NOTES}
`
	outputs := runRenderMerakiModel(t, []string{model})
	if got := merakiOutputNetwork(t, outputs, "raw")["notes"]; got != "!env TF_ACC_RMM_NOTES" {
		t.Errorf("raw: got %v, want the tag", got)
	}
	if got := merakiOutputNetwork(t, outputs, "resolved")["notes"]; got != "secret notes" {
		t.Errorf("resolved: got %v, want the value of the variable", got)
	}
}
