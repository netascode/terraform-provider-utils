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
	"strings"
	"testing"
)

// renderedSystem returns the system attribute of a rendered device configuration.
func renderedSystem(t *testing.T, result map[string]any, device, attr string) string {
	t.Helper()
	return getStringVal(getMapVal(getMapVal(renderedDevice(t, result, device), "configuration"), "system"), attr, "")
}

// renderedCli returns the content of a rendered CLI template of a device.
func renderedCli(t *testing.T, result map[string]any, device, name string) string {
	t.Helper()
	for _, c := range getSliceVal(renderedDevice(t, result, device), "cli_templates") {
		if m := toMapStringAny(c); getStringVal(m, "name", "") == name {
			return getStringVal(m, "content", "")
		}
	}
	t.Fatalf("device %q: cli template %q not found", device, name)
	return ""
}

func mustRenderDeviceConfigs(t *testing.T, model string) map[string]any {
	t.Helper()
	result, err := renderDeviceConfigs(mustYamlModel(t, model), nil, nil, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func renderDeviceConfigsError(t *testing.T, model string) error {
	t.Helper()
	_, err := renderDeviceConfigs(mustYamlModel(t, model), nil, nil, nil, nil, false)
	if err == nil {
		t.Fatal("expected an error")
	}
	return err
}

// Variables are deep merged across global, device groups and the device: maps
// are merged key by key, lists are replaced and null replaces a value. DEVICE
// and DEVICES hold the same merged variables.
func TestRenderDeviceConfigs_VariablesDeepMerged(t *testing.T) {
	result := mustRenderDeviceConfigs(t, `
nxos:
  templates:
    - name: t
      type: model
      configuration:
        system:
          location: ${jsonencode(syslog)}
          contact: ${jsonencode(servers)}
          hostname: ${jsonencode(DEVICE.variables.syslog)}
  global:
    templates: [t]
    variables:
      syslog: {server: 10.0.0.1, port: 514, vrf: management}
      servers: [a, b]
  device_groups:
    - name: DC2
      variables:
        syslog: {server: 10.2.0.1}
        servers: [c]
  devices:
    - name: leaf1
      device_groups: [DC2]
      variables:
        syslog: {vrf: null}
    - name: leaf2
`)
	if got, want := renderedSystem(t, result, "leaf1", "location"), `{"port":514,"server":"10.2.0.1","vrf":null}`; got != want {
		t.Errorf("leaf1 syslog = %s, want %s", got, want)
	}
	if got, want := renderedSystem(t, result, "leaf1", "hostname"), `{"port":514,"server":"10.2.0.1","vrf":null}`; got != want {
		t.Errorf("leaf1 DEVICE.variables.syslog = %s, want %s", got, want)
	}
	if got, want := renderedSystem(t, result, "leaf1", "contact"), `["c"]`; got != want {
		t.Errorf("leaf1 servers = %s, want %s", got, want)
	}
	if got, want := renderedSystem(t, result, "leaf2", "location"), `{"port":514,"server":"10.0.0.1","vrf":"management"}`; got != want {
		t.Errorf("leaf2 syslog = %s, want %s", got, want)
	}
}

// A variable that is a different kind of value (map, list or scalar) on two
// levels is an error naming the variable and the level.
func TestRenderDeviceConfigs_VariablesShapeConflict(t *testing.T) {
	err := renderDeviceConfigsError(t, `
nxos:
  global:
    variables:
      syslog: {server: 10.0.0.1}
  device_groups:
    - name: G
      variables:
        servers: [a]
  devices:
    - name: leaf1
      device_groups: [G]
      variables:
        syslog: 10.0.0.2
        servers: {a: 1}
`)
	for _, want := range []string{"device leaf1", "device variables", `variable "servers" (list vs map)`, `variable "syslog" (map vs scalar)`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

// Device group templates see the group's own variables deep merged on top of
// the device variables, template instances their instance and item variables.
func TestRenderDeviceConfigs_GroupAndInstanceVariablesDeepMerged(t *testing.T) {
	result := mustRenderDeviceConfigs(t, `
nxos:
  templates:
    - name: t
      type: model
      configuration:
        system: {location: "${jsonencode(s)}"}
    - name: cli
      type: cli
      content: "${jsonencode(s)}"
  device_groups:
    - name: G
      templates: [cli]
      variables: {s: {b: 2}}
  devices:
    - name: leaf1
      device_groups: [G]
      variables: {s: {a: 1, b: 1}}
  template_instances:
    - name: I
      template: t
      devices: [leaf1]
      variables: {s: {c: 3}}
      items:
        - variables: {s: {d: 4}}
`)
	if got, want := renderedCli(t, result, "leaf1", "cli/G"), `{"a":1,"b":2}`; got != want {
		t.Errorf("group template s = %s, want %s", got, want)
	}
	if got, want := renderedSystem(t, result, "leaf1", "location"), `{"a":1,"b":1,"c":3,"d":4}`; got != want {
		t.Errorf("instance s = %s, want %s", got, want)
	}
}

// The variables of a template are its default variables, below every other
// level and only visible to the template itself, not to other templates, DEVICE
// or DEVICES.
func TestRenderDeviceConfigs_TemplateDefaults(t *testing.T) {
	result := mustRenderDeviceConfigs(t, `
nxos:
  templates:
    - name: syslog
      type: model
      variables:
        syslog: {port: 514, vrf: management}
        level: 5
      configuration:
        system: {location: "${jsonencode(syslog)}", contact: "L${level}"}
    - name: other
      type: cli
      content: '${try(level, "none")}-${jsonencode(DEVICE.variables)}'
  global:
    templates: [syslog, other]
    variables:
      syslog: {server: 10.0.0.1}
  devices:
    - name: leaf1
      variables:
        level: 3
    - name: leaf2
    - name: leaf3
      variables:
        syslog: {vrf: default}
`)
	for _, tc := range []struct{ device, location, contact, other string }{
		{"leaf1", `{"port":514,"server":"10.0.0.1","vrf":"management"}`, "L3", `3-{"level":3,"syslog":{"server":"10.0.0.1"}}`},
		{"leaf2", `{"port":514,"server":"10.0.0.1","vrf":"management"}`, "L5", `none-{"syslog":{"server":"10.0.0.1"}}`},
		{"leaf3", `{"port":514,"server":"10.0.0.1","vrf":"default"}`, "L5", `none-{"syslog":{"server":"10.0.0.1","vrf":"default"}}`},
	} {
		if got := renderedSystem(t, result, tc.device, "location"); got != tc.location {
			t.Errorf("%s syslog = %s, want %s", tc.device, got, tc.location)
		}
		if got := renderedSystem(t, result, tc.device, "contact"); got != tc.contact {
			t.Errorf("%s level = %s, want %s", tc.device, got, tc.contact)
		}
		if got := renderedCli(t, result, tc.device, "other"); got != tc.other {
			t.Errorf("%s other template = %s, want %s", tc.device, got, tc.other)
		}
	}
}

// Templates of device groups and template instances see the default variables
// of their template below the device, group, instance and item variables.
func TestRenderDeviceConfigs_TemplateDefaultsGroupsAndInstances(t *testing.T) {
	result := mustRenderDeviceConfigs(t, `
nxos:
  templates:
    - name: vlan
      type: model
      variables: {name_prefix: L2, opts: {a: 1, b: 1}}
      configuration:
        system: {location: "${name_prefix}-${id}-${jsonencode(opts)}"}
  device_groups:
    - name: G
      templates: [vlan]
      variables: {id: 0, opts: {b: 2}}
  devices:
    - name: leaf1
      device_groups: [G]
    - name: leaf2
  template_instances:
    - name: I
      template: vlan
      devices: [leaf2]
      variables: {id: 10}
      items:
        - variables: {opts: {c: 3}}
`)
	if got, want := renderedSystem(t, result, "leaf1", "location"), `L2-0-{"a":1,"b":2}`; got != want {
		t.Errorf("group template = %s, want %s", got, want)
	}
	if got, want := renderedSystem(t, result, "leaf2", "location"), `L2-10-{"a":1,"b":1,"c":3}`; got != want {
		t.Errorf("template instance = %s, want %s", got, want)
	}
}

// Template defaults are merged below the merged variables of the levels: a
// global null that the device replaces with a map does not unset the default,
// while a null that is the merged value does.
func TestRenderDeviceConfigs_TemplateDefaultsMergeOrder(t *testing.T) {
	result := mustRenderDeviceConfigs(t, `
nxos:
  templates:
    - name: t
      type: model
      variables: {s: {port: 514}}
      configuration:
        system: {location: "${jsonencode(s)}"}
  global:
    templates: [t]
    variables: {s: null}
  devices:
    - name: leaf1
      variables: {s: {server: x}}
    - name: leaf2
`)
	if got, want := renderedSystem(t, result, "leaf1", "location"), `{"port":514,"server":"x"}`; got != want {
		t.Errorf("leaf1 s = %s, want %s", got, want)
	}
	if got, want := renderedSystem(t, result, "leaf2", "location"), `null`; got != want {
		t.Errorf("leaf2 s = %s, want %s", got, want)
	}
}

// Template defaults that are a different kind of value than a variable of a
// level, and template variables that are not a map, are errors.
func TestRenderDeviceConfigs_TemplateDefaultsErrors(t *testing.T) {
	err := renderDeviceConfigsError(t, `
nxos:
  templates:
    - name: t
      type: model
      variables: {s: {port: 514}}
      configuration:
        system: {location: "${jsonencode(s)}"}
  global:
    templates: [t]
    variables: {s: [a]}
  devices:
    - name: leaf1
`)
	for _, want := range []string{"global model templates", `template "t" defaults vs variables`, `variable "s" (map vs list)`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}

	err = renderDeviceConfigsError(t, `
nxos:
  templates:
    - name: t
      type: model
      variables: {s: {port: 514}}
      configuration:
        system: {location: "${jsonencode(s)}"}
  global:
    templates: [t]
  devices:
    - name: leaf1
      variables: {s: x}
`)
	for _, want := range []string{"device leaf1", `template "t" defaults vs variables`, `variable "s" (map vs scalar)`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}

	err = renderDeviceConfigsError(t, `
nxos:
  templates:
    - name: t
      type: model
      variables: [a]
      configuration:
        system: {location: x}
  global:
    templates: [t]
  devices:
    - name: leaf1
`)
	if want := `template "t": 'variables' must be a map`; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not contain %q", err, want)
	}
}

// The merged global and device group variables are cached by set of device
// groups, not merged per device.
func TestRenderDeviceConfigs_VariablesCachedByGroupSet(t *testing.T) {
	rctx := renderAll(t, mustYamlModel(t, `
nxos:
  templates:
    - name: t
      type: model
      variables: {s: {port: 514}}
      configuration:
        system: {location: "${jsonencode(s)}-${length(DEVICES)}"}
  global:
    templates: [t]
    variables: {s: {server: x}}
  device_groups:
    - name: G
      variables: {s: {vrf: y}}
  devices:
    - name: leaf1
      device_groups: [G]
    - name: leaf2
      device_groups: [G]
    - name: leaf3
      device_groups: [G]
    - name: spine1
`))
	// For {G} and no device groups
	if got := len(rctx.groupSetVars); got != 2 {
		t.Errorf("%d cached variable sets, want 2", got)
	}
}

// The variable merge cases shared with nac-validate, which keeps an identical
// copy of testdata/variable_merge.yaml (tests/unit/fixtures): the levels are
// deep merged in order, and the template defaults below the result.
func TestMergeVariables_SharedFixtures(t *testing.T) {
	content, err := os.ReadFile("testdata/variable_merge.yaml")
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
			merged := map[string]any{}
			var mergeErr error
			for _, level := range getSliceVal(tc, "levels") {
				if merged, mergeErr = mergeVariables(merged, toMapStringAny(level)); mergeErr != nil {
					break
				}
			}
			if mergeErr == nil {
				merged, mergeErr = mergeVariables(getMapVal(tc, "defaults"), merged)
			}
			if conflicts := getStringSlice(tc, "conflicts"); conflicts != nil {
				want := "conflicting types for " + strings.Join(conflicts, ", ")
				if mergeErr == nil || mergeErr.Error() != want {
					t.Fatalf("error %v, want %q", mergeErr, want)
				}
				return
			}
			if mergeErr != nil {
				t.Fatal(mergeErr)
			}
			if want := getMapVal(tc, "expected"); !reflect.DeepEqual(merged, want) {
				t.Errorf("got %#v, want %#v", merged, want)
			}
		})
	}
}
