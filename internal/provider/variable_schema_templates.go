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
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// Variable schemas of templates (see variableSchema), as checked by the
// renderer: a template with a `variable_schema` may only reference the
// variables it declares (and GLOBAL, DEVICES, DEVICE and ITEMS), and before it is
// rendered, the variables it sees (with its default variables) are checked
// against its schema, with strings converted to a declared int, num or bool.
// Instance and item variables of a template instance must be declared by the
// schema of its template. Templates without a `variable_schema` are not
// checked.

// Where a missing variable can be set, for messages.
const (
	deviceVariablesHint   = "the variables of the template, global, a device group or the device"
	instanceVariablesHint = "the variables of the template, global, a device group, the device, the template instance or an item"
	merakiNetworkHint     = "the variables of the template or the network"
	merakiDeviceHint      = "the variables of the template, the network or the device"
)

// declarations returns the variables of a schema, declared by the named template.
func (s *variableSchema) declarations(template string) map[string]vsDeclaration {
	result := make(map[string]vsDeclaration, len(s.variables))
	for name, v := range s.variables {
		result[name] = vsDeclaration{template: template, validator: v}
	}
	return result
}

// templateVariableSchema parses the variable_schema of a template, if it has
// one.
func templateVariableSchema(name string, tmpl map[string]any) (*variableSchema, error) {
	raw, ok := tmpl["variable_schema"]
	if !ok || raw == nil {
		return nil, nil
	}
	schema, err := parseVariableSchema(raw)
	if err != nil {
		return nil, fmt.Errorf("template %q: variable_schema: %w", name, err)
	}
	return schema, nil
}

// templateSources returns the HCL template strings of a template that are
// rendered: the strings of the configuration of a model template that contain
// a template expression (see hasTemplate), the content of a CLI template and
// the content of a file template (if found).
func templateSources(tmpl map[string]any, fileTemplates map[string]string, hasTemplate func(string) bool) []string {
	switch getStringVal(tmpl, "type", "") {
	case "model":
		var sources []string
		var walk func(v any)
		walk = func(v any) {
			switch val := v.(type) {
			case string:
				if hasTemplate(val) {
					sources = append(sources, val)
				}
			case []any:
				for _, item := range val {
					walk(item)
				}
			default:
				if m, ok := normalizeToMapStringAny(v); ok {
					for _, item := range m {
						walk(item)
					}
				}
			}
		}
		walk(tmpl["configuration"])
		return sources
	case "cli":
		if content := getStringVal(tmpl, "content", ""); content != "" {
			return []string{content}
		}
	case "file":
		if content, ok := lookupFileTemplate(fileTemplates, getStringVal(tmpl, "file", "")); ok {
			return []string{content}
		}
	}
	return nil
}

// undeclaredReferences returns the variables the template strings reference
// that are neither declared nor built in, sorted. Strings that do not parse
// are skipped, as rendering them reports the error.
func undeclaredReferences(sources []string, declared func(string) bool) []string {
	found := map[string]bool{}
	for _, src := range sources {
		parsed, err := parseTemplate(src, "template")
		if err != nil {
			continue
		}
		for _, traversal := range hclsyntax.Variables(parsed.expr) {
			name := traversal.RootName()
			if !builtinVariables[name] && !declared(name) {
				found[name] = true
			}
		}
	}
	names := make([]string, 0, len(found))
	for name := range found {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// undeclaredReferenceErrors formats the undeclared references of a template.
func undeclaredReferenceErrors(template string, names []string) []error {
	errs := make([]error, len(names))
	for i, name := range names {
		errs[i] = fmt.Errorf("template %q uses variable %q, which its variable_schema does not declare", template, name)
	}
	return errs
}

// --- Device models -----------------------------------------------------------

// deviceModelTemplate reports the strings of a model template that are
// rendered (see renderTemplateValues).
func deviceModelTemplate(s string) bool {
	return strings.Contains(s, "${") || strings.Contains(s, "%{")
}

// deviceModelUnknown reports values only known later: unresolved !env tags,
// and template expressions, which the final template pass may render.
func deviceModelUnknown(s string) bool {
	return isUnresolvedTag(s) || strings.Contains(s, "${") || strings.Contains(s, "%{")
}

// parseTemplateSchemas parses the variable schemas of the templates and checks
// that the templates only reference the variables they declare.
func parseTemplateSchemas(templates map[string]map[string]any, fileTemplates map[string]string) (map[string]*variableSchema, error) {
	names := make([]string, 0, len(templates))
	for name := range templates {
		names = append(names, name)
	}
	sort.Strings(names)
	var schemas map[string]*variableSchema
	var errs []error
	for _, name := range names {
		tmpl := templates[name]
		schema, err := templateVariableSchema(name, tmpl)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if schema == nil {
			continue
		}
		if schemas == nil {
			schemas = make(map[string]*variableSchema)
		}
		schemas[name] = schema
		undeclared := undeclaredReferences(templateSources(tmpl, fileTemplates, deviceModelTemplate), func(v string) bool {
			_, ok := schema.variables[v]
			return ok
		})
		errs = append(errs, undeclaredReferenceErrors(name, undeclared)...)
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("invalid variable schemas:\n%w", errors.Join(errs...))
	}
	return schemas, nil
}

// checkInstanceVariables checks that the instance and item variables of the
// template instances are declared by the schema of their template, as they
// belong to that template.
func checkInstanceVariables(instances []templateInstance, schemas map[string]*variableSchema) error {
	var errs []error
	check := func(vars map[string]any, path string, schema *variableSchema, template string) {
		names := make([]string, 0, len(vars))
		for name := range vars {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if _, ok := schema.variables[name]; !ok {
				errs = append(errs, fmt.Errorf("%s: variable %q is not declared by the variable_schema of template %q", path, name, template))
			}
		}
	}
	for _, inst := range instances {
		schema := schemas[inst.template]
		if schema == nil {
			continue
		}
		path := fmt.Sprintf("template_instances[%s]", inst.name)
		check(inst.variables, path+".variables", schema, inst.template)
		for _, item := range inst.items {
			if item.label != "" {
				check(item.variables, path+"."+item.label+".variables", schema, inst.template)
			}
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("invalid template instances:\n%w", errors.Join(errs...))
	}
	return nil
}

// checkTemplateVars checks the variables of the named template against its
// schema, if it has one, and returns them with strings converted to a declared
// int, num or bool. hint names where a missing variable can be set.
func (rctx *renderContext) checkTemplateVars(name string, vars *templateVars, hint string) (*templateVars, error) {
	schema := rctx.schemas[name]
	if schema == nil {
		return vars, nil
	}
	check := &vsCheck{unknown: deviceModelUnknown}
	changed, problems := checkVariables(schema.declarations(name), vars.lookup, rctx.resolveVarTags, check, hint)
	if len(problems) > 0 {
		return nil, variableSchemaError(problems)
	}
	if len(changed) == 0 {
		return vars, nil
	}
	return vars.derive(fmt.Sprintf("%s (template %q, converted)", vars.label, name), changed), nil
}

// checkSchemas checks the variables of the templates with a variable schema
// that apply to a prepared device, wherever they are applied, and keeps the
// checked variables for rendering (the variables of global, group and device
// templates in their scope, those of instance items in p.items).
func (p *preparedDevice) checkSchemas() []error {
	rctx := p.rctx
	var errs []error
	check := func(where string, names []string, scope *varScope) {
		for _, name := range names {
			if rctx.schemas[name] == nil {
				continue
			}
			if _, err := scope.forTemplate(name); err != nil {
				errs = append(errs, fmt.Errorf("%s %s templates: %w", where, getStringVal(rctx.templates[name], "type", ""), err))
			}
		}
	}
	check("global", getStringSlice(rctx.global, "templates"), p.scope)
	for _, g := range p.groups {
		check(fmt.Sprintf("group %q", g.name), getStringSlice(g.group, "templates"), g.scope)
	}
	check("device", getStringSlice(p.device, "templates"), p.scope)
	for i := range rctx.instances {
		inst := &rctx.instances[i]
		if !inst.targets[p.name] || rctx.schemas[inst.template] == nil {
			continue
		}
		var instVars *templateVars
		for j := range inst.items {
			item := &inst.items[j]
			if item.targets != nil && !item.targets[p.name] {
				continue
			}
			vars, err := instanceItemVars(rctx, inst, item, p.scope, &instVars)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if p.items == nil {
				p.items = make(map[instanceItemKey]*templateVars)
			}
			p.items[instanceItemKey{inst, j}] = vars
		}
	}
	return errs
}

// maxVariableProblems is the number of variable schema problems reported, and
// maxProblemDevices the number of devices named per problem.
const (
	maxVariableProblems = 20
	maxProblemDevices   = 3
)

// deviceProblem is a variable schema problem of a device.
type deviceProblem struct {
	device string
	err    error
}

// joinDeviceProblems reports the variable schema problems of devices, each
// problem once with the devices it applies to, in the order found.
func joinDeviceProblems(problems []deviceProblem) error {
	if len(problems) == 0 {
		return nil
	}
	var order []string
	devices := make(map[string][]string)
	for _, p := range problems {
		msg := p.err.Error()
		if _, ok := devices[msg]; !ok {
			order = append(order, msg)
		}
		devices[msg] = append(devices[msg], p.device)
	}
	var errs []error
	for i, msg := range order {
		if i == maxVariableProblems {
			errs = append(errs, fmt.Errorf("and %d more problems", len(order)-i))
			break
		}
		names := devices[msg]
		prefix := "device " + names[0]
		if len(names) > 1 {
			shown := names
			if len(shown) > maxProblemDevices {
				shown = shown[:maxProblemDevices]
			}
			prefix = "devices " + strings.Join(shown, ", ")
			if rest := len(names) - len(shown); rest > 0 {
				prefix += fmt.Sprintf(" and %d more", rest)
			}
		}
		errs = append(errs, fmt.Errorf("%s: %s", prefix, msg))
	}
	return errors.Join(errs...)
}

// --- Meraki ------------------------------------------------------------------

// merakiTemplate reports the strings of a model template that are rendered
// (see renderMerakiTemplateValues).
func merakiTemplate(s string) bool {
	return strings.Contains(s, "${") || strings.Contains(s, "%{")
}

// merakiSchema is the parsed variable schema of a Meraki template.
type merakiSchema struct {
	schema *variableSchema
	err    error
}

// parsedSchema returns the variable schema of a template (nil if it has none),
// parsed on first use.
func (s *merakiTemplateSet) parsedSchema(name string) (*variableSchema, error) {
	if c, ok := cacheLoad(&s.mu, &s.parsed, name); ok {
		return c.schema, c.err
	}
	c := &merakiSchema{}
	c.schema, c.err = templateVariableSchema(name, s.templates[name])
	c = cacheStore(&s.mu, &s.parsed, name, c)
	return c.schema, c.err
}

// schemaOf returns the variable schema of a template (nil if it has none),
// checking on first use that the template only references the variables
// declared by itself and the templates it inherits from. Its inheritance must
// be resolved (see expand).
func (s *merakiTemplateSet) schemaOf(name string, fileTemplates map[string]string) (*variableSchema, error) {
	if c, ok := cacheLoad(&s.mu, &s.schemas, name); ok {
		return c.schema, c.err
	}
	c := s.checkedSchema(name, fileTemplates)
	c = cacheStore(&s.mu, &s.schemas, name, c)
	return c.schema, c.err
}

// checkedSchema returns the variable schema of a template, checked as
// described in schemaOf.
func (s *merakiTemplateSet) checkedSchema(name string, fileTemplates map[string]string) *merakiSchema {
	c := &merakiSchema{}
	tmpl := s.templates[name]
	c.schema, c.err = s.parsedSchema(name)
	if c.err != nil || c.schema == nil {
		return c
	}
	// The schemas of the templates it inherits from; their errors are reported
	// with them, as they are applied too
	precedence, _ := cacheLoad(&s.mu, &s.precedence, name)
	inherited := make([]*variableSchema, 0, len(precedence))
	for _, parent := range precedence {
		if parent == name {
			continue
		}
		if parentSchema, err := s.parsedSchema(parent); err == nil && parentSchema != nil {
			inherited = append(inherited, parentSchema)
		}
	}
	declared := func(v string) bool {
		if _, ok := c.schema.variables[v]; ok {
			return true
		}
		for _, p := range inherited {
			if _, ok := p.variables[v]; ok {
				return true
			}
		}
		return false
	}
	if undeclared := undeclaredReferences(templateSources(tmpl, fileTemplates, merakiTemplate), declared); len(undeclared) > 0 {
		c.err = errors.Join(undeclaredReferenceErrors(name, undeclared)...)
		c.schema = nil
	}
	return c
}

// familyDeclarations returns the variables declared by the templates of a
// family (in application order, see family): a template's declaration of a
// variable overrides those of the templates applied before it, so that a
// child's declaration overrides its parents' declarations. The result is
// memoized and shared, so it must not be modified.
func (s *merakiTemplateSet) familyDeclarations(family []string, fileTemplates map[string]string) (map[string]vsDeclaration, error) {
	key := strings.Join(family, "\x00")
	if d, ok := cacheLoad(&s.mu, &s.declarations, key); ok {
		return d, nil
	}
	var result map[string]vsDeclaration
	var errs []error
	for _, name := range family {
		schema, err := s.schemaOf(name, fileTemplates)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if schema == nil {
			continue
		}
		if result == nil {
			result = make(map[string]vsDeclaration)
		}
		for v, d := range schema.declarations(name) {
			result[v] = d
		}
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("invalid variable schemas:\n%w", errors.Join(errs...))
	}
	return cacheStore(&s.mu, &s.declarations, key, result), nil
}

// checkScope checks the variables of a scope against the variables declared
// by a template family and returns the scope with strings converted to a
// declared int, num or bool. !env tags are already resolved, if requested.
func (s *merakiScopes) checkScope(scope *merakiScope, declared map[string]vsDeclaration) (*merakiScope, error) {
	hint := merakiNetworkHint
	if len(s.levels) > 1 {
		hint = merakiDeviceHint
	}
	check := &vsCheck{unknown: isUnresolvedTag}
	changed, problems := checkVariables(declared, scope.lookup, false, check, hint)
	if len(problems) > 0 {
		return nil, variableSchemaError(problems)
	}
	if len(changed) == 0 {
		return scope, nil
	}
	converted, err := nativeToCtyMap(changed)
	if err != nil {
		return nil, fmt.Errorf("converting variables: %w", err)
	}
	vars := make(map[string]cty.Value, len(scope.vars))
	for k, v := range scope.vars {
		vars[k] = v
	}
	for k, v := range converted {
		vars[k] = v
	}
	return &merakiScope{vars: vars, changed: changed, parent: scope}, nil
}
