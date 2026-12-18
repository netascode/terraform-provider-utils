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

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/function"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var _ function.Function = RenderModelFunction{}

func NewRenderModelFunction() function.Function {
	return &RenderModelFunction{}
}

type RenderModelFunction struct{}

func (r RenderModelFunction) Metadata(_ context.Context, req function.MetadataRequest, resp *function.MetadataResponse) {
	resp.Name = "render_model"
}

func (r RenderModelFunction) Definition(_ context.Context, _ function.DefinitionRequest, resp *function.DefinitionResponse) {
	resp.Definition = function.Definition{
		Summary: "Render an abstract data model into lower-level models with templates",
		MarkdownDescription: "Render an abstract data model (e.g. a fabric) into one lower-level model per target, e.g. a device (an `nxos` device, without device groups or templates) or a controller object (a Meraki network), " +
			"driven by a render spec in HCL. All logic specific to the abstract model is in the spec, its defaults (`defaults_yaml`) and its templates; the function is a generic engine. " +
			"The spec is all `*.hcl` files of `files`, read together in the order of their names (like the `.tf` files of a Terraform module), with these blocks:\n\n" +
			"- `spec` (one, required): `version`, the version of the spec format the spec is written for (currently `1`). A newer version is rejected with an error naming it, so an older provider never misreads a newer spec.\n" +
			"- `function \"name\"` (any number): a pure helper, usable in all expressions and templates, shaped like OpenTofu symbol library functions. Only `return` is required. `parameter \"name\"` blocks, in call order, each with an optional `type` (any value by default), `description`, `variadic` (the last parameter only: the remaining arguments as a list, `type` being the type of each argument) and `validation` blocks (`condition` and `error_message`, checked before the function is evaluated); optional `locals` (any order), `type` (the return type) and `description`. A function sees only its parameters (`param.<name>`), its locals (`local.<name>`) and the functions; functions can call each other, but not recursively.\n" +
			"- `targets`: `value`, a list (or set) of objects, one per target (e.g. a device or a controller object), each identified by a unique `name`.\n" +
			"- `target_locals` (any number): attributes evaluated per target and stored in the target. In a target local, `target.<own name>` is the attribute of the same name from `targets`, so it can default it. A target local can't be called `name`, which identifies the target.\n" +
			"- `locals` (any number): attributes evaluated once.\n" +
			"- `template \"name\"` (any number): a `file` (a template, `.tftpl`) or an inline `value`, optionally `when` and `for_each` (a list, whose element is `item`), rendered per target in the order of the spec.\n" +
			"- `output`: `path` (e.g. `nxos.devices`), `value` (the entry of the target, e.g. a device, without `configuration`, which is added) and `overrides` (a map merged last into the configuration). Without `path`, `value` is the whole document of a target and sees the rendered configuration as `configuration`, e.g. for controller models whose objects carry their settings at the top level (a Meraki network under `meraki.domains[].organizations[].networks[]`).\n\n" +
			"~> This function is intended for use within the [Network as Code](https://netascode.cisco.com/) Terraform modules and is not intended for standalone use.\n\n" +
			"~> This function is experimental and not covered by semantic versioning: its parameters, the render spec, the template functions and its results may change in any release, including minor and patch releases.\n\n" +
			"The YAML strings are merged; their `defaults` section is taken out of the model and merged on top of the `defaults` section of `defaults_yaml`, as in `render_device_configs`. " +
			"The function does not validate: the abstract model is checked by nac-validate (`nac validate`) before it is rendered. " +
			"Targets, target locals and locals are evaluated in the order of their references and may be defined in any order; cycles are reported. " +
			"Expressions and templates see `model` (the merged input without its `defaults` section, e.g. `model.fabric`), `defaults`, `local`, `targets` (the list of targets with their target locals; e.g. `{ for t in targets : t.name => t }` for a map by name), `target` and `item` (templates with `for_each`). " +
			"Template outputs are merged in order, and the overrides last, like `yaml_merge` merges YAML documents (as nac-yaml): maps deep, scalars replaced, lists of scalars appended, list items merged when the values of all their shared primitive attributes match and appended otherwise (unless a list has such duplicates, then items are appended). Overrides can therefore add to the configuration and change map values, but not change a value within a list item: an item with a changed value (e.g. `{ id = \"1/1\", description = \"X\" }`) is appended as another item. " +
			"Functions are those of `render_device_configs` plus `deepmerge(maps...)`, which merges like the engine, and `overlay(maps...)`, which merges like settings: maps deep, lists and scalars of later maps replace earlier ones, null arguments are skipped and a value that is a map in one argument and not in another is an error. The message of `fail()` is reported without the expression around it.\n\n" +
			"Returns `targets` (target name to YAML document) and `facts` (JSON of the targets and locals, for review and tests).",
		Parameters: []function.Parameter{
			function.ListParameter{
				Name:                "yaml_strings",
				ElementType:         types.StringType,
				MarkdownDescription: "YAML documents of the abstract model, merged in order.",
			},
			function.StringParameter{
				Name:                "defaults_yaml",
				MarkdownDescription: "The module's defaults, a YAML document with the single top-level key `defaults` (empty for none). The user's `defaults` section of the YAML documents overrides them.",
			},
			function.MapParameter{
				Name:                "files",
				ElementType:         types.StringType,
				MarkdownDescription: "The render spec (`*.hcl`) and the template `file`s, path to content.",
			},
		},
		Return: function.ObjectReturn{
			AttributeTypes: map[string]attr.Type{
				"targets": types.MapType{ElemType: types.StringType},
				"facts":   types.StringType,
			},
		},
	}
}

func (r RenderModelFunction) Run(ctx context.Context, req function.RunRequest, resp *function.RunResponse) {
	var yamlStrings []string
	var defaultsYaml string
	var files map[string]string
	resp.Error = function.ConcatFuncErrors(req.Arguments.Get(ctx, &yamlStrings, &defaultsYaml, &files))
	if resp.Error != nil {
		return
	}

	result, err := renderModel(yamlStrings, defaultsYaml, files)
	if err != nil {
		resp.Error = function.NewFuncError("Error rendering model: " + err.Error())
		return
	}

	targets := make(map[string]attr.Value, len(result.targets))
	for k, v := range result.targets {
		targets[k] = types.StringValue(v)
	}
	targetsValue, diags := types.MapValue(types.StringType, targets)
	if diags.HasError() {
		resp.Error = function.FuncErrorFromDiags(ctx, diags)
		return
	}
	obj, diags := types.ObjectValue(
		map[string]attr.Type{
			"targets": types.MapType{ElemType: types.StringType},
			"facts":   types.StringType,
		},
		map[string]attr.Value{
			"targets": targetsValue,
			"facts":   types.StringValue(result.facts),
		},
	)
	if diags.HasError() {
		resp.Error = function.FuncErrorFromDiags(ctx, diags)
		return
	}
	resp.Error = resp.Result.Set(ctx, obj)
}
