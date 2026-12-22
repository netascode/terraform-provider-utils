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
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/function"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/zclconf/go-cty/cty"
)

var _ function.Function = RenderMerakiModelFunction{}

func NewRenderMerakiModelFunction() function.Function {
	return &RenderMerakiModelFunction{}
}

type RenderMerakiModelFunction struct{}

func (r RenderMerakiModelFunction) Metadata(_ context.Context, req function.MetadataRequest, resp *function.MetadataResponse) {
	resp.Name = "render_meraki_model"
}

func (r RenderMerakiModelFunction) Definition(_ context.Context, _ function.DefinitionRequest, resp *function.DefinitionResponse) {
	resp.Definition = function.Definition{
		Summary: "Render a Meraki Network-as-Code model including network and device templates",
		MarkdownDescription: "Processes a Meraki Network as Code model and applies network and device templates. " +
			"YAML strings and the HCL model are merged first, then for every network " +
			"(`meraki.domains[].organizations[].networks[]`) the templates listed in `templates` are looked up in " +
			"`meraki.templates.networks`, rendered and merged in list order, with the network's own configuration " +
			"taking precedence. Afterwards the same is done for every device of every network " +
			"(`networks[].devices[]`, including devices added by network templates) using `meraki.templates.devices`.\n\n" +
			"Templates are either of type `model` (inline `configuration`, where every string value is rendered as a template) " +
			"or of type `file` (a template file referenced by `file`, whose content must be provided via `file_templates`, " +
			"rendered and decoded as YAML).\n\n" +
			"A template can inherit from other templates of the same kind (network or device) by listing them in its own `templates` " +
			"attribute, where later parents take precedence. The templates referenced by a network or device are expanded with the templates " +
			"they inherit from, and every template is applied once, in an order that keeps the order of the referenced templates and of the " +
			"parents of every template, with parents applied before the templates inheriting from them (C3 linearization). " +
			"If no such order exists, e.g. because a template is referenced after a template inheriting from it, or two templates list " +
			"the same parents in a different order, an error is returned. Inheritance cycles and references to unknown parent templates " +
			"are an error as well. Like other template errors, these errors only occur for templates that are used. " +
			"`templates` and `variables` within the `configuration` of a template (or the content of a file template) are ignored, " +
			"use the `templates` and `variables` attributes of the template instead.\n\n" +
			"A template can define default values for template variables in its own `variables` attribute. They are only visible to the " +
			"template's family among the applied templates: the templates it is combined with by inheritance, i.e. every template that the " +
			"template, or a template inheriting from it, inherits from (its parents, the templates inheriting from it and their other parents), " +
			"whose default variables are merged in application order, so that a template overrides the defaults of its parents, " +
			"also where the parents use them, and templates combined by a common child see each other's defaults. Templates applied " +
			"independently do not see each other's defaults (a parent shared by two applied templates sees the families of both). " +
			"Device templates also see the default variables of the network's templates, below their own. " +
			"Template defaults are deep merged below the evaluated network and device `variables` and are not part of the rendered `variables`.\n\n" +
			"Variable values (template defaults, network and device `variables`, also nested within maps and lists) can be computed " +
			"from other variables: a string value containing a template interpolation (`${...}`) or directive (`%{...}`) is evaluated " +
			"before the templates are rendered. Network and device `variables` are evaluated without template defaults, so that an expression " +
			"referring to a variable that only a template defines is an error (use `try()` for optional variables); template defaults are " +
			"evaluated with the evaluated network and device `variables`, e.g. `infra_subnet: 10.${site_octet}.255.0/24` as a template default " +
			"with `site_octet` defined by the network. " +
			"As in model templates, a value consisting of a single interpolation keeps the type of its result, e.g. " +
			"`ap_names: ${[for i, ap in aps : format(\"%s-AP-%02d\", site_prefix, i + 1)]}` is a list. " +
			"Expressions can refer to other computed variables, also to other keys of the same map (`guest_ssid: ${wireless.corp_ssid}-Guest`, " +
			"also dynamically, e.g. `${lookup(wireless, \"corp_ssid\")}`, where the variable itself is `null`), " +
			"and are evaluated in the order of their references; a cycle (e.g. `tags: ${concat(tags, [\"x\"])}`) is an error. " +
			"All variables are evaluated, also those not used by a template, so a reference to a variable that may not be defined " +
			"needs `try()` (e.g. `${try(syslog_port, 514)}`). Computed values are merged like literal values once they are evaluated: " +
			"a map overriding some keys of a computed map (or a computed map overriding a map) is deep merged with it, while a literal list " +
			"or scalar value replaces a computed value without evaluating it, e.g. a computed list default replaced by a literal list. " +
			"`$${` and `%%{` are a literal `${` and `%{`; values of `!env` tags are never evaluated. " +
			"For the templates of a device, variables are evaluated with the variables of the device, so that a network-level expression " +
			"referring to a variable the device overrides gets the device's value; such variables are included in the rendered device `variables`. " +
			"The variables of networks without templates, and of devices without templates that have own `variables` with expressions, " +
			"are evaluated as well (other devices without templates use the variables of their network).\n\n" +
			"Variables are deep merged across all levels (template defaults, network and device `variables`): maps are merged recursively, " +
			"so that e.g. a network can override a single key of a map variable defined by a template (`wireless: {guest_ssid: Guest-1}`) " +
			"and keep its other keys, while lists and scalar values replace the value of a lower level as a whole. An empty map therefore " +
			"keeps all keys of the lower level, while an empty list replaces the list of the lower level. A `null` value replaces the value " +
			"of a lower level (e.g. to unset a default) and is replaced by any value. A variable must otherwise be the same kind of value " +
			"(map, list or scalar) at every level, or an error naming the conflicting variables is returned.\n\n" +
			"The following variables are available in templates, in increasing order of precedence:\n\n" +
			"- Network templates: the default variables of the template's family and the network's `variables`.\n" +
			"- Device templates: the default variables of the network's templates, the default variables of the template's family, the network's " +
			"`variables` and the device's `variables`.\n\n" +
			"The `variables` of a rendered network are its own (evaluated) `variables`, without template defaults. The `variables` of a " +
			"rendered device are its own (evaluated) `variables`, plus the network `variables` whose evaluated value differs for the device, " +
			"so that the variables used for the device templates are the rendered network `variables` deep merged with the rendered device " +
			"`variables`, with the template defaults below them. As `null` values are removed from the result, a variable that is `null` " +
			"for a device shows the value of the network instead.\n\n" +
			"Only template content is rendered, `${}` expressions in the regular configuration are left untouched. " +
			"Returns an error if the same attribute is a different kind of value (map, list, or scalar) in a template and in the configuration.\n\n" +
			"The result contains the rendered model with `!env` tags preserved (`raw`), the rendered model with `!env` tags resolved (`resolved`) " +
			"and the merged default values (`defaults`). Variables with `!env` tags can be used within strings (e.g. `Bearer ${token}`): " +
			"they are resolved in `resolved` and kept unresolved in `raw`. " +
			"In `raw`, a value consisting only of an `!env` tag is kept as `!env VAR` and written as a YAML tag by `yaml_encode`, " +
			"so that YAML loaders with `!env` support (e.g. `nac-validate`, `nac-test`) resolve it. A tag used within a string is kept as text " +
			"(e.g. `Bearer !env TOKEN`), which these tools do not resolve. If such a value needs to be resolved there, " +
			"use a tag for the whole value instead (e.g. an environment variable containing `Bearer ...`). " +
			"The `meraki.templates` section is not included in the rendered model.\n\n" +
			"~> This function is intended for use within the [Network as Code](https://netascode.cisco.com/) Terraform modules and is not intended for standalone use.\n\n" +
			"## Variable Schema\n\n" +
			"A template can declare the variables it uses in its `variable_schema` attribute, a map of one-line Yamale expressions " +
			"(e.g. `vlan: int(min=1, max=4094)`) and of includes, maps referenced with `include('name')` for structured values, " +
			"which are local to the schema. A template with a `variable_schema` may only reference the variables declared by itself and the " +
			"templates it inherits from, also within `try()` (declare optional variables with `required=False`). Before the templates of a " +
			"family are rendered, the variables they see (after computed variables are evaluated, with the family's default variables) are checked " +
			"against the variables declared by the family: a template's declaration of a variable overrides those of its parents, also for " +
			"the parents' content. Declared variables are required unless `required=False`, and their values must match the expressions. " +
			"Unresolved `!env` tags are not checked. Templates without a `variable_schema` are not checked.\n\n" +
			"Expressions use a subset of Yamale: the validators `str`, `int`, `num`, `bool`, `null`, `enum`, `regex`, `ip`, `mac`, `semver`, `list`, `map`, `any` and `include`, with the keywords `required` and `none`, `min` and `max`, `exclude`, `equals`, `starts_with`, `ends_with`, `matches`, `ignore_case`, `multiline` and `dotall` (`str`), `name` and the flags (`regex`), `key` (`map`), `version` (`ip`) and `strict` (`include`); other keywords (e.g. `description`) are ignored. Regular expressions only need to match at the start of a value. What the renderer cannot check is skipped, as `nac validate` checks it before: the values of `day`, `timestamp` and `subset` (whether they are required or null is still checked, a `subset` being optional and nullable only with `allow_empty=True`, as in Yamale), and regular expressions Go cannot compile, e.g. with lookarounds or backreferences. Includes are maps of expressions and nested maps, and are strict: keys they do not declare are errors (unless included with `strict=False`). String values are converted to a declared `int`, `num` or `bool` (e.g. the value of an `!env` tag) and rendered converted.\n\n" +
			"## Set Directive\n\n" +
			"In addition to the `if` and `for` directives of HCL templates, model and file templates and computed variables " +
			"support the `set` directive, `%{ set name = expression }`, which binds a name to the value of an expression, " +
			"e.g. `%{ set vlan_ids = [for v in vlans : v.id] }` at the start of a file template, " +
			"so that the template can refer to `vlan_ids` instead of repeating the expression. " +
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
			"The following functions are available inside `${}` template expressions in model and file templates:\n\n" +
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
			"Errors are only reported for the selected branch of a conditional (or `%{ if }` directive), and `try` and `can` catch the error.",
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
		},
		Return: function.ObjectReturn{
			AttributeTypes: map[string]attr.Type{
				"raw":      types.DynamicType,
				"resolved": types.DynamicType,
				"defaults": types.DynamicType,
			},
		},
	}
}

func (r RenderMerakiModelFunction) Run(ctx context.Context, req function.RunRequest, resp *function.RunResponse) {
	var yamlStrings []string
	var modelDynamic types.Dynamic
	var defaultsYaml string
	var fileTemplatesDynamic types.Dynamic

	resp.Error = function.ConcatFuncErrors(req.Arguments.Get(ctx, &yamlStrings, &modelDynamic, &defaultsYaml, &fileTemplatesDynamic))
	if resp.Error != nil {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	// 1. Merge YAML strings, HCL model and defaults
	model, defaults, err := mergeRenderInputs(yamlStrings, modelDynamic, defaultsYaml)
	if err != nil {
		resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError("Error "+funcErrorText(err)))
		return
	}

	// 2. Extract file_templates from Dynamic
	fileTemplates, err := extractFileTemplates(fileTemplatesDynamic)
	if err != nil {
		resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError("Error "+funcErrorText(err)))
		return
	}

	// 3. Produce raw output: apply templates to the model with !env tags preserved
	// (so no secrets end up in the raw output), strip nulls
	rawResult, err := renderMerakiModel(model, fileTemplates, false)
	if err != nil {
		resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError("Error rendering Meraki model: "+funcErrorText(err)))
		return
	}
	rawDynamic, err := convertNativeToDynamic(ctx, stripNulls(rawResult))
	if err != nil {
		resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError("Error converting raw result: "+funcErrorText(err)))
		return
	}

	// 4. Produce resolved output: apply templates again with !env tags resolved in
	// variables, so that they can be used within strings (e.g. "Bearer ${token}"),
	// then resolve remaining !env tags, strip nulls. The second render is skipped
	// if the model contains no tags, as the result would be identical. Without
	// tags in the model and the result (file templates may add them), the
	// resolved output is the raw output, which is reused.
	modelTags := containsYamlTags(model)
	resolvedDynamic := rawDynamic
	if modelTags || (len(fileTemplates) > 0 && containsYamlTags(rawResult)) {
		resolvedResult := rawResult
		if modelTags {
			resolvedResult, err = renderMerakiModel(model, fileTemplates, true)
			if err != nil {
				resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError("Error rendering Meraki model: "+funcErrorText(resolvedRenderError(err, model))))
				return
			}
		}
		resolvedNative, err := resolveYamlTags(resolvedResult)
		if err != nil {
			resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError("Error resolving YAML tags: "+funcErrorText(err)))
			return
		}
		if resolvedDynamic, err = convertNativeToDynamic(ctx, stripNulls(resolvedNative)); err != nil {
			resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError("Error converting resolved result: "+funcErrorText(err)))
			return
		}
	}

	// 6. Produce defaults output (resolve !env tags of user defaults, strip nulls)
	resolvedDefaults, err := resolveYamlTags(defaults)
	if err != nil {
		resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError("Error resolving defaults YAML tags: "+funcErrorText(err)))
		return
	}
	defaultsDynamic, err := convertNativeToDynamic(ctx, stripNulls(resolvedDefaults))
	if err != nil {
		resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError("Error converting defaults: "+funcErrorText(err)))
		return
	}

	// 7. Construct ObjectValue
	objValue, diags := types.ObjectValue(
		map[string]attr.Type{
			"raw":      types.DynamicType,
			"resolved": types.DynamicType,
			"defaults": types.DynamicType,
		},
		map[string]attr.Value{
			"raw":      rawDynamic,
			"resolved": resolvedDynamic,
			"defaults": defaultsDynamic,
		},
	)
	if diags.HasError() {
		resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError(fmt.Sprintf("failed to construct result object: %s", diags)))
		return
	}

	resp.Error = function.ConcatFuncErrors(resp.Result.Set(ctx, objValue))
}

// merakiRenderContext holds parsed state for the Meraki rendering pipeline.
type merakiRenderContext struct {
	networkTemplates *merakiTemplateSet
	deviceTemplates  *merakiTemplateSet
	fileTemplates    map[string]string
	resolveVarTags   bool
	// expressions memoizes parsed variable expressions
	expressions *merakiExpressionCache
}

// renderMerakiModel applies network and device templates to the merged model and
// returns {"meraki": {...}} without the "templates" section. If resolveVarTags is set,
// !env tags in template variables are resolved before rendering,
// leaving tags of unset environment variables unchanged.
func renderMerakiModel(model map[string]any, fileTemplates map[string]string, resolveVarTags bool) (map[string]any, error) {
	result, _, err := renderMerakiModelContext(model, fileTemplates, resolveVarTags)
	return result, err
}

// renderMerakiModelContext is renderMerakiModel, also returning the render
// context for inspection in tests.
func renderMerakiModelContext(model map[string]any, fileTemplates map[string]string, resolveVarTags bool) (map[string]any, *merakiRenderContext, error) {
	meraki := getMapVal(model, "meraki")

	templates := getMapVal(meraki, "templates")
	networkTemplates, err := indexMerakiTemplates(getSliceVal(templates, "networks"))
	if err != nil {
		return nil, nil, fmt.Errorf("network templates: %w", err)
	}
	deviceTemplates, err := indexMerakiTemplates(getSliceVal(templates, "devices"))
	if err != nil {
		return nil, nil, fmt.Errorf("device templates: %w", err)
	}

	rctx := &merakiRenderContext{
		networkTemplates: networkTemplates,
		deviceTemplates:  deviceTemplates,
		fileTemplates:    fileTemplates,
		resolveVarTags:   resolveVarTags,
		expressions:      newMerakiExpressionCache(),
	}

	result := make(map[string]any, len(meraki))
	for k, v := range meraki {
		if k == "templates" || k == "domains" {
			continue
		}
		result[k] = deepCopy(v)
	}
	if domains, ok := meraki["domains"].([]any); ok {
		var networks []merakiNetworkJob
		renderedDomains := make([]any, len(domains))
		for i, d := range domains {
			domain := toMapStringAny(d)
			if domain == nil {
				renderedDomains[i] = deepCopy(d)
				continue
			}
			renderedDomains[i] = renderMerakiDomain(domain, &networks)
		}
		if err := renderMerakiNetworks(rctx, networks); err != nil {
			return nil, nil, err
		}
		result["domains"] = renderedDomains
	}

	return map[string]any{"meraki": result}, rctx, nil
}

// merakiTemplateSet holds the network or device templates by name. Inheritance
// is resolved on first use and memoized, so that errors in templates that are
// not used (e.g. an unknown parent template) do not fail the rendering, like
// other template errors (e.g. an undefined variable).
type merakiTemplateSet struct {
	templates map[string]map[string]any
	// mu guards the memoized results below, as networks are rendered
	// concurrently (see renderMerakiModelContext); they are computed without
	// holding it, and the result stored first is kept (see cacheStore)
	mu sync.Mutex
	// precedence maps a template name to its precedence list: the template
	// itself followed by the templates it inherits from, highest precedence first
	precedence map[string][]string
	// expansions memoizes expand by the referenced template names, as many
	// networks or devices typically reference the same templates
	expansions map[string]*merakiExpansion
	// defaults memoizes familyDefaults by family
	defaults map[string]*cachedVariables
	// parsed and schemas memoize parsedSchema and schemaOf by template, and
	// declarations familyDeclarations by family
	parsed       map[string]*merakiSchema
	schemas      map[string]*merakiSchema
	declarations map[string]map[string]vsDeclaration
}

// merakiExpansion holds the templates to apply for the template references of
// a network or device.
type merakiExpansion struct {
	// templates in application order (lowest precedence first)
	templates []string
	// families are the families of the templates (see family), by template
	families map[string][]string
}

// indexMerakiTemplates builds a name -> template map. Inheritance and the
// template attributes (`templates`, `variables`) are validated when a template
// is used.
func indexMerakiTemplates(list []any) (*merakiTemplateSet, error) {
	templates := make(map[string]map[string]any, len(list))
	for _, t := range list {
		tmpl := toMapStringAny(t)
		if tmpl == nil {
			continue
		}
		name := getStringVal(tmpl, "name", "")
		if name == "" {
			return nil, fmt.Errorf("template without name")
		}
		if _, exists := templates[name]; exists {
			// First definition wins
			continue
		}
		switch t := getStringVal(tmpl, "type", ""); t {
		case "model", "file":
		default:
			return nil, fmt.Errorf("template %q has unsupported type %q, expected 'model' or 'file'", name, t)
		}
		if config, ok := tmpl["configuration"]; ok {
			if stripped, changed := withoutTemplateAttributes(toMapStringAny(config)); changed {
				// Shallow copy, so that the input model is not modified
				tmpl = mergeShallow(tmpl, map[string]any{"configuration": stripped})
			}
		}
		templates[name] = tmpl
	}
	return &merakiTemplateSet{
		templates:  templates,
		precedence: make(map[string][]string),
		expansions: make(map[string]*merakiExpansion),
		defaults:   make(map[string]*cachedVariables),
	}, nil
}

// validateMerakiTemplate checks the inheritance and variable attributes of a template.
func validateMerakiTemplate(tmpl map[string]any) error {
	if v, ok := tmpl["templates"]; ok && v != nil {
		list, ok := v.([]any)
		if !ok {
			return fmt.Errorf("'templates' must be a list of template names")
		}
		for _, item := range list {
			if s, ok := item.(string); !ok || s == "" {
				return fmt.Errorf("'templates' must be a list of template names")
			}
		}
	}
	if v, ok := tmpl["variables"]; ok && v != nil && toMapStringAny(v) == nil {
		return fmt.Errorf("'variables' must be a map")
	}
	return nil
}

// merakiTemplateAttributes are the attributes of a template itself (inheritance
// and default variables). They are ignored within the configuration of a model
// template and the content of a file template, as the network or device schema
// included there allows them, but they would not be applied as expected.
var merakiTemplateAttributes = []string{"templates", "variables"}

// withoutTemplateAttributes returns config without merakiTemplateAttributes and
// whether any of them were removed. config is not modified; if nothing is
// removed, config itself is returned.
func withoutTemplateAttributes(config map[string]any) (map[string]any, bool) {
	changed := false
	for _, key := range merakiTemplateAttributes {
		if _, ok := config[key]; ok {
			changed = true
			break
		}
	}
	if !changed {
		return config, false
	}
	result := make(map[string]any, len(config))
	for k, v := range config {
		result[k] = v
	}
	for _, key := range merakiTemplateAttributes {
		delete(result, key)
	}
	return result, true
}

// expand returns the templates to apply for the given template references
// (later references taking precedence).
// Inherited templates are included and every template is applied once, in an
// order that preserves both the order of the references and the order of the
// parents of every template, with parents applied before the templates
// inheriting from them (C3 linearization). If no such order exists, e.g.
// because a template is referenced before one of its parents, an error is
// returned.
func (s *merakiTemplateSet) expand(names []string) (*merakiExpansion, error) {
	key := strings.Join(names, "\x00")
	if e, ok := cacheLoad(&s.mu, &s.expansions, key); ok {
		return e, nil
	}
	precedence, err := s.linearize(names, nil, "")
	if err != nil {
		return nil, err
	}
	order := reversedStrings(precedence)
	e := &merakiExpansion{templates: order, families: make(map[string][]string, len(order))}
	for _, name := range order {
		e.families[name] = s.family(name, order)
	}
	return cacheStore(&s.mu, &s.expansions, key, e), nil
}

// family returns the family of a template among the applied templates, in
// application order: the templates it is combined with by inheritance, i.e.
// the precedence lists of the applied templates that contain it (itself and
// the templates inheriting from it). These are its parents, the templates
// inheriting from it and their other parents. A template sees the default
// variables of its family, so that a template overrides the defaults of its
// parents also where they are used by the parents, and templates combined by a
// common child (mixins) see each other's defaults, while templates applied
// independently do not. The precedence lists of the applied templates are
// known, as they were expanded before.
func (s *merakiTemplateSet) family(name string, applied []string) []string {
	// The templates composed with name: those its descendants (itself
	// included) inherit from, i.e. its ancestors, its descendants and the
	// siblings a descendant inherits from as well
	s.mu.Lock()
	defer s.mu.Unlock()
	members := make(map[string]bool)
	for _, other := range applied {
		if slices.Contains(s.precedence[other], name) {
			for _, a := range s.precedence[other] {
				members[a] = true
			}
		}
	}
	var family []string
	for _, other := range applied {
		if members[other] {
			family = append(family, other)
		}
	}
	return family
}

// familyDefaults returns the default variables of a template family: the
// default variables of its templates merged in application order, so that a
// template overrides the defaults of its parents. The result is memoized and
// shared, so it must not be modified.
func (s *merakiTemplateSet) familyDefaults(family []string) (map[string]any, error) {
	key := strings.Join(family, "\x00")
	if c, ok := cacheLoad(&s.mu, &s.defaults, key); ok {
		return c.vars, c.err
	}
	vars, err := s.defaultVariables(family)
	c := cacheStore(&s.mu, &s.defaults, key, &cachedVariables{vars: vars, err: err})
	return c.vars, c.err
}

// precedenceOf returns the precedence list of the named template (see
// merakiTemplateSet.precedence). stack holds the templates currently being
// resolved, to detect cycles.
func (s *merakiTemplateSet) precedenceOf(name string, stack []string) ([]string, error) {
	if p, ok := cacheLoad(&s.mu, &s.precedence, name); ok {
		return p, nil
	}
	for i, n := range stack {
		if n == name {
			return nil, fmt.Errorf("template inheritance cycle: %s -> %s", strings.Join(stack[i:], " -> "), name)
		}
	}
	tmpl, ok := s.templates[name]
	if !ok {
		if len(stack) == 0 {
			return nil, fmt.Errorf("template %q not found", name)
		}
		return nil, fmt.Errorf("template %q: parent template %q not found", stack[len(stack)-1], name)
	}
	if err := validateMerakiTemplate(tmpl); err != nil {
		return nil, fmt.Errorf("template %q: %w", name, err)
	}
	stack = append(stack[:len(stack):len(stack)], name)
	parents, err := s.linearize(getStringSlice(tmpl, "templates"), stack, name)
	if err != nil {
		return nil, err
	}
	return cacheStore(&s.mu, &s.precedence, name, append([]string{name}, parents...)), nil
}

// linearize returns the C3 linearization of the given template references
// (later references taking precedence), highest precedence first. child is the
// template whose parents are linearized, for error messages ("" for the
// references of a network or device).
func (s *merakiTemplateSet) linearize(names []string, stack []string, child string) ([]string, error) {
	names = appendUniqueStrings(nil, make(map[string]bool, len(names)), names...)
	seqs := make([][]string, 0, len(names)+1)
	for i := len(names) - 1; i >= 0; i-- {
		p, err := s.precedenceOf(names[i], stack)
		if err != nil {
			return nil, err
		}
		seqs = append(seqs, p)
	}
	seqs = append(seqs, reversedStrings(names))
	merged, conflicting, ok := c3Merge(seqs)
	if !ok {
		msg := fmt.Sprintf("inconsistent order of templates %s: a template is listed after a template "+
			"inheriting from it, or templates inherit from the same templates in a different order", quoteJoin(conflicting))
		if child != "" {
			return nil, fmt.Errorf("template %q: %s", child, msg)
		}
		return nil, fmt.Errorf("%s", msg)
	}
	return merged, nil
}

// c3Merge merges precedence lists (highest precedence first) into one list that
// preserves the order of every input list, taking the first possible head of
// the lists in order (C3 linearization). If no such list exists, it returns
// false and the heads that could not be ordered.
func c3Merge(seqs [][]string) ([]string, []string, bool) {
	var result []string
	for {
		remaining := make([][]string, 0, len(seqs))
		for _, seq := range seqs {
			if len(seq) > 0 {
				remaining = append(remaining, seq)
			}
		}
		if len(remaining) == 0 {
			return result, nil, true
		}
		head, found := "", false
		for _, seq := range remaining {
			if !inAnyTail(seq[0], remaining) {
				head, found = seq[0], true
				break
			}
		}
		if !found {
			var heads []string
			seen := make(map[string]bool)
			for _, seq := range remaining {
				heads = appendUniqueStrings(heads, seen, seq[0])
			}
			return nil, heads, false
		}
		result = append(result, head)
		for i, seq := range remaining {
			if seq[0] == head {
				remaining[i] = seq[1:]
			}
		}
		seqs = remaining
	}
}

// inAnyTail reports whether item is contained in any list of seqs other than
// at its first position.
func inAnyTail(item string, seqs [][]string) bool {
	for _, seq := range seqs {
		for _, s := range seq[1:] {
			if s == item {
				return true
			}
		}
	}
	return false
}

// defaultVariables merges the default variables of the given templates in
// order, later templates taking precedence.
func (s *merakiTemplateSet) defaultVariables(names []string) (map[string]any, error) {
	var result map[string]any
	var applied []string
	for _, name := range names {
		vars := toMapStringAny(s.templates[name]["variables"])
		if len(vars) == 0 {
			continue
		}
		merged, err := mergeMerakiVariables(result, vars)
		if err != nil {
			return nil, fmt.Errorf("template defaults (%s) vs template defaults of %q: %w", merakiTemplateList(applied), name, err)
		}
		result = merged
		applied = append(applied, name)
	}
	return result, nil
}

// mergeMerakiVariables returns overlay deep merged onto base: maps are merged
// recursively, and every other value (scalars, lists, !env tags) of overlay
// replaces the value of base. A site can therefore override a single key of a
// map variable (e.g. `wireless: {guest_ssid: X}`) and keep the other keys of
// the template default, while a list is always replaced as a whole.
//
// A variable must be the same kind of value (map, list or scalar) in base and
// overlay, otherwise an error listing all conflicting variables is returned,
// like for conflicting attributes of template configurations. This also keeps
// the rendered network and device variables consistent with the variables used
// for rendering, except where a device-level null hides a network-level value
// (see the function description). null is
// compatible with every kind: it replaces a value (e.g. to unset a default) and
// is replaced.
//
// A computed value (a variable expression, i.e. a string containing `${` or
// `%{`) only has a kind once it is evaluated. If a map or another computed
// value is merged with it, the merge is deferred (see merakiDeferredMerge) and
// done after evaluation with the same rules, so that e.g. a network can
// override a single key of a computed map default. A literal scalar or list
// replaces a computed value without evaluating it, so that e.g. a computed
// list default can be replaced by a literal list.
// The error only contains variable names, not values, which may be resolved
// !env tags.
//
// Neither input is modified; the result may share unmodified values with them.
func mergeMerakiVariables(base, overlay map[string]any) (map[string]any, error) {
	return mergeVariablesMode(base, overlay, "", unmarkedComputed)
}

// mergeVariables returns overlay deep merged onto base with the rules of
// mergeMerakiVariables, without computed values: strings containing `${` are
// plain scalars. It merges the variables of the device models, whose variable
// values are not evaluated before rendering.
func mergeVariables(base, overlay map[string]any) (map[string]any, error) {
	return mergeVariablesMode(base, overlay, "", noComputed)
}

// computedMode selects the values that are computed when merging variables.
type computedMode int

const (
	// noComputed: no value is computed (device models)
	noComputed computedMode = iota
	// unmarkedComputed: deferred merges, marked expressions and strings
	// containing `${` or `%{` are computed (Meraki variables as written)
	unmarkedComputed
	// markedComputed: only deferred merges and marked expressions are computed
	// (see markMerakiVariables), not strings containing `${` (e.g. evaluated
	// values or resolved !env tags)
	markedComputed
)

// computed reports whether v is a computed value in the mode.
func (m computedMode) computed(v any) bool {
	if m == noComputed {
		return false
	}
	return isMerakiComputed(v, m == markedComputed)
}

// mergeVariablesMode is mergeMerakiVariables with the given computed mode.
// path prefixes the variable names in errors.
func mergeVariablesMode(base, overlay map[string]any, path string, mode computedMode) (map[string]any, error) {
	var conflicts []string
	result := mergeVariablesAt(base, overlay, path, &conflicts, mode)
	if len(conflicts) > 0 {
		sort.Strings(conflicts)
		return nil, fmt.Errorf("conflicting types for %s", strings.Join(conflicts, ", "))
	}
	return result, nil
}

func mergeVariablesAt(base, overlay map[string]any, path string, conflicts *[]string, mode computedMode) map[string]any {
	result := make(map[string]any, len(base)+len(overlay))
	for k, v := range base {
		result[k] = v
	}
	for k, v := range overlay {
		b := result[k]
		if b == nil || v == nil {
			result[k] = v
			continue
		}
		baseComputed, overlayComputed := mode.computed(b), mode.computed(v)
		baseMap, baseIsMap := normalizeToMapStringAny(b)
		overlayMap, overlayIsMap := normalizeToMapStringAny(v)
		switch {
		case overlayComputed:
			if baseComputed || baseIsMap {
				result[k] = newMerakiDeferredMerge(b, v)
			} else {
				result[k] = v
			}
			continue
		case baseComputed:
			if overlayIsMap {
				result[k] = newMerakiDeferredMerge(b, v)
			} else {
				result[k] = v
			}
			continue
		case baseIsMap && overlayIsMap:
			result[k] = mergeVariablesAt(baseMap, overlayMap, conflictPath(path, k), conflicts, mode)
			continue
		}
		if baseKind, overlayKind := shapeLabel(b), shapeLabel(v); baseKind != overlayKind {
			*conflicts = append(*conflicts, fmt.Sprintf("variable %q (%s vs %s)", conflictPath(path, k), baseKind, overlayKind))
			continue
		}
		result[k] = v
	}
	return result
}

// appendUniqueStrings appends the items not yet in seen to list and adds them to seen.
func appendUniqueStrings(list []string, seen map[string]bool, items ...string) []string {
	for _, item := range items {
		if !seen[item] {
			seen[item] = true
			list = append(list, item)
		}
	}
	return list
}

// reversedStrings returns a reversed copy of list.
func reversedStrings(list []string) []string {
	result := make([]string, len(list))
	for i, item := range list {
		result[len(list)-1-i] = item
	}
	return result
}

// quoteJoin returns the quoted items separated by commas.
func quoteJoin(items []string) string {
	quoted := make([]string, len(items))
	for i, item := range items {
		quoted[i] = fmt.Sprintf("%q", item)
	}
	return strings.Join(quoted, ", ")
}

// merakiNetworkJob is a network to render (see renderMerakiNetworks): its
// rendered network goes to networks[index], the rendered networks of its
// organization.
type merakiNetworkJob struct {
	domain, organization string // names, for errors
	network              map[string]any
	networks             []any
	index                int
}

// renderMerakiDomain returns a domain with its organizations (see
// renderMerakiOrganization), whose networks are added to jobs to be rendered.
func renderMerakiDomain(domain map[string]any, jobs *[]merakiNetworkJob) map[string]any {
	result := copyWithout(domain, "organizations")
	organizations, ok := domain["organizations"].([]any)
	if !ok {
		if v, exists := domain["organizations"]; exists {
			result["organizations"] = deepCopy(v)
		}
		return result
	}
	renderedOrgs := make([]any, len(organizations))
	for i, o := range organizations {
		org := toMapStringAny(o)
		if org == nil {
			renderedOrgs[i] = deepCopy(o)
			continue
		}
		renderedOrgs[i] = renderMerakiOrganization(getStringVal(domain, "name", ""), org, jobs)
	}
	result["organizations"] = renderedOrgs
	return result
}

// renderMerakiOrganization returns an organization whose networks are added
// to jobs to be rendered; networks that are not maps are copied.
func renderMerakiOrganization(domain string, org map[string]any, jobs *[]merakiNetworkJob) map[string]any {
	result := copyWithout(org, "networks")
	networks, ok := org["networks"].([]any)
	if !ok {
		if v, exists := org["networks"]; exists {
			result["networks"] = deepCopy(v)
		}
		return result
	}
	renderedNetworks := make([]any, len(networks))
	for i, n := range networks {
		network := toMapStringAny(n)
		if network == nil {
			renderedNetworks[i] = deepCopy(n)
			continue
		}
		*jobs = append(*jobs, merakiNetworkJob{
			domain:       domain,
			organization: getStringVal(org, "name", ""),
			network:      network,
			networks:     renderedNetworks,
			index:        i,
		})
	}
	result["networks"] = renderedNetworks
	return result
}

// renderMerakiNetworks renders the networks (see renderMerakiNetwork) of all
// domains and organizations on up to renderWorkers goroutines, as a model
// may have thousands of networks. Rendering a network only reads the render
// context, except for its caches, which are safe for concurrent use (see
// merakiTemplateSet and merakiExpressionCache); the devices of a network,
// which share its scopes, are rendered with it. Errors are kept by network,
// so that the error, of the first failing network in model order, is the
// same as of a serial render.
func renderMerakiNetworks(rctx *merakiRenderContext, jobs []merakiNetworkJob) error {
	errs := make([]error, len(jobs))
	forEachParallel(len(jobs), renderWorkers(), func(i int) {
		job := jobs[i]
		job.networks[job.index], errs[i] = renderMerakiNetwork(rctx, job.network)
	})
	for i, err := range errs {
		if err != nil {
			job := jobs[i]
			return fmt.Errorf("domain %q: organization %q: network %q: %w", job.domain, job.organization, getStringVal(job.network, "name", ""), err)
		}
	}
	return nil
}

func renderMerakiNetwork(rctx *merakiRenderContext, network map[string]any) (map[string]any, error) {
	// 1. Apply network templates with template default variables + network variables
	rendered, networkScopes, err := applyMerakiTemplates(rctx, network, rctx.networkTemplates, merakiParentVars{})
	if err != nil {
		return nil, err
	}

	// 2. Apply device templates with device template default variables +
	// network variables + device variables
	devices, ok := rendered["devices"].([]any)
	if !ok {
		return rendered, nil
	}
	// The rendered network variables are compared with the evaluated device
	// variables (see merakiRenderedVariables), whose !env tags are resolved when
	// rendering with resolved tags; those of a network without templates and
	// expressions are not yet
	renderedVars := getMapVal(rendered, "variables")
	if rctx.resolveVarTags {
		renderedVars = resolveYamlTagsLenient(renderedVars).(map[string]any)
	}
	parent := merakiParentVars{
		device:   true,
		own:      getMapVal(network, "variables"),
		rendered: renderedVars,
		shared:   &merakiScopes{},
	}
	if networkScopes != nil {
		// Devices without own variables have the variables of the network
		parent.shared.base = networkScopes.base
	}
	if names := getStringSlice(network, "templates"); len(names) > 0 {
		expansion, err := rctx.networkTemplates.expand(names)
		if err != nil {
			return nil, err
		}
		if parent.defaults, err = rctx.networkTemplates.familyDefaults(expansion.templates); err != nil {
			return nil, err
		}
		parent.templates = expansion.templates
	}
	for i, d := range devices {
		device := toMapStringAny(d)
		if device == nil {
			continue
		}
		renderedDevice, _, err := applyMerakiTemplates(rctx, device, rctx.deviceTemplates, parent)
		if err != nil {
			return nil, fmt.Errorf("device %q: %w", merakiDeviceName(device), err)
		}
		devices[i] = renderedDevice
	}
	rendered["devices"] = devices
	return rendered, nil
}

// merakiDeviceName returns the device name or serial for error messages.
func merakiDeviceName(device map[string]any) string {
	if name := getStringVal(device, "name", ""); name != "" {
		return name
	}
	return getStringVal(device, "serial", "")
}

// merakiParentVars are the variables of the network a device belongs to.
type merakiParentVars struct {
	// device is set when rendering the templates of a device of the network
	device bool
	// own are the network's own variables, with a higher precedence than the
	// default variables of the device's templates
	own map[string]any
	// rendered are the rendered (evaluated) variables of the network
	rendered map[string]any
	// shared are the variables of the devices of the network without own
	// variables, which are the same for all of them (see applyMerakiTemplates)
	shared *merakiScopes
	// defaults are the default variables of the network's templates (merged in
	// application order), the lowest level of the variables of the device
	// templates, and templates the network's templates, for error messages
	defaults  map[string]any
	templates []string
}

// applyMerakiTemplates renders the templates referenced by obj["templates"]
// (expanded into their inheritance chains), merges them in order and merges obj
// on top. Every template is rendered with its default variables (see
// merakiTemplateSet.templateDefaults), the parent's own variables and the
// variables of obj, in increasing order of precedence; the default variables of
// a template are only visible to that template. Variable expressions are
// evaluated with the merged variables before the templates are rendered (see
// evaluateMerakiVariables). The variables of the result are the variables of
// obj, evaluated with the variables of the parent (see merakiRenderedVariables).
// The result is a new plain map, obj is not modified. The variables of obj are
// returned as well; they must not be modified. obj is returned as is if it
// neither references templates nor contains variable expressions.
func applyMerakiTemplates(rctx *merakiRenderContext, obj map[string]any, set *merakiTemplateSet, parent merakiParentVars) (map[string]any, *merakiScopes, error) {
	templateNames := getStringSlice(obj, "templates")
	own := getMapVal(obj, "variables")
	if len(templateNames) == 0 && !merakiVariablesHaveExpressions(own) {
		return deepCopy(obj).(map[string]any), nil, nil
	}
	var expanded []string
	var families map[string][]string
	if len(templateNames) > 0 {
		expansion, err := set.expand(templateNames)
		if err != nil {
			return nil, nil, err
		}
		expanded, families = expansion.templates, expansion.families
	}
	// Devices of a network without own variables use the same variables, which
	// are therefore evaluated and converted once per network (and template)
	scopes := parent.shared
	if scopes == nil || len(own) > 0 {
		scopes = &merakiScopes{}
	}
	scopes.rctx, scopes.set = rctx, set
	scopes.levels = merakiVariableLevels(parent, own)
	scopes.network, scopes.networkTemplates = parent.defaults, parent.templates
	base, err := scopes.baseScope()
	if err != nil {
		return nil, nil, err
	}

	// The variables of every template are evaluated and checked first, so that
	// schema errors are reported (all of them, each once) before a template
	// fails on the same variables
	templateScopes := make(map[string]*merakiScope, len(expanded))
	var problems []error
	seen := make(map[string]bool)
	for _, name := range expanded {
		scope, err := scopes.forTemplate(name, families[name])
		if err != nil {
			if !seen[err.Error()] {
				seen[err.Error()] = true
				problems = append(problems, err)
			}
			continue
		}
		templateScopes[name] = scope
	}
	if len(problems) > 0 {
		return nil, nil, errors.Join(problems...)
	}

	merged := make(map[string]any)
	for _, name := range expanded {
		vars := templateScopes[name].vars
		tmpl := set.templates[name]
		var rendered map[string]any
		switch getStringVal(tmpl, "type", "") {
		case "model":
			config := getMapVal(tmpl, "configuration")
			v, err := renderMerakiTemplateValues(config, vars)
			if err != nil {
				return nil, nil, fmt.Errorf("rendering model template %q: %w", name, err)
			}
			rendered = toMapStringAny(v)
		case "file":
			filePath := getStringVal(tmpl, "file", "")
			content, ok := lookupFileTemplate(rctx.fileTemplates, filePath)
			if !ok {
				return nil, nil, fmt.Errorf("file template %q (path %q) not found in file_templates parameter", name, filePath)
			}
			s, err := renderHCLTemplate(content, vars)
			if err != nil {
				return nil, nil, fmt.Errorf("rendering file template %q: %w", name, err)
			}
			decoded, err := yamlDecode(s)
			if err != nil {
				return nil, nil, fmt.Errorf("decoding file template %q: %w", name, err)
			}
			if decoded == nil {
				continue
			}
			rendered = toMapStringAny(orderedMapToPlainMap(decoded))
			if rendered == nil {
				return nil, nil, fmt.Errorf("file template %q must render to a YAML map", name)
			}
			rendered, _ = withoutTemplateAttributes(rendered)
		}
		if rendered == nil {
			continue
		}
		if _, err := MergeMaps(rendered, merged, true); err != nil {
			return nil, nil, fmt.Errorf("template %q: %w", name, err)
		}
	}

	if _, err := MergeMaps(deepCopy(obj), merged, true); err != nil {
		return nil, nil, fmt.Errorf("merging templates: %w", err)
	}
	result := orderedMapToPlainMap(merged).(map[string]any)
	renderedVars, err := merakiRenderedVariables(parent, getMapVal(result, "variables"), base.evaluated, base.computed)
	if err != nil {
		return nil, nil, err
	}
	if len(renderedVars) > 0 {
		result["variables"] = renderedVars
	}
	return result, scopes, nil
}

// merakiScope holds the variables used to render the templates of a network
// or device. It may be shared between devices, so it must not be modified.
type merakiScope struct {
	// evaluated are the merged variables with evaluated expressions (only set
	// for the variables without template defaults)
	evaluated map[string]any
	// computed is set if the variables contain expressions
	computed bool
	// vars are the evaluated variables converted to cty
	vars map[string]cty.Value
	// native are the evaluated variables (for a scope without template
	// defaults, its evaluated variables); a scope derived from another one
	// holds the changed variables and its parent instead (see lookup)
	native  map[string]any
	changed map[string]any
	parent  *merakiScope
}

// lookup returns the evaluated value of a variable.
func (s *merakiScope) lookup(k string) (any, bool) {
	for t := s; t != nil; t = t.parent {
		if v, ok := t.changed[k]; ok {
			return v, true
		}
		if t.parent == nil {
			v, ok := t.native[k]
			return v, ok
		}
	}
	return nil, false
}

// merakiVariableLevel is a level of variables above the template defaults.
type merakiVariableLevel struct {
	vars  map[string]any
	label string
}

// merakiVariableLevels returns the levels of variables of a network or device
// above the template defaults, in increasing order of precedence: the
// network's variables, and for a device, the device's variables.
func merakiVariableLevels(parent merakiParentVars, own map[string]any) []merakiVariableLevel {
	if !parent.device {
		return []merakiVariableLevel{{own, "network variables"}}
	}
	return []merakiVariableLevel{{parent.own, "network variables"}, {own, "device variables"}}
}

// merakiScopes holds the variables of a network or device: without template
// defaults (base, which are also its rendered variables) and per template
// family with its default variables. The scopes of the devices of a network
// without own variables are shared between them.
type merakiScopes struct {
	rctx     *merakiRenderContext
	set      *merakiTemplateSet
	levels   []merakiVariableLevel
	base     *merakiScope
	byFamily map[string]*merakiScope
	// network are the default variables of the network's templates, below
	// those of the device templates (see merakiParentVars)
	network          map[string]any
	networkTemplates []string
}

// baseScope returns the variables without template defaults.
func (s *merakiScopes) baseScope() (*merakiScope, error) {
	if s.base != nil {
		return s.base, nil
	}
	var vars map[string]any
	var lower []string
	for _, level := range s.levels {
		merged, err := mergeMerakiVariables(vars, level.vars)
		if err != nil {
			return nil, fmt.Errorf("%s vs %s: %w", strings.Join(lower, " and "), level.label, err)
		}
		vars, lower = merged, append(lower, level.label)
	}
	scope, err := s.evaluate(vars)
	if err != nil {
		return nil, fmt.Errorf("variables:\n%w", err)
	}
	s.base = scope
	return scope, nil
}

// forTemplate returns the variables of the named template: the default
// variables of its family (see merakiTemplateSet.family) deep merged below the
// evaluated variables of the network or device, so that the expressions of the
// network and device variables are evaluated without template defaults. A
// family without default variables uses the variables of the network or
// device; for literal default variables, only the variables whose values
// differ because of the defaults are converted.
func (s *merakiScopes) forTemplate(name string, family []string) (*merakiScope, error) {
	key := strings.Join(family, "\x00")
	if scope, ok := s.byFamily[key]; ok {
		return scope, nil
	}
	defaults, err := s.set.familyDefaults(family)
	if err != nil {
		return nil, err
	}
	if len(s.network) > 0 {
		// Device templates see the defaults of the network's templates below
		// their own
		if defaults, err = mergeMerakiVariables(s.network, defaults); err != nil {
			return nil, fmt.Errorf("network template defaults (%s) vs defaults of device template %q: %w",
				quoteJoin(s.networkTemplates), name, err)
		}
	}
	base, err := s.baseScope()
	if err != nil {
		return nil, err
	}
	scope := base
	if len(defaults) > 0 {
		if merakiVariablesHaveExpressions(defaults) {
			scope, err = s.templateScope(name, defaults, base)
		} else {
			scope, err = s.literalTemplateScope(name, defaults, base)
		}
		if err != nil {
			return nil, err
		}
	}
	// The variables declared by the templates of the family
	declared, err := s.set.familyDeclarations(family, s.rctx.fileTemplates)
	if err != nil {
		return nil, err
	}
	if len(declared) > 0 {
		if scope, err = s.checkScope(scope, declared); err != nil {
			return nil, err
		}
	}
	if s.byFamily == nil {
		s.byFamily = make(map[string]*merakiScope)
	}
	s.byFamily[key] = scope
	return scope, nil
}

// levelsLabel names the levels of variables for error messages.
func (s *merakiScopes) levelsLabel() string {
	labels := make([]string, len(s.levels))
	for i, level := range s.levels {
		labels[i] = level.label
	}
	return strings.Join(labels, " and ")
}

// templateScope merges default variables with expressions below the evaluated
// variables of the network or device and evaluates the expressions of the
// defaults.
func (s *merakiScopes) templateScope(name string, defaults map[string]any, base *merakiScope) (*merakiScope, error) {
	markedValue, _ := markMerakiVariables(orderedMapToPlainMap(defaults))
	marked := markedValue.(map[string]any)
	if s.rctx.resolveVarTags {
		marked = resolveMerakiVariableTags(marked).(map[string]any)
	}
	// The evaluated values are not computed, also if they contain `${`
	vars, err := mergeVariablesMode(marked, base.evaluated, "", markedComputed)
	if err != nil {
		return nil, fmt.Errorf("template %q defaults vs %s: %w", name, s.levelsLabel(), err)
	}
	if err := evaluateMarkedMerakiVariables(vars, s.rctx.expressions); err != nil {
		return nil, fmt.Errorf("variables of template %q:\n%w", name, err)
	}
	ctyVars, err := nativeToCtyMap(vars)
	if err != nil {
		return nil, fmt.Errorf("converting variables of template %q: %w", name, err)
	}
	return &merakiScope{vars: ctyVars, native: vars}, nil
}

// literalTemplateScope returns the variables of a template with literal
// default variables: the variables of the network or device, with the
// variables whose values differ because of the defaults replacing them.
func (s *merakiScopes) literalTemplateScope(name string, defaults map[string]any, base *merakiScope) (*merakiScope, error) {
	var changed map[string]any
	for k, d := range defaults {
		value, ok := base.evaluated[k]
		if ok && defaultOverridden(d, value) {
			continue
		}
		d = orderedMapToPlainMap(d)
		if s.rctx.resolveVarTags {
			d = resolveYamlTagsLenient(d)
		}
		if ok {
			// Neither contains computed values: the defaults are literal and
			// the values evaluated
			var err error
			if d, err = mergeVariableValue(k, d, value); err != nil {
				return nil, fmt.Errorf("template %q defaults vs %s: %w", name, s.levelsLabel(), err)
			}
		}
		if changed == nil {
			changed = make(map[string]any, len(defaults))
		}
		changed[k] = d
	}
	if len(changed) == 0 {
		return base, nil
	}
	converted, err := nativeToCtyMap(changed)
	if err != nil {
		return nil, fmt.Errorf("converting variables of template %q: %w", name, err)
	}
	vars := make(map[string]cty.Value, len(base.vars)+len(converted))
	for k, v := range base.vars {
		vars[k] = v
	}
	for k, v := range converted {
		vars[k] = v
	}
	return &merakiScope{vars: vars, changed: changed, parent: base}, nil
}

// evaluate resolves the !env tags of the merged variables if requested,
// evaluates their expressions and converts them to cty.
func (s *merakiScopes) evaluate(vars map[string]any) (*merakiScope, error) {
	plainVars, _ := orderedMapToPlainMap(vars).(map[string]any)
	if plainVars == nil {
		plainVars = map[string]any{}
	}
	evaluated, computed, err := evaluateMerakiVariables(plainVars, s.rctx.expressions, s.rctx.resolveVarTags)
	if err != nil {
		return nil, err
	}
	ctyVars, err := nativeToCtyMap(evaluated)
	if err != nil {
		return nil, fmt.Errorf("converting variables: %w", err)
	}
	return &merakiScope{evaluated: evaluated, computed: computed, vars: ctyVars, native: evaluated}, nil
}

// merakiRenderedVariables returns the rendered variables of a network or
// device, without template defaults: for a network its variables (the
// evaluated variables), for a device its own variables, so that the variables
// of a device are the rendered network variables deep merged with the rendered
// device variables. If the variables contain expressions, the values are the
// evaluated ones, and a device additionally gets the network variables whose
// evaluated value differs for the device (e.g. a network variable referring to
// a variable the device overrides).
func merakiRenderedVariables(parent merakiParentVars, own, evaluated map[string]any, computed bool) (map[string]any, error) {
	if !parent.device {
		if computed {
			// A copy already, see evaluateMerakiVariables
			return evaluated, nil
		}
		// Shares values with the model otherwise
		return deepCopy(evaluated).(map[string]any), nil
	}
	structure := orderedMapToPlainMap(deepCopy(own)).(map[string]any)
	if !computed {
		return structure, nil
	}
	var err error
	rendered := merakiValuesAt(structure, evaluated)
	if changed := merakiVariablesChanged(orderedMapToPlainMap(parent.rendered).(map[string]any), evaluated); len(changed) > 0 {
		// Cannot conflict, as both are parts of the evaluated variables
		if rendered, err = mergeMerakiVariables(changed, rendered); err != nil {
			return nil, fmt.Errorf("variables: %w", err)
		}
	}
	// The evaluated variables may be shared with other devices
	return deepCopy(rendered).(map[string]any), nil
}

// merakiTemplateList formats template names for error messages.
func merakiTemplateList(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return quoteJoin(names)
}

// renderMerakiTemplateValues walks a native value tree and renders every string
// value containing a template interpolation (${...}) or directive (%{...}),
// returning a new value tree. Directives such as "%{ if x }a%{ else }b%{ endif }"
// are rendered as well, matching the behaviour of rendering the whole template
// with Terraform's templatestring().
func renderMerakiTemplateValues(v any, vars map[string]cty.Value) (any, error) {
	switch val := v.(type) {
	case map[string]any:
		result := make(map[string]any, len(val))
		for k, item := range val {
			rendered, err := renderMerakiTemplateValues(item, vars)
			if err != nil {
				return nil, err
			}
			result[k] = rendered
		}
		return result, nil
	case []any:
		result := make([]any, len(val))
		for i, item := range val {
			rendered, err := renderMerakiTemplateValues(item, vars)
			if err != nil {
				return nil, err
			}
			result[i] = rendered
		}
		return result, nil
	case string:
		if !strings.Contains(val, "${") && !strings.Contains(val, "%{") {
			return val, nil
		}
		return renderHCLTemplateValue(val, vars)
	default:
		return deepCopy(v), nil
	}
}

// copyWithout returns a deep copy of m without the given key.
func copyWithout(m map[string]any, except string) map[string]any {
	result := make(map[string]any, len(m))
	for k, v := range m {
		if k == except {
			continue
		}
		result[k] = deepCopy(v)
	}
	return result
}
