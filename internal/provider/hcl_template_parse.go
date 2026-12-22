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
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// Templates are parsed with parseTemplate, which adds the set directive to the
// HCL template syntax and caches the parsed templates.
//
// The set directive, `%{ set name = expression }`, binds a name to the value
// of an expression until the end of the enclosing if or else branch, for body
// or template. It is rewritten to a for directive over a list with the single
// value of the expression, `%{ for name in [expression] }`, with an endfor
// directive added before the directive that ends the enclosing block (else,
// endif or endfor) or at the end of the template. HCL evaluates the for
// directive in a child scope, so the name shadows a variable of the same name,
// a later set directive of the same name applies to the text after it, and a
// set directive within a for directive is evaluated per iteration. Only set
// directives of the template itself are rewritten, not those in string
// templates within its expressions.

// setDirectivePattern matches a possible set directive. It may also match
// escaped directives (`%%{ set`), which the rewrite skips.
var setDirectivePattern = regexp.MustCompile(`%\{~?\s*set\b`)

// templateStartPos is the position of the first character of a template.
var templateStartPos = hcl.Pos{Line: 1, Column: 1, Byte: 0}

// reservedSetNames are names a set directive cannot bind: the keywords of
// template directives and for expressions and the literals of HCL.
var reservedSetNames = map[string]bool{
	"if": true, "else": true, "endif": true, "for": true, "endfor": true, "in": true,
	"null": true, "true": true, "false": true,
}

// templateEdit is a change of the rewrite: the bytes [origStart, origEnd) of
// the template are replaced by the bytes [newStart, newEnd) of the rewritten
// template. Edits never contain newlines.
type templateEdit struct {
	origStart, origEnd int
	newStart, newEnd   int
}

// rewriteSetDirectives rewrites the set directives of a template to for
// directives (see above) and returns the rewritten template with its edits,
// in order, and the offsets in the rewritten template of the opening brackets
// of the rewritten set directives (`[` of `for name in [expression]`).
// Templates the lexer reports errors for are returned unchanged, as parsing
// them reports the errors.
func rewriteSetDirectives(src []byte, filename string) ([]byte, []templateEdit, map[int]bool, error) {
	if !setDirectivePattern.Match(src) {
		return src, nil, nil, nil
	}
	tokens, diags := hclsyntax.LexTemplate(src, filename, templateStartPos)
	if diags.HasErrors() {
		return src, nil, nil, nil
	}

	var out bytes.Buffer
	var edits []templateEdit
	setStarts := make(map[int]bool)
	last := 0 // offset of the first byte of src not yet written to out
	// replace writes the template up to orig, then text in place of the bytes
	// [orig, origEnd)
	replace := func(orig, origEnd int, text string) {
		out.Write(src[last:orig])
		edit := templateEdit{origStart: orig, origEnd: origEnd, newStart: out.Len()}
		out.WriteString(text)
		edit.newEnd = out.Len()
		edits = append(edits, edit)
		last = origEnd
	}
	// open holds the number of open set directives per enclosing block: the
	// template, then the open if and for directives
	open := []int{0}
	closeSets := func(at int, control []byte, frame int) {
		if open[frame] == 0 {
			return
		}
		// The endfor directives strip whitespace like the directive that
		// follows them, which is then preceded by a directive instead
		endfor := string(control) + " endfor }"
		replace(at, at, strings.Repeat(endfor, open[frame]))
		open[frame] = 0
	}

	eof := len(src) // where the set directives of open blocks are closed
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok.Type != hclsyntax.TokenTemplateInterp && tok.Type != hclsyntax.TokenTemplateControl {
			continue
		}
		end := matchingSequenceEnd(tokens, i)
		if end < 0 {
			// Unterminated sequence, reported by the parser: close the set
			// directives before it, so that it is not part of their expressions
			eof = tok.Range.Start.Byte
			break
		}
		if tok.Type == hclsyntax.TokenTemplateControl && i+1 < end && tokens[i+1].Type == hclsyntax.TokenIdent {
			keyword := tokens[i+1]
			start := tok.Range.Start.Byte
			switch string(keyword.Bytes) {
			case "if", "for":
				open = append(open, 0)
			case "else":
				closeSets(start, tok.Bytes, len(open)-1)
			case "endif", "endfor":
				closeSets(start, tok.Bytes, len(open)-1)
				if len(open) > 1 {
					open = open[:len(open)-1]
				}
			case "set":
				if err := checkSetDirective(src, filename, tokens[i:end+1]); err != nil {
					return nil, nil, nil, err
				}
				equals, seqEnd := tokens[i+3], tokens[end]
				// "set" and "for" have the same length, so that it needs no edit
				out.Write(src[last:keyword.Range.Start.Byte])
				out.WriteString("for")
				last = keyword.Range.End.Byte
				replace(equals.Range.Start.Byte, equals.Range.End.Byte, " in [")
				setStarts[out.Len()-1] = true
				replace(seqEnd.Range.Start.Byte, seqEnd.Range.Start.Byte, "]")
				open[len(open)-1]++
			}
		}
		i = end
	}
	// Close the set directives of blocks left open (the parser reports the
	// missing end directives) and of the template
	for frame := len(open) - 1; frame >= 0; frame-- {
		closeSets(eof, []byte("%{"), frame)
	}
	if len(edits) == 0 {
		return src, nil, nil, nil
	}
	out.Write(src[last:])
	return out.Bytes(), edits, setStarts, nil
}

// matchingSequenceEnd returns the index of the token ending the interpolation
// or directive starting at index start, or -1 if it is not terminated.
func matchingSequenceEnd(tokens hclsyntax.Tokens, start int) int {
	depth := 0
	for i := start; i < len(tokens); i++ {
		switch tokens[i].Type {
		case hclsyntax.TokenTemplateInterp, hclsyntax.TokenTemplateControl:
			depth++
		case hclsyntax.TokenTemplateSeqEnd:
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// checkSetDirective checks the tokens of a set directive, from its opening
// `%{` to its closing `}`: the keyword, a name, an equals sign and an
// expression.
func checkSetDirective(src []byte, filename string, tokens hclsyntax.Tokens) error {
	rng := hcl.RangeBetween(tokens[0].Range, tokens[len(tokens)-1].Range)
	if len(tokens) < 5 || tokens[2].Type != hclsyntax.TokenIdent || tokens[3].Type != hclsyntax.TokenEqual {
		return fmt.Errorf("invalid set directive at %s: expected %%{ set name = expression }", rng)
	}
	if name := string(tokens[2].Bytes); reservedSetNames[name] {
		return fmt.Errorf("invalid set directive at %s: %q is a reserved word and cannot be set", rng, name)
	}
	equals, end := tokens[3], tokens[len(tokens)-1]
	exprSrc := src[equals.Range.End.Byte:end.Range.Start.Byte]
	if len(bytes.TrimSpace(exprSrc)) == 0 {
		return fmt.Errorf("invalid set directive at %s: missing expression after =", rng)
	}
	if _, diags := hclsyntax.ParseExpression(exprSrc, filename, equals.Range.End); diags.HasErrors() {
		return fmt.Errorf("invalid set directive at %s: %s", rng, diags.Error())
	}
	return nil
}

// hclTemplate is a parsed template. Diagnostics of the rewritten template are
// reported at the positions of the template as written (see originalPos).
type hclTemplate struct {
	expr hclsyntax.Expression
	// rewritten is the template with set directives rewritten, edits are the
	// changes (both nil if the template has no set directives)
	rewritten []byte
	edits     []templateEdit
	// memoized is the number of set directives wrapped for the device memo
	// (see annotateDeviceMemo)
	memoized int
}

// value evaluates the template.
func (t *hclTemplate) value(ctx *hcl.EvalContext) (cty.Value, hcl.Diagnostics) {
	value, diags := t.expr.Value(ctx)
	return value, t.originalDiagnostics(diags)
}

// originalDiagnostics returns diags with the ranges of the rewritten template
// replaced by the ranges of the template as written.
func (t *hclTemplate) originalDiagnostics(diags hcl.Diagnostics) hcl.Diagnostics {
	if len(t.edits) == 0 || len(diags) == 0 {
		return diags
	}
	result := make(hcl.Diagnostics, len(diags))
	for i, d := range diags {
		copied := *d
		copied.Subject = t.originalRange(d.Subject)
		copied.Context = t.originalRange(d.Context)
		result[i] = &copied
	}
	return result
}

func (t *hclTemplate) originalRange(r *hcl.Range) *hcl.Range {
	if r == nil {
		return nil
	}
	return &hcl.Range{Filename: r.Filename, Start: t.originalPos(r.Start), End: t.originalPos(r.End)}
}

// originalPos returns the position in the template as written of a position in
// the rewritten template. A position within an edit is mapped to the replaced
// bytes, or to the position of an insertion. As edits never contain newlines,
// the line stays the same, and only edits on the same line move the column.
func (t *hclTemplate) originalPos(p hcl.Pos) hcl.Pos {
	if p.Byte < 0 || p.Byte > len(t.rewritten) {
		return p
	}
	lineStart := bytes.LastIndexByte(t.rewritten[:p.Byte], '\n') + 1
	shift, columnShift := 0, 0 // bytes added before p, in total and on its line
	for _, e := range t.edits {
		if p.Byte < e.newStart {
			break
		}
		added := (e.newEnd - e.newStart) - (e.origEnd - e.origStart)
		if p.Byte < e.newEnd {
			within := min(p.Byte-e.newStart, e.origEnd-e.origStart)
			if e.newStart >= lineStart {
				columnShift += p.Byte - e.newStart - within
			}
			return hcl.Pos{Line: p.Line, Column: p.Column - columnShift, Byte: e.origStart + within}
		}
		shift += added
		if e.newStart >= lineStart {
			columnShift += added
		}
	}
	return hcl.Pos{Line: p.Line, Column: p.Column - columnShift, Byte: p.Byte - shift}
}

type templateCacheKey struct {
	filename string
	src      string
}

// templateCacheLimit is the number of parsed templates kept: when the cache is
// full, it is emptied.
const templateCacheLimit = 10000

// cachedTemplate is a parsed template or the error parsing it.
type cachedTemplate struct {
	tmpl *hclTemplate
	err  error
}

// templateCache keeps parsed templates by source, as the same templates are
// rendered for many devices (and template instance items) and parsing is more
// expensive than evaluating most templates. Parsed templates are only read
// when evaluated, so that they can be shared by concurrent function calls.
var templateCache = struct {
	sync.Mutex
	entries map[templateCacheKey]cachedTemplate
}{entries: make(map[templateCacheKey]cachedTemplate)}

// parseTemplate parses an HCL template with set directives (see
// rewriteSetDirectives). Parsed templates and parse errors are cached.
// filename names the template in error messages.
func parseTemplate(src, filename string) (*hclTemplate, error) {
	key := templateCacheKey{filename: filename, src: src}
	templateCache.Lock()
	cached, ok := templateCache.entries[key]
	templateCache.Unlock()
	if ok {
		return cached.tmpl, cached.err
	}

	cached.tmpl, cached.err = parseTemplateUncached(src, filename)

	templateCache.Lock()
	// Of concurrent parses of the same template (devices rendered in
	// parallel), the first one cached is kept and used by all, as the device
	// memo of set directives is keyed by the parsed expressions
	if first, ok := templateCache.entries[key]; ok {
		templateCache.Unlock()
		return first.tmpl, first.err
	}
	if len(templateCache.entries) >= templateCacheLimit {
		templateCache.entries = make(map[templateCacheKey]cachedTemplate)
	}
	templateCache.entries[key] = cached
	templateCache.Unlock()
	return cached.tmpl, cached.err
}

func parseTemplateUncached(src, filename string) (*hclTemplate, error) {
	rewritten, edits, setStarts, err := rewriteSetDirectives([]byte(src), filename)
	if err != nil {
		return nil, fmt.Errorf("parsing template: %w", err)
	}
	tmpl := &hclTemplate{edits: edits}
	if edits != nil {
		tmpl.rewritten = rewritten
	}
	expr, diags := hclsyntax.ParseTemplate(rewritten, filename, templateStartPos)
	if diags.HasErrors() {
		return nil, fmt.Errorf("parsing template: %s", tmpl.originalDiagnostics(diags).Error())
	}
	// Before the template is cached and shared (see device_memo.go)
	if len(setStarts) > 0 {
		tmpl.memoized = annotateDeviceMemo(expr, &memoScope{}, setStarts)
	}
	tmpl.expr = expr
	return tmpl, nil
}
