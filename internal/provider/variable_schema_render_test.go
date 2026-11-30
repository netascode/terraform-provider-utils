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
)

func assertErrorContains(t *testing.T, err error, parts ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, p := range parts {
		if !strings.Contains(err.Error(), p) {
			t.Errorf("error %q does not contain %q", err.Error(), p)
		}
	}
}

// The variables a template sees are checked against its variable schema
// before it is rendered, wherever it is applied, with its default variables.
func TestRenderDeviceConfigs_VariableSchemaRequired(t *testing.T) {
	model := `
nxos:
  templates:
    - name: syslog
      type: model
      variables: {port: 514}
      variable_schema:
        server: ip()
        port: int(min=1, max=65535)
      configuration:
        system:
          hostname: ${server}:${port}
  device_groups:
    - name: leafs
      templates: [syslog]
      variables: {server: 10.0.0.1}
  devices:
    - name: leaf1
      device_groups: [leafs]
    - name: leaf2
      device_groups: [leafs]
      variables: {server: 10.0.0.2, port: 70000}
    - name: spine1
      templates: [syslog]
`
	err := renderDeviceConfigsError(t, model)
	assertErrorContains(t, err,
		"device leaf2",
		`group "leafs" model templates`,
		`template "syslog": variable "port": 70000 is greater than 65535`,
	)

	// Without leaf2, spine1 lacks the server
	model = strings.Replace(model, "      variables: {server: 10.0.0.2, port: 70000}\n", "", 1)
	err = renderDeviceConfigsError(t, model)
	assertErrorContains(t, err,
		"device spine1",
		`template "syslog": variable "server" is required, set it in `+deviceVariablesHint,
	)

	result := mustRenderDeviceConfigs(t, strings.Replace(model, "    - name: spine1\n      templates: [syslog]\n", "    - name: spine1\n", 1))
	if got := renderedSystem(t, result, "leaf1", "hostname"); got != "10.0.0.1:514" {
		t.Errorf("hostname %q", got)
	}
}

// The variables of every device are checked before any template is rendered:
// all problems are reported, each once with the devices it applies to, also
// if a template rendered earlier would fail on the same variables.
func TestRenderDeviceConfigs_VariableSchemaCheckedFirst(t *testing.T) {
	model := `
nxos:
  global:
    templates: [consumer]
  templates:
    - name: consumer
      type: model
      configuration:
        system:
          hostname: '${[for i in GLOBAL.template_instances : tonumber(i.variables.vlan_id) if i.name == "web"][0] < 4095 ? "ok" : fail("bad vlan")}'
    - name: vlan
      type: model
      variable_schema:
        vlan_id: int(min=1, max=4094)
      configuration:
        system:
          description: vlan ${vlan_id}
    - name: mtu
      type: model
      variable_schema:
        mtu: int()
      configuration:
        system:
          mtu: ${mtu}
  devices:
    - name: leaf1
      templates: [mtu]
    - name: leaf2
      templates: [mtu]
    - name: leaf3
      templates: [mtu]
    - name: leaf4
      templates: [mtu]
      variables: {mtu: 9216}
    - name: leaf5
      templates: [mtu]
  template_instances:
    - name: web
      template: vlan
      devices: [leaf4]
      variables: {vlan_id: 5000}
`
	err := renderDeviceConfigsError(t, model)
	assertErrorContains(t, err,
		`devices leaf1, leaf2, leaf3 and 1 more: device model templates: variables do not match the variable_schema:`,
		`template "mtu": variable "mtu" is required`,
		`device leaf4: template instance "web": variables do not match the variable_schema:`,
		`template "vlan": variable "vlan_id": 5000 is greater than 4094`,
	)
	if strings.Contains(err.Error(), "bad vlan") {
		t.Errorf("template rendered before the check: %v", err)
	}
}

// Terraform ends the message of a function error with a period.
func TestFuncErrorText(t *testing.T) {
	err := variableSchemaError([]string{`template "t": variable "v": 'x' is not a int.`})
	if got := funcErrorText(err); strings.HasSuffix(got, ".") {
		t.Errorf("message %q ends with a period", got)
	}
}

// Strings are converted to a declared int, num or bool before rendering, e.g.
// the values of !env tags.
func TestRenderDeviceConfigs_VariableSchemaConversion(t *testing.T) {
	t.Setenv("NAC_TEST_MTU", "9216")
	model := mustYamlModel(t, `
nxos:
  templates:
    - name: mtu
      type: model
      variable_schema:
        mtu: int()
        enabled: bool()
      configuration:
        system:
          mtu: ${mtu}
          enabled: ${enabled}
          untyped: ${untyped_mtu}
  devices:
    - name: leaf1
      templates: [mtu]
      variables:
        mtu: "!env NAC_TEST_MTU"
        enabled: "true"
        untyped_mtu: "!env NAC_TEST_MTU"
`)
	// untyped_mtu is not declared
	_, err := renderDeviceConfigs(model, nil, nil, nil, nil, true)
	assertErrorContains(t, err, `template "mtu" uses variable "untyped_mtu", which its variable_schema does not declare`)

	system := getMapVal(getSliceVal(model["nxos"].(map[string]any), "templates")[0].(map[string]any), "configuration")["system"].(map[string]any)
	delete(system, "untyped")
	result, err := renderDeviceConfigs(model, nil, nil, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	config := getMapVal(getMapVal(renderedDevice(t, result, "leaf1"), "configuration"), "system")
	if !reflect.DeepEqual(config["mtu"], int64(9216)) || config["enabled"] != true {
		t.Errorf("system %#v", config)
	}

	// Without resolving tags, the tag is only known later
	if _, err := renderDeviceConfigs(model, nil, nil, nil, nil, false); err != nil {
		t.Fatal(err)
	}
}

// Instance and item variables must be declared by the schema of the template,
// and the variables of every item are checked.
func TestRenderDeviceConfigs_VariableSchemaInstances(t *testing.T) {
	model := `
nxos:
  templates:
    - name: vlan
      type: cli
      variable_schema:
        vlan_id: int(min=1, max=4094)
        vlan_name: str(required=False)
      content: |
        vlan ${vlan_id}
        %{ if try(vlan_name, null) != null }name ${vlan_name}%{ endif }
  devices:
    - name: leaf1
  template_instances:
    - name: web
      template: vlan
      devices: [leaf1]
      variables: {vlan_name: web}
      items:
        - name: a
          variables: {vlan_id: 10}
        - name: b
          variables: {vlan_id: 5000}
`
	err := renderDeviceConfigsError(t, model)
	assertErrorContains(t, err, `template instance "web" items[name=b]`, `template "vlan": variable "vlan_id": 5000 is greater than 4094`)

	err = renderDeviceConfigsError(t, strings.Replace(model, "{vlan_id: 10}", "{vlanid: 10}", 1))
	assertErrorContains(t, err, `template_instances[web].items[name=a].variables: variable "vlanid" is not declared by the variable_schema of template "vlan"`)

	result := mustRenderDeviceConfigs(t, strings.Replace(model, "5000", "20", 1))
	if got := renderedCli(t, result, "leaf1", "vlan/instance/web/b"); !strings.Contains(got, "vlan 20\nname web") {
		t.Errorf("cli %q", got)
	}
}

// A template with a schema may only reference declared variables (and the
// built-in variables); variables of for expressions are not references.
func TestRenderDeviceConfigs_VariableSchemaReferences(t *testing.T) {
	model := mustYamlModel(t, `
nxos:
  templates:
    - name: file
      type: file
      file: peers.tftpl
      variable_schema:
        peers: list(include('peer'))
        peer: {ip: ip()}
    - name: other
      type: model
      configuration:
        system:
          hostname: ${undeclared_but_no_schema}
  devices:
    - name: leaf1
`)
	files := map[string]string{"peers.tftpl": "%{ for p in peers }${p.ip} ${DEVICE.name} ${missing}%{ endfor }"}
	_, err := renderDeviceConfigs(model, files, nil, nil, nil, false)
	assertErrorContains(t, err, `template "file" uses variable "missing", which its variable_schema does not declare`)
	if strings.Contains(err.Error(), `"p"`) || strings.Contains(err.Error(), "undeclared_but_no_schema") {
		t.Errorf("unexpected references in %q", err.Error())
	}
}

// Templates without a variable schema are not checked.
func TestRenderDeviceConfigs_VariableSchemaOptIn(t *testing.T) {
	result := mustRenderDeviceConfigs(t, `
nxos:
  templates:
    - name: t
      type: model
      configuration:
        system:
          hostname: ${try(name, "x")}-${port}
  devices:
    - name: leaf1
      templates: [t]
      variables: {port: "514"}
`)
	if got := renderedSystem(t, result, "leaf1", "hostname"); got != "x-514" {
		t.Errorf("hostname %q", got)
	}
}

func TestRenderDeviceConfigs_VariableSchemaInvalid(t *testing.T) {
	err := renderDeviceConfigsError(t, `
nxos:
  templates:
    - name: t
      type: model
      variable_schema:
        peer: include('p')
  devices:
    - name: leaf1
`)
	assertErrorContains(t, err, "invalid variable schemas", `template "t": variable_schema: peer: include "p" is not defined in the variable_schema`)
}

// On Meraki, the variables of a template are checked after the network and
// device variables are evaluated, so computed values are checked too.
func TestRenderMerakiModel_VariableSchema(t *testing.T) {
	model := `
meraki:
  templates:
    networks:
      - name: base
        type: model
        variables: {vlan: 10}
        variable_schema:
          vlan: int(min=1, max=4094)
          site: str()
        configuration:
          notes: ${site}/${vlan}
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [base]
              variables:
                site: rome
                offset: 5000
                vlan: ${offset + 1}
`
	_, err := renderMerakiModel(mustYamlModel(t, model), nil, false)
	assertErrorContains(t, err, `template "base": variable "vlan": 5001 is greater than 4094`)

	_, err = renderMerakiModel(mustYamlModel(t, strings.Replace(model, "                site: rome\n", "", 1)), nil, false)
	assertErrorContains(t, err, `template "base": variable "site" is required, set it in `+merakiNetworkHint)

	result, err := renderMerakiModel(mustYamlModel(t, strings.Replace(model, "offset: 5000", "offset: 1", 1)), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := firstNetwork(t, result)["notes"]; got != "rome/2" {
		t.Errorf("notes %#v", got)
	}
}

// The variables of all templates of a network are checked before its templates
// are rendered, and every problem is reported.
func TestRenderMerakiModel_VariableSchemaCheckedFirst(t *testing.T) {
	model := `
meraki:
  templates:
    networks:
      - name: notes
        type: model
        configuration:
          notes: '${tonumber(vlan) < 4095 ? "ok" : fail("bad vlan")}'
      - name: base
        type: model
        variable_schema:
          vlan: int(min=1, max=4094)
        configuration:
          name: vlan-${vlan}
      - name: site
        type: model
        variable_schema:
          site: str()
        configuration:
          time_zone: ${site}
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [notes, base, site]
              variables: {vlan: 5000}
`
	_, err := renderMerakiModel(mustYamlModel(t, model), nil, false)
	assertErrorContains(t, err,
		`template "base": variable "vlan": 5000 is greater than 4094`,
		`template "site": variable "site" is required`,
	)
	if strings.Contains(err.Error(), "bad vlan") {
		t.Errorf("template rendered before the check: %v", err)
	}
}

// A child's declaration overrides its parent's, also for the parent's
// configuration; a template may reference the variables its parents declare.
func TestRenderMerakiModel_VariableSchemaInheritance(t *testing.T) {
	model := `
meraki:
  templates:
    networks:
      - name: base
        type: model
        variable_schema:
          vlan: int()
        configuration:
          notes: vlan ${vlan}
      - name: named
        type: model
        templates: [base]
        variables: {vlan: data}
        variable_schema:
          vlan: str()
        configuration:
          time_zone: ${vlan}
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              templates: [named]
`
	result, err := renderMerakiModel(mustYamlModel(t, model), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if net := firstNetwork(t, result); net["notes"] != "vlan data" || net["time_zone"] != "data" {
		t.Errorf("network %#v", net)
	}

	_, err = renderMerakiModel(mustYamlModel(t, strings.Replace(model, "time_zone: ${vlan}", "time_zone: ${vlan}${zone}", 1)), nil, false)
	assertErrorContains(t, err, `template "named" uses variable "zone", which its variable_schema does not declare`)
}

// Device templates see the network and device variables, converted to the
// declared types.
func TestRenderMerakiModel_VariableSchemaDevices(t *testing.T) {
	t.Setenv("NAC_TEST_RADIO", "36")
	model := `
meraki:
  templates:
    devices:
      - name: ap
        type: model
        variable_schema:
          channel: int()
          floor: str()
        configuration:
          notes: ${floor}
          wireless:
            radio_settings:
              five_ghz_settings:
                channel: ${channel}
  domains:
    - name: EMEA
      organizations:
        - name: Org1
          networks:
            - name: Net1
              variables: {channel: "!env NAC_TEST_RADIO"}
              devices:
                - serial: Q2XX
                  templates: [ap]
                  variables: {floor: "1"}
                - serial: Q3XX
                  templates: [ap]
`
	result, err := renderMerakiModel(mustYamlModel(t, strings.Replace(model, "                - serial: Q3XX\n                  templates: [ap]\n", "", 1)), nil, true)
	if err != nil {
		t.Fatal(err)
	}
	device := toMapStringAny(getSliceVal(firstNetwork(t, result), "devices")[0])
	channel := getMapVal(getMapVal(getMapVal(device, "wireless"), "radio_settings"), "five_ghz_settings")["channel"]
	if !reflect.DeepEqual(channel, int64(36)) {
		t.Errorf("channel %#v", channel)
	}

	_, err = renderMerakiModel(mustYamlModel(t, model), nil, true)
	assertErrorContains(t, err, `device "Q3XX"`, `template "ap": variable "floor" is required, set it in `+merakiDeviceHint)
}
