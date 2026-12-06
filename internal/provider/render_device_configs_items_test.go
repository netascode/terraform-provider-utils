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
	"encoding/json"
	"reflect"
	"testing"
)

// itemsModel has template instances with and without items, items narrowed by
// devices and by device groups (defined and only referenced by devices), an
// item with empty devices (not narrowed), items: null and items: [], a template
// with default variables and templates without instances. The dump template
// renders ITEMS as JSON on spine1.
const itemsModel = `
nxos:
  templates:
    - name: network
      type: cli
      content: "-"
      variables:
        dhcp_servers: []
    - name: vrf
      type: cli
      content: "-"
    - name: endpoint
      type: cli
      content: "-"
    - name: dump
      type: cli
      content: "${jsonencode(ITEMS)}"
  device_groups:
    - name: LEAF
    - name: BORDER
      devices: [border1]
  devices:
    - name: leaf1
      device_groups: [LEAF, VPC]
    - name: border1
    - name: leaf2
      device_groups: [LEAF]
    - name: spine1
      templates: [dump]
  template_instances:
    - name: NETWORKS
      template: network
      device_groups: [BORDER, LEAF]
      variables:
        vrf: PROD
        opts: {a: 1, b: 2}
      items:
        - name: WEB
          variables: {name: WEB, vlan_id: 101, opts: {b: 3}}
        - devices: [leaf2]
          variables: {name: APP, vlan_id: 102}
        - name: EDGE
          device_groups: [BORDER]
          variables: {name: EDGE, vlan_id: 103}
        - name: VPC_ONLY
          device_groups: [VPC]
          variables: {name: VPC_ONLY, vlan_id: 104}
        - name: ALL
          devices: []
          variables: {name: ALL, vlan_id: 105}
    - name: SINGLE
      template: vrf
      devices: [border1, leaf1]
      variables: {name: PROD}
    - name: NULL_ITEMS
      template: vrf
      device_groups: [LEAF]
      items:
    - name: EMPTY
      template: endpoint
      devices: [leaf1]
      items: []
`

const itemsModelWant = `{
  "network": [
    {"instance": "NETWORKS", "name": "WEB", "index": 0,
     "variables": {"vrf": "PROD", "opts": {"a": 1, "b": 3}, "name": "WEB", "vlan_id": 101},
     "devices": ["leaf1", "border1", "leaf2"]},
    {"instance": "NETWORKS", "name": null, "index": 1,
     "variables": {"vrf": "PROD", "opts": {"a": 1, "b": 2}, "name": "APP", "vlan_id": 102},
     "devices": ["leaf2"]},
    {"instance": "NETWORKS", "name": "EDGE", "index": 2,
     "variables": {"vrf": "PROD", "opts": {"a": 1, "b": 2}, "name": "EDGE", "vlan_id": 103},
     "devices": ["border1"]},
    {"instance": "NETWORKS", "name": "VPC_ONLY", "index": 3,
     "variables": {"vrf": "PROD", "opts": {"a": 1, "b": 2}, "name": "VPC_ONLY", "vlan_id": 104},
     "devices": ["leaf1"]},
    {"instance": "NETWORKS", "name": "ALL", "index": 4,
     "variables": {"vrf": "PROD", "opts": {"a": 1, "b": 2}, "name": "ALL", "vlan_id": 105},
     "devices": ["leaf1", "border1", "leaf2"]}
  ],
  "vrf": [
    {"instance": "SINGLE", "name": null, "index": null, "variables": {"name": "PROD"}, "devices": ["leaf1", "border1"]},
    {"instance": "NULL_ITEMS", "name": null, "index": null, "variables": {}, "devices": ["leaf1", "leaf2"]}
  ],
  "endpoint": [],
  "dump": []
}`

// renderedItems returns ITEMS as rendered by the dump template on spine1.
func renderedItems(t *testing.T, result map[string]any) any {
	t.Helper()
	var got any
	if err := json.Unmarshal([]byte(renderedCli(t, result, "spine1", "dump")), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func assertJSONEqual(t *testing.T, got any, want string) {
	t.Helper()
	var w any
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, w) {
		g, _ := json.MarshalIndent(got, "", "  ")
		t.Errorf("got\n%s\nwant\n%s", g, want)
	}
}

// ITEMS has the items of the template instances per template, in instance and
// item order, with the merged instance and item variables (without template
// defaults) and the devices each item renders on, also devices not managed.
func TestRenderDeviceConfigs_ItemsVariable(t *testing.T) {
	result := mustRenderDeviceConfigs(t, itemsModel)
	assertJSONEqual(t, renderedItems(t, result), itemsModelWant)

	// Only spine1 managed: ITEMS still lists the unmanaged devices
	result, err := renderDeviceConfigs(mustYamlModel(t, itemsModel), nil, []string{"spine1"}, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	assertJSONEqual(t, renderedItems(t, result), itemsModelWant)
}

// The devices of an item are the devices it renders on.
func TestRenderDeviceConfigs_ItemsDevicesMatchRendering(t *testing.T) {
	model := mustYamlModel(t, itemsModel)
	model["nxos"].(map[string]any)["templates"].([]any)[0].(map[string]any)["content"] = "${name}"
	result, err := renderDeviceConfigs(model, nil, nil, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range renderedItems(t, result).(map[string]any)["network"].([]any) {
		im := item.(map[string]any)
		on := map[string]bool{}
		for _, d := range im["devices"].([]any) {
			on[d.(string)] = true
		}
		name := im["variables"].(map[string]any)["name"].(string)
		for _, device := range []string{"leaf1", "border1", "leaf2", "spine1"} {
			rendered := false
			for _, content := range renderedCliContents(t, result, device) {
				if content == name {
					rendered = true
				}
			}
			if rendered != on[device] {
				t.Errorf("network %s: rendered on %s = %v, in ITEMS devices = %v", name, device, rendered, on[device])
			}
		}
	}
}

// !env tags in instance and item variables are resolved in ITEMS if tags are
// resolved, like in DEVICES.
func TestRenderDeviceConfigs_ItemsEnvTags(t *testing.T) {
	t.Setenv("NAC_TEST_ITEMS_TOKEN", "secret")
	model := `
nxos:
  templates:
    - name: t
      type: cli
      content: "-"
    - name: dump
      type: cli
      content: "${ITEMS.t[0].variables.token}"
  devices:
    - name: spine1
      templates: [dump]
  template_instances:
    - name: i
      template: t
      devices: [spine1]
      variables:
        token: "!env NAC_TEST_ITEMS_TOKEN"
`
	for _, tc := range []struct {
		resolve bool
		want    string
	}{{false, "!env NAC_TEST_ITEMS_TOKEN"}, {true, "secret"}} {
		result, err := renderDeviceConfigs(mustYamlModel(t, model), nil, nil, nil, nil, tc.resolve)
		if err != nil {
			t.Fatal(err)
		}
		if got := renderedCli(t, result, "spine1", "dump"); got != tc.want {
			t.Errorf("resolve %v: got %q, want %q", tc.resolve, got, tc.want)
		}
	}
}

// ITEMS is available in configuration values, model templates and template
// instances, a user variable named ITEMS takes precedence and a set directive
// can bind it.
func TestRenderDeviceConfigs_ItemsAvailability(t *testing.T) {
	result := mustRenderDeviceConfigs(t, `
nxos:
  templates:
    - name: network
      type: model
      configuration:
        interfaces:
          ethernets:
            - id: "${name}"
              description: "n=${length([for n in ITEMS.network : n if contains(n.devices, DEVICE.name)])}"
    - name: shadowed
      type: cli
      content: "${ITEMS}"
    - name: set
      type: cli
      content: "%{ set nets = ITEMS.network }${length(nets)}%{ set ITEMS = \"x\" }${ITEMS}"
  devices:
    - name: leaf1
      templates: [set]
    - name: leaf2
      templates: [shadowed]
      variables:
        ITEMS: custom
    - name: spine1
      configuration:
        system:
          location: '${join(",", [for n in ITEMS.network : n.variables.name])}'
  template_instances:
    - name: NETWORKS
      template: network
      devices: [leaf1]
      items:
        - variables: {name: WEB}
        - variables: {name: APP}
          devices: [leaf1]
`)
	if got := renderedEthernets(t, result, "leaf1"); !reflect.DeepEqual(got, map[string]string{"WEB": "n=2", "APP": "n=2"}) {
		t.Errorf("template instance: got %v", got)
	}
	if got := renderedLocation(t, result, "spine1"); got != "WEB,APP" {
		t.Errorf("configuration value: got %q", got)
	}
	if got := renderedCli(t, result, "leaf2", "shadowed"); got != "custom" {
		t.Errorf("user variable: got %q", got)
	}
	if got := renderedCli(t, result, "leaf1", "set"); got != "2x" {
		t.Errorf("set directive: got %q", got)
	}
}

// A template with a variable_schema may use ITEMS without declaring it, and
// cannot declare it.
func TestRenderDeviceConfigs_ItemsVariableSchema(t *testing.T) {
	model := `
nxos:
  templates:
    - name: network
      type: cli
      variable_schema:
        name: str()
      content: "${name}"
    - name: endpoint
      type: cli
      variable_schema:
        vlan: str()
      content: "${[for n in ITEMS.network : n.variables.name if n.variables.name == vlan][0]}"
  devices:
    - name: leaf1
  template_instances:
    - name: NETWORKS
      template: network
      devices: [leaf1]
      items:
        - variables: {name: WEB}
    - name: ENDPOINTS
      template: endpoint
      devices: [leaf1]
      variables: {vlan: WEB}
`
	result := mustRenderDeviceConfigs(t, model)
	if got := renderedCli(t, result, "leaf1", "endpoint/instance/ENDPOINTS"); got != "WEB" {
		t.Errorf("got %q", got)
	}

	m := mustYamlModel(t, model)
	m["nxos"].(map[string]any)["templates"].([]any)[1].(map[string]any)["variable_schema"].(map[string]any)["ITEMS"] = "any()"
	_, err := renderDeviceConfigs(m, nil, nil, nil, nil, false)
	assertErrorContains(t, err, `"ITEMS" is a built-in variable and cannot be declared`)
}

// An endpoint template resolves networks by name with ITEMS and fails for a
// network that is not available on the device, as the nac-nxos-terraform
// example templates do.
func TestRenderDeviceConfigs_ItemsLookup(t *testing.T) {
	model := mustYamlModel(t, `
nxos:
  templates:
    - name: network
      type: file
      file: templates/network.yaml.tftpl
    - name: endpoint
      type: file
      file: templates/endpoint.yaml.tftpl
  device_groups:
    - name: LEAF
  devices:
    - name: leaf1
      device_groups: [LEAF]
    - name: leaf2
      device_groups: [LEAF]
  template_instances:
    - name: NETWORKS
      template: network
      device_groups: [LEAF]
      items:
        - name: WEB
          variables: {name: WEB, vlan_id: 101}
        - name: APP
          device_groups: [LEAF]
          devices: [leaf2]
          variables: {name: APP, vlan_id: 102}
        - name: DB
          devices: [leaf2]
          variables: {name: DB, vlan_id: 103}
    - name: ENDPOINTS
      template: endpoint
      devices: [leaf1]
      items:
        - variables: {port: "1/1", vlans: [WEB, APP]}
`)
	fileTemplates := map[string]string{
		"templates/network.yaml.tftpl": "vlan:\n  vlans:\n    - id: ${vlan_id}\n",
		"templates/endpoint.yaml.tftpl": `%{ set ids = [for v in vlans : [for n in ITEMS.network : contains(n.devices, DEVICE.name) ? n.variables.vlan_id : fail("network ${v} is not available on ${DEVICE.name}") if n.variables.name == v][0]] ~}
interfaces:
  ethernets:
    - id: "${port}"
      description: "${join(",", ids)}"
`,
	}
	result, err := renderDeviceConfigs(model, fileTemplates, nil, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := renderedEthernets(t, result, "leaf1")["1/1"]; got != "101,102" {
		t.Errorf("got %q, want %q", got, "101,102")
	}

	items := getSliceVal(getSliceVal(model["nxos"].(map[string]any), "template_instances")[1].(map[string]any), "items")
	items[0].(map[string]any)["variables"].(map[string]any)["vlans"] = []any{"WEB", "DB"}
	_, err = renderDeviceConfigs(model, fileTemplates, nil, nil, nil, false)
	assertErrorContains(t, err, "network DB is not available on leaf1")
}

// ITEMS is converted once per render, shared by all devices, and not at all
// without templates.
func TestRenderDeviceConfigs_ItemsVariableConvertedOnce(t *testing.T) {
	rctx := renderAll(t, mustYamlModel(t, itemsModel))
	if rctx.itemsCtyConversions != 1 {
		t.Errorf("ITEMS converted %d times, want 1", rctx.itemsCtyConversions)
	}

	rctx = renderAll(t, mustYamlModel(t, `
nxos:
  devices:
    - name: leaf1
      configuration:
        system:
          location: fixed
`))
	if rctx.itemsCtyConversions != 0 {
		t.Errorf("ITEMS converted %d times without any template, want 0", rctx.itemsCtyConversions)
	}
}

// Item variables that are a different kind of value than the instance
// variables of the same name are reported when the instances are parsed, also
// for items not rendered on any device and without templates using ITEMS.
func TestRenderDeviceConfigs_ItemsVariableConflict(t *testing.T) {
	_, err := renderDeviceConfigs(mustYamlModel(t, `
nxos:
  templates:
    - name: t
      type: cli
      content: "-"
  device_groups:
    - name: EMPTY
  devices:
    - name: leaf1
  template_instances:
    - name: i
      template: t
      devices: [leaf1]
      variables:
        opts: {a: 1}
      items:
        - name: unrendered
          device_groups: [EMPTY]
          variables:
            opts: [1]
`), nil, nil, nil, nil, false)
	assertErrorContains(t, err, `template_instances[i].items[name=unrendered]: variables: conflicting types for variable "opts" (map vs list)`)
}

// ITEMS has the variables converted by the variable schema of the template, as
// the template sees them (also resolved !env tags), item names are strings and
// expressions in variable values are not evaluated.
func TestRenderDeviceConfigs_ItemsSchemaConversion(t *testing.T) {
	t.Setenv("NAC_TEST_ITEMS_VLAN", "102")
	model := `
nxos:
  templates:
    - name: network
      type: cli
      variable_schema:
        vlan_id: int()
        gateway: bool(required=False)
        desc: str(required=False)
      content: "vlan ${vlan_id}"
    - name: dump
      type: cli
      content: '${join(",", [for n in ITEMS.network : "${n.name}:${jsonencode(n.variables.vlan_id)}:${jsonencode(try(n.variables.gateway, null))}:${strlen(try(n.variables.desc, ""))}"])}'
    - name: lookup
      type: cli
      content: '${join(",", [for n in ITEMS.network : n.name if contains([101, 102], n.variables.vlan_id)])}'
  devices:
    - name: leaf1
      templates: [dump, lookup]
  template_instances:
    - name: NETWORKS
      template: network
      devices: [leaf1]
      variables:
        gateway: "true"
      items:
        - name: 1001
          variables: {vlan_id: "101", desc: "VLAN_${vlan_id}"}
        - name: ENV
          variables: {vlan_id: "!env NAC_TEST_ITEMS_VLAN"}
`
	for _, tc := range []struct {
		resolve      bool
		dump, lookup string
	}{
		// desc is the unevaluated VLAN_${vlan_id} (15 characters), not VLAN_101
		{false, `1001:101:true:15,ENV:"!env NAC_TEST_ITEMS_VLAN":true:0`, "1001"},
		{true, `1001:101:true:15,ENV:102:true:0`, "1001,ENV"},
	} {
		result, err := renderDeviceConfigs(mustYamlModel(t, model), nil, nil, nil, nil, tc.resolve)
		if err != nil {
			t.Fatal(err)
		}
		if got := renderedCli(t, result, "leaf1", "dump"); got != tc.dump {
			t.Errorf("resolve %v: dump = %q, want %q", tc.resolve, got, tc.dump)
		}
		if got := renderedCli(t, result, "leaf1", "lookup"); got != tc.lookup {
			t.Errorf("resolve %v: lookup = %q, want %q", tc.resolve, got, tc.lookup)
		}
	}
}
