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
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/tfversion"
)

// --- Go unit tests for the rendering pipeline ---

func mustYamlModel(tb testing.TB, s string) map[string]any {
	tb.Helper()
	decoded, err := yamlDecode(s)
	if err != nil {
		tb.Fatalf("decoding YAML: %v", err)
	}
	m, ok := orderedMapToPlainMap(decoded).(map[string]any)
	if !ok {
		tb.Fatalf("model is not a map")
	}
	return m
}

func firstNetwork(t *testing.T, result map[string]any) map[string]any {
	t.Helper()
	meraki := getMapVal(result, "meraki")
	domain := toMapStringAny(getSliceVal(meraki, "domains")[0])
	org := toMapStringAny(getSliceVal(domain, "organizations")[0])
	return toMapStringAny(getSliceVal(org, "networks")[0])
}

func TestRenderMerakiModel_NetworkModelTemplate(t *testing.T) {
	model := mustYamlModel(t, `
meraki:
  templates:
    networks:
      - name: base
        type: model
        configuration:
          time_zone: Europe/Berlin
          notes: "Site ${site_id}"
          vlan_id: "${vlan}"
          tags: "${tags}"
          product_types: [appliance]
      - name: override
        type: model
        configuration:
          time_zone: UTC
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [base, override]
              variables:
                site_id: 42
                vlan: 10
                tags: [a, b]
              notes: Own notes
`)
	result, err := renderMerakiModel(model, nil, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := getMapVal(result, "meraki")["templates"]; ok {
		t.Errorf("templates section should not be included in result")
	}
	net := firstNetwork(t, result)
	if got := net["time_zone"]; got != "UTC" {
		t.Errorf("time_zone: later template should win, got %v", got)
	}
	if got := net["notes"]; got != "Own notes" {
		t.Errorf("notes: network config should win, got %v", got)
	}
	if got := net["vlan_id"]; got != int64(10) {
		t.Errorf("vlan_id: expected typed int64 10, got %#v", got)
	}
	if got := net["tags"]; !reflect.DeepEqual(got, []any{"a", "b"}) {
		t.Errorf("tags: expected list, got %#v", got)
	}
	if got := net["name"]; got != "Net1" {
		t.Errorf("name: got %v", got)
	}
	if !reflect.DeepEqual(getStringSlice(net, "templates"), []string{"base", "override"}) {
		t.Errorf("templates attribute of network should be preserved")
	}
}

func TestRenderMerakiModel_FileTemplate(t *testing.T) {
	model := mustYamlModel(t, `
meraki:
  templates:
    networks:
      - name: vlans
        type: file
        file: ./templates/vlans.yaml.tftpl
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [vlans]
              variables:
                vlans: [10, 20]
`)
	fileTemplates := map[string]string{
		"templates/vlans.yaml.tftpl": "appliance:\n  vlans:\n%{ for v in vlans ~}\n    - vlan_id: ${v}\n      name: VLAN${v}\n%{ endfor ~}\n",
	}
	result, err := renderMerakiModel(model, fileTemplates, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	net := firstNetwork(t, result)
	vlans := getSliceVal(getMapVal(net, "appliance"), "vlans")
	if len(vlans) != 2 {
		t.Fatalf("expected 2 vlans, got %#v", vlans)
	}
	if got := toMapStringAny(vlans[1])["name"]; got != "VLAN20" {
		t.Errorf("expected VLAN20, got %v", got)
	}
}

func TestRenderMerakiModel_DeviceTemplates(t *testing.T) {
	model := mustYamlModel(t, `
meraki:
  templates:
    networks:
      - name: net
        type: model
        variables:
          floor: "0"
        configuration:
          devices:
            - name: from-template
              templates: [dev]
    devices:
      - name: dev
        type: model
        variables:
          floor: "1"
        configuration:
          address: "${address}"
          notes: "floor ${floor}"
          tags: ["${role}"]
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [net]
              variables:
                address: Network Street 1
                role: network-role
              devices:
                - name: own
                  templates: [dev]
                  variables:
                    role: device-role
                  tags: [own]
`)
	result, err := renderMerakiModel(model, nil, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	net := firstNetwork(t, result)
	devices := getSliceVal(net, "devices")
	if len(devices) != 2 {
		t.Fatalf("expected 2 devices, got %#v", devices)
	}
	byName := map[string]map[string]any{}
	for _, d := range devices {
		dm := toMapStringAny(d)
		byName[getStringVal(dm, "name", "")] = dm
	}

	own := byName["own"]
	if got := own["address"]; got != "Network Street 1" {
		t.Errorf("own.address: expected network variable, got %v", got)
	}
	if got := own["notes"]; got != "floor 1" {
		t.Errorf("own.notes: expected device template default (above the network template default), got %v", got)
	}
	if got := own["tags"]; !reflect.DeepEqual(got, []any{"device-role", "own"}) {
		t.Errorf("own.tags: expected device variable to win and lists merged, got %#v", got)
	}

	tmpl := byName["from-template"]
	if tmpl == nil {
		t.Fatalf("device added by network template missing")
	}
	if got := tmpl["tags"]; !reflect.DeepEqual(got, []any{"network-role"}) {
		t.Errorf("from-template.tags: expected network variable, got %#v", got)
	}
}

func TestRenderMerakiModel_ConfigNotTemplated(t *testing.T) {
	model := mustYamlModel(t, `
meraki:
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              notes: "literal ${foo}"
              devices:
                - name: dev1
                  notes: "literal ${bar}"
`)
	result, err := renderMerakiModel(model, nil, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	net := firstNetwork(t, result)
	if got := net["notes"]; got != "literal ${foo}" {
		t.Errorf("network notes should be untouched, got %v", got)
	}
	dev := toMapStringAny(getSliceVal(net, "devices")[0])
	if got := dev["notes"]; got != "literal ${bar}" {
		t.Errorf("device notes should be untouched, got %v", got)
	}
}

func TestRenderMerakiModel_InputNotModified(t *testing.T) {
	model := mustYamlModel(t, `
meraki:
  templates:
    networks:
      - name: base
        type: model
        configuration:
          settings:
            local_status_page_enabled: true
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [base]
              settings:
                remote_status_page_enabled: false
            - name: Net2
              templates: [base]
`)
	if _, err := renderMerakiModel(model, nil, false); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	result, err := renderMerakiModel(model, nil, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	org := toMapStringAny(getSliceVal(toMapStringAny(getSliceVal(getMapVal(result, "meraki"), "domains")[0]), "organizations")[0])
	net2 := toMapStringAny(getSliceVal(org, "networks")[1])
	if _, ok := getMapVal(net2, "settings")["remote_status_page_enabled"]; ok {
		t.Errorf("settings of Net1 leaked into Net2: %#v", net2["settings"])
	}
	input := toMapStringAny(getSliceVal(toMapStringAny(getSliceVal(toMapStringAny(getSliceVal(getMapVal(model, "meraki"), "domains")[0]), "organizations")[0]), "networks")[0])
	if _, ok := getMapVal(input, "settings")["local_status_page_enabled"]; ok {
		t.Errorf("input model was modified")
	}
}

func TestRenderMerakiModel_Errors(t *testing.T) {
	cases := map[string]struct {
		model string
		want  string
	}{
		"missing template": {
			model: `
meraki:
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [missing]
`,
			want: `domain "EMEA": organization "Org1": network "Net1": template "missing" not found`,
		},
		"missing file": {
			model: `
meraki:
  templates:
    networks:
      - name: t
        type: file
        file: missing.yaml
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [t]
`,
			want: `file template "t" (path "missing.yaml") not found`,
		},
		"missing device template": {
			model: `
meraki:
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              devices:
                - serial: Q2XX-XXXX-XXXX
                  templates: [missing]
`,
			want: `device "Q2XX-XXXX-XXXX": template "missing" not found`,
		},
		"invalid type": {
			model: `
meraki:
  templates:
    devices:
      - name: t
        type: cli
`,
			want: `device templates: template "t" has unsupported type "cli"`,
		},
		"undefined variable": {
			model: `
meraki:
  templates:
    networks:
      - name: t
        type: model
        configuration:
          notes: "${undefined}"
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [t]
`,
			want: `rendering model template "t"`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := renderMerakiModel(mustYamlModel(t, tc.model), nil, false)
			if err == nil {
				t.Fatalf("expected error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("expected error containing %q, got %q", tc.want, err.Error())
			}
		})
	}
}

func TestRenderMerakiModel_ModelTemplateDirectives(t *testing.T) {
	model := mustYamlModel(t, `
meraki:
  templates:
    networks:
      - name: t
        type: model
        configuration:
          notes: "%{ if flag }on%{ else }off%{ endif }"
          escaped: "$${literal} %%{ literal }"
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [t]
              variables:
                flag: true
`)
	result, err := renderMerakiModel(model, nil, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	net := firstNetwork(t, result)
	if got := net["notes"]; got != "on" {
		t.Errorf("expected directive to be rendered, got %v", got)
	}
	if got := net["escaped"]; got != "${literal} %{ literal }" {
		t.Errorf("expected escapes to be unescaped, got %v", got)
	}
}

func TestRenderMerakiModel_DuplicateTemplateFirstWins(t *testing.T) {
	model := mustYamlModel(t, `
meraki:
  templates:
    networks:
      - name: t
        type: model
        configuration:
          notes: first
      - name: t
        type: file
        file: second.yaml
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [t]
`)
	result, err := renderMerakiModel(model, nil, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := firstNetwork(t, result)["notes"]; got != "first" {
		t.Errorf("expected first template definition to win, got %v", got)
	}
}

func TestRenderMerakiModel_EmptyModel(t *testing.T) {
	result, err := renderMerakiModel(map[string]any{}, nil, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !reflect.DeepEqual(result, map[string]any{"meraki": map[string]any{}}) {
		t.Errorf("unexpected result: %#v", result)
	}
}

// --- Terraform function tests ---

func TestRenderMerakiModelFunction_Basic(t *testing.T) {
	t.Setenv("TF_ACC_MERAKI_PSK", "secret123")
	resource.UnitTest(t, resource.TestCase{
		TerraformVersionChecks: []tfversion.TerraformVersionCheck{
			tfversion.SkipBelow(tfversion.Version1_8_0),
		},
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: testAccRenderMerakiModel_basic(),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckOutput("time_zone", "Europe/Berlin"),
					resource.TestCheckOutput("notes", "Site 7"),
					resource.TestCheckOutput("vlan_id", "100"),
					resource.TestCheckOutput("file_name", "Guest-7"),
					resource.TestCheckOutput("device_address", "Main Street 1"),
					resource.TestCheckOutput("device_notes", "AP floor 3"),
					resource.TestCheckOutput("psk_raw", "!env TF_ACC_MERAKI_PSK"),
					resource.TestCheckOutput("psk_resolved", "secret123"),
					resource.TestCheckOutput("auth_raw", "Bearer !env TF_ACC_MERAKI_PSK"),
					resource.TestCheckOutput("auth_resolved", "Bearer secret123"),
					resource.TestCheckOutput("auth_pure_raw", "!env TF_ACC_MERAKI_PSK"),
					resource.TestCheckOutput("auth_pure_resolved", "secret123"),
					resource.TestCheckOutput("default_time_zone", "UTC"),
					resource.TestCheckOutput("default_user", "user-value"),
					resource.TestCheckOutput("has_templates", "false"),
					resource.TestCheckOutput("has_defaults", "false"),
				),
			},
		},
	})
}

func testAccRenderMerakiModel_basic() string {
	return `
	locals {
		yaml = <<-EOT
		defaults:
		  meraki:
		    domains:
		      organizations:
		        networks:
		          user_default: user-value
		meraki:
		  templates:
		    networks:
		      - name: base
		        type: model
		        configuration:
		          time_zone: Europe/Berlin
		          notes: "Site $${site_id}"
		          auth: "Bearer $${token}"
		          auth_pure: "$${token}"
		          appliance:
		            vlans:
		              - vlan_id: "$${vlan}"
		      - name: wireless
		        type: file
		        file: templates/wireless.yaml
		    devices:
		      - name: ap
		        type: model
		        configuration:
		          address: "$${address}"
		          notes: "AP floor $${floor}"
		  domains:
		    - name: EMEA
		      organizations:
		        - name: Org1
		          networks:
		            - name: Net1
		              templates: [base, wireless]
		              variables:
		                site_id: 7
		                vlan: 100
		                address: Main Street 1
		                token: !env TF_ACC_MERAKI_PSK
		              wireless:
		                ssids:
		                  - name: Corp
		                    psk: !env TF_ACC_MERAKI_PSK
		              devices:
		                - name: ap1
		                  templates: [ap]
		                  variables:
		                    floor: 3
		EOT

		file_templates = {
			"templates/wireless.yaml" = "wireless:\n  ssids:\n    - name: Guest-$${site_id}\n"
		}

		defaults = <<-EOT
		defaults:
		  meraki:
		    domains:
		      organizations:
		        networks:
		          time_zone: UTC
		          user_default: module-value
		EOT

		result   = provider::utils::render_meraki_model([local.yaml], {}, local.defaults, local.file_templates)
		raw      = local.result.raw.meraki.domains[0].organizations[0].networks[0]
		resolved = local.result.resolved.meraki.domains[0].organizations[0].networks[0]
		ssids    = { for s in local.resolved.wireless.ssids : s.name => s }
		raw_ssids = { for s in local.raw.wireless.ssids : s.name => s }
	}

	output "time_zone" {
		value = local.resolved.time_zone
	}
	output "notes" {
		value = local.resolved.notes
	}
	output "vlan_id" {
		value = tostring(local.resolved.appliance.vlans[0].vlan_id)
	}
	output "file_name" {
		value = local.ssids["Guest-7"].name
	}
	output "device_address" {
		value = local.resolved.devices[0].address
	}
	output "device_notes" {
		value = local.resolved.devices[0].notes
	}
	output "psk_raw" {
		value = local.raw_ssids["Corp"].psk
	}
	output "psk_resolved" {
		value = local.ssids["Corp"].psk
	}
	output "auth_raw" {
		value = local.raw.auth
	}
	output "auth_resolved" {
		value = local.resolved.auth
	}
	output "auth_pure_raw" {
		value = local.raw.auth_pure
	}
	output "auth_pure_resolved" {
		value = local.resolved.auth_pure
	}
	output "default_time_zone" {
		value = local.result.defaults.meraki.domains.organizations.networks.time_zone
	}
	output "default_user" {
		value = local.result.defaults.meraki.domains.organizations.networks.user_default
	}
	output "has_templates" {
		value = tostring(can(local.result.resolved.meraki.templates))
	}
	output "has_defaults" {
		value = tostring(can(local.result.resolved.defaults))
	}
	`
}

func TestRenderMerakiModelFunction_HclModel(t *testing.T) {
	resource.UnitTest(t, resource.TestCase{
		TerraformVersionChecks: []tfversion.TerraformVersionCheck{
			tfversion.SkipBelow(tfversion.Version1_8_0),
		},
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: `
				locals {
					model = {
						meraki = {
							templates = {
								networks = [{
									name = "t"
									type = "model"
									configuration = {
										notes = "$${greeting} world"
									}
								}]
							}
							domains = [{
								name = "EMEA"
								organizations = [{
									name = "Org1"
									networks = [{
										name      = "Net1"
										templates = ["t"]
										variables = { greeting = "hello" }
									}]
								}]
							}]
						}
					}
					result = provider::utils::render_meraki_model([], local.model, "", {})
				}

				output "notes" {
					value = local.result.resolved.meraki.domains[0].organizations[0].networks[0].notes
				}
				`,
				Check: resource.TestCheckOutput("notes", "hello world"),
			},
		},
	})
}

func TestRenderMerakiModelFunction_MissingTemplate(t *testing.T) {
	resource.UnitTest(t, resource.TestCase{
		TerraformVersionChecks: []tfversion.TerraformVersionCheck{
			tfversion.SkipBelow(tfversion.Version1_8_0),
		},
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: `
				locals {
					yaml = <<-EOT
					meraki:
					  domains:
					    - name: EMEA
					      organizations:
					        - name: Org1
					          networks:
					            - name: Net1
					              templates: [missing]
					EOT
					result = provider::utils::render_meraki_model([local.yaml], {}, "", {})
				}

				output "result" {
					value = local.result.resolved
				}
				`,
				ExpectError: regexp.MustCompile(`template\s+"missing"\s+not\s+found`),
			},
		},
	})
}

// Deep merged variables through the Terraform function, with YAML input decoded
// into ordered maps (unlike the Go unit tests, which use plain maps).
func TestRenderMerakiModelFunction_DeepMergedVariables(t *testing.T) {
	resource.UnitTest(t, resource.TestCase{
		TerraformVersionChecks: []tfversion.TerraformVersionCheck{
			tfversion.SkipBelow(tfversion.Version1_8_0),
		},
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: `
				locals {
					yaml = <<-EOT
					meraki:
					  templates:
					    networks:
					      - name: wireless
					        type: model
					        variables:
					          wireless:
					            corp_ssid: Data
					            guest:
					              ssid: Guest
					              bw_down: 0
					            radius: [10.0.0.1, 10.0.0.2]
					        configuration:
					          notes: '$${wireless.corp_ssid}/$${wireless.guest.ssid}/$${wireless.guest.bw_down}/$${join(",", wireless.radius)}'
					      - name: branch
					        type: model
					        templates: [wireless]
					        variables:
					          wireless:
					            guest:
					              bw_down: 5000
					  domains:
					    - name: EMEA
					      organizations:
					        - name: Org1
					          networks:
					            - name: Net1
					              templates: [branch]
					              variables:
					                wireless:
					                  guest:
					                    ssid: Guest-1
					                  radius: [10.9.9.9]
					EOT
					result = provider::utils::render_meraki_model([local.yaml], {}, "", {})
					network = local.result.resolved.meraki.domains[0].organizations[0].networks[0]
				}

				output "notes" {
					value = local.network.notes
				}
				output "guest_ssid" {
					value = local.network.variables.wireless.guest.ssid
				}
				output "has_corp_ssid" {
					value = tostring(can(local.network.variables.wireless.corp_ssid))
				}
				`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckOutput("notes", "Data/Guest-1/5000/10.9.9.9"),
					resource.TestCheckOutput("guest_ssid", "Guest-1"),
					// Template defaults are not part of the rendered variables
					resource.TestCheckOutput("has_corp_ssid", "false"),
				),
			},
		},
	})
}

func TestRenderMerakiModelFunction_VariableKindConflict(t *testing.T) {
	resource.UnitTest(t, resource.TestCase{
		TerraformVersionChecks: []tfversion.TerraformVersionCheck{
			tfversion.SkipBelow(tfversion.Version1_8_0),
		},
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: `
				locals {
					yaml = <<-EOT
					meraki:
					  templates:
					    networks:
					      - name: wireless
					        type: model
					        variables:
					          wireless:
					            guest:
					              ssid: Guest
					        configuration:
					          notes: "$${wireless.guest.ssid}"
					  domains:
					    - name: EMEA
					      organizations:
					        - name: Org1
					          networks:
					            - name: Net1
					              templates: [wireless]
					              variables:
					                wireless:
					                  guest: Guest-1
					EOT
					result = provider::utils::render_meraki_model([local.yaml], {}, "", {})
				}

				output "result" {
					value = local.result.resolved
				}
				`,
				ExpectError: regexp.MustCompile(`variable\s+"wireless.guest"\s+\(map\s+vs\s+scalar\)`),
			},
		},
	})
}

// --- Template inheritance and default variables ---

func TestRenderMerakiModel_TemplateInheritance(t *testing.T) {
	model := mustYamlModel(t, `
meraki:
  templates:
    networks:
      - name: base
        type: model
        configuration:
          time_zone: UTC
          notes: "base ${site}"
          product_types: [appliance]
      - name: branch
        type: model
        templates: [base]
        configuration:
          time_zone: Europe/Rome
          product_types: [switch]
      - name: small-branch
        type: model
        templates: [branch]
        configuration:
          product_types: [wireless]
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [small-branch]
              variables:
                site: rome
`)
	result, err := renderMerakiModel(model, nil, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	net := firstNetwork(t, result)
	if got := net["notes"]; got != "base rome" {
		t.Errorf("notes: expected inherited from grandparent, got %v", got)
	}
	if got := net["time_zone"]; got != "Europe/Rome" {
		t.Errorf("time_zone: child should override parent, got %v", got)
	}
	if got := net["product_types"]; !reflect.DeepEqual(got, []any{"appliance", "switch", "wireless"}) {
		t.Errorf("product_types: expected lists merged in chain order, got %#v", got)
	}
	if got := getStringSlice(net, "templates"); !reflect.DeepEqual(got, []string{"small-branch"}) {
		t.Errorf("templates: expected network's own list to be preserved, got %#v", got)
	}
}

func TestMerakiTemplateSet_Expand(t *testing.T) {
	set, err := indexMerakiTemplates(getSliceVal(getMapVal(getMapVal(mustYamlModel(t, `
meraki:
  templates:
    networks:
      - {name: base, type: model}
      - {name: other, type: model}
      - {name: a, type: model, templates: [base]}
      - {name: b, type: model, templates: [other, base]}
      - {name: c, type: model, templates: [a, b]}
`), "meraki"), "templates"), "networks"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	cases := []struct {
		names []string
		want  []string
	}{
		{[]string{"a"}, []string{"base", "a"}},
		// b applies base after other (base wins), also when combined with a
		{[]string{"b"}, []string{"other", "base", "b"}},
		{[]string{"a", "b"}, []string{"other", "base", "a", "b"}},
		{[]string{"b", "a"}, []string{"other", "base", "b", "a"}},
		{[]string{"c"}, []string{"other", "base", "a", "b", "c"}},
		{[]string{"base", "a"}, []string{"base", "a"}},
		{[]string{"base", "base"}, []string{"base"}},
		{[]string{"a", "a", "b"}, []string{"other", "base", "a", "b"}},
	}
	for _, tc := range cases {
		got, err := set.expand(tc.names)
		if err != nil {
			t.Fatalf("expand(%v): unexpected error: %v", tc.names, err)
		}
		if !reflect.DeepEqual(got.templates, tc.want) {
			t.Errorf("expand(%v) = %v, want %v", tc.names, got.templates, tc.want)
		}
	}

	// Memoized by the referenced template names
	first, _ := set.expand([]string{"a", "b"})
	second, _ := set.expand([]string{"a", "b"})
	if first != second {
		t.Errorf("expand: expected memoized result")
	}
}

func TestMerakiTemplateSet_ExpandPreservesParentOrder(t *testing.T) {
	// b lists its parents as [q, p], so that p overrides q. The order must be
	// kept when b is inherited together with a template that also inherits p.
	set, err := indexMerakiTemplates(getSliceVal(getMapVal(getMapVal(mustYamlModel(t, `
meraki:
  templates:
    networks:
      - {name: p, type: model}
      - {name: q, type: model}
      - {name: a, type: model, templates: [p]}
      - {name: b, type: model, templates: [q, p]}
      - {name: c, type: model, templates: [a, b]}
`), "meraki"), "templates"), "networks"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for names, want := range map[string][]string{
		"b": {"q", "p", "b"},
		"c": {"q", "p", "a", "b", "c"},
	} {
		got, err := set.expand([]string{names})
		if err != nil {
			t.Fatalf("expand(%s): unexpected error: %v", names, err)
		}
		if !reflect.DeepEqual(got.templates, want) {
			t.Errorf("expand(%s) = %v, want %v", names, got.templates, want)
		}
	}
}

func TestRenderMerakiModel_TemplateDefaultVariables(t *testing.T) {
	model := mustYamlModel(t, `
meraki:
  templates:
    networks:
      - name: base
        type: model
        variables:
          syslog_port: 514
          site: base-site
          servers: [1.1.1.1]
        configuration:
          notes: "${site}:${syslog_port}:${servers[0]}:${role}"
      - name: branch
        type: model
        templates: [base]
        variables:
          site: branch-site
          role: branch
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Defaults
              templates: [branch]
            - name: Overridden
              templates: [branch]
              variables:
                site: own-site
                syslog_port: 1514
`)
	result, err := renderMerakiModel(model, nil, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	org := toMapStringAny(getSliceVal(toMapStringAny(getSliceVal(getMapVal(result, "meraki"), "domains")[0]), "organizations")[0])
	networks := getSliceVal(org, "networks")
	defaults := toMapStringAny(networks[0])
	if got := defaults["notes"]; got != "branch-site:514:1.1.1.1:branch" {
		t.Errorf("Defaults.notes: expected child defaults to override parent defaults, got %v", got)
	}
	// Template defaults are not part of the rendered variables
	if v, ok := defaults["variables"]; ok {
		t.Errorf("Defaults.variables: expected none, got %#v", v)
	}
	overridden := toMapStringAny(networks[1])
	if got := overridden["notes"]; got != "own-site:1514:1.1.1.1:branch" {
		t.Errorf("Overridden.notes: expected network variables to win, got %v", got)
	}
	if got, want := getMapVal(overridden, "variables"), map[string]any{"site": "own-site", "syslog_port": 1514}; !reflect.DeepEqual(got, want) {
		t.Errorf("Overridden.variables: expected network variables only, got %#v", got)
	}
}

func TestRenderMerakiModel_DeviceTemplateInheritanceAndDefaults(t *testing.T) {
	model := mustYamlModel(t, `
meraki:
  templates:
    networks:
      - name: net
        type: model
        variables:
          floor: "1"
          role: network-default
    devices:
      - name: dev-base
        type: model
        variables:
          role: device-default
          rack: r0
          floor: "0"
        configuration:
          notes: "${role}/${rack}/${floor}"
      - name: ap
        type: model
        templates: [dev-base]
        variables:
          rack: r1
        configuration:
          tags: [ap]
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [net]
              devices:
                - name: d1
                  templates: [ap]
                - name: d2
                  templates: [ap]
                  variables:
                    rack: r9
            - name: Net2
              templates: [net]
              variables:
                rack: network-rack
              devices:
                - name: d3
                  templates: [ap]
`)
	result, err := renderMerakiModel(model, nil, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	net := firstNetwork(t, result)
	if v, ok := net["variables"]; ok {
		t.Errorf("network variables: expected none (template defaults are not rendered), got %#v", v)
	}
	devices := getSliceVal(net, "devices")
	d1 := toMapStringAny(devices[0])
	// Device templates see the defaults of their family (the child ap
	// overrides rack of its parent dev-base, also where dev-base uses it),
	// above the network template defaults
	if got := d1["notes"]; got != "device-default/r1/0" {
		t.Errorf("d1.notes: got %v", got)
	}
	if got := d1["tags"]; !reflect.DeepEqual(got, []any{"ap"}) {
		t.Errorf("d1.tags: got %#v", got)
	}
	if v, ok := d1["variables"]; ok {
		t.Errorf("d1.variables: expected none, got %#v", v)
	}
	d2 := toMapStringAny(devices[1])
	if got := d2["notes"]; got != "device-default/r9/0" {
		t.Errorf("d2.notes: expected device variable to win, got %v", got)
	}

	// The network's own variables override device template defaults
	org := toMapStringAny(getSliceVal(toMapStringAny(getSliceVal(getMapVal(result, "meraki"), "domains")[0]), "organizations")[0])
	net2 := toMapStringAny(getSliceVal(org, "networks")[1])
	d3 := toMapStringAny(getSliceVal(net2, "devices")[0])
	if got := d3["notes"]; got != "device-default/network-rack/0" {
		t.Errorf("d3.notes: expected network variable to override device template default, got %v", got)
	}
	if v, ok := d3["variables"]; ok {
		t.Errorf("d3.variables: expected none, got %#v", v)
	}
	if got, want := getMapVal(net2, "variables"), map[string]any{"rack": "network-rack"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Net2.variables: got %#v, want %#v", got, want)
	}
}

func TestRenderMerakiModel_DeepMergedVariables(t *testing.T) {
	model := mustYamlModel(t, `
meraki:
  templates:
    networks:
      - name: wireless
        type: model
        variables:
          wireless:
            corp_ssid: Data
            guest:
              ssid: Guest
              bw_down: 0
            radius: [10.0.0.1, 10.0.0.2]
        configuration:
          notes: '${wireless.corp_ssid}/${wireless.guest.ssid}/${wireless.guest.bw_down}/${join(",", wireless.radius)}'
      - name: branch
        type: model
        templates: [wireless]
        variables:
          wireless:
            guest:
              bw_down: 5000
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Defaults
              templates: [branch]
            - name: Overridden
              templates: [branch]
              variables:
                wireless:
                  guest:
                    ssid: Guest-2
                  radius: [10.9.9.9]
`)
	result, err := renderMerakiModel(model, nil, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	org := toMapStringAny(getSliceVal(toMapStringAny(getSliceVal(getMapVal(result, "meraki"), "domains")[0]), "organizations")[0])
	networks := getSliceVal(org, "networks")

	// Template defaults are deep merged in application order
	defaults := toMapStringAny(networks[0])
	if got := defaults["notes"]; got != "Data/Guest/5000/10.0.0.1,10.0.0.2" {
		t.Errorf("Defaults.notes: expected child map default merged into parent default, got %v", got)
	}

	// Network variables are deep merged onto the template defaults; lists are replaced
	overridden := toMapStringAny(networks[1])
	if got := overridden["notes"]; got != "Data/Guest-2/5000/10.9.9.9" {
		t.Errorf("Overridden.notes: expected single map keys overridden and list replaced, got %v", got)
	}
	// The rendered variables are the network's own, without template defaults
	wantVars := map[string]any{"wireless": map[string]any{
		"guest":  map[string]any{"ssid": "Guest-2"},
		"radius": []any{"10.9.9.9"},
	}}
	if got := getMapVal(overridden, "variables"); !reflect.DeepEqual(got, wantVars) {
		t.Errorf("Overridden.variables: got %#v, want %#v", got, wantVars)
	}

	// The template definitions must not be modified by merging
	tmpl := toMapStringAny(getSliceVal(getMapVal(getMapVal(model, "meraki"), "templates"), "networks")[0])
	guest := getMapVal(getMapVal(getMapVal(tmpl, "variables"), "wireless"), "guest")
	if !reflect.DeepEqual(guest, map[string]any{"ssid": "Guest", "bw_down": 0}) {
		t.Errorf("template variables modified by merging: %#v", guest)
	}
}

// Templates combined by a common child see each other's defaults (they belong
// to the same family), templates applied independently do not.
func TestRenderMerakiModel_SiblingTemplateDefaults(t *testing.T) {
	model := mustYamlModel(t, `
meraki:
  templates:
    networks:
      - name: addressing
        type: model
        variables:
          addressing:
            prefix: '${format("10.%d", site)}'
      - name: inventory
        type: model
        variables:
          gateway: ${addressing.prefix}.0.1
        configuration:
          notes: ${gateway}
      - name: branch
        type: model
        templates: [addressing, inventory]
      - name: standalone
        type: model
        configuration:
          time_zone: '${try(addressing.prefix, "none")}'
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [branch, standalone]
              variables:
                site: 21
`)
	result, err := renderMerakiModel(model, nil, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	net := firstNetwork(t, result)
	if got := net["notes"]; got != "10.21.0.1" {
		t.Errorf("notes: expected the sibling's default, got %v", got)
	}
	if got := net["time_zone"]; got != "none" {
		t.Errorf("time_zone: expected an independently applied template not to see it, got %v", got)
	}
}

// Device templates see the defaults of the network's templates, below their
// own defaults and the network and device variables.
func TestRenderMerakiModel_DeviceTemplatesSeeNetworkTemplateDefaults(t *testing.T) {
	model := mustYamlModel(t, `
meraki:
  templates:
    networks:
      - name: setup
        type: model
        variables:
          network:
            tags: [ubac]
          floor: network-template
          rack: network-template
          room: network-template
    devices:
      - name: base
        type: model
        variables:
          rack: device-template
          room: device-template
        configuration:
          tags: ${network.tags}
          notes: ${floor}/${rack}/${room}
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [setup]
              variables:
                room: network
              devices:
                - name: d1
                  templates: [base]
`)
	result, err := renderMerakiModel(model, nil, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	d1 := toMapStringAny(getSliceVal(firstNetwork(t, result), "devices")[0])
	if got := d1["tags"]; !reflect.DeepEqual(got, []any{"ubac"}) {
		t.Errorf("tags: expected the network template default, got %#v", got)
	}
	if got := d1["notes"]; got != "network-template/device-template/network" {
		t.Errorf("notes: got %v", got)
	}

	// Conflicting defaults name the templates
	model = mustYamlModel(t, `
meraki:
  templates:
    networks:
      - name: setup
        type: model
        variables:
          floor: [1]
    devices:
      - name: base
        type: model
        variables:
          floor: {a: 1}
        configuration:
          notes: x
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [setup]
              devices:
                - name: d1
                  templates: [base]
`)
	_, err = renderMerakiModel(model, nil, false)
	assertErrorContains(t, err, `network template defaults ("setup") vs defaults of device template "base"`)
}

func TestRenderMerakiModel_DeepMergedDeviceVariables(t *testing.T) {
	model := mustYamlModel(t, `
meraki:
  templates:
    networks:
      - name: net
        type: model
        variables:
          switching:
            mtu: 9000
    devices:
      - name: access
        type: model
        variables:
          switching:
            data_vlan: 10
            ap_native_vlan: 511
            mtu: 1500
        configuration:
          notes: "${switching.data_vlan}/${switching.ap_native_vlan}/${switching.mtu}"
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [net]
              variables:
                switching:
                  data_vlan: 20
              devices:
                - name: d1
                  templates: [access]
                - name: d2
                  templates: [access]
                  variables:
                    switching:
                      ap_native_vlan: 1
`)
	result, err := renderMerakiModel(model, nil, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	net := firstNetwork(t, result)
	devices := getSliceVal(net, "devices")
	d1 := toMapStringAny(devices[0])
	// Precedence per key: network template default (mtu 9000) < device template
	// default < network variable < device variable
	if got := d1["notes"]; got != "20/511/1500" {
		t.Errorf("d1.notes: got %v", got)
	}
	d2 := toMapStringAny(devices[1])
	if got := d2["notes"]; got != "20/1/1500" {
		t.Errorf("d2.notes: got %v", got)
	}

	// The rendered network variables deep merged with the rendered device
	// variables are the network and device variables, without template defaults
	if v, ok := d1["variables"]; ok {
		t.Errorf("d1.variables: expected none, got %#v", v)
	}
	for _, tc := range []struct {
		device map[string]any
		want   map[string]any
	}{
		{d1, map[string]any{"data_vlan": 20}},
		{d2, map[string]any{"data_vlan": 20, "ap_native_vlan": 1}},
	} {
		effective := mustMergeMerakiVariables(t, getMapVal(net, "variables"), getMapVal(tc.device, "variables"))
		if got := getMapVal(effective, "switching"); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%v: network + device variables: got %#v, want %#v", tc.device["name"], got, tc.want)
		}
	}
}

func TestRenderMerakiModel_VariableKindConflicts(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "between templates",
			yaml: `
meraki:
  templates:
    networks:
      - {name: a, type: model, variables: {k: {x: 1}}}
      - {name: b, type: model, templates: [a], variables: {k: 5}}
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - {name: Net1, templates: [b]}
`,
			want: `network "Net1": template defaults ("a") vs template defaults of "b": conflicting types for variable "k" (map vs scalar)`,
		},
		{
			name: "template default and network variable",
			yaml: `
meraki:
  templates:
    networks:
      - {name: a, type: model, variables: {servers: [1.1.1.1]}}
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - {name: Net1, templates: [a], variables: {servers: 1.1.1.1}}
`,
			want: `network "Net1": template "a" defaults vs network variables: conflicting types for variable "servers" (list vs scalar)`,
		},
		{
			name: "device template default and device variable",
			yaml: `
meraki:
  templates:
    devices:
      - {name: dev, type: model, variables: {k: 5}, configuration: {notes: "${k.b}"}}
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              devices:
                - {name: d1, templates: [dev], variables: {k: {b: 2}}}
`,
			want: `network "Net1": device "d1": template "dev" defaults vs network variables and device variables: conflicting types for variable "k" (scalar vs map)`,
		},
		{
			name: "network variable and device template default",
			yaml: `
meraki:
  templates:
    devices:
      - {name: dev, type: model, variables: {k: [1]}}
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              variables: {k: 1}
              devices:
                - {name: d1, templates: [dev]}
`,
			want: `network "Net1": device "d1": template "dev" defaults vs network variables and device variables: conflicting types for variable "k" (list vs scalar)`,
		},
		{
			name: "network variable and device variable",
			yaml: `
meraki:
  templates:
    devices:
      - {name: dev, type: model}
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              variables: {k: {a: 1}}
              devices:
                - {name: d1, templates: [dev], variables: {k: [1]}}
`,
			want: `network "Net1": device "d1": network variables vs device variables: conflicting types for variable "k" (map vs list)`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := renderMerakiModel(mustYamlModel(t, tt.yaml), nil, false)
			if err == nil {
				t.Fatalf("expected error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q does not contain %q", err.Error(), tt.want)
			}
		})
	}
}

func TestRenderMerakiModel_EnvTagsInDeepMergedVariables(t *testing.T) {
	t.Setenv("MERAKI_TEST_TOKEN", "secret-token")
	model := mustYamlModel(t, `
meraki:
  templates:
    networks:
      - name: splunk
        type: model
        variables:
          splunk:
            url: https://default.example.com
            token: !env MERAKI_TEST_TOKEN
        configuration:
          notes: "${splunk.url} Bearer ${splunk.token}"
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [splunk]
              variables:
                splunk:
                  url: https://site.example.com
`)
	raw, err := renderMerakiModel(model, nil, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	net := firstNetwork(t, raw)
	if got := net["notes"]; got != "https://site.example.com Bearer !env MERAKI_TEST_TOKEN" {
		t.Errorf("raw notes: got %v", got)
	}
	// The rendered variables are the network's own, without template defaults
	if got := getMapVal(net, "variables"); !reflect.DeepEqual(got, map[string]any{"splunk": map[string]any{"url": "https://site.example.com"}}) {
		t.Errorf("raw variables: got %#v", got)
	}

	resolvedRender, err := renderMerakiModel(model, nil, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resolvedNative, err := resolveYamlTags(resolvedRender)
	if err != nil {
		t.Fatalf("resolving tags: %v", err)
	}
	net = firstNetwork(t, toMapStringAny(resolvedNative))
	if got := net["notes"]; got != "https://site.example.com Bearer secret-token" {
		t.Errorf("resolved notes: got %v", got)
	}
	if got := getMapVal(getMapVal(net, "variables"), "splunk"); !reflect.DeepEqual(got, map[string]any{"url": "https://site.example.com"}) {
		t.Errorf("resolved variables.splunk: got %#v", got)
	}
}

// A device-level null that hides a network-level map cannot be represented in
// the rendered variables (see the function description): this test documents
// the exception, so that a change of it is noticed.
func TestRenderMerakiModel_DeviceNullHidingNetworkMap(t *testing.T) {
	model := mustYamlModel(t, `
meraki:
  templates:
    devices:
      - {name: dev, type: model, configuration: {notes: '${jsonencode(k)}'}}
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              variables: {k: {a: 1}}
              devices:
                - {name: d1, templates: [dev], variables: {k: null}}
`)
	result, err := renderMerakiModel(model, nil, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	net := firstNetwork(t, result)
	d1 := toMapStringAny(getSliceVal(net, "devices")[0])
	// The device variable null hides the network variable map
	if got := d1["notes"]; got != `null` {
		t.Errorf("d1.notes: got %v", got)
	}
	// As null values are removed from the result, the merged rendered
	// variables show the network value instead
	effective := mustMergeMerakiVariables(t, getMapVal(net, "variables"), stripNulls(getMapVal(d1, "variables")).(map[string]any))
	if got, want := getMapVal(effective, "k"), map[string]any{"a": 1}; !reflect.DeepEqual(got, want) {
		t.Errorf("network + device variables: got %#v, want %#v", got, want)
	}
}

func mustMergeMerakiVariables(t *testing.T, base, overlay map[string]any) map[string]any {
	t.Helper()
	merged, err := mergeMerakiVariables(base, overlay)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return merged
}

func TestMergeMerakiVariables(t *testing.T) {
	om := NewOrderedMap(2)
	om.Set("a", 1)
	om.Set("b", map[string]any{"x": 1})
	tests := []struct {
		name          string
		base, overlay map[string]any
		want          map[string]any
	}{
		{"nil base", nil, map[string]any{"a": 1}, map[string]any{"a": 1}},
		{"scalar replaced", map[string]any{"a": 1, "b": 2}, map[string]any{"a": 3}, map[string]any{"a": 3, "b": 2}},
		{"scalar of other type replaced", map[string]any{"a": 1}, map[string]any{"a": "!env A"}, map[string]any{"a": "!env A"}},
		{"list replaced", map[string]any{"a": []any{1, 2}}, map[string]any{"a": []any{3}}, map[string]any{"a": []any{3}}},
		{"empty list replaces", map[string]any{"a": []any{1, 2}}, map[string]any{"a": []any{}}, map[string]any{"a": []any{}}},
		{"nested maps merged", map[string]any{"m": map[string]any{"a": 1, "n": map[string]any{"x": 1, "y": 2}}}, map[string]any{"m": map[string]any{"n": map[string]any{"y": 3}}}, map[string]any{"m": map[string]any{"a": 1, "n": map[string]any{"x": 1, "y": 3}}}},
		{"empty map keeps base", map[string]any{"m": map[string]any{"a": 1}}, map[string]any{"m": map[string]any{}}, map[string]any{"m": map[string]any{"a": 1}}},
		{"null replaces map", map[string]any{"a": map[string]any{"x": 1}}, map[string]any{"a": nil}, map[string]any{"a": nil}},
		{"map replaces null", map[string]any{"a": nil}, map[string]any{"a": map[string]any{"x": 1}}, map[string]any{"a": map[string]any{"x": 1}}},
		{"ordered maps merged", map[string]any{"o": om}, map[string]any{"o": map[string]any{"b": map[string]any{"y": 2}}}, map[string]any{"o": map[string]any{"a": 1, "b": map[string]any{"x": 1, "y": 2}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := mustMergeMerakiVariables(t, tt.base, tt.overlay); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestMergeMerakiVariables_Conflicts(t *testing.T) {
	base := map[string]any{
		"scalar": 1,
		"list":   []any{1},
		"m":      map[string]any{"n": map[string]any{"x": 1}, "ok": 1},
	}
	overlay := map[string]any{
		"scalar": map[string]any{"x": 1},
		"list":   "a",
		"m":      map[string]any{"n": []any{1}, "ok": 2},
	}
	_, err := mergeMerakiVariables(base, overlay)
	if err == nil {
		t.Fatalf("expected error")
	}
	// All conflicts are reported, sorted, with their path and without values
	want := `conflicting types for variable "list" (list vs scalar), variable "m.n" (map vs list), variable "scalar" (scalar vs map)`
	if got := err.Error(); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestRenderMerakiModel_FileTemplateInheritance(t *testing.T) {
	model := mustYamlModel(t, `
meraki:
  templates:
    networks:
      - name: base
        type: model
        configuration:
          time_zone: UTC
      - name: vlans
        type: file
        file: vlans.yaml.tftpl
        templates: [base]
        variables:
          vlans: [10]
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [vlans]
`)
	fileTemplates := map[string]string{
		"vlans.yaml.tftpl": "appliance:\n  vlans:\n%{ for v in vlans ~}\n    - vlan_id: ${v}\n%{ endfor ~}\n",
	}
	result, err := renderMerakiModel(model, fileTemplates, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	net := firstNetwork(t, result)
	if got := net["time_zone"]; got != "UTC" {
		t.Errorf("time_zone: expected inherited from model template, got %v", got)
	}
	if got := getSliceVal(getMapVal(net, "appliance"), "vlans"); len(got) != 1 {
		t.Errorf("vlans: expected rendered with default variable, got %#v", got)
	}
}

func TestRenderMerakiModel_TemplateInheritanceErrors(t *testing.T) {
	network := `
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [a]
`
	cases := map[string]struct {
		model string
		want  string
	}{
		"cycle": {
			model: `
meraki:
  templates:
    networks:
      - {name: a, type: model, templates: [b]}
      - {name: b, type: model, templates: [c]}
      - {name: c, type: model, templates: [a]}
` + network,
			want: `network "Net1": template inheritance cycle: a -> b -> c -> a`,
		},
		"self reference": {
			model: `
meraki:
  templates:
    networks:
      - {name: a, type: model, templates: [a]}
` + network,
			want: `template inheritance cycle: a -> a`,
		},
		"missing parent": {
			model: `
meraki:
  templates:
    networks:
      - {name: a, type: model, templates: [missing]}
` + network,
			want: `network "Net1": template "a": parent template "missing" not found`,
		},
		"parent of other kind": {
			model: `
meraki:
  templates:
    devices:
      - {name: dev, type: model}
    networks:
      - {name: a, type: model, templates: [dev]}
` + network,
			want: `template "a": parent template "dev" not found`,
		},
		"template listed after its child": {
			model: `
meraki:
  templates:
    networks:
      - {name: base, type: model}
      - {name: a, type: model, templates: [base]}
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [a, base]
`,
			want: `network "Net1": inconsistent order of templates "base", "a"`,
		},
		"conflicting parent order": {
			model: `
meraki:
  templates:
    networks:
      - {name: p, type: model}
      - {name: q, type: model}
      - {name: x, type: model, templates: [p, q]}
      - {name: y, type: model, templates: [q, p]}
      - {name: a, type: model, templates: [x, y]}
` + network,
			want: `template "a": inconsistent order of templates`,
		},
		"templates not a list": {
			model: `
meraki:
  templates:
    networks:
      - {name: a, type: model, templates: base}
` + network,
			want: `template "a": 'templates' must be a list of template names`,
		},
		"variables not a map": {
			model: `
meraki:
  templates:
    networks:
      - {name: a, type: model, variables: [x]}
` + network,
			want: `template "a": 'variables' must be a map`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := renderMerakiModel(mustYamlModel(t, tc.model), nil, false)
			if err == nil {
				t.Fatalf("expected error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("expected error containing %q, got %q", tc.want, err.Error())
			}
		})
	}
}

func TestRenderMerakiModel_TemplateAttributesInConfigurationIgnored(t *testing.T) {
	model := mustYamlModel(t, `
meraki:
  templates:
    networks:
      - name: other
        type: model
        configuration:
          notes: from other
      - name: net
        type: model
        variables:
          site: from-variables
        configuration:
          notes: "net ${site}"
          templates: [other]
          variables:
            site: "${undefined}"
      - name: file
        type: file
        file: net.yaml.tftpl
    devices:
      - name: dev
        type: model
        configuration:
          notes: 'dev ${try(site, "none")}'
          templates: [other]
          variables:
            site: ignored
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [net, file]
              devices:
                - name: d1
                  templates: [dev]
`)
	fileTemplates := map[string]string{
		"net.yaml.tftpl": "time_zone: UTC\ntemplates: [other]\nvariables:\n  site: from-file\n",
	}
	result, err := renderMerakiModel(model, fileTemplates, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	net := firstNetwork(t, result)
	if got := net["notes"]; got != "net from-variables" {
		t.Errorf("notes: expected 'other' not to be applied, got %v", got)
	}
	if got := net["time_zone"]; got != "UTC" {
		t.Errorf("time_zone: expected file template to be applied, got %v", got)
	}
	if got := getStringSlice(net, "templates"); !reflect.DeepEqual(got, []string{"net", "file"}) {
		t.Errorf("templates: expected network's own list only, got %#v", got)
	}
	if v, ok := net["variables"]; ok {
		t.Errorf("variables: expected none, got %#v", v)
	}
	d1 := toMapStringAny(getSliceVal(net, "devices")[0])
	// The network template default is visible, the variables within the
	// configuration of the device template are not
	if got := d1["notes"]; got != "dev from-variables" {
		t.Errorf("d1.notes: got %v", got)
	}
	if got := getStringSlice(d1, "templates"); !reflect.DeepEqual(got, []string{"dev"}) {
		t.Errorf("d1.templates: expected device's own list only, got %#v", got)
	}
	if _, ok := d1["variables"]; ok {
		t.Errorf("d1.variables: expected none, got %#v", d1["variables"])
	}

	// The input model must not be modified
	tmpl := toMapStringAny(getSliceVal(getMapVal(getMapVal(model, "meraki"), "templates"), "networks")[1])
	if _, ok := getMapVal(tmpl, "configuration")["templates"]; !ok {
		t.Errorf("configuration of the input model was modified")
	}
}

func TestRenderMerakiModel_UnusedBrokenTemplatesIgnored(t *testing.T) {
	model := mustYamlModel(t, `
meraki:
  templates:
    networks:
      - {name: ok, type: model, configuration: {notes: ok}}
      - {name: missing-parent, type: model, templates: [missing]}
      - {name: bad-variables, type: model, variables: [x]}
    devices:
      - {name: x, type: model, templates: [y]}
      - {name: y, type: model, templates: [x]}
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [ok]
`)
	result, err := renderMerakiModel(model, nil, false)
	if err != nil {
		t.Fatalf("unused templates should not fail the rendering: %v", err)
	}
	if got := firstNetwork(t, result)["notes"]; got != "ok" {
		t.Errorf("notes: got %v", got)
	}
}

func TestRenderMerakiModel_EnvTagsInDefaultVariables(t *testing.T) {
	t.Setenv("MERAKI_TEST_TOKEN", "secret-token")
	model := mustYamlModel(t, `
meraki:
  templates:
    networks:
      - name: net
        type: model
        variables:
          token: !env MERAKI_TEST_TOKEN
        configuration:
          notes: "Bearer ${token}"
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [net]
`)
	// raw: tags are kept, also within strings and in the rendered variables
	raw, err := renderMerakiModel(model, nil, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	net := firstNetwork(t, raw)
	if got := net["notes"]; got != "Bearer !env MERAKI_TEST_TOKEN" {
		t.Errorf("raw notes: got %v", got)
	}
	if v, ok := net["variables"]; ok {
		t.Errorf("raw variables: expected none (template defaults are not rendered), got %#v", v)
	}

	// resolved: tags are resolved within strings; whole-value tags are resolved
	// by resolveYamlTags afterwards
	resolvedRender, err := renderMerakiModel(model, nil, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resolvedNative, err := resolveYamlTags(resolvedRender)
	if err != nil {
		t.Fatalf("resolving tags: %v", err)
	}
	resolved := toMapStringAny(resolvedNative)
	net = firstNetwork(t, resolved)
	if got := net["notes"]; got != "Bearer secret-token" {
		t.Errorf("resolved notes: got %v", got)
	}

	// errors that only occur with resolved values do not reveal them
	failing := mustYamlModel(t, `
meraki:
  templates:
    networks:
      - name: net
        type: model
        variables:
          token: !env MERAKI_TEST_TOKEN
        configuration:
          notes: "${tonumber(token)}"
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [net]
`)
	_, err = renderMerakiModel(failing, nil, true)
	if err == nil {
		t.Fatalf("expected error")
	}
	if msg := resolvedRenderError(err, failing).Error(); strings.Contains(msg, "secret-token") {
		t.Errorf("error reveals the value of the !env tag: %s", msg)
	}
}

// fail is also available in render_meraki_model templates.
func TestRenderMerakiModel_FailFunction(t *testing.T) {
	model := mustYamlModel(t, `
meraki:
  templates:
    networks:
      - name: base
        type: model
        configuration:
          notes: '${site_id > 0 ? "Site ${site_id}" : fail("site_id must be positive, not ${site_id}")}'
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [base]
              variables:
                site_id: 0
`)
	_, err := renderMerakiModel(model, nil, false)
	if err == nil || !strings.Contains(err.Error(), `Call to function "fail" failed: site_id must be positive, not 0`) {
		t.Errorf("error = %v, want fail message", err)
	}
}

// The default variables of a template are visible to its family (the template,
// the templates it inherits from and the templates inheriting from it among the
// applied templates), not to unrelated templates. A parent shared by two
// applied templates sees the defaults of both, the later reference taking
// precedence.
func TestRenderMerakiModel_TemplateDefaultsScopedToFamily(t *testing.T) {
	model := mustYamlModel(t, `
meraki:
  templates:
    networks:
      - name: base
        type: model
        variables: {site: base, base_only: b}
        configuration:
          notes: '${site}/${try(a_only, "-")}/${try(b_only, "-")}'
      - name: a
        type: model
        templates: [base]
        variables: {site: a, a_only: a}
        configuration:
          name_tag: '${site}/${base_only}/${try(b_only, "-")}'
      - name: b
        type: model
        templates: [base]
        variables: {site: b, b_only: b}
        configuration:
          time_zone: '${site}/${base_only}/${try(a_only, "-")}'
      - name: unrelated
        type: model
        configuration:
          product_types: ['${try(site, "-")}']
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [a, b, unrelated]
`)
	result, err := renderMerakiModel(model, nil, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	net := firstNetwork(t, result)
	for key, want := range map[string]any{
		// The shared parent sees the defaults of both children, b (referenced
		// later) taking precedence
		"notes": "b/a/b",
		// The children see their own and the parent's defaults, not those of
		// their sibling
		"name_tag":  "a/b/-",
		"time_zone": "b/b/-",
		// Unrelated templates see no defaults of the others
		"product_types": []any{"-"},
	} {
		if got := net[key]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %#v, want %#v", key, got, want)
		}
	}
}
