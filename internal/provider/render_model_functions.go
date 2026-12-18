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
	"math/big"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
	"github.com/zclconf/go-cty/cty/function"
)

// The spec version block and the spec's functions.
//
//	spec {
//	  version = 1
//	}
//
//	function "in_range" {
//	  description = "..."   # optional
//	  type        = bool    # optional return type
//	  parameter "value" {
//	    type = number       # optional, any value by default
//	  }
//	  parameter "range" {
//	    type = string
//	    validation {        # any number
//	      condition     = can(regex("^[0-9]+-[0-9]+$", param.range))
//	      error_message = "Expected a range like 100-199"
//	    }
//	  }
//	  locals {              # optional, any order
//	    bounds = range_bounds(param.range)
//	  }
//	  return = param.value >= local.bounds[0] && param.value <= local.bounds[1]
//	}
//
// The function shape follows OpenTofu's symbol library functions. A function
// sees only its parameters (param.<name>), its locals (local.<name>) and the
// functions; a parameter with `variadic = true` (the last one) receives the
// remaining arguments as a list. Functions can call each other, but not
// recursively.

// renderModelSpecVersion is the newest spec format version the engine renders.
const renderModelSpecVersion = 1

var (
	// The blocks taken out of the spec before its other blocks are decoded
	renderModelSpecHeaderSchema = &hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{
		{Type: "spec"},
		{Type: "function", LabelNames: []string{"name"}},
	}}
	renderModelVersionSchema = &hcl.BodySchema{Attributes: []hcl.AttributeSchema{
		{Name: "version", Required: true},
	}}
	specFunctionSchema = &hcl.BodySchema{
		Attributes: []hcl.AttributeSchema{{Name: "description"}, {Name: "type"}, {Name: "return", Required: true}},
		Blocks:     []hcl.BlockHeaderSchema{{Type: "parameter", LabelNames: []string{"name"}}, {Type: "locals"}},
	}
	specParameterSchema = &hcl.BodySchema{
		Attributes: []hcl.AttributeSchema{{Name: "type"}, {Name: "description"}, {Name: "variadic"}},
		Blocks:     []hcl.BlockHeaderSchema{{Type: "validation"}},
	}
	specValidationSchema = &hcl.BodySchema{Attributes: []hcl.AttributeSchema{
		{Name: "condition", Required: true}, {Name: "error_message", Required: true},
	}}
)

type specFunction struct {
	name        string
	pos         string // file:line of the block
	description string
	returnType  cty.Type
	params      []*specParameter
	variadic    *specParameter // the last parameter, if it is variadic
	locals      []*hcl.Attribute
	result      hcl.Expression
	calls       []string // functions called, for the recursion check
}

type specParameter struct {
	name        string
	typ         cty.Type
	description string
	validations []specValidation
}

type specValidation struct {
	condition, message hcl.Expression
}

func rangePos(r hcl.Range) string {
	return fmt.Sprintf("%s:%d", r.Filename, r.Start.Line)
}

// decodeSpecVersion checks the spec block: one, with a version the engine
// renders.
func decodeSpecVersion(blocks []*hcl.Block) []string {
	if len(blocks) == 0 {
		return []string{fmt.Sprintf("a spec block is required, with the version of the spec format: spec { version = %d }", renderModelSpecVersion)}
	}
	if len(blocks) > 1 {
		return []string{fmt.Sprintf("%s: only one spec block is allowed", rangePos(blocks[1].DefRange))}
	}
	c, diags := blocks[0].Body.Content(renderModelVersionSchema)
	if err := diagsError(diags); err != nil {
		return []string{err.Error()}
	}
	a := c.Attributes["version"]
	v, diags := a.Expr.Value(nil)
	if err := diagsError(diags); err != nil {
		return []string{err.Error()}
	}
	pos := rangePos(a.Range)
	if v.IsNull() || v.Type() != cty.Number || !v.AsBigFloat().IsInt() || v.AsBigFloat().Cmp(big.NewFloat(1)) < 0 {
		return []string{fmt.Sprintf("%s: spec version must be a whole number from 1", pos)}
	}
	if n, _ := v.AsBigFloat().Int64(); n > renderModelSpecVersion {
		return []string{fmt.Sprintf("%s: spec version %d needs a newer netascode/utils provider: this one renders spec versions up to %d", pos, n, renderModelSpecVersion)}
	}
	return nil
}

// decodeSpecFunctions decodes the function blocks and checks them: names,
// parameters, references, the order of their locals and recursion.
func decodeSpecFunctions(blocks []*hcl.Block) (map[string]*specFunction, []string) {
	var errs []string
	addDiags := func(d hcl.Diagnostics) {
		if err := diagsError(d); err != nil {
			errs = append(errs, err.Error())
		}
	}
	funcs := map[string]*specFunction{}
	for _, b := range blocks {
		f := &specFunction{name: b.Labels[0], pos: rangePos(b.DefRange), returnType: cty.DynamicPseudoType}
		if prev, dup := funcs[f.name]; dup {
			errs = append(errs, fmt.Sprintf("%s: function %q is already defined at %s", f.pos, f.name, prev.pos))
			continue
		}
		funcs[f.name] = f
		fail := func(r hcl.Range, format string, args ...any) {
			errs = append(errs, fmt.Sprintf("%s: function %q: %s", rangePos(r), f.name, fmt.Sprintf(format, args...)))
		}

		c, d := b.Body.Content(specFunctionSchema)
		addDiags(d)
		if a := c.Attributes["description"]; a != nil {
			f.description = constAttrString(a, fail)
		}
		if a := c.Attributes["type"]; a != nil {
			ty, d := typeexpr.TypeConstraint(a.Expr)
			addDiags(d)
			if !d.HasErrors() {
				f.returnType = ty
			}
		}
		if a := c.Attributes["return"]; a != nil {
			f.result = a.Expr
		}

		// Parameters, in call order; only the last one can be variadic
		params := map[string]bool{}
		for _, pb := range c.Blocks {
			if pb.Type != "parameter" {
				continue
			}
			p := &specParameter{name: pb.Labels[0], typ: cty.DynamicPseudoType}
			if params[p.name] {
				fail(pb.DefRange, "parameter %q is already defined", p.name)
				continue
			}
			params[p.name] = true
			pc, d := pb.Body.Content(specParameterSchema)
			addDiags(d)
			if a := pc.Attributes["type"]; a != nil {
				ty, d := typeexpr.TypeConstraint(a.Expr)
				addDiags(d)
				if !d.HasErrors() {
					p.typ = ty
				}
			}
			if a := pc.Attributes["description"]; a != nil {
				p.description = constAttrString(a, fail)
			}
			variadic := false
			if a := pc.Attributes["variadic"]; a != nil {
				v, d := a.Expr.Value(nil)
				addDiags(d)
				if !d.HasErrors() {
					if v.IsNull() || v.Type() != cty.Bool {
						fail(a.Range, "variadic must be true or false")
					} else {
						variadic = v.True()
					}
				}
			}
			for _, vb := range pc.Blocks {
				vc, d := vb.Body.Content(specValidationSchema)
				addDiags(d)
				if vc.Attributes["condition"] != nil && vc.Attributes["error_message"] != nil {
					p.validations = append(p.validations, specValidation{
						condition: vc.Attributes["condition"].Expr,
						message:   vc.Attributes["error_message"].Expr,
					})
				}
			}
			if f.variadic != nil {
				fail(pb.DefRange, "parameter %q follows the variadic parameter %q, which must be the last one", p.name, f.variadic.name)
			}
			if variadic {
				f.variadic = p
			} else {
				f.params = append(f.params, p)
			}
		}

		// Locals: any number of blocks, evaluated in the order of their references
		localAttrs := map[string]*hcl.Attribute{}
		for _, lb := range c.Blocks {
			if lb.Type != "locals" {
				continue
			}
			attrs, d := lb.Body.JustAttributes()
			addDiags(d)
			for name, a := range attrs {
				if prev, dup := localAttrs[name]; dup {
					fail(a.Range, "local %q is already defined at %s", name, rangePos(prev.Range))
					continue
				}
				localAttrs[name] = a
			}
		}
		f.locals = orderFunctionLocals(localAttrs, fail)

		// References: a function sees only its parameters and locals
		locals := map[string]bool{}
		for name := range localAttrs {
			locals[name] = true
		}
		check := func(expr hcl.Expression, withLocals bool) {
			if expr == nil {
				return
			}
			for _, t := range expr.Variables() {
				root := t.RootName()
				var names map[string]bool
				switch {
				case root == "param":
					names = params
				case root == "local" && withLocals:
					names = locals
				case root == "local":
					fail(t.SourceRange(), "validation can only use the parameters (param.<name>), not local.%s", traversalAttr(t))
					continue
				default:
					fail(t.SourceRange(), "%s is not available: a function sees only its parameters (param.<name>) and locals (local.<name>)", root)
					continue
				}
				if attr := traversalAttr(t); attr != "" && !names[attr] {
					kind := "parameter"
					if root == "local" {
						kind = "local"
					}
					fail(t.SourceRange(), "there is no %s %q", kind, attr)
				}
			}
			f.calls = append(f.calls, calledFunctions(expr)...)
		}
		check(f.result, true)
		for _, a := range f.locals {
			check(a.Expr, true)
		}
		for _, p := range append(append([]*specParameter{}, f.params...), variadicList(f.variadic)...) {
			for _, v := range p.validations {
				check(v.condition, false)
				check(v.message, false)
			}
		}
	}
	errs = append(errs, checkRecursion(funcs)...)
	return funcs, errs
}

func variadicList(p *specParameter) []*specParameter {
	if p == nil {
		return nil
	}
	return []*specParameter{p}
}

// constAttrString returns the value of an attribute that must be a constant
// string.
func constAttrString(a *hcl.Attribute, fail func(hcl.Range, string, ...any)) string {
	v, d := a.Expr.Value(nil)
	if d.HasErrors() || v.IsNull() || v.Type() != cty.String {
		fail(a.Range, "%s must be a constant string", a.Name)
		return ""
	}
	return v.AsString()
}

// traversalAttr returns the attribute after the root of a traversal (x in
// param.x), or "" if there is none.
func traversalAttr(t hcl.Traversal) string {
	if len(t) > 1 {
		if a, ok := t[1].(hcl.TraverseAttr); ok {
			return a.Name
		}
	}
	return ""
}

// calledFunctions returns the names of the functions an expression calls.
func calledFunctions(expr hcl.Expression) []string {
	node, ok := expr.(hclsyntax.Node)
	if !ok {
		return nil
	}
	var names []string
	hclsyntax.VisitAll(node, func(n hclsyntax.Node) hcl.Diagnostics {
		if call, ok := n.(*hclsyntax.FunctionCallExpr); ok {
			names = append(names, call.Name)
		}
		return nil
	})
	return names
}

// orderFunctionLocals returns the locals of a function in the order of their
// references, reporting cycles.
func orderFunctionLocals(attrs map[string]*hcl.Attribute, fail func(hcl.Range, string, ...any)) []*hcl.Attribute {
	names := make([]string, 0, len(attrs))
	for name := range attrs {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool { return attrs[names[i]].Range.Start.Byte < attrs[names[j]].Range.Start.Byte })
	const (
		visiting = 1
		done     = 2
	)
	state := map[string]int{}
	var ordered []*hcl.Attribute
	var visit func(name string, path []string) bool
	visit = func(name string, path []string) bool {
		switch state[name] {
		case done:
			return true
		case visiting:
			fail(attrs[name].Range, "locals depend on each other (a cycle): %s", strings.Join(append(path, name), " -> "))
			return false
		}
		state[name] = visiting
		for _, t := range attrs[name].Expr.Variables() {
			if t.RootName() != "local" {
				continue
			}
			if dep := traversalAttr(t); attrs[dep] != nil {
				if !visit(dep, append(path, name)) {
					return false
				}
			}
		}
		state[name] = done
		ordered = append(ordered, attrs[name])
		return true
	}
	for _, name := range names {
		if state[name] == 0 && !visit(name, nil) {
			return nil
		}
	}
	return ordered
}

// checkRecursion reports functions that call themselves, directly or through
// other functions.
func checkRecursion(funcs map[string]*specFunction) []string {
	names := make([]string, 0, len(funcs))
	for name := range funcs {
		names = append(names, name)
	}
	sort.Strings(names)
	state := map[string]int{}
	var errs []string
	var visit func(name string, path []string)
	visit = func(name string, path []string) {
		if state[name] == 2 {
			return
		}
		if state[name] == 1 {
			cycle := append(path, name)
			for i, n := range cycle {
				if n == name {
					cycle = cycle[i:]
					break
				}
			}
			errs = append(errs, fmt.Sprintf("%s: function %q calls itself (%s): functions can't be recursive", funcs[name].pos, name, strings.Join(cycle, " -> ")))
			return
		}
		state[name] = 1
		for _, callee := range funcs[name].calls {
			if funcs[callee] != nil {
				visit(callee, append(path, name))
			}
		}
		state[name] = 2
	}
	for _, name := range names {
		visit(name, nil)
	}
	return errs
}

// function returns the cty function of a spec function; funcs returns all
// functions of the spec, for calls from the function's expressions.
func (f *specFunction) function(funcs func() map[string]function.Function) function.Function {
	param := func(p *specParameter) function.Parameter {
		return function.Parameter{
			Name:             p.name,
			Description:      p.description,
			Type:             p.typ,
			AllowNull:        true,
			AllowUnknown:     true,
			AllowDynamicType: true,
		}
	}
	spec := &function.Spec{
		Description: f.description,
		Type:        function.StaticReturnType(f.returnType),
		Impl: func(args []cty.Value, retType cty.Type) (cty.Value, error) {
			return f.call(args, retType, funcs())
		},
	}
	for _, p := range f.params {
		spec.Params = append(spec.Params, param(p))
	}
	if f.variadic != nil {
		vp := param(f.variadic)
		spec.VarParam = &vp
	}
	return function.New(spec)
}

// call evaluates the function: the validations of its parameters, its locals
// and its return value. With an argument that is not known yet (the engine
// evaluates expressions before all of their inputs are known), the result is
// unknown.
func (f *specFunction) call(args []cty.Value, retType cty.Type, funcs map[string]function.Function) (cty.Value, error) {
	for _, a := range args {
		if !a.IsWhollyKnown() {
			return cty.UnknownVal(retType), nil
		}
	}
	params := make(map[string]cty.Value, len(f.params)+1)
	for i, p := range f.params {
		params[p.name] = args[i]
	}
	if f.variadic != nil {
		params[f.variadic.name] = cty.EmptyTupleVal
		if rest := args[len(f.params):]; len(rest) > 0 {
			params[f.variadic.name] = cty.TupleVal(rest)
		}
	}
	ctx := &hcl.EvalContext{
		Variables: map[string]cty.Value{"param": cty.ObjectVal(params)},
		Functions: funcs,
	}

	for _, p := range append(append([]*specParameter{}, f.params...), variadicList(f.variadic)...) {
		for _, v := range p.validations {
			ok, err := boolValue(v.condition, ctx)
			if err != nil {
				return cty.NilVal, fmt.Errorf("parameter %q: validation condition: %w", p.name, err)
			}
			if ok {
				continue
			}
			msg, diags := v.message.Value(ctx)
			if diags.HasErrors() {
				return cty.NilVal, fmt.Errorf("parameter %q: validation error_message: %w", p.name, diagsError(diags))
			}
			if msg, err := convert.Convert(msg, cty.String); err == nil && !msg.IsNull() && msg.IsKnown() {
				return cty.NilVal, fmt.Errorf("parameter %q: %s", p.name, strings.TrimSuffix(msg.AsString(), "."))
			}
			return cty.NilVal, fmt.Errorf("parameter %q: validation failed", p.name)
		}
	}

	locals := make(map[string]cty.Value, len(f.locals))
	for _, a := range f.locals {
		ctx.Variables["local"] = cty.ObjectVal(locals)
		v, diags := a.Expr.Value(ctx)
		if diags.HasErrors() {
			return cty.NilVal, fmt.Errorf("local.%s: %w", a.Name, diagsError(diags))
		}
		locals[a.Name] = v
	}
	ctx.Variables["local"] = cty.ObjectVal(locals)

	v, diags := f.result.Value(ctx)
	if diags.HasErrors() {
		return cty.NilVal, diagsError(diags)
	}
	if retType != cty.DynamicPseudoType {
		converted, err := convert.Convert(v, retType)
		if err != nil {
			return cty.NilVal, fmt.Errorf("return value: %v", err)
		}
		v = converted
	}
	return v, nil
}
