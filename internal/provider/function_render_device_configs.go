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
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/function"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/zclconf/go-cty/cty"
)

var _ function.Function = RenderDeviceConfigsFunction{}

func NewRenderDeviceConfigsFunction() function.Function {
	return &RenderDeviceConfigsFunction{}
}

type RenderDeviceConfigsFunction struct{}

func (r RenderDeviceConfigsFunction) Metadata(_ context.Context, req function.MetadataRequest, resp *function.MetadataResponse) {
	resp.Name = "render_device_configs"
}

func (r RenderDeviceConfigsFunction) Definition(_ context.Context, _ function.DefinitionRequest, resp *function.DefinitionResponse) {
	resp.Definition = function.Definition{
		Summary: "Render per-device configurations from a hierarchical Network-as-Code model",
		MarkdownDescription: "Processes a Network as Code model structure to produce fully rendered per-device configurations. " +
			"Handles template evaluation, deep merging with precedence cascade (global → group → template instance → device), " +
			"interface group merging, and CLI template collection. Supports nxos, iosxe, and iosxr architectures. " +
			"Returns an error if the same attribute is a different kind of value (map, list, or scalar) at different precedence levels; " +
			"scalar values and types may otherwise differ across levels, with the more specific level taking precedence.\n\n" +
			"The `raw` output keeps `!env` tags unresolved, also where variables with `!env` tags are used in templates, " +
			"while the `resolved` output resolves them, so that variables with `!env` tags can be used within strings (e.g. `Bearer ${token}`). " +
			"In the `raw` output, a value consisting only of an `!env` tag is kept as `!env VAR` and written as a YAML tag by `yaml_encode`, " +
			"so that YAML loaders with `!env` support (e.g. `nac-validate`, `nac-test`) resolve it. A tag used within a string is kept as text " +
			"(e.g. `Bearer !env TOKEN`), which these tools do not resolve. If such a value needs to be resolved there, " +
			"use a tag for the whole value instead (e.g. an environment variable containing `Bearer ...`).\n\n" +
			"The names in the `templates` lists of `global`, the device groups and the devices must be templates of type `file`, `model` or `cli`; " +
			"unknown templates and templates of other types are reported as errors, all at once.\n\n" +
			"CLI templates are named after their template: `<template>` for templates of `global` and the device, `<template>/<group>` for device group templates " +
			"and `<template>/instance/<instance>` for template instances. An entry replaces an earlier entry with the same name, " +
			"in increasing order of precedence (`global`, device groups, template instances, device templates, then the device's `cli_templates`), " +
			"e.g. a template assigned both to `global` and to the device is only rendered once, and a device's `cli_templates` entry replaces a template of the same name.\n\n" +
			"~> This function is intended for use within the [Network as Code](https://netascode.cisco.com/) Terraform modules and is not intended for standalone use.\n\n" +
			"String values of model templates, configuration values and interface group configurations are rendered as templates " +
			"if they contain a template interpolation (`${...}`) or directive (`%{...}`), e.g. `%{ if enabled }on%{ else }off%{ endif }`; " +
			"`$${` and `%%{` are a literal `${` and `%{`.\n\n" +
			"## Template Variables\n\n" +
			"The following variables are available inside `${}` template expressions in model templates, " +
			"file templates, CLI templates, configuration values and interface group configurations:\n\n" +
			"- The default variables of the template (its own `variables` attribute), the `variables` of `global`, the device groups the device belongs to " +
			"(in device group order) and the device, in increasing order of precedence. Templates of a device group additionally see that group's own `variables` " +
			"on top of the device variables. The default variables of a template are only visible to that template, not to other templates, " +
			"configuration values, interface group configurations, `DEVICES`, `DEVICE` or `ITEMS`.\n" +
			"- `GLOBAL`: the whole architecture section of the merged model (e.g. `GLOBAL.devices`).\n" +
			"- `DEVICES`: all devices of the model in model order, including devices not managed in this run, each with its `name`, " +
			"the names of the `device_groups` it belongs to (devices listing the group and devices listed by the group, in device group order, followed by groups the device lists that are not defined), " +
			"the names of the `template_instances` targeting it (by `devices` or `device_groups`, in instance order, also if all items of an instance are narrowed to other devices) " +
			"and its `variables` (the variables of `global`, its device groups and the device, merged as for the device's own templates, without template default variables). " +
			"This allows templates to refer to other devices, e.g. " +
			"`[for d in DEVICES : d.variables.mgmt_ip if contains(d.device_groups, \"VPC\") && d.name != DEVICE.name]`.\n" +
			"- `DEVICE`: the device being rendered, i.e. its element of `DEVICES` " +
			"(e.g. `DEVICE.name`, `contains(DEVICE.device_groups, \"LEAFS\")`, `contains(DEVICE.template_instances, \"SERVICE_PROD_WEB\")`, `DEVICE.variables.leaf_id`). This allows a single template attached to a device group or `global` " +
			"to select the entries of a shared list that apply to the device, e.g. " +
			"`%{ for e in endpoints ~}%{ if contains(e.switches, DEVICE.name) ~}...%{ endif ~}%{ endfor ~}` in a file template.\n" +
			"- `ITEMS`: the items of the template instances by template, a map with every template of `<arch>.templates` as key and the items of its instances, " +
			"in instance and item order, as value (an empty list for templates without instances). Each item has the name of its `instance`, its `name` and its `index` in `items` " +
			"(names are strings, also if given as numbers; name and index are null for the single item of an instance without `items`, while `items: []` adds no item), " +
			"its `variables` (the instance and item `variables`, deep merged as for its template, with strings converted to an `int`, `num` or `bool` declared by the " +
			"`variable_schema` of the template, without template default variables and the variables of `global`, device groups and devices, which differ per device) " +
			"and the names of the `devices` it renders on (the devices of the instance, narrowed by the item's `devices` and `device_groups`, in model order, including devices " +
			"not managed in this run). Expressions in variable values (e.g. `desc: VLAN_${vlan_id}`) are not evaluated in `ITEMS`: refer to the variables they are built from " +
			"(e.g. `n.variables.vlan_id`) instead of rendering such a value in another template, where it would be evaluated with the variables of that template. " +
			"This allows templates to refer to the items of other template instances where they are rendered, e.g. " +
			"`[for n in ITEMS.network : n.variables.vlan_id if n.variables.name == \"PROD_WEB\" && contains(n.devices, DEVICE.name)]`.\n\n" +
			"Variables are deep merged across these levels: maps are merged recursively, so that e.g. a device can override " +
			"a single key of a map variable (`syslog: {server: 10.2.0.1}`) and keep its other keys, while lists and scalar values replace the value of " +
			"a lower level as a whole. An empty map therefore keeps all keys of the lower level, while an empty list replaces the list of the lower level. " +
			"A `null` value replaces the value of a lower level (e.g. to unset a default) and is replaced by the value of a higher level. " +
			"A variable must otherwise be the same kind of value (map, list or scalar) at every level, or an error naming the conflicting variables is returned. " +
			"The default variables of a template are deep merged below the merged variables the template sees otherwise, so that e.g. a `null` " +
			"replaces a default only if it is the merged value of the variable.\n\n" +
			"A user variable named `GLOBAL`, `DEVICES`, `DEVICE` or `ITEMS` takes precedence over the built-in variable of the same name.\n\n" +
			"## Variable Schema\n\n" +
			"A template can declare the variables it uses in its `variable_schema` attribute, a map of one-line Yamale expressions " +
			"(e.g. `vlan_id: int(min=1, max=4094)`) and of includes, maps referenced with `include('name')` for structured values. " +
			"A template with a `variable_schema` may only reference the variables it declares and `GLOBAL`, `DEVICES`, `DEVICE` and `ITEMS`, " +
			"also within `try()` (declare optional variables with `required=False`). Wherever the template is applied, the variables it sees, " +
			"with its default variables, are checked before it is rendered: declared variables are required unless `required=False`, " +
			"and their values must match the expressions. The `variables` of a template instance and its items must be declared by the " +
			"schema of the instance's template. Values containing `${` or `%{` and unresolved `!env` tags are not checked. " +
			"Templates without a `variable_schema` are not checked.\n\n" +
			"Expressions use a subset of Yamale: the validators `str`, `int`, `num`, `bool`, `null`, `enum`, `regex`, `ip`, `mac`, `semver`, `list`, `map`, `any` and `include`, with the keywords `required` and `none`, `min` and `max`, `exclude`, `equals`, `starts_with`, `ends_with`, `matches`, `ignore_case`, `multiline` and `dotall` (`str`), `name` and the flags (`regex`), `key` (`map`), `version` (`ip`) and `strict` (`include`); other keywords (e.g. `description`) are ignored. Regular expressions only need to match at the start of a value. What the renderer cannot check is skipped, as `nac validate` checks it before: the values of `day`, `timestamp` and `subset` (whether they are required or null is still checked, a `subset` being optional and nullable only with `allow_empty=True`, as in Yamale), and regular expressions Go cannot compile, e.g. with lookarounds or backreferences. Includes are maps of expressions and nested maps, and are strict: keys they do not declare are errors (unless included with `strict=False`). String values are converted to a declared `int`, `num` or `bool` (e.g. the value of an `!env` tag) and rendered converted.\n\n" +
			"## Template Instances\n\n" +
			"A template instance (`<arch>.template_instances`) applies a template to a set of devices with its own variables, " +
			"e.g. one instance per service, without a device group per service:\n\n" +
			"- `name` (required, unique, without `/`) identifies the instance in error messages and in the names of CLI templates (`<template>/instance/<instance>`, " +
			"which differ from the names of device group CLI templates, `<template>/<group>`, also if a device group has the same name).\n" +
			"- `template` (required) is the name of a `file`, `model` or `cli` template in `<arch>.templates`.\n" +
			"- `devices` and `device_groups` select the devices the instance applies to (at least one is required). " +
			"Device groups include devices listing the group and devices listed by the group.\n" +
			"- `variables` are only visible to this instance. Its template sees its default variables and the variables of `global`, the device groups and the device " +
			"(as other templates do), then the instance `variables`, deep merged in increasing order of precedence, plus `GLOBAL`, `DEVICES`, `DEVICE` and `ITEMS`.\n" +
			"- `items` renders the template once per item, each with its own `variables` deep merged on top of the instance `variables`. " +
			"An instance without `items` (or with `items` set to null) renders the template once, `items: []` not at all. " +
			"An item's `devices` and `device_groups` narrow the devices of the instance: devices must be devices of the instance, " +
			"device groups select the devices of the instance that are members. " +
			"An item's optional `name` (unique within the instance, without `/`) names its CLI templates `<template>/instance/<instance>/<name>`, " +
			"which do not change when items are added or reordered; CLI templates of items without a name are named `<template>/instance/<instance>/items[<index>]`. " +
			"The items of all instances, with their variables and the devices they render on, are available to templates as `ITEMS`.\n\n" +
			"Unknown attributes, templates, devices and device groups, values of the wrong type, duplicate names, " +
			"devices of an item outside its instance and item `variables` that are a different kind of value (map, list or scalar) than the instance `variables` of the same name " +
			"are reported as errors, all at once, also for items not rendered on any device. " +
			"The configurations of template instances are merged after the device group configurations and before the device templates, " +
			"in instance and item order. Template instances (or items of one instance) setting a value in a map to different values " +
			"on a device are reported as errors; equal values (e.g. a feature enabled by several instances) are allowed. " +
			"List items are merged by their values, so instances adding the same list item (e.g. a VLAN ID) with different values " +
			"result in two list items, which fails when the configuration is applied (e.g. as a duplicate key in the Terraform module).\n\n" +
			"## Set Directive\n\n" +
			"In addition to the `if` and `for` directives of HCL templates, model, file and CLI templates, configuration values and interface group " +
			"configurations support the `set` directive, `%{ set name = expression }`, which binds a name to the value of an expression, " +
			"e.g. `%{ set leafs = [for d in DEVICES : d if contains(d.device_groups, \"LEAF\")] }` at the start of a file template, " +
			"so that the template can refer to `leafs` instead of repeating the expression. " +
			"The name is available until the end of the enclosing `if` or `else` branch, `for` body or template, and takes precedence over " +
			"a variable of the same name there. A later `set` directive of the same name applies to the text after it, " +
			"and a `set` directive within a `for` directive is evaluated per iteration, e.g. `%{ for i, s in spines }%{ set port = i + 1 }...%{ endfor }`. " +
			"Whitespace is stripped with `~` as with other directives, and `%%{` is a literal `%{`. " +
			"A template with a `variable_schema` may use the names of its `set` directives, while their expressions may only reference declared variables. " +
			"The keywords `if`, `else`, `endif`, `for`, `endfor` and `in` and the literals `null`, `true` and `false` cannot be set. " +
			"A value consisting of a `set` directive and an interpolation is a string template: the interpolation must be a string, number or bool " +
			"(e.g. `%{ set n = vlan + 1000 }${n}` is the string `1010`), lists and objects are an error. " +
			"`set` directives in string templates within expressions (e.g. `${\"%{ set x = 1 }\"}`) are not supported.\n\n" +
			"## Template Functions\n\n" +
			"The following functions are available inside `${}` template expressions in model templates, " +
			"file templates, and CLI templates:\n\n" +
			"**Numeric:** `abs`, `ceil`, `floor`, `log`, `max`, `min`, `parseint`, `pow`, `signum`, `sum`\n\n" +
			"**String:** `chomp`, `endswith`, `format`, `formatlist`, `indent`, `join`, `lower`, `regex`, " +
			"`regexall`, `replace`, `sort`, `split`, `startswith`, `strcontains`, " +
			"`substr`, `title`, `trim`, `trimprefix`, `trimsuffix`, `trimspace`, `upper`\n\n" +
			"`replace` replaces all matches of a regular expression if the search string is surrounded by slashes, e.g. `replace(name, \"/^Ethernet/\", \"eth\")`, as in Terraform and OpenTofu.\n\n" +
			"**Collection:** `chunklist`, `coalesce`, `coalescelist`, `compact`, `concat`, `contains`, " +
			"`distinct`, `element`, `flatten`, `index`, `keys`, `length`, `lookup`, `merge`, `one`, " +
			"`range`, `reverse`, `setintersection`, `setproduct`, `setsubtract`, `setunion`, `slice`, " +
			"`values`, `zipmap`\n\n" +
			"`index`, `length`, `coalesce` and `lookup` work as in Terraform and OpenTofu: `index(list, value)` returns the position of a value, " +
			"`length` also counts the characters of a string, `coalesce` skips empty strings and the default of `lookup` is optional.\n\n" +
			"**Type Conversion:** `tobool`, `tonumber`, `tostring`\n\n" +
			"**Encoding:** `base64decode`, `base64encode`, `csvdecode`, `jsondecode`, `jsonencode`\n\n" +
			"**IP Network:** `cidrcontains`, `cidrhost`, `cidrnetmask`, `cidrsubnet`, `cidrsubnets` (as in Terraform, except that negative subnet numbers and prefix extensions of `cidrsubnet` are errors, IPv4-mapped IPv6 prefixes are supported by `cidrhost` and `cidrsubnets` can allocate subnets at the start of the address space; `cidrcontains` as in OpenTofu)\n\n" +
			"**Date/Time:** `formatdate`, `timeadd`\n\n" +
			"**Boolean:** `alltrue`, `anytrue`\n\n" +
			"**Error Handling:** `try`, `can`, `fail`\n\n" +
			"`fail(message)` stops rendering with the message as error, e.g. `${contains(vlans, vlan) ? vlan : fail(\"VLAN ${vlan} is not defined\")}`. " +
			"Errors are only reported for the selected branch of a conditional (or `%{ if }` directive), and `try` and `can` catch the error.\n\n" +
			"**Network:** `parse_vlans`, `expand_interfaces`\n\n" +
			"`parse_vlans(vlans)` converts VLANs in CLI notation (a number, a string such as `\"10,20-29\"`, or a list of them) " +
			"to the `ids` and `ranges` object the device data models use for VLAN lists, e.g. `parse_vlans([10, \"20-29\"])` returns " +
			"`{ids = [10], ranges = [{from = 20, to = 29}]}`, " +
			"for use as `trunk_allowed_vlans: ${jsonencode(parse_vlans(vlans))}` (nxos) or `trunk_allowed_vlans: {vlans: ${jsonencode(parse_vlans(vlans))}}` (iosxe). " +
			"An empty list returns an empty object and null returns null. " +
			"Invalid VLANs (other than IDs from 1 to 4094 and ranges of them, e.g. `all`) are reported as errors.\n\n" +
			"`expand_interfaces(interfaces)` expands interface ranges in CLI notation (a string such as `\"1/10,1/20-23\"`, or a list of them) " +
			"to a list of interface IDs, e.g. `[\"1/10\", \"1/20\", \"1/21\", \"1/22\", \"1/23\"]`, in the given order. A range applies to the last number of an ID " +
			"(e.g. `1/1/1-4` for breakout ports, `10-12` for port-channels) and covers at most 1024 interfaces.",
		Parameters: []function.Parameter{
			function.ListParameter{
				Name:                "yaml_strings",
				ElementType:         types.StringType,
				MarkdownDescription: "List of YAML strings to decode and merge into the base model.",
			},
			function.DynamicParameter{
				Name:                "model",
				MarkdownDescription: "HCL model variable to merge on top of the YAML strings.",
			},
			function.StringParameter{
				Name:                "defaults_yaml",
				MarkdownDescription: "Module defaults YAML string. User defaults from model override these.",
			},
			function.DynamicParameter{
				Name:                "file_templates",
				MarkdownDescription: "Map of file path to pre-read file content for file-type templates.",
			},
			function.ListParameter{
				Name:                "managed_devices",
				ElementType:         types.StringType,
				MarkdownDescription: "List of device names to manage. Empty list means all devices.",
			},
			function.ListParameter{
				Name:                "managed_device_groups",
				ElementType:         types.StringType,
				MarkdownDescription: "List of device group names to manage. Empty list means all device groups.",
			},
		},
		Return: function.ObjectReturn{
			AttributeTypes: map[string]attr.Type{
				"raw":              types.DynamicType,
				"resolved":         types.DynamicType,
				"provider_devices": types.DynamicType,
			},
		},
	}
}

func (r RenderDeviceConfigsFunction) Run(ctx context.Context, req function.RunRequest, resp *function.RunResponse) {
	var yamlStrings []string
	var modelDynamic types.Dynamic
	var defaultsYaml string
	var fileTemplatesDynamic types.Dynamic
	var managedDevicesTF []string
	var managedGroupsTF []string

	resp.Error = function.ConcatFuncErrors(req.Arguments.Get(ctx, &yamlStrings, &modelDynamic, &defaultsYaml, &fileTemplatesDynamic, &managedDevicesTF, &managedGroupsTF))
	if resp.Error != nil {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	// 1-4. Merge YAML strings, HCL model and defaults
	model, defaults, err := mergeRenderInputs(yamlStrings, modelDynamic, defaultsYaml)
	if err != nil {
		resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError("Error "+funcErrorText(err)))
		return
	}

	// 5. Extract file_templates from Dynamic
	fileTemplates, err := extractFileTemplates(fileTemplatesDynamic)
	if err != nil {
		resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError("Error "+funcErrorText(err)))
		return
	}

	// 6. Discover architecture and build provider_devices
	arch, err := discoverArchitecture(model)
	if err != nil {
		resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError("Error discovering architecture: "+funcErrorText(err)))
		return
	}
	defaultManaged := getBoolVal(getMapVal(getMapVal(defaults, arch), "devices"), "managed", true)
	providerDevices := buildProviderDevices(model, arch, defaultManaged)

	// 7. Run the render pipeline with !env tags preserved in variables, so that
	// no secrets end up in the raw output
	result, err := renderDeviceConfigs(model, fileTemplates, managedDevicesTF, managedGroupsTF, defaults, false)
	if err != nil {
		resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError("Error rendering device configs: "+funcErrorText(err)))
		return
	}

	// 8. Produce raw output (strip nulls, preserve !env tags)
	rawResult := stripNulls(result)
	rawDynamic, err := convertNativeToDynamic(ctx, rawResult)
	if err != nil {
		resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError("Error converting raw result: "+funcErrorText(err)))
		return
	}

	// 9. Produce resolved output: run the render pipeline again with !env tags
	// resolved in variables, so that they can be used within strings
	// (e.g. "Bearer ${token}"), then resolve remaining !env tags, strip nulls.
	// The second render is skipped if the model contains no tags, as the result
	// would be identical. Without tags in the model and the result (file
	// templates may add them), the resolved output is the raw output, which is
	// reused.
	modelTags := containsYamlTags(model)
	resolvedDynamic := rawDynamic
	if modelTags || (len(fileTemplates) > 0 && containsYamlTags(result)) {
		resolvedRender := result
		if modelTags {
			resolvedRender, err = renderDeviceConfigs(model, fileTemplates, managedDevicesTF, managedGroupsTF, defaults, true)
			if err != nil {
				resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError("Error rendering device configs: "+funcErrorText(resolvedRenderError(err, model))))
				return
			}
		}
		resolvedNative, err := resolveYamlTags(resolvedRender)
		if err != nil {
			resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError("Error resolving YAML tags: "+funcErrorText(err)))
			return
		}
		if resolvedDynamic, err = convertNativeToDynamic(ctx, stripNulls(resolvedNative)); err != nil {
			resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError("Error converting resolved result: "+funcErrorText(err)))
			return
		}
	}

	// 10. Produce provider_devices output
	pdResult := stripNulls(providerDevices)
	pdDynamic, err := convertNativeToDynamic(ctx, pdResult)
	if err != nil {
		resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError("Error converting provider_devices: "+funcErrorText(err)))
		return
	}

	// 11. Construct ObjectValue
	objValue, diags := types.ObjectValue(
		map[string]attr.Type{
			"raw":              types.DynamicType,
			"resolved":         types.DynamicType,
			"provider_devices": types.DynamicType,
		},
		map[string]attr.Value{
			"raw":              rawDynamic,
			"resolved":         resolvedDynamic,
			"provider_devices": pdDynamic,
		},
	)
	if diags.HasError() {
		resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError(fmt.Sprintf("failed to construct result object: %s", diags)))
		return
	}

	resp.Error = function.ConcatFuncErrors(resp.Result.Set(ctx, objValue))
}

// renderContext holds parsed state for the rendering pipeline.
type renderContext struct {
	arch            string
	archConfig      map[string]any
	global          map[string]any
	devices         []any
	deviceGroups    []any
	interfaceGroups []any
	templates       map[string]map[string]any
	schemas         map[string]*variableSchema // parsed variable schemas, by template
	instances       []templateInstance         // parsed <arch>.template_instances
	fileTemplates   map[string]string
	defaultOrder    int
	defaultStage    string
	defaultManaged  bool
	defaultConfig   map[string]any // defaults[arch].devices.configuration
	// resolveVarTags resolves !env tags in template variables (including GLOBAL)
	// before rendering, so that they can be used within strings (e.g. "Bearer ${token}").
	resolveVarTags bool
	globalVar      any // value of the GLOBAL variable (archConfig, with tags resolved if resolveVarTags)
	// GLOBAL as a cty value, converted at most once per render on first use (see globalCtyValue)
	globalCty     cty.Value
	globalCtyErr  error
	globalCtyOnce sync.Once
	// globalCtyConversions counts conversions of GLOBAL (for tests)
	globalCtyConversions int
	// DEVICES as a cty value, converted at most once per render on first use (see devicesCtyValue)
	devicesCty     cty.Value
	devicesCtyErr  error
	devicesCtyOnce sync.Once
	// devicesCtyConversions counts conversions of DEVICES (for tests)
	devicesCtyConversions int
	// deviceIndex maps device names to their index in DEVICES (set by devicesCtyValue)
	deviceIndex map[string]int
	// ITEMS as a cty value, converted at most once per render on first use (see itemsCtyValue)
	itemsCty     cty.Value
	itemsCtyErr  error
	itemsCtyOnce sync.Once
	// itemsCtyConversions counts conversions of ITEMS (for tests)
	itemsCtyConversions int
	// varsMu guards groupSetVars and deviceVars, as devices are rendered
	// concurrently (see renderDevicesParallel)
	varsMu sync.Mutex
	// groupSetVars caches the merged global and device group variables by set
	// of device groups (see groupSetVariables)
	groupSetVars map[string]*cachedVariables
	// deviceVars caches the device groups and variables by device (see deviceVariables)
	deviceVars map[uintptr]*cachedDevice
	// noMemo turns off the per-device memo of set directives (for tests)
	noMemo bool
}

// globalCtyValue returns the GLOBAL variable (the whole architecture config) as
// a cty value. It is converted once per render, on first use, and shared by all
// devices and device groups: cty values are immutable, and converting the whole
// model per device made rendering time grow with devices × model size. Devices
// rendered concurrently wait for the conversion of the first one.
func (rctx *renderContext) globalCtyValue() (cty.Value, error) {
	rctx.globalCtyOnce.Do(func() {
		rctx.globalCty, rctx.globalCtyErr = nativeToCty(rctx.globalVar)
		rctx.globalCtyConversions++
	})
	return rctx.globalCty, rctx.globalCtyErr
}

// devicesNative returns the DEVICES variable: all devices of the model (also
// devices not managed in this run), in model order, each with its name, the
// names of the device groups it belongs to and its variables (global, device
// group and device variables, as seen by its device templates). The device
// groups are the defined device groups it belongs to (in device group order,
// membership in either direction), followed by the device groups it lists that
// are not defined (in the order listed), as in GLOBAL. It also sets deviceIndex.
func (rctx *renderContext) devicesNative() ([]any, error) {
	result := make([]any, 0, len(rctx.devices))
	rctx.deviceIndex = make(map[string]int, len(rctx.devices))
	for _, deviceRaw := range rctx.devices {
		device, ok := deviceRaw.(map[string]any)
		if !ok {
			continue
		}
		name := getStringVal(device, "name", "")
		groups := []any{}
		seen := map[string]bool{}
		for _, dgRaw := range rctx.deviceGroups {
			if dg, ok := dgRaw.(map[string]any); ok && deviceMatchesGroup(device, dg) {
				dgName := getStringVal(dg, "name", "")
				if !seen[dgName] {
					seen[dgName] = true
					groups = append(groups, dgName)
				}
			}
		}
		for _, dgName := range getStringSlice(device, "device_groups") {
			if !seen[dgName] {
				seen[dgName] = true
				groups = append(groups, dgName)
			}
		}
		deviceVars, err := buildDeviceVariables(rctx, device)
		if err != nil {
			return nil, fmt.Errorf("device %q: %w", name, err)
		}
		var variables any = deviceVars
		if rctx.resolveVarTags {
			variables = resolveYamlTagsLenient(variables)
		}
		// Template instances targeting the device (also if all of their items
		// are narrowed to other devices), in instance order
		instances := []any{}
		for _, inst := range rctx.instances {
			if inst.targets[name] {
				instances = append(instances, inst.name)
			}
		}
		if _, dup := rctx.deviceIndex[name]; !dup {
			rctx.deviceIndex[name] = len(result)
		}
		result = append(result, map[string]any{
			"name":               name,
			"device_groups":      groups,
			"template_instances": instances,
			"variables":          variables,
		})
	}
	return result, nil
}

// devicesCtyValue returns the DEVICES variable as a cty value. Like GLOBAL, it
// is converted once per render, on first use, and shared by all devices; the
// DEVICE variable of each device is its element of DEVICES. A conversion error
// names the device whose entry could not be converted.
func (rctx *renderContext) devicesCtyValue() (cty.Value, error) {
	rctx.devicesCtyOnce.Do(func() {
		devices, err := rctx.devicesNative()
		if err == nil {
			rctx.devicesCty, err = devicesToCty(devices)
		}
		rctx.devicesCtyErr = err
		rctx.devicesCtyConversions++
	})
	return rctx.devicesCty, rctx.devicesCtyErr
}

// itemsCtyValue returns the ITEMS variable (see itemsNative) as a cty value.
// Like GLOBAL and DEVICES, it is converted once per render, on first use, and
// shared by all devices.
func (rctx *renderContext) itemsCtyValue() (cty.Value, error) {
	rctx.itemsCtyOnce.Do(func() {
		rctx.itemsCty, rctx.itemsCtyErr = nativeToCty(rctx.itemsNative())
		rctx.itemsCtyConversions++
	})
	return rctx.itemsCty, rctx.itemsCtyErr
}

// devicesToCty converts the native DEVICES variable to a cty tuple, naming the
// device of an element that cannot be converted.
func devicesToCty(devices []any) (cty.Value, error) {
	if len(devices) == 0 {
		return cty.EmptyTupleVal, nil
	}
	elems := make([]cty.Value, len(devices))
	for i, d := range devices {
		v, err := nativeToCty(d)
		if err != nil {
			return cty.NilVal, fmt.Errorf("device %q: %w", getStringVal(toMapStringAny(d), "name", ""), err)
		}
		elems[i] = v
	}
	return cty.TupleVal(elems), nil
}

// varsToCty converts template variables to cty values and adds GLOBAL, DEVICES,
// DEVICE (the element of DEVICES of the named device, if device is set) and
// ITEMS, unless a user variable of the same name takes precedence. If resolveVarTags
// is set, !env tags in all variables except GLOBAL (which is resolved once in
// extractRenderContext) are resolved, leaving tags of unset environment
// variables unchanged.
func (rctx *renderContext) varsToCty(vars map[string]any, device string) (map[string]cty.Value, error) {
	result, err := rctx.userVarsToCty(vars)
	if err != nil {
		return nil, err
	}
	if _, ok := result["GLOBAL"]; !ok {
		global, err := rctx.globalCtyValue()
		if err != nil {
			return nil, fmt.Errorf("key %q: %w", "GLOBAL", err)
		}
		result["GLOBAL"] = global
	}
	_, userDevices := result["DEVICES"]
	_, userDevice := result["DEVICE"]
	if !userDevices || (!userDevice && device != "") {
		devices, err := rctx.devicesCtyValue()
		if err != nil {
			return nil, fmt.Errorf("key %q: %w", "DEVICES", err)
		}
		if !userDevices {
			result["DEVICES"] = devices
		}
		if i, ok := rctx.deviceIndex[device]; ok && !userDevice && device != "" {
			result["DEVICE"] = devices.Index(cty.NumberIntVal(int64(i)))
		}
	}
	if _, ok := result["ITEMS"]; !ok {
		items, err := rctx.itemsCtyValue()
		if err != nil {
			return nil, fmt.Errorf("key %q: %w", "ITEMS", err)
		}
		result["ITEMS"] = items
	}
	return result, nil
}

// userVarsToCty converts user variables to cty values, resolving !env tags in
// all variables except GLOBAL if resolveVarTags is set.
func (rctx *renderContext) userVarsToCty(vars map[string]any) (map[string]cty.Value, error) {
	if rctx.resolveVarTags {
		resolved := make(map[string]any, len(vars))
		for k, v := range vars {
			if k == "GLOBAL" {
				resolved[k] = v
				continue
			}
			resolved[k] = resolveYamlTagsLenient(v)
		}
		vars = resolved
	}
	return nativeToCtyMap(vars)
}

// overlayVarsToCty returns the converted variables of base with the overlay
// variables replacing those of base, converting only the overlay variables.
// User variables of the overlay take precedence over the built-in variables of
// base.
func (rctx *renderContext) overlayVarsToCty(base *templateVars, overlay map[string]any) (map[string]cty.Value, error) {
	baseValues, err := base.get()
	if err != nil {
		return nil, err
	}
	overlayValues, err := rctx.userVarsToCty(overlay)
	if err != nil {
		return nil, err
	}
	result := make(map[string]cty.Value, len(baseValues)+len(overlayValues))
	for k, v := range baseValues {
		result[k] = v
	}
	for k, v := range overlayValues {
		result[k] = v
	}
	return result, nil
}

// templateVars holds the template variables of a device, device group,
// template or template instance and converts them to cty on first use, so that
// devices without templates or ${...} expressions skip the conversion
// entirely. Variables derived from other variables (see derive) only hold and
// convert the variables that differ.
type templateVars struct {
	rctx  *renderContext
	label string // error context, e.g. `group "leafs" vars`
	// native are the variables, or if base is set, the variables that differ
	// from the variables of base
	native map[string]any
	device string        // name of the device rendered, for the DEVICE variable (not added if empty)
	base   *templateVars // if set, the variables are those of base with native replacing them
	values map[string]cty.Value
	err    error
	done   bool
	// shadowsBuiltin is set if a user variable replaces a built-in variable
	// (GLOBAL, DEVICES, DEVICE or ITEMS), known once the values are converted
	shadowsBuiltin bool
	// deviceMemo is the memo of set directives of the device, kept by the
	// variables of the device (those without base), created on first use
	deviceMemo *deviceMemo
}

func newTemplateVars(rctx *renderContext, label string, native map[string]any, device string) *templateVars {
	return &templateVars{rctx: rctx, label: label, native: native, device: device}
}

func (v *templateVars) get() (map[string]cty.Value, error) {
	if !v.done {
		if v.base != nil {
			// overlayVarsToCty converts the base variables first
			v.values, v.err = v.rctx.overlayVarsToCty(v.base, v.native)
			v.shadowsBuiltin = v.base.shadowsBuiltin
		} else {
			v.values, v.err = v.rctx.varsToCty(v.native, v.device)
		}
		for k := range v.native {
			if builtinVariables[k] {
				v.shadowsBuiltin = true
			}
		}
		if v.err != nil {
			v.err = fmt.Errorf("%s: %w", v.label, v.err)
		}
		v.done = true
	}
	return v.values, v.err
}

// memo returns the memo of set directives of the device, or nil if the
// variables have no device or a user variable replaces a built-in variable,
// as the memo assumes the built-in variables of the device. It must be called
// after get. The memo is shared by all variables derived from the variables
// of the device (see prepareDevice), and only kept while they are: a device
// is rendered by one goroutine, so it needs no lock.
func (v *templateVars) memo() *deviceMemo {
	if v.device == "" || v.shadowsBuiltin || v.rctx.noMemo {
		return nil
	}
	root := v
	for root.base != nil {
		root = root.base
	}
	if root.deviceMemo == nil {
		root.deviceMemo = newDeviceMemo()
	}
	return root.deviceMemo
}

// renderDeviceTemplate renders a template (file or CLI template) of a device
// with the variables, using the memo of set directives of the device. All
// templates rendered for a device go through it or renderDeviceTemplateValue.
func renderDeviceTemplate(content string, vars *templateVars) (string, error) {
	values, err := vars.get()
	if err != nil {
		return "", err
	}
	return renderHCLTemplateMemo(content, values, deviceTemplateFunctions, vars)
}

// renderDeviceTemplateValue renders a template string of a device's model
// (model templates, configurations, interface groups) to a native value with
// the variables (see renderHCLTemplateValue), using the memo of set
// directives of the device.
func renderDeviceTemplateValue(content string, vars *templateVars) (any, error) {
	values, err := vars.get()
	if err != nil {
		return nil, err
	}
	return renderHCLTemplateValueMemo(content, values, deviceTemplateFunctions, vars)
}

// matchedGroup is a device group the device belongs to, with the variables of its templates.
type matchedGroup struct {
	group map[string]any
	name  string
	scope *varScope
}

// renderDeviceConfigs is the core pipeline.
// If resolveVarTags is set, !env tags in template variables are resolved before rendering.
func renderDeviceConfigs(model map[string]any, fileTemplates map[string]string, managedDevices, managedGroups []string, defaults map[string]any, resolveVarTags bool) (map[string]any, error) {
	render := func(memo bool) (map[string]any, error) {
		return renderDeviceConfigsMemo(model, fileTemplates, managedDevices, managedGroups, defaults, resolveVarTags, memo)
	}
	if deviceMemoCheck != nil {
		return deviceMemoCheck(render)
	}
	return render(deviceMemoEnabled)
}

// deviceMemoCheck, if set (by tests), renders in place of renderDeviceConfigs,
// to compare the results with and without the memo of set directives.
var deviceMemoCheck func(render func(memo bool) (map[string]any, error)) (map[string]any, error)

// renderDeviceConfigsMemo is renderDeviceConfigs, with the memo of set
// directives if memo is set (see device_memo.go).
func renderDeviceConfigsMemo(model map[string]any, fileTemplates map[string]string, managedDevices, managedGroups []string, defaults map[string]any, resolveVarTags, memo bool) (map[string]any, error) {
	// 1. Discover architecture
	arch, err := discoverArchitecture(model)
	if err != nil {
		return nil, err
	}

	// 2. Extract context
	rctx, err := extractRenderContext(model, arch, fileTemplates, defaults, resolveVarTags)
	if err != nil {
		return nil, err
	}
	rctx.noMemo = !memo

	// 3. Filter managed devices
	managed := filterManagedDevices(rctx, managedDevices, managedGroups)

	// The devices are rendered on up to renderWorkers goroutines (see
	// forEachParallel). Rendering a device only reads the render context,
	// except for its caches, which are safe for concurrent use (see
	// globalCtyValue, groupSetVariables); results and errors are kept by
	// device, so that the result and the error, of the first failing device
	// in model order, are the same as of a serial render.
	devices := make([]map[string]any, 0, len(managed))
	for _, deviceRaw := range managed {
		if device, ok := deviceRaw.(map[string]any); ok {
			devices = append(devices, device)
		}
	}
	workers := renderWorkers()
	renderedDevices := make([]any, len(devices))
	errs := make([]error, len(devices))
	firstError := func() error {
		for i, err := range errs {
			if err != nil {
				return fmt.Errorf("device %v: %w", getStringVal(devices[i], "name", ""), err)
			}
		}
		return nil
	}

	// 4. A plain model (see plainModel) skips the render pipeline
	if rctx.plainModel() {
		forEachParallel(len(devices), workers, func(i int) {
			renderedDevices[i], errs[i] = rctx.renderPlainDevice(devices[i])
		})
		if err := firstError(); err != nil {
			return nil, err
		}
		return map[string]any{arch: map[string]any{"devices": renderedDevices}}, nil
	}

	// 5. Process each device. With variable schemas, the variables of every
	// device are prepared and checked first, so that schema errors are
	// reported before templates fail on the same variables.
	prepared := make([]*preparedDevice, len(devices))
	if len(rctx.schemas) > 0 {
		checks := make([][]error, len(devices))
		forEachParallel(len(devices), workers, func(i int) {
			if prepared[i], errs[i] = prepareDevice(rctx, devices[i]); errs[i] == nil {
				checks[i] = prepared[i].checkSchemas()
			}
		})
		var problems []deviceProblem
		for i := range devices {
			if errs[i] != nil {
				return nil, firstError()
			}
			for _, err := range checks[i] {
				problems = append(problems, deviceProblem{device: prepared[i].name, err: err})
			}
		}
		if err := joinDeviceProblems(problems); err != nil {
			return nil, err
		}
	}
	forEachParallel(len(devices), workers, func(i int) {
		p := prepared[i]
		if p == nil {
			if p, errs[i] = prepareDevice(rctx, devices[i]); errs[i] != nil {
				return
			}
		}
		// The variables of the device, with its memo of set directives, are
		// only kept while it is rendered
		prepared[i] = nil
		renderedDevices[i], errs[i] = p.render()
	})
	if err := firstError(); err != nil {
		return nil, err
	}

	// 6. Return result
	return map[string]any{
		arch: map[string]any{
			"devices": renderedDevices,
		},
	}, nil
}

func discoverArchitecture(model map[string]any) (string, error) {
	var arch string
	for k := range model {
		if k == "defaults" {
			continue
		}
		if arch != "" {
			return "", fmt.Errorf("multiple architecture keys found: %q and %q", arch, k)
		}
		arch = k
	}
	if arch == "" {
		return "", fmt.Errorf("no architecture key found in model (only 'defaults' present)")
	}
	return arch, nil
}

// validateTemplateReferences checks the templates lists of global, the device
// groups and the devices: each name must be a template of type file, model or
// cli, as a misspelled name would otherwise not apply the template without
// notice. All problems are returned at once, each with the path of the list.
func validateTemplateReferences(archConfig map[string]any, templates map[string]map[string]any) error {
	var errs []error
	check := func(path string, owner map[string]any) {
		for _, name := range getStringSlice(owner, "templates") {
			tmpl, ok := templates[name]
			if !ok {
				errs = append(errs, fmt.Errorf("%s: unknown template %q", path, name))
				continue
			}
			switch t := getStringVal(tmpl, "type", ""); t {
			case "file", "model", "cli":
			default:
				errs = append(errs, fmt.Errorf("%s: template %q has unsupported type %q", path, name, t))
			}
		}
	}
	check("global.templates", getMapVal(archConfig, "global"))
	for i, dgRaw := range getSliceVal(archConfig, "device_groups") {
		if dg := toMapStringAny(dgRaw); dg != nil {
			check(fmt.Sprintf("device_groups[%s].templates", listEntryName(dg, i)), dg)
		}
	}
	for i, dRaw := range getSliceVal(archConfig, "devices") {
		if d := toMapStringAny(dRaw); d != nil {
			check(fmt.Sprintf("devices[%s].templates", listEntryName(d, i)), d)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("invalid template references:\n%w", errors.Join(errs...))
	}
	return nil
}

// listEntryName returns the name of a list entry, or its index if it has none.
func listEntryName(m map[string]any, index int) string {
	if name := getStringVal(m, "name", ""); name != "" {
		return name
	}
	return fmt.Sprint(index)
}

func extractRenderContext(model map[string]any, arch string, fileTemplates map[string]string, defaults map[string]any, resolveVarTags bool) (*renderContext, error) {
	archConfig := getMapVal(model, arch)
	var globalVar any = archConfig
	if resolveVarTags {
		globalVar = resolveYamlTagsLenient(archConfig)
	}
	defaultsArch := getMapVal(defaults, arch)

	// Parse templates into lookup map
	templatesList := getSliceVal(archConfig, "templates")
	templates := make(map[string]map[string]any, len(templatesList))
	for _, t := range templatesList {
		if tm, ok := t.(map[string]any); ok {
			if name, ok := tm["name"].(string); ok {
				templates[name] = tm
			}
		}
	}

	devices := getSliceVal(archConfig, "devices")
	deviceGroups := getSliceVal(archConfig, "device_groups")
	refErr := validateTemplateReferences(archConfig, templates)
	schemas, schemaErr := parseTemplateSchemas(templates, fileTemplates)
	instances, err := parseTemplateInstances(archConfig, templates, devices, deviceGroups)
	if err == nil {
		err = checkInstanceVariables(instances, schemas)
	}
	if err := errors.Join(refErr, schemaErr, err); err != nil {
		return nil, err
	}

	return &renderContext{
		arch:            arch,
		archConfig:      archConfig,
		global:          getMapVal(archConfig, "global"),
		devices:         devices,
		deviceGroups:    deviceGroups,
		instances:       instances,
		interfaceGroups: getSliceVal(archConfig, "interface_groups"),
		templates:       templates,
		schemas:         schemas,
		fileTemplates:   fileTemplates,
		defaultOrder:    getIntVal(getMapVal(defaultsArch, "templates"), "order", 0),
		defaultStage:    getStringVal(getMapVal(defaultsArch, "templates"), "stage", "post"),
		defaultManaged:  getBoolVal(getMapVal(defaultsArch, "devices"), "managed", true),
		defaultConfig:   getMapVal(getMapVal(defaultsArch, "devices"), "configuration"),
		resolveVarTags:  resolveVarTags,
		globalVar:       globalVar,
	}, nil
}

func filterManagedDevices(rctx *renderContext, managedDevices, managedGroups []string) []any {
	if len(managedDevices) == 0 && len(managedGroups) == 0 {
		return rctx.devices
	}

	managedDeviceSet := toStringSet(managedDevices)
	managedGroupSet := toStringSet(managedGroups)

	var result []any
	for _, deviceRaw := range rctx.devices {
		device, ok := deviceRaw.(map[string]any)
		if !ok {
			continue
		}
		name := getStringVal(device, "name", "")

		// Check managed_devices filter
		if len(managedDeviceSet) > 0 && !managedDeviceSet[name] {
			continue
		}

		// Check managed_device_groups filter
		if len(managedGroupSet) > 0 {
			if !deviceInAnyManagedGroup(device, rctx.deviceGroups, managedGroupSet) {
				continue
			}
		}

		result = append(result, deviceRaw)
	}
	return result
}

func deviceInAnyManagedGroup(device map[string]any, deviceGroups []any, managedGroupSet map[string]bool) bool {
	deviceName := getStringVal(device, "name", "")
	deviceGroupNames := getStringSlice(device, "device_groups")

	for _, dgRaw := range deviceGroups {
		dg, ok := dgRaw.(map[string]any)
		if !ok {
			continue
		}
		dgName := getStringVal(dg, "name", "")
		if !managedGroupSet[dgName] {
			continue
		}
		// Bidirectional: device lists the group OR group lists the device
		if containsString(deviceGroupNames, dgName) {
			return true
		}
		if containsString(getStringSlice(dg, "devices"), deviceName) {
			return true
		}
	}
	return false
}

func deviceMatchesGroup(device map[string]any, group map[string]any) bool {
	deviceName := getStringVal(device, "name", "")
	dgName := getStringVal(group, "name", "")
	deviceGroupNames := getStringSlice(device, "device_groups")
	groupDeviceNames := getStringSlice(group, "devices")
	return containsString(deviceGroupNames, dgName) || containsString(groupDeviceNames, deviceName)
}

// preparedDevice is a device with its variables, ready to be rendered.
type preparedDevice struct {
	rctx    *renderContext
	device  map[string]any
	name    string
	ctyVars *templateVars
	scope   *varScope
	groups  []matchedGroup
	// items holds the checked variables of template instance items, computed
	// by checkSchemas
	items map[instanceItemKey]*templateVars
}

// renderSingleDevice processes one device through the full pipeline.
func renderSingleDevice(rctx *renderContext, device map[string]any) (map[string]any, error) {
	p, err := prepareDevice(rctx, device)
	if err != nil {
		return nil, err
	}
	return p.render()
}

// prepareDevice builds the variables of a device and its device groups.
func prepareDevice(rctx *renderContext, device map[string]any) (*preparedDevice, error) {
	p := &preparedDevice{rctx: rctx, device: device, name: getStringVal(device, "name", "")}

	// 4a. Build device variables (deep merge), converted to cty on first use;
	// templates with default variables see them below the device variables
	levels, deviceVars, err := rctx.deviceVariables(device)
	if err != nil {
		return p, fmt.Errorf("variables: %w", err)
	}
	p.ctyVars = newTemplateVars(rctx, "converting variables", deviceVars, p.name)
	p.scope = &varScope{rctx: rctx, device: device, levels: levels, vars: p.ctyVars}

	// Device groups of this device, each with its variables on top of the device variables
	for _, dg := range levels.groups {
		name := getStringVal(dg, "name", "")
		groupScope, err := p.scope.groupScope(dg)
		if err != nil {
			return p, fmt.Errorf("variables: %w", err)
		}
		p.groups = append(p.groups, matchedGroup{group: dg, name: name, scope: groupScope})
	}
	return p, nil
}

// render renders a prepared device.
func (p *preparedDevice) render() (map[string]any, error) {
	rctx, device, deviceName := p.rctx, p.device, p.name
	ctyVars, scope, groups := p.ctyVars, p.scope, p.groups

	// 4b. Process file templates
	globalFileTmpls, err := processFileTemplates(rctx, getStringSlice(rctx.global, "templates"), scope)
	if err != nil {
		return nil, fmt.Errorf("global file templates: %w", err)
	}

	var groupFileTmpls []map[string]any
	var groupModelTmpls []map[string]any
	var groupConfigs []map[string]any
	for _, g := range groups {
		// Group file templates with extra group variables
		ft, err := processFileTemplates(rctx, getStringSlice(g.group, "templates"), g.scope)
		if err != nil {
			return nil, fmt.Errorf("group %q file templates: %w", g.name, err)
		}
		groupFileTmpls = append(groupFileTmpls, ft...)

		// Group model templates
		mt, err := processModelTemplates(rctx, getStringSlice(g.group, "templates"), g.scope)
		if err != nil {
			return nil, fmt.Errorf("group %q model templates: %w", g.name, err)
		}
		groupModelTmpls = append(groupModelTmpls, mt)

		// Group configuration
		if cfg := getMapVal(g.group, "configuration"); len(cfg) > 0 {
			groupConfigs = append(groupConfigs, cfg)
		}
	}

	// Template instances that apply to the device
	instanceConfigs, instanceCli, err := renderTemplateInstances(rctx, deviceName, scope, p.items)
	if err != nil {
		return nil, err
	}

	deviceFileTmpls, err := processFileTemplates(rctx, getStringSlice(device, "templates"), scope)
	if err != nil {
		return nil, fmt.Errorf("device file templates: %w", err)
	}

	// 4c. Process model templates
	globalModelTmpl, err := processModelTemplates(rctx, getStringSlice(rctx.global, "templates"), scope)
	if err != nil {
		return nil, fmt.Errorf("global model templates: %w", err)
	}

	deviceModelTmpl, err := processModelTemplates(rctx, getStringSlice(device, "templates"), scope)
	if err != nil {
		return nil, fmt.Errorf("device model templates: %w", err)
	}

	// 4d. 10-level precedence cascade
	merged := make(map[string]any)
	// 1. Global file templates
	for _, ft := range globalFileTmpls {
		if _, err := MergeMaps(ft, merged, true); err != nil {
			return nil, fmt.Errorf("global file templates: %w", err)
		}
	}
	// 2. Global model templates
	if _, err := MergeMaps(globalModelTmpl, merged, true); err != nil {
		return nil, fmt.Errorf("global model templates: %w", err)
	}
	// 3. Global configuration
	if _, err := MergeMaps(deepCopy(getMapVal(rctx.global, "configuration")), merged, true); err != nil {
		return nil, fmt.Errorf("global configuration: %w", err)
	}
	// 4. Group file templates
	for _, ft := range groupFileTmpls {
		if _, err := MergeMaps(ft, merged, true); err != nil {
			return nil, fmt.Errorf("group file templates: %w", err)
		}
	}
	// 5. Group model templates
	for _, mt := range groupModelTmpls {
		if _, err := MergeMaps(mt, merged, true); err != nil {
			return nil, fmt.Errorf("group model templates: %w", err)
		}
	}
	// 6. Group configurations
	for _, gc := range groupConfigs {
		if _, err := MergeMaps(deepCopy(gc), merged, true); err != nil {
			return nil, fmt.Errorf("group configuration: %w", err)
		}
	}
	// 7. Template instances
	if err := checkInstanceConflicts(instanceConfigs); err != nil {
		return nil, err
	}
	for _, ic := range instanceConfigs {
		if _, err := MergeMaps(ic.config, merged, true); err != nil {
			return nil, fmt.Errorf("template instances: %w", err)
		}
	}
	// 8. Device file templates
	for _, ft := range deviceFileTmpls {
		if _, err := MergeMaps(ft, merged, true); err != nil {
			return nil, fmt.Errorf("device file templates: %w", err)
		}
	}
	// 9. Device model templates
	if _, err := MergeMaps(deviceModelTmpl, merged, true); err != nil {
		return nil, fmt.Errorf("device model templates: %w", err)
	}
	// 10. Device configuration
	if _, err := MergeMaps(deepCopy(getMapVal(device, "configuration")), merged, true); err != nil {
		return nil, fmt.Errorf("device configuration: %w", err)
	}

	// 4e. Final template pass
	merged, err = templatePassOnMap(merged, ctyVars)
	if err != nil {
		return nil, fmt.Errorf("final template pass: %w", err)
	}

	// 4e2. Apply defaults as fallbacks
	if len(rctx.defaultConfig) > 0 {
		applyDefaults(merged, rctx.defaultConfig)
	}

	// 4f. Interface groups
	igConfigs, err := resolveInterfaceGroupConfigs(rctx, ctyVars)
	if err != nil {
		return nil, fmt.Errorf("interface groups: %w", err)
	}
	if err := applyInterfaceGroups(merged, igConfigs); err != nil {
		return nil, fmt.Errorf("interface groups: %w", err)
	}

	// 4g. CLI templates
	cliTemplates, err := collectCliTemplates(rctx, device, scope, groups, instanceCli)
	if err != nil {
		return nil, fmt.Errorf("cli templates: %w", err)
	}

	// 4h. Assemble output
	return deviceOutput(rctx, device, merged, cliTemplates), nil
}

// deviceOutput assembles a rendered device.
func deviceOutput(rctx *renderContext, device, configuration map[string]any, cliTemplates []any) map[string]any {
	output := map[string]any{
		"name":          getStringVal(device, "name", ""),
		"managed":       getBoolVal(device, "managed", rctx.defaultManaged),
		"configuration": configuration,
		"cli_templates": cliTemplates,
	}
	// Copy optional metadata fields (omit if not present)
	for _, field := range []string{"url", "host", "protocol"} {
		if v, ok := device[field]; ok && v != nil {
			output[field] = v
		}
	}
	return output
}

// plainDeviceKeys are the keys a device of a plain model may have.
var plainDeviceKeys = map[string]bool{
	"name": true, "url": true, "host": true, "protocol": true,
	"managed": true, "configuration": true, "cli_templates": true,
}

// plainModel reports whether the model holds nothing but fully rendered
// devices, e.g. rendered by another module: devices with their
// name, url, host, protocol, managed, configuration and cli_templates only, no
// template expressions in their configurations, and no global, variables,
// device groups, interface groups, templates or template instances. Keys
// without a value, e.g. an empty global, count as absent.
func (rctx *renderContext) plainModel() bool {
	for k, v := range rctx.archConfig {
		if k != "devices" && !emptyValue(v) {
			return false
		}
	}
	for _, d := range rctx.devices {
		device, ok := d.(map[string]any)
		if !ok {
			return false
		}
		for k, v := range device {
			if !plainDeviceKeys[k] && !emptyValue(v) {
				return false
			}
		}
		if containsTemplate(device["configuration"]) {
			return false
		}
	}
	return true
}

// renderPlainDevice renders a device of a plain model (see plainModel), with
// the same output as the full pipeline: its configuration with the defaults
// applied, and its cli_templates. Without defaults, the configuration is
// handed on as it is, without copying it: the raw output copies it when
// removing null values, and the resolved output is either that copy or one
// made when resolving !env tags.
func (rctx *renderContext) renderPlainDevice(device map[string]any) (map[string]any, error) {
	config := getMapVal(device, "configuration")
	if len(rctx.defaultConfig) > 0 {
		// A copy, merged like the device configuration level of the full
		// pipeline (which leaves out null values), with the defaults applied
		merged := make(map[string]any, len(config))
		for k, v := range config {
			if v != nil {
				merged[k] = deepCopy(v)
			}
		}
		applyDefaults(merged, rctx.defaultConfig)
		config = merged
	}
	// Only the device's own cli_templates: a plain model has no templates
	cliTemplates, err := collectCliTemplates(rctx, device, nil, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("cli templates: %w", err)
	}
	return deviceOutput(rctx, device, config, cliTemplates), nil
}

// containsTemplate reports whether a string in the value tree contains a
// template expression, which the final template pass renders.
func containsTemplate(v any) bool {
	switch val := v.(type) {
	case string:
		return deviceModelTemplate(val)
	case map[string]any:
		for _, item := range val {
			if containsTemplate(item) {
				return true
			}
		}
	case []any:
		for _, item := range val {
			if containsTemplate(item) {
				return true
			}
		}
	}
	return false
}

// emptyValue reports whether v is null, an empty map or an empty list.
func emptyValue(v any) bool {
	switch val := v.(type) {
	case nil:
		return true
	case map[string]any:
		return len(val) == 0
	case []any:
		return len(val) == 0
	}
	return false
}

func processFileTemplates(rctx *renderContext, templateNames []string, source varSource) ([]map[string]any, error) {
	var results []map[string]any
	for _, name := range templateNames {
		tmpl, ok := rctx.templates[name]
		if !ok || getStringVal(tmpl, "type", "") != "file" {
			continue
		}
		filePath := getStringVal(tmpl, "file", "")
		content, ok := lookupFileTemplate(rctx.fileTemplates, filePath)
		if !ok {
			return nil, fmt.Errorf("file template %q (path %q) not found in file_templates parameter%s", name, filePath, fileTemplateHint(filePath))
		}
		vars, err := source.forTemplate(name)
		if err != nil {
			return nil, err
		}
		rendered, err := renderDeviceTemplate(content, vars)
		if err != nil {
			return nil, fmt.Errorf("rendering file template %q: %w", name, err)
		}
		decoded, err := yamlDecode(rendered)
		if err != nil {
			return nil, fmt.Errorf("decoding file template %q: %w", name, err)
		}
		// Convert nested maps too, like the model, as the final template pass
		// and the removal of null values only walk map[string]any
		if m, ok := orderedMapToPlainMap(decoded).(map[string]any); ok {
			results = append(results, m)
		}
	}
	return results, nil
}

// fileTemplateHint explains a file template that was not found if its path
// lacks the .tftpl extension, as modules such as nac-nxos only load file
// templates with that extension.
func fileTemplateHint(path string) string {
	if strings.HasSuffix(path, ".tftpl") {
		return ""
	}
	return " (file templates must have the .tftpl extension to be loaded by modules such as nac-nxos)"
}

func processModelTemplates(rctx *renderContext, templateNames []string, source varSource) (map[string]any, error) {
	merged := make(map[string]any)
	for _, name := range templateNames {
		tmpl, ok := rctx.templates[name]
		if !ok || getStringVal(tmpl, "type", "") != "model" {
			continue
		}
		config := getMapVal(tmpl, "configuration")
		if len(config) == 0 {
			continue
		}
		vars, err := source.forTemplate(name)
		if err != nil {
			return nil, err
		}
		rendered, err := renderTemplateValues(config, vars)
		if err != nil {
			return nil, fmt.Errorf("rendering model template %q: %w", name, err)
		}
		if m, ok := rendered.(map[string]any); ok {
			if _, err := MergeMaps(m, merged, true); err != nil {
				return nil, fmt.Errorf("model template %q: %w", name, err)
			}
		}
	}
	return merged, nil
}

// renderTemplateValues walks a native value tree and renders the string values
// containing a template interpolation (${...}) or directive (%{...}), e.g.
// "%{ if x }a%{ else }b%{ endif }". Other values are returned unchanged.
// Variables are only converted if a string contains a template.
func renderTemplateValues(v any, vars *templateVars) (any, error) {
	switch val := v.(type) {
	case map[string]any:
		result := make(map[string]any, len(val))
		for k, item := range val {
			rendered, err := renderTemplateValues(item, vars)
			if err != nil {
				return nil, err
			}
			result[k] = rendered
		}
		return result, nil
	case []any:
		result := make([]any, len(val))
		for i, item := range val {
			rendered, err := renderTemplateValues(item, vars)
			if err != nil {
				return nil, err
			}
			result[i] = rendered
		}
		return result, nil
	case string:
		if !deviceModelTemplate(val) {
			return val, nil
		}
		return renderDeviceTemplateValue(val, vars)
	default:
		return v, nil
	}
}

func templatePassOnMap(m map[string]any, vars *templateVars) (map[string]any, error) {
	if len(m) == 0 {
		return m, nil
	}
	rendered, err := renderTemplateValues(m, vars)
	if err != nil {
		return nil, err
	}
	if result, ok := rendered.(map[string]any); ok {
		return result, nil
	}
	return m, nil
}

func resolveInterfaceGroupConfigs(rctx *renderContext, vars *templateVars) (map[string]map[string]any, error) {
	igConfigs := make(map[string]map[string]any)
	for _, igRaw := range rctx.interfaceGroups {
		ig, ok := igRaw.(map[string]any)
		if !ok {
			continue
		}
		name := getStringVal(ig, "name", "")
		if name == "" {
			continue
		}
		config := getMapVal(ig, "configuration")
		if len(config) == 0 {
			igConfigs[name] = map[string]any{}
			continue
		}
		rendered, err := renderTemplateValues(config, vars)
		if err != nil {
			return nil, fmt.Errorf("interface group %q: %w", name, err)
		}
		if m, ok := rendered.(map[string]any); ok {
			igConfigs[name] = m
		}
	}
	return igConfigs, nil
}

func applyInterfaceGroups(config map[string]any, igConfigs map[string]map[string]any) error {
	interfaces := getMapVal(config, "interfaces")
	if len(interfaces) == 0 || len(igConfigs) == 0 {
		return nil
	}
	for typeName, typeVal := range interfaces {
		items, ok := typeVal.([]any)
		if !ok {
			continue
		}
		for i, itemRaw := range items {
			itemMap := toMapStringAny(itemRaw)
			if itemMap == nil {
				continue
			}
			// Recurse into subinterfaces first
			if subsRaw, ok := itemMap["subinterfaces"]; ok {
				if subs, ok := subsRaw.([]any); ok {
					for j, subRaw := range subs {
						subMap := toMapStringAny(subRaw)
						if subMap == nil {
							continue
						}
						merged, err := applyInterfaceGroupToItem(subMap, igConfigs)
						if err != nil {
							return fmt.Errorf("interface %q subinterface: %w", typeName, err)
						}
						subs[j] = merged
					}
					itemMap["subinterfaces"] = subs
				}
			}
			merged, err := applyInterfaceGroupToItem(itemMap, igConfigs)
			if err != nil {
				return fmt.Errorf("interface %q: %w", typeName, err)
			}
			items[i] = merged
		}
		interfaces[typeName] = items
	}
	config["interfaces"] = interfaces
	return nil
}

// toMapStringAny converts *OrderedMap or map[string]any to map[string]any.
func toMapStringAny(v any) map[string]any {
	switch val := v.(type) {
	case map[string]any:
		return val
	case *OrderedMap:
		result := make(map[string]any, val.Len())
		for _, e := range val.Entries() {
			result[e.Key] = e.Value
		}
		return result
	}
	return nil
}

func applyInterfaceGroupToItem(item map[string]any, igConfigs map[string]map[string]any) (map[string]any, error) {
	groups := getStringSlice(item, "interface_groups")
	if len(groups) == 0 {
		return item, nil
	}
	merged := make(map[string]any)
	for _, g := range groups {
		if cfg, ok := igConfigs[g]; ok {
			if _, err := MergeMaps(deepCopy(cfg), merged, true); err != nil {
				return nil, fmt.Errorf("interface group %q: %w", g, err)
			}
		}
	}
	if _, err := MergeMaps(item, merged, true); err != nil {
		return nil, err
	}
	return merged, nil
}

// applyDefaults recursively applies default values as fallbacks into a config map.
// For each key in defaults:
//   - Missing from config → set from defaults (scalars only when inListItem)
//   - Both are maps → recurse
//   - Config has array, defaults has map → apply defaults to each array item
//   - Config has scalar → skip (config value takes precedence)
//
// When applying defaults to list items, new map sub-trees are not added —
// only scalar values and recursion into already-existing maps.
func applyDefaults(config map[string]any, defaults map[string]any) {
	for key, defVal := range defaults {
		configVal, exists := config[key]
		if !exists {
			// A copy, as the defaults are shared by all devices, which are
			// rendered concurrently and whose configurations may be changed
			// later (e.g. by interface groups)
			config[key] = deepCopy(defVal)
			continue
		}

		defMap := toMapStringAny(defVal)
		if defMap == nil {
			// Default is a scalar, config already has this key — skip
			continue
		}

		configMap := toMapStringAny(configVal)
		if configMap != nil {
			// Both are maps — recurse
			applyDefaults(configMap, defMap)
			config[key] = configMap
			continue
		}

		if configSlice, ok := configVal.([]any); ok {
			// Config has array, defaults has map — apply to each item
			for i, item := range configSlice {
				itemMap := toMapStringAny(item)
				if itemMap != nil {
					applyDefaults(itemMap, defMap)
					configSlice[i] = itemMap
				}
			}
			continue
		}
	}
}

// collectCliTemplates collects the CLI templates of a device: global, device
// group, template instance, device templates and direct cli_templates entries,
// in increasing order of precedence. The Terraform modules use the names as
// resource keys, so an entry replaces an earlier entry with the same name in
// place (e.g. a template assigned globally and to the device, or a direct entry
// overriding a template).
func collectCliTemplates(rctx *renderContext, device map[string]any, scope *varScope, groups []matchedGroup, instanceCli []any) ([]any, error) {
	var result []any
	index := make(map[string]int)
	add := func(entry any) {
		name := getStringVal(toMapStringAny(entry), "name", "")
		if i, ok := index[name]; ok && name != "" {
			result[i] = entry
			return
		}
		index[name] = len(result)
		result = append(result, entry)
	}

	render := func(name, content string, source varSource) (string, error) {
		vars, err := source.forTemplate(name)
		if err != nil {
			return "", err
		}
		return renderDeviceTemplate(content, vars)
	}

	// Global CLI templates
	for _, name := range getStringSlice(rctx.global, "templates") {
		tmpl, ok := rctx.templates[name]
		if !ok || getStringVal(tmpl, "type", "") != "cli" {
			continue
		}
		content := getStringVal(tmpl, "content", "")
		if content == "" {
			continue
		}
		rendered, err := render(name, content, scope)
		if err != nil {
			return nil, fmt.Errorf("global cli template %q: %w", name, err)
		}
		add(map[string]any{
			"name":    name,
			"content": rendered,
			"order":   getIntVal(tmpl, "order", rctx.defaultOrder),
			"stage":   getStringVal(tmpl, "stage", rctx.defaultStage),
		})
	}

	// Group CLI templates
	for _, g := range groups {
		dg, dgName := g.group, g.name
		for _, name := range getStringSlice(dg, "templates") {
			tmpl, ok := rctx.templates[name]
			if !ok || getStringVal(tmpl, "type", "") != "cli" {
				continue
			}
			content := getStringVal(tmpl, "content", "")
			if content == "" {
				continue
			}
			rendered, err := render(name, content, g.scope)
			if err != nil {
				return nil, fmt.Errorf("group %q cli template %q: %w", dgName, name, err)
			}
			add(map[string]any{
				"name":    fmt.Sprintf("%s/%s", name, dgName),
				"content": rendered,
				"order":   getIntVal(tmpl, "order", rctx.defaultOrder),
				"stage":   getStringVal(tmpl, "stage", rctx.defaultStage),
			})
		}
	}

	// Template instance CLI templates (rendered by renderTemplateInstances)
	for _, entry := range instanceCli {
		add(entry)
	}

	// Device CLI templates
	for _, name := range getStringSlice(device, "templates") {
		tmpl, ok := rctx.templates[name]
		if !ok || getStringVal(tmpl, "type", "") != "cli" {
			continue
		}
		content := getStringVal(tmpl, "content", "")
		if content == "" {
			continue
		}
		rendered, err := render(name, content, scope)
		if err != nil {
			return nil, fmt.Errorf("device cli template %q: %w", name, err)
		}
		add(map[string]any{
			"name":    name,
			"content": rendered,
			"order":   getIntVal(tmpl, "order", rctx.defaultOrder),
			"stage":   getStringVal(tmpl, "stage", rctx.defaultStage),
		})
	}

	// Direct device cli_templates
	if directCli := getSliceVal(device, "cli_templates"); len(directCli) > 0 {
		for _, cli := range directCli {
			if m, ok := cli.(map[string]any); ok {
				if _, hasOrder := m["order"]; !hasOrder {
					m["order"] = rctx.defaultOrder
				}
				if _, hasStage := m["stage"]; !hasStage {
					m["stage"] = rctx.defaultStage
				}
			}
		}
		for _, entry := range directCli {
			add(entry)
		}
	}

	if result == nil {
		result = []any{}
	}
	return result, nil
}

// orderedMapToPlainMap recursively converts *OrderedMap trees to map[string]any.
func orderedMapToPlainMap(v any) any {
	switch val := v.(type) {
	case *OrderedMap:
		result := make(map[string]any, val.Len())
		for _, e := range val.Entries() {
			result[e.Key] = orderedMapToPlainMap(e.Value)
		}
		return result
	case []any:
		result := make([]any, len(val))
		for i, item := range val {
			result[i] = orderedMapToPlainMap(item)
		}
		return result
	default:
		return v
	}
}

// stripNulls recursively removes keys with nil values from maps.
func stripNulls(v any) any {
	switch val := v.(type) {
	case map[string]any:
		result := make(map[string]any, len(val))
		for k, v := range val {
			if v == nil {
				continue
			}
			result[k] = stripNulls(v)
		}
		return result
	case []any:
		result := make([]any, len(val))
		for i, item := range val {
			result[i] = stripNulls(item)
		}
		return result
	default:
		return v
	}
}

// buildProviderDevices extracts name/managed and connection fields (url/host/protocol)
// from all devices for provider configuration.
func buildProviderDevices(model map[string]any, arch string, defaultManaged bool) []any {
	archConfig := getMapVal(model, arch)
	devices := getSliceVal(archConfig, "devices")
	result := make([]any, 0, len(devices))
	for _, d := range devices {
		dm := toMapStringAny(d)
		if dm == nil {
			continue
		}
		pd := map[string]any{
			"name":    getStringVal(dm, "name", ""),
			"managed": getBoolVal(dm, "managed", defaultManaged),
		}
		// Copy optional connection fields (omit if not present)
		for _, field := range []string{"url", "host", "protocol"} {
			if v, ok := dm[field]; ok && v != nil {
				pd[field] = v
			}
		}
		result = append(result, pd)
	}
	return result
}

// --- Helper functions ---

func nativeToCtyMap(m map[string]any) (map[string]cty.Value, error) {
	result := make(map[string]cty.Value, len(m))
	for k, v := range m {
		ctyVal, err := nativeToCty(v)
		if err != nil {
			return nil, fmt.Errorf("key %q: %w", k, err)
		}
		result[k] = ctyVal
	}
	return result, nil
}

func getMapVal(m map[string]any, key string) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	if v, ok := m[key]; ok {
		if vm, ok := v.(map[string]any); ok {
			return vm
		}
		if om, ok := v.(*OrderedMap); ok {
			result := make(map[string]any, om.Len())
			for _, entry := range om.Entries() {
				result[entry.Key] = entry.Value
			}
			return result
		}
	}
	return map[string]any{}
}

func getSliceVal(m map[string]any, key string) []any {
	if m == nil {
		return nil
	}
	if v, ok := m[key]; ok {
		if vs, ok := v.([]any); ok {
			return vs
		}
	}
	return nil
}

func getStringVal(m map[string]any, key string, def string) string {
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return def
}

func getBoolVal(m map[string]any, key string, def bool) bool {
	if v, ok := m[key]; ok {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return def
}

func getIntVal(m map[string]any, key string, def int) int {
	if v, ok := m[key]; ok {
		switch n := v.(type) {
		case int:
			return n
		case int64:
			return int(n)
		case float64:
			return int(n)
		}
	}
	return def
}

func getStringSlice(m map[string]any, key string) []string {
	raw := getSliceVal(m, key)
	if raw == nil {
		return nil
	}
	result := make([]string, 0, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok {
			result = append(result, s)
		}
	}
	return result
}

func toStringSet(s []string) map[string]bool {
	if len(s) == 0 {
		return nil
	}
	m := make(map[string]bool, len(s))
	for _, v := range s {
		m[v] = true
	}
	return m
}

func containsString(s []string, val string) bool {
	for _, v := range s {
		if v == val {
			return true
		}
	}
	return false
}

func mergeShallow(base, overlay map[string]any) map[string]any {
	result := make(map[string]any, len(base)+len(overlay))
	for k, v := range base {
		result[k] = v
	}
	for k, v := range overlay {
		result[k] = v
	}
	return result
}

func normalizeToMapStringAny(val any) (map[string]any, bool) {
	switch v := val.(type) {
	case map[string]any:
		return v, true
	case *OrderedMap:
		result := make(map[string]any, v.Len())
		for _, entry := range v.Entries() {
			result[entry.Key] = entry.Value
		}
		return result, true
	}
	return nil, false
}
