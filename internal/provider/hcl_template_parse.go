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
	"sync"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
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

// rewriteSetDirectives rewrites the set directives of a template to for
// directives (see above). Templates the lexer reports errors for are returned
// unchanged, as parsing them reports the errors.
func rewriteSetDirectives(src []byte, filename string) ([]byte, error) {
	if !setDirectivePattern.Match(src) {
		return src, nil
	}
	tokens, diags := hclsyntax.LexTemplate(src, filename, templateStartPos)
	if diags.HasErrors() {
		return src, nil
	}

	var out bytes.Buffer
	last := 0 // offset of the first byte of src not yet written to out
	// open holds the number of open set directives per enclosing block: the
	// template, then the open if and for directives
	open := []int{0}
	closeSets := func(at int, control []byte, frame int) {
		if open[frame] == 0 {
			return
		}
		out.Write(src[last:at])
		last = at
		for ; open[frame] > 0; open[frame]-- {
			// The endfor directive strips whitespace like the directive that
			// follows it, which is then preceded by a directive instead
			out.Write(control)
			out.WriteString(" endfor }")
		}
	}

	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok.Type != hclsyntax.TokenTemplateInterp && tok.Type != hclsyntax.TokenTemplateControl {
			continue
		}
		end := matchingSequenceEnd(tokens, i)
		if end < 0 {
			return src, nil // unterminated sequence, reported by the parser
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
					return nil, err
				}
				equals := tokens[i+3]
				out.Write(src[last:keyword.Range.Start.Byte])
				out.WriteString("for")
				out.Write(src[keyword.Range.End.Byte:equals.Range.Start.Byte])
				out.WriteString(" in [")
				out.Write(src[equals.Range.End.Byte:tokens[end].Range.Start.Byte])
				out.WriteString("]")
				last = tokens[end].Range.Start.Byte
				open[len(open)-1]++
			}
		}
		i = end
	}
	// Close the set directives of blocks left open (the parser reports the
	// missing end directives) and of the template
	for frame := len(open) - 1; frame >= 0; frame-- {
		closeSets(len(src), []byte("%{"), frame)
	}
	if last == 0 {
		return src, nil
	}
	out.Write(src[last:])
	return out.Bytes(), nil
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

// parsedTemplate is the result of parsing a template.
type parsedTemplate struct {
	expr hclsyntax.Expression
	err  error
}

type templateCacheKey struct {
	filename string
	src      string
}

// templateCacheLimit is the number of parsed templates kept: when the cache is
// full, it is emptied.
const templateCacheLimit = 10000

// templateCache keeps parsed templates by source, as the same templates are
// rendered for many devices (and template instance items) and parsing is more
// expensive than evaluating most templates. Parsed templates are only read
// when evaluated, so that they can be shared by concurrent function calls.
var templateCache = struct {
	sync.Mutex
	entries map[templateCacheKey]parsedTemplate
}{entries: make(map[templateCacheKey]parsedTemplate)}

// parseTemplate parses an HCL template with set directives (see
// rewriteSetDirectives). Parsed templates and parse errors are cached.
// filename names the template in error messages.
func parseTemplate(src, filename string) (hclsyntax.Expression, error) {
	key := templateCacheKey{filename: filename, src: src}
	templateCache.Lock()
	parsed, ok := templateCache.entries[key]
	templateCache.Unlock()
	if ok {
		return parsed.expr, parsed.err
	}

	parsed = parseTemplateUncached(src, filename)

	templateCache.Lock()
	if len(templateCache.entries) >= templateCacheLimit {
		templateCache.entries = make(map[templateCacheKey]parsedTemplate)
	}
	templateCache.entries[key] = parsed
	templateCache.Unlock()
	return parsed.expr, parsed.err
}

func parseTemplateUncached(src, filename string) parsedTemplate {
	rewritten, err := rewriteSetDirectives([]byte(src), filename)
	if err != nil {
		return parsedTemplate{err: fmt.Errorf("parsing template: %w", err)}
	}
	expr, diags := hclsyntax.ParseTemplate(rewritten, filename, templateStartPos)
	if diags.HasErrors() {
		return parsedTemplate{err: fmt.Errorf("parsing template: %s", diags.Error())}
	}
	return parsedTemplate{expr: expr}
}
