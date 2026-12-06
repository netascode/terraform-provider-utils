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
	"reflect"
	"strings"
	"testing"
)

// Lookups of other template instances, as in the nac-nxos-terraform example:
// an endpoint resolves its networks by name to VLAN IDs, if the network is
// available on the device, and a network renders only on devices with an
// endpoint using it. The global templates rebuild the items from
// GLOBAL.template_instances and re-implement the targeting of the renderer,
// the items templates use ITEMS.

// lookupItemsGlobal builds the items of the instances of a template from
// GLOBAL.template_instances.
func lookupItemsGlobal(template string) string {
	return `flatten([for i in GLOBAL.template_instances : [for it in concat([for x in [0] : {} if try(i.items, null) == null], try([for it in i.items : it], [])) : { vars = merge(try(i.variables, {}), try(it.variables, {})), instance = i.name, item_devices = try(it.devices, null), item_groups = try(it.device_groups, null) }] if i.template == "` + template + `"])`
}

// lookupOnDeviceGlobal is the targeting check of an item built by lookupItemsGlobal.
const lookupOnDeviceGlobal = `(contains(DEVICE.template_instances, n.instance) && ((n.item_devices == null && n.item_groups == null) || try(contains(n.item_devices, DEVICE.name), false) || anytrue(try([for g in n.item_groups : contains(DEVICE.device_groups, g)], []))))`

var lookupTemplatesGlobal = map[string]string{
	"templates/network.yaml.tftpl": `%{ set nets = ` + lookupItemsGlobal("network") + ` ~}
%{ set endpoints = ` + lookupItemsGlobal("endpoint") + ` ~}
%{ if length([for n in nets : n if n.vars.name == name]) > 1 ~}
${fail("network ${name} is not unique")}
%{ endif ~}
%{ if anytrue([for n in endpoints : contains(n.vars.vlans, name) && ` + lookupOnDeviceGlobal + `]) ~}
vlan:
  vlans:
    - id: ${vlan_id}
%{ endif ~}
`,
	"templates/endpoint.yaml.tftpl": `%{ set nets = ` + lookupItemsGlobal("network") + ` ~}
interfaces:
  ethernets:
    - id: "${port}"
      description: "${join(",", [for v in vlans : [for n in nets : ` + lookupOnDeviceGlobal + ` ? tostring(n.vars.vlan_id) : fail("network ${v} is not available") if n.vars.name == v][0]])}"
`,
}

var lookupTemplatesItems = map[string]string{
	"templates/network.yaml.tftpl": `%{ if length([for n in ITEMS.network : n if n.variables.name == name]) > 1 ~}
${fail("network ${name} is not unique")}
%{ endif ~}
%{ if anytrue([for n in ITEMS.endpoint : contains(n.variables.vlans, name) && contains(n.devices, DEVICE.name)]) ~}
vlan:
  vlans:
    - id: ${vlan_id}
%{ endif ~}
`,
	"templates/endpoint.yaml.tftpl": `interfaces:
  ethernets:
    - id: "${port}"
      description: "${join(",", [for v in vlans : [for n in ITEMS.network : contains(n.devices, DEVICE.name) ? tostring(n.variables.vlan_id) : fail("network ${v} is not available") if n.variables.name == v][0]])}"
`,
}

// lookupModel has leaves leafs, a network instance with networks items for all
// leafs, the last tenth of them narrowed to the first leaf, and an endpoint
// instance per leaf with endpoints items, each using two networks.
func lookupModel(tb testing.TB, leaves, networks, endpoints int) map[string]any {
	tb.Helper()
	var sb strings.Builder
	sb.WriteString(`nxos:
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
`)
	for l := 1; l <= leaves; l++ {
		fmt.Fprintf(&sb, "    - name: leaf%d\n      device_groups: [LEAF]\n", l)
	}
	sb.WriteString("  template_instances:\n    - name: NETWORKS\n      template: network\n      device_groups: [LEAF]\n      items:\n")
	narrowed := networks - networks/10
	for n := 0; n < networks; n++ {
		fmt.Fprintf(&sb, "        - name: NET%d\n          variables: {name: NET%d, vlan_id: %d}\n", n, n, 100+n)
		if n >= narrowed {
			sb.WriteString("          devices: [leaf1]\n")
		}
	}
	for l := 1; l <= leaves; l++ {
		fmt.Fprintf(&sb, "    - name: ENDPOINTS_LEAF%d\n      template: endpoint\n      devices: [leaf%d]\n      items:\n", l, l)
		for e := 0; e < endpoints; e++ {
			// Networks narrowed to leaf1 are only used on leaf1
			pool := narrowed
			if l == 1 {
				pool = networks
			}
			fmt.Fprintf(&sb, "        - variables: {port: \"1/%d\", vlans: [NET%d, NET%d]}\n", e+1, (e*7+l)%pool, (e*13+3*l)%pool)
		}
	}
	return mustYamlModel(tb, sb.String())
}

// The global and the items templates render the same configurations.
func TestRenderDeviceConfigs_ItemsLookupsMatchGlobalLookups(t *testing.T) {
	model := lookupModel(t, 4, 40, 10)
	global, err := renderDeviceConfigs(model, lookupTemplatesGlobal, nil, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	items, err := renderDeviceConfigs(model, lookupTemplatesItems, nil, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(global, items) {
		t.Errorf("global and items templates render different configurations")
	}
	if len(getSliceVal(getMapVal(getMapVal(renderedDevice(t, items, "leaf1"), "configuration"), "vlan"), "vlans")) == 0 {
		t.Errorf("no VLANs rendered on leaf1")
	}
}

func BenchmarkRenderDeviceConfigs_InstanceLookups(b *testing.B) {
	model := lookupModel(b, 6, 60, 8)
	for _, bc := range []struct {
		name      string
		templates map[string]string
	}{{"global", lookupTemplatesGlobal}, {"items", lookupTemplatesItems}} {
		b.Run(bc.name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				if _, err := renderDeviceConfigs(model, bc.templates, nil, nil, nil, false); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
