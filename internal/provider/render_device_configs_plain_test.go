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
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

// plainModelYaml has what a plain model can have: fully rendered devices with
// their name, url, managed, configuration (with null values, which keep a
// default from applying, as on the full path) and CLI templates, an empty
// global, and defaults, which apply as on the full path.
const plainModelYaml = `
nxos:
  global: {}
  devices:
    - name: LEAF1
      url: https://10.0.0.1
      configuration:
        system: {hostname: leaf-1, mtu: null}
        dns: null
        interfaces:
          ethernets:
            - {id: "1/1", description: to LEAF2}
            - {id: "1/2"}
            - {id: "1/3", mtu: null}
      cli_templates:
        - {name: banner, content: "banner motd #hi#"}
    - name: LEAF2
      managed: false
      configuration:
        system: {hostname: leaf-2, mtu: 1500}
    - name: LEAF3
defaults:
  nxos:
    devices:
      configuration:
        system: {mtu: 9216}
        interfaces:
          ethernets:
            mtu: 9000
`

// plainUncopiedYaml has no defaults: its configurations are handed on without
// copying them. A null value at the top of a configuration is left out of the
// outputs, as by the merge of the full path.
const plainUncopiedYaml = `
nxos:
  devices:
    - name: LEAF1
      configuration:
        system: {hostname: leaf-1, mtu: null}
        dns: null
        interfaces:
          ethernets:
            - {id: "1/1", description: port 1}
    - name: LEAF2
`

// unusedInterfaceGroup is referenced by no interface: it changes no output,
// but makes the model take the full path.
const unusedInterfaceGroup = `
nxos:
  interface_groups:
    - name: UNUSED
      configuration: {description: unused}
`

func renderPlainTestModel(t *testing.T, yamlStrings ...string) (map[string]any, bool) {
	t.Helper()
	model, defaults, err := mergeRenderInputs(yamlStrings, types.DynamicNull(), "defaults: {}\n")
	if err != nil {
		t.Fatal(err)
	}
	rctx, err := extractRenderContext(model, "nxos", nil, defaults, false)
	if err != nil {
		t.Fatal(err)
	}
	result, err := renderDeviceConfigs(model, nil, nil, nil, defaults, false)
	if err != nil {
		t.Fatal(err)
	}
	return stripNulls(result).(map[string]any), rctx.plainModel()
}

func TestRenderDeviceConfigs_PlainModelMatchesFullPath(t *testing.T) {
	plainResult, plain := renderPlainTestModel(t, plainModelYaml)
	if !plain {
		t.Fatal("plain model: plainModel() = false")
	}
	fullResult, plain := renderPlainTestModel(t, plainModelYaml, unusedInterfaceGroup)
	if plain {
		t.Fatal("model with an interface group: plainModel() = true")
	}
	if !reflect.DeepEqual(plainResult, fullResult) {
		t.Errorf("plain path differs from full path:\nplain: %v\nfull:  %v", plainResult, fullResult)
	}

	leaf1 := plainResult["nxos"].(map[string]any)["devices"].([]any)[0].(map[string]any)
	config := leaf1["configuration"].(map[string]any)
	if got := config["system"].(map[string]any)["hostname"]; got != "leaf-1" {
		t.Errorf("hostname: got %v, want leaf-1", got)
	}
	eth := config["interfaces"].(map[string]any)["ethernets"].([]any)
	if got := eth[1].(map[string]any)["mtu"]; got != 9000 {
		t.Errorf("default mtu: got %v, want 9000", got)
	}
	if got := len(leaf1["cli_templates"].([]any)); got != 1 {
		t.Errorf("cli_templates: got %d, want 1", got)
	}
}

func TestRenderDeviceConfigs_PlainModelUncopiedMatchesFullPath(t *testing.T) {
	plainResult, plain := renderPlainTestModel(t, plainUncopiedYaml)
	if !plain {
		t.Fatal("plain model: plainModel() = false")
	}
	fullResult, _ := renderPlainTestModel(t, plainUncopiedYaml, unusedInterfaceGroup)
	if !reflect.DeepEqual(plainResult, fullResult) {
		t.Errorf("plain path differs from full path:\nplain: %v\nfull:  %v", plainResult, fullResult)
	}
	leaf2 := plainResult["nxos"].(map[string]any)["devices"].([]any)[1].(map[string]any)
	if got, ok := leaf2["configuration"].(map[string]any); !ok || len(got) != 0 {
		t.Errorf("device without configuration: got %v, want an empty configuration", leaf2["configuration"])
	}
}

// Anything but devices with their configurations takes the full path.
func TestRenderDeviceConfigs_PlainModel(t *testing.T) {
	for name, tc := range map[string]struct {
		yaml  string
		plain bool
	}{
		"devices only":      {"nxos: {devices: [{name: A, url: u, managed: true, configuration: {system: {}}, cli_templates: []}]}", true},
		"empty sections":    {"nxos: {global: {}, device_groups: [], devices: [{name: A, variables: {}, templates: []}]}", true},
		"global":            {"nxos: {global: {configuration: {system: {mtu: 1}}}, devices: [{name: A}]}", false},
		"global variables":  {"nxos: {global: {variables: {x: 1}}, devices: [{name: A}]}", false},
		"device variables":  {"nxos: {devices: [{name: A, variables: {x: 1}}]}", false},
		"device groups":     {"nxos: {device_groups: [{name: G}], devices: [{name: A}]}", false},
		"device group list": {"nxos: {devices: [{name: A, device_groups: [G]}]}", false},
		"device templates":  {"nxos: {templates: [{name: T, type: model}], devices: [{name: A, templates: [T]}]}", false},
		"interface groups":  {"nxos: {interface_groups: [{name: I}], devices: [{name: A}]}", false},
		"unknown key":       {"nxos: {devices: [{name: A, other: 1}]}", false},
		"interpolation":     {"nxos: {devices: [{name: A, configuration: {system: {hostname: \"${DEVICE.name}\"}}}]}", false},
		"directive":         {"nxos: {devices: [{name: A, configuration: {x: [\"%{ if true }a%{ endif }\"]}}]}", false},
	} {
		t.Run(name, func(t *testing.T) {
			model, defaults, err := mergeRenderInputs([]string{tc.yaml}, types.DynamicNull(), "")
			if err != nil {
				t.Fatal(err)
			}
			rctx, err := extractRenderContext(model, "nxos", nil, defaults, false)
			if err != nil {
				t.Fatal(err)
			}
			if got := rctx.plainModel(); got != tc.plain {
				t.Errorf("plainModel() = %v, want %v", got, tc.plain)
			}
		})
	}
}

// The plain path leaves the configurations of the model unchanged, also when
// it applies defaults: rendering twice, as for the raw and resolved outputs,
// gives the same result.
func TestRenderDeviceConfigs_PlainPathKeepsModel(t *testing.T) {
	for _, yaml := range []string{plainModelYaml, plainUncopiedYaml} {
		testPlainPathKeepsModel(t, yaml)
	}
}

func testPlainPathKeepsModel(t *testing.T, yaml string) {
	t.Helper()
	model, defaults, err := mergeRenderInputs([]string{yaml}, types.DynamicNull(), "defaults: {}\n")
	if err != nil {
		t.Fatal(err)
	}
	configurations := func() []any {
		var c []any
		for _, d := range getSliceVal(getMapVal(model, "nxos"), "devices") {
			c = append(c, deepCopy(getMapVal(d.(map[string]any), "configuration")))
		}
		return c
	}
	before := configurations()
	first, err := renderDeviceConfigs(model, nil, nil, nil, defaults, false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(configurations(), before) {
		t.Fatal("rendering changed a configuration of the model")
	}
	second, err := renderDeviceConfigs(model, nil, nil, nil, defaults, false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stripNulls(first), stripNulls(second)) {
		t.Error("second render differs from the first")
	}
}

// Without !env tags, the resolved output is the raw output.
func TestRenderDeviceConfigsFunction_ResolvedReusesRaw(t *testing.T) {
	resp := runRenderDeviceConfigs(t, []string{plainModelYaml}, "")
	result, ok := resp.Result.Value().(types.Object)
	if !ok {
		t.Fatalf("result: got %T, want an object", resp.Result.Value())
	}
	attrs := result.Attributes()
	if !attrs["raw"].Equal(attrs["resolved"]) {
		t.Error("resolved differs from raw for a model without tags")
	}
}

// A file template can add !env tags to a model without tags: the resolved
// output resolves them.
func TestRenderDeviceConfigsFunction_ResolvedWithTagsFromFileTemplates(t *testing.T) {
	t.Setenv("TF_ACC_RDC_PLAIN_TOKEN", "secret")
	model := `
nxos:
  templates:
    - {name: snmp, type: file, file: snmp.yaml.tftpl}
  devices:
    - {name: LEAF1, templates: [snmp]}
`
	resp := runRenderDeviceConfigs(t, []string{model}, "", "snmp.yaml.tftpl", "snmp:\n  community: !env TF_ACC_RDC_PLAIN_TOKEN\n")
	result, ok := resp.Result.Value().(types.Object)
	if !ok {
		t.Fatalf("result: got %T, want an object", resp.Result.Value())
	}
	community := func(output string) any {
		native, err := convertDynamicToNative(result.Attributes()[output].(types.Dynamic))
		if err != nil {
			t.Fatal(err)
		}
		device := getSliceVal(getMapVal(native.(map[string]any), "nxos"), "devices")[0].(map[string]any)
		return getMapVal(getMapVal(device, "configuration"), "snmp")["community"]
	}
	if got := community("raw"); got != "!env TF_ACC_RDC_PLAIN_TOKEN" {
		t.Errorf("raw: got %v, want the tag", got)
	}
	if got := community("resolved"); got != "secret" {
		t.Errorf("resolved: got %v, want the value of the variable", got)
	}
}

// A plain model with an !env tag in a configuration keeps the tag in the raw
// output and resolves it in the resolved output, as the full path does.
func TestRenderDeviceConfigsFunction_PlainModelWithTags(t *testing.T) {
	t.Setenv("TF_ACC_RDC_PLAIN_COMMUNITY", "secret")
	model := `
nxos:
  devices:
    - name: LEAF1
      configuration:
        snmp: {community: !env TF_ACC_RDC_PLAIN_COMMUNITY}
`
	for name, yamlStrings := range map[string][]string{
		"plain path": {model},
		"full path":  {model, unusedInterfaceGroup},
	} {
		t.Run(name, func(t *testing.T) {
			resp := runRenderDeviceConfigs(t, yamlStrings, "defaults: {}\n")
			result, ok := resp.Result.Value().(types.Object)
			if !ok {
				t.Fatalf("result: got %T, want an object", resp.Result.Value())
			}
			community := func(output string) any {
				native, err := convertDynamicToNative(result.Attributes()[output].(types.Dynamic))
				if err != nil {
					t.Fatal(err)
				}
				device := getSliceVal(getMapVal(native.(map[string]any), "nxos"), "devices")[0].(map[string]any)
				return getMapVal(getMapVal(device, "configuration"), "snmp")["community"]
			}
			if got := community("raw"); got != "!env TF_ACC_RDC_PLAIN_COMMUNITY" {
				t.Errorf("raw: got %v, want the tag", got)
			}
			if got := community("resolved"); got != "secret" {
				t.Errorf("resolved: got %v, want the value of the variable", got)
			}
		})
	}
}
