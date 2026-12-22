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
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
	"github.com/zclconf/go-cty/cty/function"
)

// render_model renders an abstract data model (e.g. a fabric) into one
// lower-level model per target, e.g. a device (an nxos device, without device
// groups or templates) or a controller object (a Meraki network). Everything specific to the abstract model lives in the render
// spec (HCL, all *.hcl files of the files argument), its defaults (the
// defaults_yaml argument) and its templates; this file is the generic engine:
//
//  1. merge the input YAML documents; take their `defaults` section out and
//     merge it on top of the module's defaults (as render_device_configs)
//  2. evaluate `targets` (e.g. devices), `target_locals` (per target, stored in
//     the target) and `locals` (once) in the order of their references
//  3. render the `template` blocks per target (`when`, `for_each`), merge their
//     outputs in order and the output `overrides` last, like nac-yaml merges
//     YAML files (MergeMaps: list items merge when their shared primitive
//     values match, lists of scalars are appended)
//  4. return one YAML document per target, and the targets and locals as JSON
//
// The engine does not validate: the abstract model is checked by nac-validate,
// with the module's nac/schema.yaml and nac/rules, before it is rendered.
//
// Spec expressions see `model` (the merged input without its `defaults`
// section), `defaults`, `local`,
// `targets`, `target` (target_locals, templates, output) and
// `item` (templates with for_each). Template files see the same names.

// renderModelSpec is a parsed render spec.
type renderModelSpec struct {
	targetsValue hcl.Expression
	targetLocals []*hcl.Attribute // in file order
	locals       []*hcl.Attribute // in file order
	templates    []renderModelTemplate
	outputPath   []string       // nil: value is the whole document
	outputValue  hcl.Expression // nil: no target attributes besides the configuration
	overrides    hcl.Expression // nil: no overrides
	funcs        map[string]function.Function
}

type renderModelTemplate struct {
	name    string
	file    string
	value   hcl.Expression // inline configuration, instead of file
	when    hcl.Expression
	forEach hcl.Expression
}

// renderModelResult is the result of render_model.
type renderModelResult struct {
	targets map[string]string // target name -> YAML document
	facts   string            // JSON: targets and locals
}

var renderModelSpecSchema = &hcl.BodySchema{
	Blocks: []hcl.BlockHeaderSchema{
		{Type: "targets"},
		{Type: "target_locals"},
		{Type: "locals"},
		{Type: "template", LabelNames: []string{"name"}},
		{Type: "output"},
	},
}

var (
	renderModelTargetsSchema = &hcl.BodySchema{Attributes: []hcl.AttributeSchema{
		{Name: "value", Required: true},
	}}
	renderModelTemplateSchema = &hcl.BodySchema{Attributes: []hcl.AttributeSchema{
		{Name: "file"}, {Name: "value"}, {Name: "when"}, {Name: "for_each"},
	}}
	renderModelOutputSchema = &hcl.BodySchema{Attributes: []hcl.AttributeSchema{
		{Name: "path"}, {Name: "value"}, {Name: "overrides"},
	}}
)

// failPrefix precedes the message of fail() in HCL diagnostics.
const failPrefix = `Call to function "fail" failed: `

// callFailedPattern matches the detail of HCL's "Error in function call".
var callFailedPattern = regexp.MustCompile(`(?s)^Call to function "([^"]+)" failed: (.*)$`)

// cleanRenderError reduces an error of fail() to its message, without the HCL
// diagnostic around it (position, "Error in function call", trailing period).
func cleanRenderError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if i := strings.Index(msg, failPrefix); i >= 0 {
		return errors.New(strings.TrimSuffix(strings.TrimSpace(msg[i+len(failPrefix):]), "."))
	}
	return err
}

// diagsError converts the errors of HCL diagnostics to an error, one line per
// diagnostic with its position, or only the message for fail().
func diagsError(diags hcl.Diagnostics) error {
	var msgs []string
	for _, d := range diags {
		if d.Severity != hcl.DiagError {
			continue
		}
		if i := strings.Index(d.Detail, failPrefix); i >= 0 {
			msgs = append(msgs, strings.TrimSuffix(strings.TrimSpace(d.Detail[i+len(failPrefix):]), "."))
			continue
		}
		msg := d.Summary
		if d.Detail != "" {
			msg += ": " + d.Detail
		}
		// A failed function call, e.g. of a spec function whose parameter
		// validation failed: "<function>: <message>"
		if m := callFailedPattern.FindStringSubmatch(d.Detail); d.Summary == "Error in function call" && m != nil {
			msg = m[1] + ": " + strings.TrimSuffix(strings.TrimSpace(m[2]), ".")
		}
		if d.Subject != nil {
			msg = fmt.Sprintf("%s:%d: %s", d.Subject.Filename, d.Subject.Start.Line, msg)
		}
		msgs = append(msgs, msg)
	}
	if len(msgs) == 0 {
		return nil
	}
	return errors.New(strings.Join(msgs, "\n"))
}

// parseRenderModelSpec parses the *.hcl files of files (in the order of their
// names) as one spec, like the .tf files of a Terraform module.
func parseRenderModelSpec(files map[string]string) (*renderModelSpec, error) {
	var names []string
	for name := range files {
		if strings.HasSuffix(name, ".hcl") {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("no render spec: files must contain at least one *.hcl file")
	}
	sort.Strings(names)
	order := make(map[string]int, len(names))
	parser := hclparse.NewParser()
	var parsed []*hcl.File
	var diags hcl.Diagnostics
	for i, name := range names {
		order[name] = i
		f, d := parser.ParseHCL([]byte(files[name]), name)
		diags = append(diags, d...)
		if f != nil {
			parsed = append(parsed, f)
		}
	}
	if diags.HasErrors() {
		return nil, fmt.Errorf("invalid render spec:\n%w", diagsError(diags))
	}

	spec := &renderModelSpec{}
	var errs []string
	addDiags := func(d hcl.Diagnostics) {
		if err := diagsError(d); err != nil {
			errs = append(errs, err.Error())
		}
	}

	// The spec version and the functions, then the other blocks
	header, body, diags := hcl.MergeFiles(parsed).PartialContent(renderModelSpecHeaderSchema)
	addDiags(diags)
	var versionBlocks, funcBlocks []*hcl.Block
	for _, b := range header.Blocks {
		if b.Type == "spec" {
			versionBlocks = append(versionBlocks, b)
		} else {
			funcBlocks = append(funcBlocks, b)
		}
	}
	if versionErrs := decodeSpecVersion(versionBlocks); len(versionErrs) > 0 {
		// A newer version may have blocks this engine doesn't know: report only the version
		return nil, fmt.Errorf("invalid render spec:\n%s", strings.Join(versionErrs, "\n"))
	}
	userFuncs, funcErrs := decodeSpecFunctions(funcBlocks)
	errs = append(errs, funcErrs...)
	content, diags := body.Content(renderModelSpecSchema)
	addDiags(diags)
	if content == nil {
		return nil, fmt.Errorf("invalid render spec:\n%s", strings.Join(errs, "\n"))
	}

	byType := map[string][]*hcl.Block{}
	for _, b := range content.Blocks {
		byType[b.Type] = append(byType[b.Type], b)
	}
	single := func(typ string, required bool) *hcl.Block {
		blocks := byType[typ]
		switch {
		case len(blocks) == 0 && required:
			errs = append(errs, fmt.Sprintf("%s %s block is required", article(typ), typ))
		case len(blocks) > 1:
			errs = append(errs, fmt.Sprintf("%s:%d: only one %s block is allowed", blocks[1].DefRange.Filename, blocks[1].DefRange.Start.Line, typ))
		}
		if len(blocks) == 0 {
			return nil
		}
		return blocks[0]
	}
	constString := func(attr *hcl.Attribute) string {
		v, d := attr.Expr.Value(nil)
		if d.HasErrors() {
			addDiags(d)
			return ""
		}
		if v.IsNull() || v.Type() != cty.String {
			errs = append(errs, fmt.Sprintf("%s:%d: %s must be a string", attr.Range.Filename, attr.Range.Start.Line, attr.Name))
			return ""
		}
		return v.AsString()
	}

	if b := single("targets", true); b != nil {
		c, d := b.Body.Content(renderModelTargetsSchema)
		addDiags(d)
		if a := c.Attributes["value"]; a != nil {
			spec.targetsValue = a.Expr
		}
	}
	attributes := func(typ string) []*hcl.Attribute {
		var list []*hcl.Attribute
		seen := map[string]*hcl.Attribute{}
		for _, b := range byType[typ] {
			attrs, d := b.Body.JustAttributes()
			addDiags(d)
			for name, a := range attrs {
				if prev, dup := seen[name]; dup {
					errs = append(errs, fmt.Sprintf("%s:%d: %s %q is already defined at %s:%d", a.Range.Filename, a.Range.Start.Line, typ, name, prev.Range.Filename, prev.Range.Start.Line))
					continue
				}
				seen[name] = a
				list = append(list, a)
			}
		}
		sort.SliceStable(list, func(i, j int) bool {
			a, b := list[i].Range, list[j].Range
			if a.Filename != b.Filename {
				return order[a.Filename] < order[b.Filename]
			}
			return a.Start.Byte < b.Start.Byte
		})
		return list
	}
	spec.targetLocals = attributes("target_locals")
	for _, a := range spec.targetLocals {
		// The name identifies the target (the key of the targets result, checked for
		// uniqueness): a target local must not change it
		if a.Name == "name" {
			errs = append(errs, fmt.Sprintf("%s:%d: target_locals: name identifies the target and can't be a target local (use another attribute, e.g. hostname)", a.Range.Filename, a.Range.Start.Line))
		}
	}
	spec.locals = attributes("locals")

	templateNames := map[string]bool{}
	for _, b := range byType["template"] {
		c, d := b.Body.Content(renderModelTemplateSchema)
		addDiags(d)
		tmpl := renderModelTemplate{name: b.Labels[0]}
		pos := fmt.Sprintf("%s:%d", b.DefRange.Filename, b.DefRange.Start.Line)
		if templateNames[tmpl.name] {
			errs = append(errs, fmt.Sprintf("%s: duplicate template %q", pos, tmpl.name))
		}
		templateNames[tmpl.name] = true
		if a := c.Attributes["file"]; a != nil {
			n := len(errs)
			// Checked here, not only when the template renders, so that a
			// template whose when is false or for_each empty is checked too
			if tmpl.file = constString(a); len(errs) == n { // constString reports its own errors
				if _, ok := lookupFileTemplate(files, tmpl.file); !ok {
					errs = append(errs, fmt.Sprintf("%s:%d: template %q: file %q not found in files", a.Range.Filename, a.Range.Start.Line, tmpl.name, tmpl.file))
				}
			}
		}
		if a := c.Attributes["value"]; a != nil {
			tmpl.value = a.Expr
		}
		if a := c.Attributes["when"]; a != nil {
			tmpl.when = a.Expr
		}
		if a := c.Attributes["for_each"]; a != nil {
			tmpl.forEach = a.Expr
		}
		if (c.Attributes["file"] == nil) == (tmpl.value == nil) {
			errs = append(errs, fmt.Sprintf("%s: template %q: exactly one of file and value is required", pos, tmpl.name))
		}
		spec.templates = append(spec.templates, tmpl)
	}

	if b := single("output", true); b != nil {
		c, d := b.Body.Content(renderModelOutputSchema)
		addDiags(d)
		if a := c.Attributes["path"]; a != nil {
			n := len(errs)
			if p := constString(a); len(errs) == n { // constString reports its own errors
				spec.outputPath = strings.Split(p, ".")
				if slices.Contains(spec.outputPath, "") {
					errs = append(errs, fmt.Sprintf("%s:%d: path must be keys separated by dots (e.g. nxos.devices), not %q", a.Range.Filename, a.Range.Start.Line, p))
				}
			}
		}
		if a := c.Attributes["value"]; a != nil {
			spec.outputValue = a.Expr
		}
		if a := c.Attributes["overrides"]; a != nil {
			spec.overrides = a.Expr
		}
		if c.Attributes["path"] == nil && spec.outputValue == nil {
			errs = append(errs, fmt.Sprintf("%s:%d: output: path or value is required", b.DefRange.Filename, b.DefRange.Start.Line))
		}
	}

	// The functions, read by the spec's functions when they are called
	spec.funcs = renderModelFunctions()
	for name, f := range userFuncs {
		if _, ok := spec.funcs[name]; ok {
			errs = append(errs, fmt.Sprintf("%s: function %q: a built-in function has this name", f.pos, name))
		}
		spec.funcs[name] = f.function(func() map[string]function.Function { return spec.funcs })
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("invalid render spec:\n%s", strings.Join(errs, "\n"))
	}
	return spec, nil
}

func isListLike(ty cty.Type) bool {
	return ty.IsListType() || ty.IsTupleType()
}

// renderModelEnv holds the evaluation state of a render. Values that are not
// evaluated yet are unknown (cty.DynamicVal).
type renderModelEnv struct {
	spec         *renderModelSpec
	files        map[string]string
	model        cty.Value
	defaults     cty.Value // the module's defaults with the user's on top
	locals       map[string]cty.Value
	keys         []string               // target names
	base         []map[string]cty.Value // target attributes from the targets block
	targetLocals []map[string]cty.Value // per target
	targets      cty.Value              // tuple of target objects (base + target locals)
}

// target returns the object of target i: its attributes and target locals.
// Within the target local `self`, target.<self> is the attribute of the same
// name from the targets block (absent if there is none), so that a target
// local can default an attribute (hostname = try(target.hostname, target.name)).
func (env *renderModelEnv) target(i int, self string) cty.Value {
	attrs := make(map[string]cty.Value, len(env.base[i])+len(env.targetLocals[i]))
	for k, v := range env.base[i] {
		attrs[k] = v
	}
	for k, v := range env.targetLocals[i] {
		if k == self {
			continue
		}
		attrs[k] = v
	}
	return cty.ObjectVal(attrs)
}

func (env *renderModelEnv) rebuildTargets() {
	list := make([]cty.Value, len(env.base))
	for i := range env.base {
		list[i] = env.target(i, "")
	}
	env.targets = cty.TupleVal(list)
}

// ctx returns an evaluation context; target and item are left out if they are
// cty.NilVal.
func (env *renderModelEnv) ctx(target, item cty.Value) *hcl.EvalContext {
	vars := map[string]cty.Value{
		"model":    env.model,
		"defaults": env.defaults,
		"local":    cty.ObjectVal(env.locals),
		"targets":  env.targets,
	}
	if target != cty.NilVal {
		vars["target"] = target
	}
	if item != cty.NilVal {
		vars["item"] = item
	}
	return &hcl.EvalContext{Variables: vars, Functions: env.spec.funcs}
}

// evaluate evaluates targets, target locals and locals in the order of their
// references: each pass evaluates what is not known yet, with the values not
// evaluated yet unknown, and keeps the results that are wholly known. A pass
// without progress means a cycle.
func (env *renderModelEnv) evaluate() error {
	env.locals = make(map[string]cty.Value, len(env.spec.locals))
	for _, a := range env.spec.locals {
		env.locals[a.Name] = cty.DynamicVal
	}
	env.targets = cty.DynamicVal
	targetsDone := false
	localsDone := map[string]bool{}
	targetLocalsDone := map[string]bool{}
	for {
		progress := false
		if !targetsDone {
			v, diags := env.spec.targetsValue.Value(env.ctx(cty.NilVal, cty.NilVal))
			if diags.HasErrors() {
				return fmt.Errorf("targets: %w", diagsError(diags))
			}
			if v.IsWhollyKnown() {
				if err := env.setTargets(v); err != nil {
					return err
				}
				targetsDone, progress = true, true
			}
		}
		if targetsDone {
			for _, a := range env.spec.targetLocals {
				if targetLocalsDone[a.Name] {
					continue
				}
				values, failed := env.evaluateTargetLocal(a)
				var errs []string
				done, changed := true, false
				for i, v := range values {
					if failed[i] != nil {
						errs = append(errs, fmt.Sprintf("%s: target_locals.%s: %v", env.keys[i], a.Name, failed[i]))
						continue
					}
					if v == cty.NilVal {
						continue // known before
					}
					if !v.IsWhollyKnown() {
						done = false
						continue
					}
					env.targetLocals[i][a.Name] = v
					changed = true
				}
				if len(errs) > 0 {
					return errors.New(strings.Join(errs, "\n"))
				}
				if changed {
					env.rebuildTargets()
					progress = true
				}
				if done {
					targetLocalsDone[a.Name] = true
				}
			}
		}
		for _, a := range env.spec.locals {
			if localsDone[a.Name] {
				continue
			}
			v, diags := a.Expr.Value(env.ctx(cty.NilVal, cty.NilVal))
			if diags.HasErrors() {
				return fmt.Errorf("local.%s: %w", a.Name, diagsError(diags))
			}
			if v.IsWhollyKnown() {
				env.locals[a.Name] = v
				localsDone[a.Name] = true
				progress = true
			}
		}
		if targetsDone && len(localsDone) == len(env.spec.locals) && len(targetLocalsDone) == len(env.spec.targetLocals) {
			return nil
		}
		if !progress {
			var pending []string
			if !targetsDone {
				pending = append(pending, "targets")
			}
			for _, a := range env.spec.targetLocals {
				if !targetLocalsDone[a.Name] {
					pending = append(pending, "target_locals."+a.Name)
				}
			}
			for _, a := range env.spec.locals {
				if !localsDone[a.Name] {
					pending = append(pending, "local."+a.Name)
				}
			}
			return fmt.Errorf("cannot evaluate %s: they depend on each other (a cycle)", strings.Join(pending, ", "))
		}
	}
}

// setTargets sets the targets from the value of the targets block, a list of
// objects identified by their name.
func (env *renderModelEnv) setTargets(v cty.Value) error {
	if v.IsNull() {
		v = cty.EmptyTupleVal
	}
	if !v.Type().IsListType() && !v.Type().IsTupleType() && !v.Type().IsSetType() {
		return fmt.Errorf("targets must be a list of objects, not %s", v.Type().FriendlyName())
	}
	seen := map[string]int{}
	var errs []string
	for it := v.ElementIterator(); it.Next(); {
		_, t := it.Element()
		i := len(env.base)
		if t.IsNull() || (!t.Type().IsObjectType() && !t.Type().IsMapType()) {
			return fmt.Errorf("targets[%d] must be an object", i)
		}
		attrs := t.AsValueMap()
		name, ok := attrs["name"]
		if !ok || name.IsNull() {
			return fmt.Errorf("targets[%d] has no name", i)
		}
		k, err := convert.Convert(name, cty.String)
		if err != nil {
			return fmt.Errorf("targets[%d]: name must be a string", i)
		}
		ks := k.AsString()
		if j, dup := seen[ks]; dup {
			errs = append(errs, fmt.Sprintf("targets[%d] and targets[%d] have the same name %q", j, i, ks))
		}
		seen[ks] = i
		locals := make(map[string]cty.Value, len(env.spec.targetLocals))
		for _, a := range env.spec.targetLocals {
			locals[a.Name] = cty.DynamicVal
		}
		env.keys = append(env.keys, ks)
		env.base = append(env.base, attrs)
		env.targetLocals = append(env.targetLocals, locals)
	}
	if len(errs) > 0 {
		return fmt.Errorf("invalid targets:\n  %s", strings.Join(errs, "\n  "))
	}
	env.rebuildTargets()
	return nil
}

// forEachItems returns the elements of a for_each value: a list, set or tuple.
// Null has no elements. Maps are not accepted, as item would lose their keys.
func forEachItems(v cty.Value) ([]cty.Value, error) {
	if v.IsNull() {
		return nil, nil
	}
	ty := v.Type()
	if ty.IsMapType() || ty.IsObjectType() {
		return nil, fmt.Errorf("for_each must be a list, not %s (for a map, use e.g. [for k, v in map : merge(v, { name = k })])", ty.FriendlyName())
	}
	if !ty.IsListType() && !ty.IsTupleType() && !ty.IsSetType() {
		return nil, fmt.Errorf("for_each must be a list, not %s", ty.FriendlyName())
	}
	var values []cty.Value
	for it := v.ElementIterator(); it.Next(); {
		_, e := it.Element()
		values = append(values, e)
	}
	return values, nil
}

// boolValue evaluates an expression that must return a bool.
func boolValue(expr hcl.Expression, ctx *hcl.EvalContext) (bool, error) {
	v, diags := expr.Value(ctx)
	if diags.HasErrors() {
		return false, diagsError(diags)
	}
	b, err := convert.Convert(v, cty.Bool)
	if err != nil || b.IsNull() || !b.IsKnown() {
		return false, fmt.Errorf("must be a bool, not %s", v.Type().FriendlyName())
	}
	return b.True(), nil
}

func renderModel(yamlStrings []string, defaultsYaml string, files map[string]string) (*renderModelResult, error) {
	spec, err := parseRenderModelSpec(files)
	if err != nil {
		return nil, err
	}

	// 1. Merge the input, then its defaults section on top of the module's
	data, defaults, err := mergeRenderModelInput(yamlStrings, defaultsYaml)
	if err != nil {
		return nil, err
	}

	// 2. Targets, target locals and locals
	env, err := newRenderModelEnv(spec, files, data, defaults)
	if err != nil {
		return nil, err
	}

	// 3. Templates per target
	result := &renderModelResult{}
	if result.targets, err = env.renderTargets(renderWorkers()); err != nil {
		return nil, err
	}

	// 4. Targets and locals, for review and tests
	factsJSON, err := json.Marshal(map[string]any{
		"targets": ctyToNative(env.targets),
		"locals":  ctyToNative(cty.ObjectVal(env.locals)),
	})
	if err != nil {
		return nil, fmt.Errorf("encoding facts: %w", err)
	}
	result.facts = string(factsJSON)
	return result, nil
}

// evaluateTargetLocal evaluates a target local for the targets where it is not
// known yet, on up to renderWorkers goroutines, as a target local may do
// per-target work such as placing services on a switch. It returns the values
// and errors by target (cty.NilVal and nil for a target where it is known).
// Evaluating it for a target only reads the environment and the target locals
// of that target; the caller stores the values.
func (env *renderModelEnv) evaluateTargetLocal(a *hcl.Attribute) ([]cty.Value, []error) {
	values := make([]cty.Value, len(env.base))
	errs := make([]error, len(env.base))
	forEachParallel(len(env.base), renderWorkers(), func(i int) {
		if env.targetLocals[i][a.Name].IsWhollyKnown() {
			return
		}
		v, diags := a.Expr.Value(env.ctx(env.target(i, a.Name), cty.NilVal))
		if diags.HasErrors() {
			errs[i] = diagsError(diags)
			return
		}
		values[i] = v
	})
	return values, errs
}

// mergeRenderModelInput merges the input YAML documents and returns the merged
// model without its `defaults` section, and that section merged on top of the
// module's defaults (see renderModelDefaults).
func mergeRenderModelInput(yamlStrings []string, defaultsYaml string) (map[string]any, map[string]any, error) {
	docs, errs := decodeYamlStrings(yamlStrings)
	merged := NewOrderedMap(0)
	for i, decoded := range docs {
		if err := errs[i]; err != nil {
			return nil, nil, fmt.Errorf("decoding YAML string %d: %w", i, err)
		}
		if decoded != nil {
			if _, err := MergeMaps(decoded, merged, true); err != nil {
				return nil, nil, fmt.Errorf("merging YAML string %d: %w", i, err)
			}
		}
	}
	defaults, err := renderModelDefaults(defaultsYaml, merged)
	if err != nil {
		return nil, nil, err
	}
	merged.Delete("defaults")
	data, _ := orderedMapToPlainMap(merged).(map[string]any)
	if data == nil {
		data = map[string]any{}
	}
	return data, defaults, nil
}

// newRenderModelEnv returns the environment of the merged model and defaults,
// with its targets, target locals and locals evaluated.
func newRenderModelEnv(spec *renderModelSpec, files map[string]string, data, defaults map[string]any) (*renderModelEnv, error) {
	env := &renderModelEnv{spec: spec, files: files}
	var err error
	if env.model, err = nativeToCty(data); err != nil {
		return nil, err
	}
	if env.defaults, err = nativeToCty(defaults); err != nil {
		return nil, err
	}
	if err := env.evaluate(); err != nil {
		return nil, err
	}
	return env, nil
}

// renderTargets renders every target (see renderTarget) and encodes its output
// document as YAML, on up to workers goroutines, and returns the documents by
// target name. Rendering a target only reads the environment, whose values
// (cty values, parsed expressions and templates, functions) do not change
// once evaluated; results are kept by target index, so that the result and
// the errors, reported for all failing targets in target order, are the same
// as of a serial render.
func (env *renderModelEnv) renderTargets(workers int) (map[string]string, error) {
	docs := make([]string, len(env.base))
	errs := make([]error, len(env.base))
	forEachParallel(len(env.base), workers, func(i int) {
		doc, err := env.renderTarget(i)
		if err != nil {
			errs[i] = err
			return
		}
		if docs[i], err = yamlEncode(doc); err != nil {
			errs[i] = fmt.Errorf("encoding: %w", err)
		}
	})
	targets := make(map[string]string, len(env.base))
	var failed []string
	for i, err := range errs {
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", env.keys[i], err))
			continue
		}
		targets[env.keys[i]] = docs[i]
	}
	if len(failed) > 0 {
		return nil, fmt.Errorf("rendering failed:\n%s", strings.Join(failed, "\n"))
	}
	return targets, nil
}

// renderTarget renders the templates of target i and returns its output
// document, e.g. {nxos: {devices: [{name: ..., configuration: ...}]}}.
func (env *renderModelEnv) renderTarget(i int) (map[string]any, error) {
	target := env.target(i, "")
	ctx := env.ctx(target, cty.NilVal)
	config := map[string]any{}
	merger := newListMerger(config, true)
	for _, tmpl := range env.spec.templates {
		if tmpl.when != nil {
			ok, err := boolValue(tmpl.when, ctx)
			if err != nil {
				return nil, fmt.Errorf("template %q: when: %w", tmpl.name, err)
			}
			if !ok {
				continue
			}
		}
		items := []cty.Value{cty.NilVal}
		if tmpl.forEach != nil {
			v, diags := tmpl.forEach.Value(ctx)
			if diags.HasErrors() {
				return nil, fmt.Errorf("template %q: for_each: %w", tmpl.name, diagsError(diags))
			}
			var err error
			if items, err = forEachItems(v); err != nil {
				return nil, fmt.Errorf("template %q: %w", tmpl.name, err)
			}
		}
		for idx, item := range items {
			label := fmt.Sprintf("template %q", tmpl.name)
			if tmpl.forEach != nil {
				label = fmt.Sprintf("%s, item %d", label, idx)
				if item.Type().IsObjectType() && item.Type().HasAttribute("name") {
					if n := item.GetAttr("name"); !n.IsNull() && n.Type() == cty.String {
						label = fmt.Sprintf("template %q, item %q", tmpl.name, n.AsString())
					}
				}
			}
			out, err := env.renderTemplate(tmpl, env.ctx(target, item))
			if err != nil {
				return nil, fmt.Errorf("%s: %w", label, err)
			}
			if err := merger.Merge(out); err != nil {
				return nil, fmt.Errorf("%s: merging: %w", label, err)
			}
		}
	}
	if env.spec.overrides != nil {
		v, diags := env.spec.overrides.Value(ctx)
		if diags.HasErrors() {
			return nil, fmt.Errorf("output overrides: %w", diagsError(diags))
		}
		if ov := ctyToNative(v); ov != nil {
			if _, ok := ov.(map[string]any); !ok {
				return nil, fmt.Errorf("output overrides must be a map, not %s", v.Type().FriendlyName())
			}
			if err := merger.Merge(stripNulls(ov)); err != nil {
				return nil, fmt.Errorf("output overrides: merging: %w", err)
			}
		}
	}

	// Whole document: the value, which sees the rendered configuration
	if env.spec.outputPath == nil {
		cfg, err := nativeToCty(config)
		if err != nil {
			return nil, fmt.Errorf("output: %w", err)
		}
		docCtx := env.ctx(target, cty.NilVal)
		docCtx.Variables["configuration"] = cfg
		v, diags := env.spec.outputValue.Value(docCtx)
		if diags.HasErrors() {
			return nil, fmt.Errorf("output value: %w", diagsError(diags))
		}
		doc, ok := stripNulls(ctyToNative(v)).(map[string]any)
		if !ok {
			return nil, fmt.Errorf("output value must be a map, not %s", v.Type().FriendlyName())
		}
		return doc, nil
	}

	device := map[string]any{}
	if env.spec.outputValue != nil {
		v, diags := env.spec.outputValue.Value(ctx)
		if diags.HasErrors() {
			return nil, fmt.Errorf("output value: %w", diagsError(diags))
		}
		var ok bool
		if device, ok = stripNulls(ctyToNative(v)).(map[string]any); !ok {
			return nil, fmt.Errorf("output value must be a map, not %s", v.Type().FriendlyName())
		}
		if _, ok := device["configuration"]; ok {
			return nil, fmt.Errorf("output value must not contain configuration, which is rendered by the templates (use overrides to change it)")
		}
	}
	device["configuration"] = config

	// Wrap the device: path a.b -> {a: {b: [device]}}
	var doc any = []any{device}
	for i := len(env.spec.outputPath) - 1; i >= 0; i-- {
		doc = map[string]any{env.spec.outputPath[i]: doc}
	}
	return doc.(map[string]any), nil
}

// renderTemplate renders one template (file or inline value) to a
// configuration fragment without null values.
func (env *renderModelEnv) renderTemplate(tmpl renderModelTemplate, ctx *hcl.EvalContext) (any, error) {
	if tmpl.value != nil {
		v, diags := tmpl.value.Value(ctx)
		if diags.HasErrors() {
			return nil, diagsError(diags)
		}
		out := stripNulls(ctyToNative(v))
		if out == nil {
			return map[string]any{}, nil
		}
		if _, ok := out.(map[string]any); !ok {
			return nil, fmt.Errorf("value must be a map, not %s", v.Type().FriendlyName())
		}
		return out, nil
	}
	content, ok := lookupFileTemplate(env.files, tmpl.file)
	if !ok {
		return nil, fmt.Errorf("file %q not found in files", tmpl.file)
	}
	s, err := renderHCLTemplateWithFunctions(content, ctx.Variables, ctx.Functions)
	if err != nil {
		return nil, cleanRenderError(err)
	}
	decoded, err := yamlDecode(s)
	if err != nil {
		return nil, fmt.Errorf("decoding rendered YAML: %w\n%s", err, numberLines(s))
	}
	if decoded == nil {
		return map[string]any{}, nil
	}
	out := stripNulls(orderedMapToPlainMap(decoded))
	if _, ok := out.(map[string]any); !ok {
		return nil, fmt.Errorf("must render to a YAML map")
	}
	return out, nil
}

// numberLines prefixes the lines of s with their numbers, for errors in
// rendered YAML.
func numberLines(s string) string {
	lines := strings.Split(s, "\n")
	var b strings.Builder
	for i, l := range lines {
		fmt.Fprintf(&b, "%4d | %s\n", i+1, l)
	}
	return b.String()
}

// renderModelDefaults returns the defaults, as in render_device_configs: the
// `defaults` section of the module's defaults (a YAML document with the single
// top-level key `defaults`, empty for none) with the user's `defaults` section
// (of the merged input) merged on top.
func renderModelDefaults(defaultsYaml string, merged *OrderedMap) (map[string]any, error) {
	var defaults any = NewOrderedMap(0)
	decoded, err := yamlDecode(defaultsYaml)
	if err != nil {
		return nil, fmt.Errorf("decoding defaults_yaml: %w", err)
	}
	if decoded != nil {
		om, ok := decoded.(*OrderedMap)
		v, has := any(nil), false
		if ok && om.Len() == 1 {
			v, has = om.Get("defaults")
		}
		if !has {
			return nil, fmt.Errorf("defaults_yaml must have a single top-level key `defaults`")
		}
		if v != nil {
			defaults = v
		}
	}
	if user, ok := merged.Get("defaults"); ok && user != nil {
		if _, err := MergeMaps(user, defaults, true); err != nil {
			return nil, fmt.Errorf("merging defaults: %w", err)
		}
	}
	d, ok := orderedMapToPlainMap(defaults).(map[string]any)
	if !ok {
		return nil, fmt.Errorf("defaults must be a map")
	}
	return d, nil
}

// renderModelFunctions are the functions of render_model: those of
// render_device_configs plus deepmerge, which merges like the engine, and
// overlay, which merges like settings (maps deep, other values replaced).
func renderModelFunctions() map[string]function.Function {
	funcs := make(map[string]function.Function, len(deviceTemplateFunctions)+2)
	for name, f := range deviceTemplateFunctions {
		funcs[name] = unknownSafe(f)
	}
	funcs["deepmerge"] = function.New(&function.Spec{
		VarParam: &function.Parameter{Name: "values", Type: cty.DynamicPseudoType, AllowNull: true, AllowDynamicType: true},
		Type:     function.StaticReturnType(cty.DynamicPseudoType),
		Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
			result := map[string]any{}
			merger := newListMerger(result, true)
			for i, a := range args {
				if a.IsNull() {
					continue
				}
				if !a.IsWhollyKnown() {
					return cty.UnknownVal(cty.DynamicPseudoType), nil
				}
				v := ctyToNative(a)
				if _, ok := v.(map[string]any); !ok {
					return cty.NilVal, function.NewArgErrorf(i, "must be a map or object")
				}
				if err := merger.Merge(v); err != nil {
					return cty.NilVal, function.NewArgError(i, err)
				}
			}
			if len(result) == 0 {
				return cty.EmptyObjectVal, nil
			}
			return nativeToCty(result)
		},
	})
	funcs["overlay"] = function.New(&function.Spec{
		VarParam: &function.Parameter{Name: "values", Type: cty.DynamicPseudoType, AllowNull: true, AllowDynamicType: true},
		Type:     function.StaticReturnType(cty.DynamicPseudoType),
		Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
			result := map[string]any{}
			for i, a := range args {
				if a.IsNull() {
					continue
				}
				if !a.IsWhollyKnown() {
					return cty.UnknownVal(cty.DynamicPseudoType), nil
				}
				v, ok := ctyToNative(a).(map[string]any)
				if !ok {
					return cty.NilVal, function.NewArgErrorf(i, "must be a map or object")
				}
				var err error
				if result, err = mergeVariables(result, v); err != nil {
					return cty.NilVal, function.NewArgError(i, err)
				}
			}
			if len(result) == 0 {
				return cty.EmptyObjectVal, nil
			}
			return nativeToCty(result)
		},
	})
	return funcs
}

// unknownSafe returns f, or for a function whose parameters do not accept
// unknown values, f returning an unknown value for arguments that contain
// unknown values (the engine evaluates expressions before all of their inputs
// are known; functions only see unknown arguments at the top level otherwise).
func unknownSafe(f function.Function) function.Function {
	params, varParam := f.Params(), f.VarParam()
	for _, p := range params {
		if p.AllowUnknown {
			return f
		}
	}
	if varParam != nil && varParam.AllowUnknown {
		return f
	}
	return function.New(&function.Spec{
		Description: f.Description(),
		Params:      params,
		VarParam:    varParam,
		Type:        f.ReturnTypeForValues,
		Impl: func(args []cty.Value, retType cty.Type) (cty.Value, error) {
			for _, a := range args {
				if !a.IsWhollyKnown() {
					return cty.UnknownVal(retType), nil
				}
			}
			return f.Call(args)
		},
	})
}

func article(word string) string {
	if strings.ContainsAny(word[:1], "aeiou") {
		return "an"
	}
	return "a"
}
