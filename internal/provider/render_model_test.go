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

// testModelSpec defines locals before the targets and target locals they use,
// and a target local (router_id) that uses a local: the engine evaluates them
// in the order of their references.
const testModelSpec = `
spec {
  version = 1
}
locals {
  router_ids = { for t in targets : t.name => t.router_id }
  by_name    = { for t in targets : t.name => t }
  mtu        = try(model.fabric.mtu, defaults.fabric.mtu)
  pools      = { for g in model.fabric.groups : g.name => try(g.loopback_pool, defaults.fabric.loopback_pool) }
}

function "host" {
  parameter "pool" {
    type = string
  }
  parameter "id" {
    type = number
  }
  return = cidrhost(param.pool, param.id)
}

targets {
  value = flatten([for g in model.fabric.groups : [for n in g.nodes : merge(n, { group = g.name })]])
}

target_locals {
  peers     = [for t in targets : t.name if t.group == target.group && t.name != target.name]
  router_id = host(local.pools[target.group], target.id)
  hostname  = lower(try(target.hostname, target.name))
}

template "base" {
  value = {
    system = {
      hostname = target.hostname
      mtu      = local.mtu
    }
    interfaces = {
      loopbacks = [{ id = 0, description = "ROUTER_ID", ip = { address = "${target.router_id}/32" } }]
    }
  }
}

template "peer" {
  file = "templates/peer.yaml.tftpl"
}

template "vlans" {
  for_each = model.fabric.vlans
  when     = target.group == "LEAFS"
  value = {
    vlan = { vlans = [{ id = item.id, name = item.name }] }
  }
}

output {
  path = "nxos.devices"
  value = {
    name          = target.name
    url           = "https://${target.mgmt_ip}"
    device_groups = [target.group]
  }
  overrides = try(target.overrides, null)
}
`

const testModelDefaults = `
defaults:
  fabric:
    mtu: 9216
    loopback_pool: 10.0.0.0/24
`

const testModelPeerTemplate = `interfaces:
  ethernets:
%{ for p in target.peers ~}
    - id: 1/${local.by_name[p].id + 48}
      description: PEER_${p}
      mtu: ${local.mtu}
%{ endfor ~}
`

const testModelInput = `
fabric:
  vlans:
    - id: 10
      name: WEB
    - id: 20
      name: APP
  groups:
    - name: SPINES
      nodes:
        - name: S1
          id: 1
          mgmt_ip: 10.1.0.1
    - name: LEAFS
      loopback_pool: 10.0.1.0/24
      nodes:
        - name: L1
          id: 1
          mgmt_ip: 10.1.1.1
          overrides:
            interfaces:
              ethernets:
                - id: 1/50
                  speed: 100g
        - name: L2
          hostname: LEAF-2
          id: 2
          mgmt_ip: 10.1.1.2
`

func testModelFiles(spec string) map[string]string {
	return map[string]string{
		"render.hcl":                  spec,
		"./templates/peer.yaml.tftpl": testModelPeerTemplate,
	}
}

func decodeDoc(t *testing.T, s string) map[string]any {
	t.Helper()
	d, err := yamlDecode(s)
	if err != nil {
		t.Fatalf("decoding %q: %v", s, err)
	}
	return orderedMapToPlainMap(d).(map[string]any)
}

func renderedModelDevice(t *testing.T, res *renderModelResult, name string) map[string]any {
	t.Helper()
	s, ok := res.targets[name]
	if !ok {
		t.Fatalf("device %q not rendered (have %v)", name, sortedKeysOf(res.targets))
	}
	devices := getSliceVal(getMapVal(decodeDoc(t, s), "nxos"), "devices")
	if len(devices) != 1 {
		t.Fatalf("device %q: expected one device entry, got %v", name, devices)
	}
	return devices[0].(map[string]any)
}

func sortedKeysOf(m map[string]string) []string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

func TestRenderModel_Basic(t *testing.T) {
	res, err := renderModel([]string{testModelInput}, testModelDefaults, testModelFiles(testModelSpec))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.targets) != 3 {
		t.Fatalf("expected 3 devices, got %v", sortedKeysOf(res.targets))
	}

	l1 := renderedModelDevice(t, res, "L1")
	if l1["url"] != "https://10.1.1.1" || !reflect.DeepEqual(l1["device_groups"], []any{"LEAFS"}) {
		t.Errorf("L1 entry: %v", l1)
	}
	cfg := getMapVal(l1, "configuration")
	if got := getMapVal(cfg, "system"); got["hostname"] != "l1" || fmt.Sprint(got["mtu"]) != "9216" {
		t.Errorf("L1 system (defaults, locals, target local defaulting from the target): %v", got)
	}
	// Pool of the group, allocated by id with a user function
	lo := getSliceVal(getMapVal(cfg, "interfaces"), "loopbacks")[0].(map[string]any)
	if getMapVal(lo, "ip")["address"] != "10.0.1.1/32" {
		t.Errorf("L1 loopback: %v", lo)
	}
	// File template with a map of the targets; the override item has the same id and no
	// conflicting primitive values, so it is merged, not appended (nac-yaml)
	eths := getSliceVal(getMapVal(cfg, "interfaces"), "ethernets")
	if len(eths) != 1 {
		t.Fatalf("L1 ethernets: expected 1 (override merged), got %v", eths)
	}
	if e := eths[0].(map[string]any); e["id"] != "1/50" || e["description"] != "PEER_L2" || e["speed"] != "100g" || fmt.Sprint(e["mtu"]) != "9216" {
		t.Errorf("L1 ethernet: %v", e)
	}
	// for_each with when
	if got := getSliceVal(getMapVal(cfg, "vlan"), "vlans"); len(got) != 2 {
		t.Errorf("L1 vlans: %v", got)
	}
	if got := getMapVal(getMapVal(renderedModelDevice(t, res, "L2"), "configuration"), "system"); got["hostname"] != "leaf-2" {
		t.Errorf("L2 hostname (from the target): %v", got)
	}

	s1 := getMapVal(renderedModelDevice(t, res, "S1"), "configuration")
	if _, ok := s1["vlan"]; ok {
		t.Errorf("S1: vlans rendered although when is false")
	}
	if lo := getSliceVal(getMapVal(s1, "interfaces"), "loopbacks")[0].(map[string]any); getMapVal(lo, "ip")["address"] != "10.0.0.1/32" {
		t.Errorf("S1 loopback (default pool): %v", lo)
	}
	if _, ok := getMapVal(s1, "interfaces")["ethernets"]; ok {
		t.Errorf("S1 has no peers, but ethernets were rendered")
	}

	if !strings.Contains(res.facts, `"router_ids":{"L1":"10.0.1.1","L2":"10.0.1.2","S1":"10.0.0.1"}`) {
		t.Errorf("facts: %s", res.facts)
	}
	if !strings.Contains(res.facts, `"peers":["L2"]`) {
		t.Errorf("facts: targets with their target locals: %s", res.facts)
	}
}

func TestRenderModel_MultipleSpecFiles(t *testing.T) {
	// Templates are rendered in the order of the files, then of the blocks
	files := testModelFiles(testModelSpec)
	files["z_last.hcl"] = `template "mtu" {
  value = { system = { mtu = 1500 } }
}`
	files["a_first.hcl"] = `template "first" {
  value = { system = { mtu = 1000, banner = "FIRST" } }
}`
	res, err := renderModel([]string{testModelInput}, testModelDefaults, files)
	if err != nil {
		t.Fatal(err)
	}
	got := getMapVal(getMapVal(renderedModelDevice(t, res, "S1"), "configuration"), "system")
	if fmt.Sprint(got["mtu"]) != "1500" || got["banner"] != "FIRST" {
		t.Errorf("system: %v", got)
	}
}

func TestRenderModel_Defaults(t *testing.T) {
	// The user's defaults section overrides the module's; it is not part of the model
	input := testModelInput + `
defaults:
  fabric:
    mtu: 9000
`
	spec := strings.Replace(testModelSpec, "  mtu        = try(model.fabric.mtu, defaults.fabric.mtu)", "  mtu        = try(model.fabric.mtu, defaults.fabric.mtu)\n  pool       = defaults.fabric.loopback_pool", 1)
	res, err := renderModel([]string{input}, testModelDefaults, testModelFiles(spec))
	if err != nil {
		t.Fatal(err)
	}
	if got := getMapVal(getMapVal(renderedModelDevice(t, res, "S1"), "configuration"), "system"); fmt.Sprint(got["mtu"]) != "9000" {
		t.Errorf("mtu: user default must win: %v", got)
	}
	if !strings.Contains(res.facts, `"pool":"10.0.0.0/24"`) {
		t.Errorf("module default kept where the user sets none: %s", res.facts)
	}

	// A value in the model wins over the defaults
	res, err = renderModel([]string{strings.Replace(input, "fabric:\n  vlans:", "fabric:\n  mtu: 1500\n  vlans:", 1)}, testModelDefaults, testModelFiles(spec))
	if err != nil {
		t.Fatal(err)
	}
	if got := getMapVal(getMapVal(renderedModelDevice(t, res, "S1"), "configuration"), "system"); fmt.Sprint(got["mtu"]) != "1500" {
		t.Errorf("mtu: the model must win: %v", got)
	}

	// Without module defaults, only the user's defaults apply
	res, err = renderModel([]string{input + "    loopback_pool: 10.9.0.0/24\n"}, "", testModelFiles(testModelSpec))
	if err != nil {
		t.Fatal(err)
	}
	if got := getMapVal(getMapVal(renderedModelDevice(t, res, "S1"), "configuration"), "system"); fmt.Sprint(got["mtu"]) != "9000" {
		t.Errorf("mtu without module defaults: %v", got)
	}

	// The module's defaults have a single top-level key defaults
	if _, err := renderModel([]string{testModelInput}, "fabric:\n  mtu: 9216\n", testModelFiles(testModelSpec)); err == nil || !strings.Contains(err.Error(), "single top-level key `defaults`") {
		t.Errorf("defaults without the defaults key: %v", err)
	}
}

func TestRenderModel_ModelIsTheWholeInput(t *testing.T) {
	// model holds every section of the input except defaults
	input := testModelInput + "site:\n  name: S\ndefaults:\n  fabric:\n    mtu: 9000\n"
	spec := testModelSpec + "\nlocals {\n  site         = model.site.name\n  has_defaults = can(model.defaults)\n}\n"
	res, err := renderModel([]string{input}, testModelDefaults, testModelFiles(spec))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"site":"S"`, `"has_defaults":false`} {
		if !strings.Contains(res.facts, want) {
			t.Errorf("facts must contain %s: %s", want, res.facts)
		}
	}
}

func TestRenderModel_TemplateErrorsNameTargetAndTemplate(t *testing.T) {
	spec := strings.Replace(testModelSpec, "hostname = target.hostname", `hostname = target.id == 2 ? fail("id 2 is reserved") : target.hostname`, 1)
	_, err := renderModel([]string{testModelInput}, testModelDefaults, testModelFiles(spec))
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), `L2: template "base": id 2 is reserved`) {
		t.Errorf("error: %v", err)
	}
	// Only the message of fail(), without the HCL diagnostic around it
	if strings.Contains(err.Error(), "Call to function") || strings.HasSuffix(err.Error(), ".") {
		t.Errorf("fail() message not cleaned up: %v", err)
	}
	if strings.Contains(err.Error(), "L1:") {
		t.Errorf("L1 must render: %v", err)
	}
}

func TestRenderModel_Cycle(t *testing.T) {
	spec := testModelSpec + `
locals {
  a = local.b + 1
  b = length([for t in targets : t if t.c > local.a])
}

target_locals {
  c = local.a
}
`
	_, err := renderModel([]string{testModelInput}, testModelDefaults, testModelFiles(spec))
	if err == nil || !strings.Contains(err.Error(), "cannot evaluate target_locals.c, local.by_name, local.a, local.b: they depend on each other") {
		t.Errorf("error: %v", err)
	}
}

func TestRenderModel_SpecErrors(t *testing.T) {
	const ok = "spec {\n  version = 1\n}\ntargets {\n  value = []\n}\noutput {\n  path = \"a.b\"\n}\n"
	for name, tc := range map[string]struct{ spec, want string }{
		"syntax":                        {"targets {", "render.hcl:1"},
		"unknown block":                 {ok + "foo {}", `Unsupported block type`},
		"unknown argument":              {ok + "template \"t\" {\n  value = {}\n  foo = 1\n}", `Unsupported argument`},
		"check block":                   {ok + "check \"c\" {}", `Unsupported block type`},
		"two spec blocks":               {"spec {\n  version = 1\n}\n" + ok, "only one spec block is allowed"},
		"no spec block":                 {strings.Replace(ok, "spec {\n  version = 1\n}\n", "", 1), "a spec block is required"},
		"newer version":                 {strings.Replace(ok, "version = 1", "version = 2", 1), "spec version 2 needs a newer netascode/utils provider"},
		"newer version, unknown blocks": {strings.Replace(ok, "version = 1", "version = 2", 1) + "future {}", "spec version 2 needs a newer"},
		"version 0":                     {strings.Replace(ok, "version = 1", "version = 0", 1), "spec version must be a whole number from 1"},
		"version string":                {strings.Replace(ok, "version = 1", `version = "1"`, 1), "spec version must be a whole number from 1"},
		"missing output":                {strings.Replace(ok, "output {\n  path = \"a.b\"\n}\n", "", 1), "an output block is required"},
		"two outputs":                   {ok + "output {\n  path = \"a.b\"\n}", "only one output block is allowed"},
		"template source":               {ok + "template \"t\" {}", "exactly one of file and value is required"},
		"missing template file":         {ok + "template \"t\" {\n  file = \"t.tftpl\"\n  when = false\n}", `render.hcl:11: template "t": file "t.tftpl" not found in files`},
		"target local name":             {ok + "target_locals {\n  name = \"x\"\n}", `render.hcl:11: target_locals: name identifies the target and can't be a target local`},
		"duplicate local":               {ok + "locals {\n  a = 1\n}\nlocals {\n  a = 2\n}", `locals "a" is already defined at render.hcl:`},
		"builtin function":              {ok + "function \"cidrhost\" {\n  return = 1\n}", `function "cidrhost": a built-in function has this name`},
		"empty path":                    {strings.Replace(ok, `"a.b"`, `""`, 1), `path must be keys separated by dots (e.g. nxos.devices), not ""`},
		"output without path and value": {strings.Replace(ok, "output {\n  path = \"a.b\"\n}\n", "output {}\n", 1), "output: path or value is required"},
		"targets key":                   {strings.Replace(ok, "value = []", "key = \"id\"\n  value = []", 1), `Unsupported argument`},
		"target without name":           {strings.Replace(ok, "value = []", "value = [{ id = 1 }]", 1), "targets[0] has no name"},
		"duplicate target names":        {strings.Replace(ok, "value = []", `value = [{ name = "a" }, { name = "a" }]`, 1), `targets[0] and targets[1] have the same name "a"`},
		"empty path key":                {strings.Replace(ok, `"a.b"`, `"a..b"`, 1), `path must be keys separated by dots (e.g. nxos.devices), not "a..b"`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := renderModel(nil, "", map[string]string{"render.hcl": tc.spec})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v, want %q", err, tc.want)
			}
		})
	}
	if _, err := renderModel(nil, "", map[string]string{"render.yaml": ""}); err == nil || !strings.Contains(err.Error(), "at least one *.hcl file") {
		t.Errorf("no spec files: %v", err)
	}
}

func TestRenderModel_DuplicateTargets(t *testing.T) {
	input := strings.Replace(testModelInput, "name: L2", "name: L1", 1)
	_, err := renderModel([]string{input}, testModelDefaults, testModelFiles(testModelSpec))
	if err == nil || !strings.Contains(err.Error(), `same name "L1"`) {
		t.Errorf("error: %v", err)
	}
}

func TestRenderModel_MergesLikeYamlMerge(t *testing.T) {
	// Template outputs and overrides merge like nac-yaml: list items whose
	// shared primitive values match are merged, others appended; lists of
	// scalars are appended; a list with duplicates is concatenated.
	spec := `
spec {
  version = 1
}

targets {
  value = [{ name = "S1" }]
}

template "a" {
  value = {
    ethernets = [{ id = "1/1", mtu = 9216 }, { id = "1/2", description = "B" }]
    vlans     = [10]
    peers     = [{ ip = "1.1.1.1" }, { ip = "1.1.1.1" }]
  }
}

template "b" {
  value = {
    ethernets = [{ id = "1/1", description = "A" }, { id = "1/2", description = "C" }]
    vlans     = [20]
    peers     = [{ ip = "1.1.1.1", asn = 1 }]
  }
}

output {
  path      = "nxos.devices"
  overrides = { ethernets = [{ id = "1/1", speed = "auto" }] }
}
`
	res, err := renderModel([]string{"x: 1\n"}, "", map[string]string{"render.hcl": spec})
	if err != nil {
		t.Fatal(err)
	}
	got := renderedModelDevice(t, res, "S1")["configuration"]
	want := map[string]any{
		"ethernets": []any{
			map[string]any{"id": "1/1", "mtu": 9216, "description": "A", "speed": "auto"},
			map[string]any{"id": "1/2", "description": "B"},
			map[string]any{"id": "1/2", "description": "C"},
		},
		"vlans": []any{10, 20},
		"peers": []any{
			map[string]any{"ip": "1.1.1.1"},
			map[string]any{"ip": "1.1.1.1"},
			map[string]any{"ip": "1.1.1.1", "asn": 1},
		},
	}
	if !reflect.DeepEqual(toNativeMap(got), want) {
		t.Errorf("got %#v\nwant %#v", got, want)
	}
}

func TestRenderModel_WholeDocumentOutput(t *testing.T) {
	// Without path, the output value is the whole document of a target and
	// sees the rendered configuration (overrides included)
	spec := `
spec {
  version = 1
}

targets {
  value = [{ name = "N1", org = "Acme" }]
}

template "a" {
  value = { notes = "Branch", tags = ["a"] }
}

output {
  overrides = { tags = ["b"] }
  value = {
    meraki = { domains = [{ name = "Global", organizations = [{
      name     = target.org
      networks = [merge(configuration, { name = target.name, unused = null })]
    }] }] }
  }
}
`
	res, err := renderModel(nil, "", map[string]string{"render.hcl": spec})
	if err != nil {
		t.Fatal(err)
	}
	got, err := yamlDecode(res.targets["N1"])
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"meraki": map[string]any{"domains": []any{map[string]any{
		"name": "Global",
		"organizations": []any{map[string]any{
			"name":     "Acme",
			"networks": []any{map[string]any{"name": "N1", "notes": "Branch", "tags": []any{"a", "b"}}},
		}},
	}}}}
	if !reflect.DeepEqual(toNativeMap(orderedMapToPlainMap(got)), want) {
		t.Errorf("got %#v\nwant %#v", orderedMapToPlainMap(got), want)
	}

	// configuration is only known in a whole-document value
	bad := strings.Replace(spec, `value = { notes = "Branch", tags = ["a"] }`, `value = { notes = configuration }`, 1)
	if _, err := renderModel(nil, "", map[string]string{"render.hcl": bad}); err == nil || !strings.Contains(err.Error(), "configuration") {
		t.Errorf("error: %v", err)
	}
}

func TestRenderModel_Overlay(t *testing.T) {
	// overlay merges like settings: maps deep, lists and scalars replaced
	spec := `
spec {
  version = 1
}

targets {
  value = [{ name = "S1" }]
}

locals {
  merged = overlay(
    { a = { b = 1, c = [1, 2] }, d = "x", e = { f = 1 } },
    null,
    { a = { c = [3] }, d = "y" },
  )
}

template "a" {
  value = local.merged
}

output {
  path = "nxos.devices"
}
`
	res, err := renderModel(nil, "", map[string]string{"render.hcl": spec})
	if err != nil {
		t.Fatal(err)
	}
	got := renderedModelDevice(t, res, "S1")["configuration"]
	want := map[string]any{"a": map[string]any{"b": 1, "c": []any{3}}, "d": "y", "e": map[string]any{"f": 1}}
	if !reflect.DeepEqual(toNativeMap(got), want) {
		t.Errorf("got %#v\nwant %#v", got, want)
	}

	if _, err := renderModel(nil, "", map[string]string{"render.hcl": strings.Replace(spec, "null,", `"x",`, 1)}); err == nil || !strings.Contains(err.Error(), "must be a map") {
		t.Errorf("error: %v", err)
	}
	if _, err := renderModel(nil, "", map[string]string{"render.hcl": strings.Replace(spec, `d = "y"`, `d = { z = 1 }`, 1)}); err == nil || !strings.Contains(err.Error(), "conflicting types") {
		t.Errorf("error: %v", err)
	}
}

func TestRenderModel_RenderErrors(t *testing.T) {
	const targets = "spec {\n  version = 1\n}\ntargets {\n  value = [{ name = \"S1\" }]\n}\n"
	for name, tc := range map[string]struct{ spec, want string }{
		"configuration in output value": {
			targets + "output {\n  path  = \"a.b\"\n  value = { name = target.name, configuration = {} }\n}\n",
			"S1: output value must not contain configuration",
		},
		"for_each map": {
			targets + "template \"t\" {\n  for_each = { x = 1 }\n  value    = {}\n}\noutput {\n  path = \"a.b\"\n}\n",
			`S1: template "t": for_each must be a list, not object`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := renderModel(nil, "", map[string]string{"render.hcl": tc.spec})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v, want %q", err, tc.want)
			}
		})
	}
}

func TestRenderModel_OverridesAppendChangedListItems(t *testing.T) {
	// Overrides merge like nac-yaml: a list item with a changed value does not
	// replace the generated item, it is appended
	spec := `
spec {
  version = 1
}

targets {
  value = [{ name = "S1" }]
}

template "a" {
  value = { ethernets = [{ id = "1/1", description = "generated" }] }
}

output {
  path      = "nxos.devices"
  overrides = { ethernets = [{ id = "1/1", description = "override" }] }
}
`
	res, err := renderModel(nil, "", map[string]string{"render.hcl": spec})
	if err != nil {
		t.Fatal(err)
	}
	got := renderedModelDevice(t, res, "S1")["configuration"]
	want := map[string]any{"ethernets": []any{
		map[string]any{"id": "1/1", "description": "generated"},
		map[string]any{"id": "1/1", "description": "override"},
	}}
	if !reflect.DeepEqual(toNativeMap(got), want) {
		t.Errorf("got %#v\nwant %#v", got, want)
	}
}

func TestRenderModel_Functions(t *testing.T) {
	spec := `
spec {
  version = 1
}

# The smallest function
function "range_bounds" {
  parameter "range" {}
  return = [for p in split("-", param.range) : tonumber(trimspace(p))]
}

# Types, validation, locals in any order, a call of another function
function "in_range" {
  description = "Whether a value is inside a range like 100-199"
  type        = bool
  parameter "value" {
    type = number
  }
  parameter "range" {
    type = string
    validation {
      condition     = can(regex("^[0-9]+-[0-9]+$", param.range))
      error_message = "Expected a range like 100-199, not ${param.range}"
    }
  }
  locals {
    inside = param.value >= local.bounds[0] && param.value <= local.bounds[1]
    bounds = range_bounds(param.range)
  }
  return = local.inside
}

# A variadic parameter, and a return value converted to the return type
function "joined" {
  type = string
  parameter "separator" {
    type = string
  }
  parameter "parts" {
    type     = number
    variadic = true
  }
  return = length(param.parts) == 0 ? "none" : join(param.separator, param.parts)
}

targets {
  value = [{ name = "S1", vlan = 150, range = try(model.range, "100-199") }]
}

target_locals {
  inside = in_range(target.vlan, target.range)
}

locals {
  joined = joined("-", 1, 2, 3)
  none   = joined("-")
  count  = joined(",", 7)
}

template "t" {
  value = { inside = target.inside, joined = local.joined, none = local.none, count = local.count }
}

output {
  path = "a.b"
}
`
	res, err := renderModel([]string{"x: 1\n"}, "", map[string]string{"render.hcl": spec})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"inside: true", "joined: 1-2-3", "none: none", "count: \"7\""} {
		if !strings.Contains(res.targets["S1"], want) {
			t.Errorf("missing %q in\n%s", want, res.targets["S1"])
		}
	}

	// A failed validation names the target, the function, the parameter and the message
	_, err = renderModel([]string{"range: 100\n"}, "", map[string]string{"render.hcl": spec})
	for _, want := range []string{"S1: target_locals.inside", `render.hcl:51: in_range: parameter "range": Expected a range like 100-199, not 100`} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v, want %q", err, want)
		}
	}
}

func TestRenderModel_FunctionErrors(t *testing.T) {
	const ok = "spec {\n  version = 1\n}\ntargets {\n  value = []\n}\noutput {\n  path = \"a.b\"\n}\n"
	for name, tc := range map[string]struct{ spec, want string }{
		"no return":           {`function "f" {}`, `The argument "return" is required`},
		"old syntax":          {"function \"f\" {\n  params = [x]\n  result = x\n}", `Unsupported argument`},
		"duplicate function":  {"function \"f\" {\n  return = 1\n}\nfunction \"f\" {\n  return = 2\n}", `function "f" is already defined at render.hcl:`},
		"duplicate param":     {"function \"f\" {\n  parameter \"x\" {}\n  parameter \"x\" {}\n  return = 1\n}", `parameter "x" is already defined`},
		"after variadic":      {"function \"f\" {\n  parameter \"x\" {\n    variadic = true\n  }\n  parameter \"y\" {}\n  return = 1\n}", `parameter "y" follows the variadic parameter "x"`},
		"unknown param":       {"function \"f\" {\n  parameter \"x\" {}\n  return = param.y\n}", `there is no parameter "y"`},
		"unknown local":       {"function \"f\" {\n  return = local.y\n}", `there is no local "y"`},
		"model":               {"function \"f\" {\n  return = model.fabric\n}", `model is not available: a function sees only its parameters`},
		"local in validation": {"function \"f\" {\n  parameter \"x\" {\n    validation {\n      condition     = local.y\n      error_message = \"no\"\n    }\n  }\n  locals {\n    y = true\n  }\n  return = 1\n}", `validation can only use the parameters (param.<name>), not local.y`},
		"local cycle":         {"function \"f\" {\n  locals {\n    a = local.b\n    b = local.a\n  }\n  return = local.a\n}", `locals depend on each other (a cycle): a -> b -> a`},
		"recursion":           {"function \"f\" {\n  parameter \"x\" {}\n  return = g(param.x)\n}\nfunction \"g\" {\n  parameter \"x\" {}\n  return = f(param.x)\n}", `calls itself (f -> g -> f): functions can't be recursive`},
		"bad type":            {"function \"f\" {\n  type = strng\n  return = 1\n}", `Invalid type specification`},
		"variadic not bool":   {"function \"f\" {\n  parameter \"x\" {\n    variadic = \"yes\"\n  }\n  return = 1\n}", `variadic must be true or false`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := renderModel(nil, "", map[string]string{"render.hcl": ok + tc.spec})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v, want %q", err, tc.want)
			}
		})
	}

	// Wrong argument types and a return value that does not convert are render errors
	const base = "spec {\n  version = 1\n}\ntargets {\n  value = [{ name = \"S1\" }]\n}\noutput {\n  path = \"a.b\"\n}\n"
	for name, tc := range map[string]struct{ spec, want string }{
		"argument type": {"function \"f\" {\n  parameter \"x\" {\n    type = number\n  }\n  return = param.x\n}\nlocals {\n  v = f(\"abc\")\n}", `Invalid value for "x" parameter`},
		"return type":   {"function \"f\" {\n  type = number\n  return = \"abc\"\n}\nlocals {\n  v = f()\n}", `return value`},
		"arguments":     {"function \"f\" {\n  parameter \"x\" {}\n  return = param.x\n}\nlocals {\n  v = f()\n}", `Not enough function arguments`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := renderModel(nil, "", map[string]string{"render.hcl": base + tc.spec})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v, want %q", err, tc.want)
			}
		})
	}
}
