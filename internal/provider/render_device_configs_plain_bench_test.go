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
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/function"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// plainDeviceYaml is one fully rendered device, as an abstraction module
// (render_model) hands it over: a complete configuration, no device groups,
// templates, variables or template expressions.
func plainDeviceYaml(i int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "nxos:\n  devices:\n    - name: LEAF%d\n      url: https://10.0.%d.%d\n      configuration:\n", i, i/250, i%250)
	fmt.Fprintf(&b, "        system:\n          hostname: LEAF%d\n          mtu: 9216\n", i)
	b.WriteString("        interfaces:\n          ethernets:\n")
	for p := 1; p <= 48; p++ {
		fmt.Fprintf(&b, "            - id: \"1/%d\"\n              description: port %d\n              mtu: 9216\n              switchport:\n                mode: trunk\n                trunk_allowed_vlans:\n                  ids: [2001, 2002, 2003]\n", p, p)
	}
	b.WriteString("          vlans:\n")
	for v := 2001; v <= 2050; v++ {
		fmt.Fprintf(&b, "            - id: %d\n              vrf: PROD\n              ipv4: {address: 10.%d.%d.1/24}\n              fabric_forwarding_mode: anycast-gateway\n", v, v/256, v%256)
	}
	b.WriteString("        vlan:\n          vlans:\n")
	for v := 2001; v <= 2100; v++ {
		fmt.Fprintf(&b, "            - {id: %d, name: VLAN%d, vn_segment: %d}\n", v, v, 10000+v)
	}
	b.WriteString("        routing:\n          bgp:\n            asn: \"65000\"\n            neighbors:\n")
	for n := 1; n <= 20; n++ {
		fmt.Fprintf(&b, "              - {address: 10.1.0.%d, remote_asn: \"65000\", description: spine %d}\n", n, n)
	}
	return b.String()
}

func plainYamlStrings(devices int) []string {
	strs := make([]string, devices)
	for i := range strs {
		strs[i] = plainDeviceYaml(i)
	}
	return strs
}

// runRenderDeviceConfigs calls the function as Terraform does, with optional
// file templates (path, content, path, content, ...).
func runRenderDeviceConfigs(tb testing.TB, yamlStrings []string, defaultsYaml string, fileTemplates ...string) *function.RunResponse {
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
	empty := types.ListValueMust(types.StringType, nil)
	req := function.RunRequest{Arguments: function.NewArgumentsData([]attr.Value{
		types.ListValueMust(types.StringType, strs),
		types.DynamicNull(),
		types.StringValue(defaultsYaml),
		fileTemplatesValue,
		empty,
		empty,
	})}
	resp := &function.RunResponse{Result: function.NewResultData(types.ObjectUnknown(map[string]attr.Type{
		"raw": types.DynamicType, "resolved": types.DynamicType, "provider_devices": types.DynamicType,
	}))}
	RenderDeviceConfigsFunction{}.Run(context.Background(), req, resp)
	if resp.Error != nil {
		tb.Fatal(resp.Error)
	}
	return resp
}

const plainDefaultsYaml = "defaults:\n  nxos:\n    devices:\n      managed: true\n    templates:\n      stage: post\n      order: 0\n"

// plainConfigDefaultsYaml also has defaults of the device configuration,
// which the plain path applies to a copy of each configuration.
const plainConfigDefaultsYaml = "defaults:\n  nxos:\n    devices:\n      managed: true\n      configuration:\n        interfaces:\n          ethernets:\n            speed: auto\n"

func BenchmarkRenderDeviceConfigs_Plain(b *testing.B) {
	for _, devices := range []int{100, 500} {
		yamlStrings := plainYamlStrings(devices)
		b.Run(fmt.Sprintf("%d-devices", devices), func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				runRenderDeviceConfigs(b, yamlStrings, plainDefaultsYaml)
			}
		})
	}
	yamlStrings := plainYamlStrings(500)
	b.Run("500-devices-config-defaults", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			runRenderDeviceConfigs(b, yamlStrings, plainConfigDefaultsYaml)
		}
	})
}

// BenchmarkRenderDeviceConfigs_PlainPipeline measures the render pipeline
// alone, on the decoded model.
func BenchmarkRenderDeviceConfigs_PlainPipeline(b *testing.B) {
	model, defaults, err := mergeRenderInputs(plainYamlStrings(500), types.DynamicNull(), plainDefaultsYaml)
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		result, err := renderDeviceConfigs(model, nil, nil, nil, defaults, false)
		if err != nil {
			b.Fatal(err)
		}
		_ = stripNulls(result)
	}
}

// BenchmarkRenderDeviceConfigs_PlainDecode measures decoding and merging the
// YAML strings alone.
func BenchmarkRenderDeviceConfigs_PlainDecode(b *testing.B) {
	yamlStrings := plainYamlStrings(500)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := mergeRenderInputs(yamlStrings, types.DynamicNull(), plainDefaultsYaml); err != nil {
			b.Fatal(err)
		}
	}
}
