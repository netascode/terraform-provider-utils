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

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// Per-device memoization of set directives.
//
// render_device_configs renders every template once per template, template
// instance item and CLI template on a device, without shared state, so a
// device-wide value (e.g. the VLANs used by the endpoints of a device) would
// be computed again for every network item. A set directive whose expression
// only references the built-in variables (GLOBAL, DEVICES, DEVICE, ITEMS) and
// names bound by earlier such set directives has the same value in every
// render on a device: an HCL expression's value only depends on its free
// variables (hclsyntax.Variables, as HCL has no dynamic variable lookup) and
// its functions, which are pure (see deviceTemplateFunctions), and the
// built-in variables are the same for every render on a device.
//
// When a template is parsed (before it is cached), the expressions of such
// set directives are wrapped in a memoExpr (see annotateDeviceMemo). When a
// device is rendered, the renders pass the device's deviceMemo in the
// evaluation context (see withDeviceMemo): a memoExpr evaluates its expression
// the first time it is reached on the device and returns the same value and
// diagnostics in later renders on the device. Without a memo (other
// functions, or a render whose variables replace a built-in variable), it
// evaluates its expression every time, as if it was not wrapped.

// deviceMemoEnabled turns the per-device memo on. It is always on; tests turn
// it off to compare the results (see device_memo_test.go).
var deviceMemoEnabled = true

// deviceMemoKey is the evaluation context variable holding the device memo.
// It is not a valid HCL identifier, so templates cannot reference it, and it
// has more than two characters that no identifier has, so that HCL never
// suggests it for an unknown variable ("Did you mean ...?" suggests names
// within an edit distance of two).
const deviceMemoKey = "\x00device memo\x00"

// memoExpr is the expression of a device-invariant set directive. It embeds
// the wrapped expression, so that it is a node of the syntax tree that walks
// (hclsyntax.Walk, hclsyntax.Variables) visit the children of; only the
// wrapped node itself is not visited, which is why bare variable references
// are never wrapped (see worthMemoizing).
type memoExpr struct {
	hclsyntax.Expression
}

// Value returns the value of the wrapped expression from the device memo in
// ctx, evaluating it on first use, or evaluates it if ctx has no memo.
func (e *memoExpr) Value(ctx *hcl.EvalContext) (cty.Value, hcl.Diagnostics) {
	memo := lookupDeviceMemo(ctx)
	if memo == nil {
		return e.Expression.Value(ctx)
	}
	if entry, ok := memo.entries[e]; ok {
		return entry.val, entry.diags
	}
	val, diags := e.Expression.Value(ctx)
	memo.entries[e] = memoEntry{val: val, diags: diags}
	return val, diags
}

// memoSource provides the device memo for a render (nil for none), only
// looked up for templates with memoized set directives.
type memoSource interface {
	memo() *deviceMemo
}

// memoEntry is the value and diagnostics of a memoExpr on a device.
type memoEntry struct {
	val   cty.Value
	diags hcl.Diagnostics
}

// deviceMemo holds the values of the memoExprs evaluated on a device in one
// render_device_configs call. It is only used by the goroutine rendering the
// device.
type deviceMemo struct {
	entries map[*memoExpr]memoEntry
}

func newDeviceMemo() *deviceMemo {
	return &deviceMemo{entries: make(map[*memoExpr]memoEntry)}
}

var deviceMemoType = cty.Capsule("deviceMemo", reflect.TypeOf(deviceMemo{}))

// withDeviceMemo returns a child of ctx holding memo (ctx itself if memo is
// nil). The child has the functions of ctx, as HCL suggests the functions of
// the innermost context for an unknown function.
func withDeviceMemo(ctx *hcl.EvalContext, memo *deviceMemo) *hcl.EvalContext {
	if memo == nil {
		return ctx
	}
	child := ctx.NewChild()
	child.Variables = map[string]cty.Value{deviceMemoKey: cty.CapsuleVal(deviceMemoType, memo)}
	child.Functions = ctx.Functions
	return child
}

// lookupDeviceMemo returns the device memo of ctx or one of its parents, or
// nil.
func lookupDeviceMemo(ctx *hcl.EvalContext) *deviceMemo {
	for c := ctx; c != nil; c = c.Parent() {
		if v, ok := c.Variables[deviceMemoKey]; ok {
			return v.EncapsulatedValue().(*deviceMemo)
		}
	}
	return nil
}

// memoScope is a lexical scope of a template: the names bound by set
// directives and for directives, each with whether its value is
// device-invariant.
type memoScope struct {
	names  map[string]bool
	parent *memoScope
}

func (s *memoScope) child() *memoScope {
	return &memoScope{names: make(map[string]bool, 2), parent: s}
}

func (s *memoScope) lookup(name string) (invariant, found bool) {
	for c := s; c != nil; c = c.parent {
		if v, ok := c.names[name]; ok {
			return v, true
		}
	}
	return false, false
}

// deviceInvariant reports whether the value of e is the same in every render
// on a device: e only references built-in variables (unless a binding of the
// template shadows them) and device-invariant names of the scope.
func deviceInvariant(e hclsyntax.Expression, scope *memoScope) bool {
	for _, t := range hclsyntax.Variables(e) {
		name := t.RootName()
		if invariant, found := scope.lookup(name); found {
			if !invariant {
				return false
			}
		} else if !builtinVariables[name] {
			return false
		}
	}
	return true
}

// worthMemoizing reports whether evaluating e may cost more than a memo
// lookup: e calls a function, has a for expression, a splat or an index with
// a computed key. Bare variable references and literals are not wrapped.
func worthMemoizing(e hclsyntax.Expression) bool {
	worth := false
	_ = hclsyntax.VisitAll(e, func(n hclsyntax.Node) hcl.Diagnostics {
		switch n.(type) {
		case *hclsyntax.FunctionCallExpr, *hclsyntax.ForExpr, *hclsyntax.SplatExpr, *hclsyntax.IndexExpr:
			worth = true
		}
		return nil
	})
	return worth
}

// annotateDeviceMemo wraps the expressions of the device-invariant set
// directives of a template in memoExprs and returns the number wrapped.
// setStarts are the offsets of the opening brackets of the rewritten set
// directives (`%{ for name in [expression] }`, see rewriteSetDirectives),
// which tell them apart from for directives. It walks the template
// structure (parts, if and for directives), binding the names of for
// directives in the scope of their body: those of set directives as
// device-invariant if their expression is, those of other for directives as
// not. It must be called before the template is shared.
func annotateDeviceMemo(e hclsyntax.Expression, scope *memoScope, setStarts map[int]bool) int {
	n := 0
	switch x := e.(type) {
	case *hclsyntax.TemplateExpr:
		for _, p := range x.Parts {
			n += annotateDeviceMemo(p, scope, setStarts)
		}
	case *hclsyntax.TemplateWrapExpr:
		n += annotateDeviceMemo(x.Wrapped, scope, setStarts)
	case *hclsyntax.TemplateJoinExpr:
		n += annotateDeviceMemo(x.Tuple, scope, setStarts)
	case *hclsyntax.ConditionalExpr:
		n += annotateDeviceMemo(x.TrueResult, scope, setStarts)
		n += annotateDeviceMemo(x.FalseResult, scope, setStarts)
	case *hclsyntax.ForExpr:
		invariant := false
		if coll, ok := x.CollExpr.(*hclsyntax.TupleConsExpr); ok && len(coll.Exprs) == 1 && setStarts[coll.SrcRange.Start.Byte] {
			if deviceInvariant(coll.Exprs[0], scope) {
				invariant = true
				if worthMemoizing(coll.Exprs[0]) {
					coll.Exprs[0] = &memoExpr{Expression: coll.Exprs[0]}
					n++
				}
			}
		}
		body := scope.child()
		if x.KeyVar != "" {
			body.names[x.KeyVar] = false
		}
		body.names[x.ValVar] = invariant
		n += annotateDeviceMemo(x.ValExpr, body, setStarts)
	}
	return n
}
