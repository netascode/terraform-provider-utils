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
	"math"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Variable schemas (`variable_schema`) of templates.
//
// A variable schema declares the variables a template uses: string entries are
// variables, as one-line Yamale expressions, and map entries are includes for
// structured values, local to the schema. The renderer supports this subset of
// Yamale, with Yamale's semantics:
//
//   - validators: str, int, num, bool, null, enum, regex, ip, mac, semver,
//     list, map, any and include (also by their class names, e.g. Integer)
//   - keywords: required and none on every validator; min and max (str, int,
//     num, list, map); exclude, equals, starts_with, ends_with, matches,
//     ignore_case, multiline and dotall (str); name, ignore_case, multiline and
//     dotall (regex); key (map); version (ip); strict (include). Other keywords,
//     e.g. description or ref, are ignored, as by Yamale
//   - includes are maps of expressions and nested maps, and are strict unless
//     included with strict=False: keys they do not declare are errors
//
// Regular expressions use Go's syntax (RE2), which lacks a few constructs of
// Python's, e.g. lookarounds and backreferences. Like Python's re.match, they
// only need to match at the start of a value.
//
// What the renderer cannot check is skipped, as nac validate (Yamale) checks it
// before rendering: the values of the day, timestamp and subset validators
// (whether they are required or null is still checked, a subset being
// optional and nullable only with allow_empty, as in Yamale, whatever its
// required and none keywords say), and regular expressions Go
// cannot compile. A regex() whose compiled patterns do not match a value
// accepts it if one of its patterns was skipped.
//
// String values are converted to a declared int, num or bool (e.g. values of
// !env tags), and the converted values are rendered.

// builtinVariables are the variables the renderer adds, which a variable schema
// cannot declare and templates may use without declaring them.
var builtinVariables = map[string]bool{"GLOBAL": true, "DEVICES": true, "DEVICE": true, "ITEMS": true}

// vsAliases maps the class names of Yamale validators to their tags.
var vsAliases = map[string]string{
	"String": "str", "Integer": "int", "Number": "num", "Boolean": "bool",
	"Null": "null", "Enum": "enum", "Regex": "regex", "Ip": "ip", "Mac": "mac",
	"SemVer": "semver", "List": "list", "Map": "map", "Any": "any",
	"Include": "include",
}

// vsTags are the supported validators.
var vsTags = map[string]bool{
	"str": true, "int": true, "num": true, "bool": true, "null": true,
	"enum": true, "regex": true, "ip": true, "mac": true, "semver": true,
	"list": true, "map": true, "any": true, "include": true,
}

// vsUnchecked are Yamale validators whose values the renderer does not check.
var vsUnchecked = map[string]bool{
	"day": true, "Day": true, "timestamp": true, "Timestamp": true, "subset": true, "Subset": true,
}

var semverRegexp = regexp.MustCompile(`^(?P<major>0|[1-9]\d*)\.(?P<minor>0|[1-9]\d*)\.(?P<patch>0|[1-9]\d*)(?:-(?P<prerelease>(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*)(?:\.(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*))*))?(?:\+(?P<buildmetadata>[0-9a-zA-Z-]+(?:\.[0-9a-zA-Z-]+)*))?$`)

// vsNode is a node of a variable schema: a validator or a map of fields
// (within an include).
type vsNode interface{ isVSNode() }

// vsValidator is a parsed Yamale validator call, e.g. int(min=1, max=4094).
type vsValidator struct {
	tag      string
	args     []any          // constant positional arguments (enum values, regex patterns, include name)
	children []*vsValidator // validator positional arguments (list, map, any)
	required bool
	none     bool // an optional field may be null
	// constraints
	min, max         *float64
	exclude          *string
	equals           *string
	startsWith       *string
	endsWith         *string
	ignoreCase       bool
	matches          *regexp.Regexp
	regexes          []*regexp.Regexp
	skippedRegexes   int // regex() patterns Go cannot compile
	regexName        string
	key              *vsValidator
	ipVersion        int
	strict           *bool
	include          *vsMapNode // the resolved include
	includeName      string
	conversionTarget string // int, num or bool: strings are converted to it
	unchecked        string // day, timestamp or subset, whose values are not checked
}

func (*vsValidator) isVSNode() {}

// vsMapNode is a map of fields: an include, or a nested map within one.
type vsMapNode struct {
	keys   []string
	fields map[string]vsNode
}

func (*vsMapNode) isVSNode() {}

// variableSchema is a parsed variable schema: its variables, with their
// includes resolved.
type variableSchema struct {
	variables map[string]*vsValidator
	names     []string // the declared variables, sorted
}

// parseVariableSchema parses the variable_schema of a template.
func parseVariableSchema(raw any) (*variableSchema, error) {
	m, ok := normalizeToMapStringAny(raw)
	if !ok {
		return nil, fmt.Errorf("must be a map of variables and includes")
	}
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names)

	var errs []string
	expressions := map[string]*vsValidator{}
	includes := map[string]any{}
	for _, name := range names {
		// Neither a variable nor an include, as in nac-validate
		if builtinVariables[name] {
			errs = append(errs, fmt.Sprintf("%q is a built-in variable and cannot be declared", name))
			continue
		}
		switch entry := m[name].(type) {
		case string:
			v, err := parseVSExpression(entry)
			if err != nil {
				errs = append(errs, fmt.Sprintf("%s: %v", name, err))
				continue
			}
			expressions[name] = v
		default:
			if _, ok := normalizeToMapStringAny(entry); !ok {
				errs = append(errs, fmt.Sprintf("%s: must be a Yamale expression (a variable) or a map (an include)", name))
				continue
			}
			includes[name] = entry
		}
	}

	r := &vsResolver{raw: includes, variables: expressions, resolved: map[string]*vsMapNode{}}
	schema := &variableSchema{variables: map[string]*vsValidator{}}
	for _, name := range names {
		v, ok := expressions[name]
		if !ok {
			continue
		}
		if err := r.resolve(v); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		schema.variables[name] = v
		schema.names = append(schema.names, name)
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return schema, nil
}

// vsResolver resolves the includes of a variable schema.
type vsResolver struct {
	raw       map[string]any
	variables map[string]*vsValidator
	resolved  map[string]*vsMapNode
}

// resolve resolves the includes referenced by v and its nested validators.
func (r *vsResolver) resolve(v *vsValidator) error {
	if v.tag == "include" {
		node, err := r.includeNode(v.includeName)
		if err != nil {
			return err
		}
		v.include = node
	}
	for _, c := range v.children {
		if err := r.resolve(c); err != nil {
			return err
		}
	}
	if v.key != nil {
		return r.resolve(v.key)
	}
	return nil
}

// includeNode returns the parsed include of the given name. Includes may
// reference themselves (recursive structures), so they are registered before
// their fields are parsed.
func (r *vsResolver) includeNode(name string) (*vsMapNode, error) {
	if node, ok := r.resolved[name]; ok {
		return node, nil
	}
	raw, ok := r.raw[name]
	if !ok {
		if _, isVar := r.variables[name]; isVar || builtinVariables[name] {
			return nil, fmt.Errorf("%q is a variable, not an include", name)
		}
		return nil, fmt.Errorf("include %q is not defined in the variable_schema", name)
	}
	node := &vsMapNode{}
	r.resolved[name] = node
	if err := r.parseMap(node, raw, name); err != nil {
		return nil, err
	}
	return node, nil
}

func (r *vsResolver) parseMap(node *vsMapNode, raw any, path string) error {
	m, _ := normalizeToMapStringAny(raw)
	node.fields = make(map[string]vsNode, len(m))
	for k := range m {
		node.keys = append(node.keys, k)
	}
	sort.Strings(node.keys)
	for _, k := range node.keys {
		switch entry := m[k].(type) {
		case string:
			v, err := parseVSExpression(entry)
			if err != nil {
				return fmt.Errorf("%s.%s: %v", path, k, err)
			}
			if err := r.resolve(v); err != nil {
				return fmt.Errorf("%s.%s: %v", path, k, err)
			}
			node.fields[k] = v
		default:
			if _, ok := normalizeToMapStringAny(entry); !ok {
				return fmt.Errorf("%s.%s: must be a Yamale expression or a map", path, k)
			}
			child := &vsMapNode{}
			if err := r.parseMap(child, entry, path+"."+k); err != nil {
				return err
			}
			node.fields[k] = child
		}
	}
	return nil
}

// --- Parsing -----------------------------------------------------------------

// vsCall is a parsed call before it is turned into a validator.
type vsCall struct {
	name   string
	args   []any // constants, *vsCall or vsName
	kwargs map[string]any
}

// vsName is a bare name argument, e.g. `str` in list(str): Yamale accepts
// validator names, but ignores them as arguments.
type vsName string

type vsParser struct {
	src string
	pos int
}

// parseVSExpression parses a one-line Yamale expression.
func parseVSExpression(src string) (*vsValidator, error) {
	p := &vsParser{src: src}
	p.skipSpace()
	call, err := p.call()
	if err == nil {
		p.skipSpace()
		if p.pos < len(p.src) {
			err = fmt.Errorf("unexpected %q", p.src[p.pos:])
		}
	}
	if err != nil {
		return nil, fmt.Errorf("invalid schema expression %q: %v", src, err)
	}
	v, err := newVSValidator(call)
	if err != nil {
		return nil, fmt.Errorf("invalid schema expression %q: %v", src, err)
	}
	return v, nil
}

func (p *vsParser) skipSpace() {
	for p.pos < len(p.src) && strings.ContainsRune(" \t\r\n", rune(p.src[p.pos])) {
		p.pos++
	}
}

func (p *vsParser) peek() byte {
	if p.pos < len(p.src) {
		return p.src[p.pos]
	}
	return 0
}

func (p *vsParser) ident() string {
	start := p.pos
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || p.pos > start && c >= '0' && c <= '9' {
			p.pos++
			continue
		}
		break
	}
	return p.src[start:p.pos]
}

func (p *vsParser) call() (*vsCall, error) {
	name := p.ident()
	if name == "" {
		return nil, fmt.Errorf("schema expressions must be enclosed by a validator")
	}
	p.skipSpace()
	if p.peek() != '(' {
		return nil, fmt.Errorf("schema expressions must be enclosed by a validator")
	}
	p.pos++
	call := &vsCall{name: name, kwargs: map[string]any{}}
	for {
		p.skipSpace()
		if p.peek() == ')' {
			p.pos++
			return call, nil
		}
		// A keyword argument: name=value
		save := p.pos
		if kw := p.ident(); kw != "" {
			p.skipSpace()
			if p.peek() == '=' && !strings.HasPrefix(p.src[p.pos:], "==") {
				p.pos++
				p.skipSpace()
				value, err := p.value()
				if err != nil {
					return nil, err
				}
				if _, dup := call.kwargs[kw]; dup {
					return nil, fmt.Errorf("keyword argument repeated: %s", kw)
				}
				call.kwargs[kw] = value
				if err := p.argEnd(); err != nil {
					return nil, err
				}
				continue
			}
		}
		p.pos = save
		if len(call.kwargs) > 0 {
			return nil, fmt.Errorf("positional argument follows keyword argument")
		}
		value, err := p.value()
		if err != nil {
			return nil, err
		}
		call.args = append(call.args, value)
		if err := p.argEnd(); err != nil {
			return nil, err
		}
	}
}

// argEnd consumes the comma after an argument, if any.
func (p *vsParser) argEnd() error {
	p.skipSpace()
	switch p.peek() {
	case ',':
		p.pos++
		return nil
	case ')':
		return nil
	case 0:
		return fmt.Errorf("unexpected end of expression")
	default:
		return fmt.Errorf("unexpected %q", p.src[p.pos:])
	}
}

// value parses an argument value: a constant (string, number, True, False,
// None), a validator call or a validator name.
func (p *vsParser) value() (any, error) {
	c := p.peek()
	switch {
	case c == '-' || c == '+':
		p.pos++
		p.skipSpace()
		v, err := p.number()
		if err != nil {
			return nil, err
		}
		if c == '-' {
			switch n := v.(type) {
			case int64:
				return -n, nil
			case float64:
				return -n, nil
			}
		}
		return v, nil
	case c >= '0' && c <= '9' || c == '.':
		return p.number()
	case c == '\'' || c == '"':
		return p.strings("")
	case c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
		save := p.pos
		name := p.ident()
		// String prefixes, e.g. r'...'
		if q := p.peek(); (q == '\'' || q == '"') && isVSStringPrefix(name) {
			return p.strings(strings.ToLower(name))
		}
		switch name {
		case "True":
			return true, nil
		case "False":
			return false, nil
		case "None":
			return nil, nil
		}
		p.skipSpace()
		if p.peek() == '(' {
			p.pos = save
			return p.call()
		}
		if vsTags[name] || vsAliases[name] != "" || vsUnchecked[name] {
			return vsName(name), nil
		}
		return nil, fmt.Errorf("argument values must either be constant literals, or else reference other validators")
	case c == 0:
		return nil, fmt.Errorf("unexpected end of expression")
	default:
		return nil, fmt.Errorf("unexpected %q", p.src[p.pos:])
	}
}

func isVSStringPrefix(s string) bool {
	switch strings.ToLower(s) {
	case "r", "u":
		return true
	}
	return false
}

var vsNumberRegexp = regexp.MustCompile(`^(?:0[xX][0-9a-fA-F_]+|0[oO][0-7_]+|0[bB][01_]+|(?:[0-9][0-9_]*)?\.?[0-9_]*(?:[eE][+-]?[0-9_]+)?)`)

func (p *vsParser) number() (any, error) {
	text := vsNumberRegexp.FindString(p.src[p.pos:])
	if text == "" || text == "." {
		return nil, fmt.Errorf("invalid number at %q", p.src[p.pos:])
	}
	p.pos += len(text)
	clean := strings.ReplaceAll(text, "_", "")
	lower := strings.ToLower(clean)
	switch {
	case strings.HasPrefix(lower, "0x"), strings.HasPrefix(lower, "0o"), strings.HasPrefix(lower, "0b"):
		n, err := strconv.ParseInt(clean, 0, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid number %q", text)
		}
		return n, nil
	case strings.ContainsAny(clean, ".eE"):
		f, err := strconv.ParseFloat(clean, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid number %q", text)
		}
		return f, nil
	default:
		n, err := strconv.ParseInt(clean, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid number %q", text)
		}
		return n, nil
	}
}

// strings parses one or more adjacent string literals, which Python
// concatenates.
func (p *vsParser) strings(prefix string) (string, error) {
	var b strings.Builder
	for {
		s, err := p.stringLiteral(prefix == "r")
		if err != nil {
			return "", err
		}
		b.WriteString(s)
		save := p.pos
		p.skipSpace()
		prefix = ""
		if q := p.peek(); q == '\'' || q == '"' {
			continue
		}
		if name := p.ident(); name != "" && isVSStringPrefix(name) {
			if q := p.peek(); q == '\'' || q == '"' {
				prefix = strings.ToLower(name)
				continue
			}
		}
		p.pos = save
		return b.String(), nil
	}
}

func (p *vsParser) stringLiteral(raw bool) (string, error) {
	quote := p.src[p.pos]
	delim := string(quote)
	if strings.HasPrefix(p.src[p.pos:], strings.Repeat(delim, 3)) {
		delim = strings.Repeat(delim, 3)
	}
	p.pos += len(delim)
	var b strings.Builder
	for {
		if p.pos >= len(p.src) {
			return "", fmt.Errorf("unterminated string")
		}
		if strings.HasPrefix(p.src[p.pos:], delim) {
			p.pos += len(delim)
			return b.String(), nil
		}
		c := p.src[p.pos]
		if c == '\\' && p.pos+1 < len(p.src) {
			if raw {
				b.WriteString(p.src[p.pos : p.pos+2])
				p.pos += 2
				continue
			}
			p.pos++
			p.escape(&b)
			continue
		}
		if len(delim) == 1 && c == '\n' {
			return "", fmt.Errorf("unterminated string")
		}
		b.WriteByte(c)
		p.pos++
	}
}

// escape decodes the escape sequence after a backslash. Unknown escapes keep
// the backslash, as in Python (e.g. "\$" in a regular expression).
func (p *vsParser) escape(b *strings.Builder) {
	c := p.src[p.pos]
	simple := map[byte]string{'\\': "\\", '\'': "'", '"': "\"", 'n': "\n", 't': "\t", 'r': "\r", 'a': "\a", 'b': "\b", 'f': "\f", 'v': "\v", '\n': ""}
	if s, ok := simple[c]; ok {
		b.WriteString(s)
		p.pos++
		return
	}
	hex := func(n int) bool {
		if p.pos+1+n > len(p.src) {
			return false
		}
		v, err := strconv.ParseUint(p.src[p.pos+1:p.pos+1+n], 16, 32)
		if err != nil {
			return false
		}
		b.WriteRune(rune(v))
		p.pos += 1 + n
		return true
	}
	switch {
	case c == 'x' && hex(2), c == 'u' && hex(4), c == 'U' && hex(8):
		return
	case c >= '0' && c <= '7':
		end := p.pos
		for end < len(p.src) && end < p.pos+3 && p.src[end] >= '0' && p.src[end] <= '7' {
			end++
		}
		v, _ := strconv.ParseUint(p.src[p.pos:end], 8, 32)
		b.WriteRune(rune(v))
		p.pos = end
		return
	}
	b.WriteByte('\\')
}

// --- Validators --------------------------------------------------------------

// vsKeywords are the keywords each validator uses (beyond required and none).
var vsKeywords = map[string][]string{
	"str":     {"min", "max", "exclude", "equals", "starts_with", "ends_with", "matches", "ignore_case", "multiline", "dotall"},
	"int":     {"min", "max"},
	"num":     {"min", "max"},
	"list":    {"min", "max"},
	"map":     {"min", "max", "key"},
	"regex":   {"name", "ignore_case", "multiline", "dotall"},
	"ip":      {"version"},
	"include": {"strict"},
}

func newVSValidator(call *vsCall) (*vsValidator, error) {
	tag := call.name
	if alias, ok := vsAliases[tag]; ok {
		tag = alias
	}
	unchecked := ""
	if vsUnchecked[call.name] {
		// Accepts any value but null; nac validate checks it
		tag, unchecked = "unchecked", strings.ToLower(call.name)
	} else if !vsTags[tag] {
		return nil, fmt.Errorf("not a registered validator: %q", call.name)
	}
	v := &vsValidator{tag: tag, required: true, none: true, unchecked: unchecked}
	for _, a := range call.args {
		switch arg := a.(type) {
		case *vsCall:
			child, err := newVSValidator(arg)
			if err != nil {
				return nil, err
			}
			v.children = append(v.children, child)
		case vsName:
			// Ignored by Yamale
		default:
			v.args = append(v.args, arg)
		}
	}
	kw := call.kwargs
	if r, ok := kw["required"]; ok {
		v.required = pyTruthy(r)
	}
	if n, ok := kw["none"]; ok {
		v.none = pyTruthy(n)
	}
	if unchecked == "subset" {
		// As in Yamale, a subset is optional and may be null only with
		// allow_empty, whatever required and none say
		allowEmpty := false
		if a, ok := kw["allow_empty"]; ok {
			allowEmpty = pyTruthy(a)
		}
		v.required, v.none = !allowEmpty, allowEmpty
	}
	used := map[string]bool{}
	for _, k := range vsKeywords[tag] {
		used[k] = true
	}
	get := func(k string) (any, bool) {
		val, ok := kw[k]
		return val, ok && used[k]
	}
	number := func(k string, integer bool) (*float64, error) {
		val, ok := get(k)
		if !ok {
			return nil, nil
		}
		f, ok := vsConstNumber(val, integer)
		if !ok {
			return nil, fmt.Errorf("%s must be a number", k)
		}
		return &f, nil
	}
	str := func(k string) (*string, error) {
		val, ok := get(k)
		if !ok {
			return nil, nil
		}
		s, ok := val.(string)
		if !ok {
			s = pyStr(val)
		}
		return &s, nil
	}
	var err error
	integerBounds := tag != "num"
	if v.min, err = number("min", integerBounds); err != nil {
		return nil, err
	}
	if v.max, err = number("max", integerBounds); err != nil {
		return nil, err
	}
	for k, dst := range map[string]**string{"exclude": &v.exclude, "equals": &v.equals, "starts_with": &v.startsWith, "ends_with": &v.endsWith} {
		if *dst, err = str(k); err != nil {
			return nil, err
		}
	}
	if ic, ok := get("ignore_case"); ok {
		v.ignoreCase = pyTruthy(ic)
	}
	flags := ""
	for k, f := range map[string]string{"ignore_case": "i", "multiline": "m", "dotall": "s"} {
		if val, ok := get(k); ok && pyTruthy(val) {
			flags += f
		}
	}
	// compile returns nil for a pattern Go cannot compile (e.g. with a
	// lookaround), which is then skipped: nac validate checks it
	compile := func(pattern string) *regexp.Regexp {
		prefix := "^(?:"
		if flags != "" {
			prefix = "(?" + flags + ")" + prefix
		}
		re, err := regexp.Compile(prefix + pattern + ")")
		if err != nil {
			return nil
		}
		return re
	}
	if m, ok := get("matches"); ok {
		s, isStr := m.(string)
		if !isStr {
			return nil, fmt.Errorf("matches must be a string")
		}
		v.matches = compile(s)
	}
	switch tag {
	case "regex":
		for _, a := range v.args {
			if s, ok := a.(string); ok {
				if re := compile(s); re != nil {
					v.regexes = append(v.regexes, re)
				} else {
					v.skippedRegexes++
				}
			}
		}
		if n, ok := get("name"); ok && n != nil {
			v.regexName = pyStr(n)
		}
	case "map":
		if k, ok := get("key"); ok {
			kc, isCall := k.(*vsCall)
			if !isCall {
				return nil, fmt.Errorf("key must be a validator")
			}
			if v.key, err = newVSValidator(kc); err != nil {
				return nil, err
			}
		}
	case "ip":
		if ver, ok := get("version"); ok {
			f, isNum := vsConstNumber(ver, true)
			if !isNum {
				return nil, fmt.Errorf("version must be a number")
			}
			v.ipVersion = int(f)
		}
	case "include":
		if len(v.args) == 0 {
			return nil, fmt.Errorf("include() requires the name of an include")
		}
		name, ok := v.args[0].(string)
		if !ok {
			return nil, fmt.Errorf("the name of an include must be a string")
		}
		v.includeName = name
		if s, ok := get("strict"); ok && s != nil {
			strict := pyTruthy(s)
			v.strict = &strict
		}
	case "int", "num", "bool":
		v.conversionTarget = tag
	}
	return v, nil
}

// vsConstNumber converts a constant keyword value to a number, as Python's
// int() or float() would (int() truncates floats).
func vsConstNumber(val any, integer bool) (float64, bool) {
	var f float64
	switch n := val.(type) {
	case int64:
		f = float64(n)
	case float64:
		f = n
	case bool:
		if n {
			f = 1
		}
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		if err != nil || integer && strings.ContainsAny(n, ".eE") {
			return 0, false
		}
		f = parsed
	default:
		return 0, false
	}
	if integer {
		f = math.Trunc(f)
	}
	return f, true
}

// pyTruthy is Python's bool() of a constant.
func pyTruthy(v any) bool {
	switch val := v.(type) {
	case nil:
		return false
	case bool:
		return val
	case int64:
		return val != 0
	case float64:
		return val != 0
	case string:
		return val != ""
	}
	return true
}

// --- Validation --------------------------------------------------------------

// vsCheck validates values against a variable schema.
type vsCheck struct {
	// unknown reports values only known later (e.g. unresolved !env tags),
	// which are not checked
	unknown func(string) bool
}

// validate validates a value against a node at path, converting strings to a
// declared int, num or bool if convert is set. It returns the value, converted
// if needed, whether it was converted, and the errors ("path: message").
func (c *vsCheck) validate(node vsNode, data any, path string, strict, convert bool) (any, bool, []string) {
	if m, ok := node.(*vsMapNode); ok {
		return c.validateFields(m, data, path, strict, convert)
	}
	v := node.(*vsValidator)
	if data == nil && !v.required && v.none {
		return nil, false, nil
	}
	if s, ok := data.(string); ok && c.unknown != nil && c.unknown(s) {
		return data, false, nil
	}
	converted := false
	if s, ok := data.(string); ok && convert && v.conversionTarget != "" {
		if value, ok := convertVSString(s, v.conversionTarget); ok {
			data, converted = value, true
		}
	}
	if errs := v.validatePrimitive(data); len(errs) > 0 {
		for i, e := range errs {
			errs[i] = path + ": " + e
		}
		return data, converted, errs
	}
	switch v.tag {
	case "include":
		strict := strict
		if v.strict != nil {
			strict = *v.strict
		}
		return c.validateFields(v.include, data, path, strict, convert)
	case "list", "map":
		out, changed, errs := c.validateItems(v, data, path, strict, convert)
		return out, converted || changed, errs
	case "any":
		if len(v.children) == 0 {
			return data, converted, nil
		}
		// Without conversion first: any(int(), str()) accepts the string "1"
		var first []string
		for _, pass := range []bool{false, true} {
			if pass && !convert {
				break
			}
			var errs []string
			for _, child := range v.children {
				out, changed, childErrs := c.validate(child, data, path, strict, pass)
				if len(childErrs) == 0 {
					return out, converted || changed, nil
				}
				errs = append(errs, childErrs...)
			}
			if !pass {
				first = errs
			}
		}
		return data, converted, first
	}
	return data, converted, nil
}

// validateFields validates a map of fields (an include or a nested map).
func (c *vsCheck) validateFields(node *vsMapNode, data any, path string, strict, convert bool) (any, bool, []string) {
	m, ok := normalizeToMapStringAny(data)
	if !ok {
		return data, false, []string{fmt.Sprintf("%s : '%s' is not a map", path, pyStr(data))}
	}
	var errs []string
	if strict {
		var unexpected []string
		for k := range m {
			if _, ok := node.fields[k]; !ok {
				unexpected = append(unexpected, k)
			}
		}
		sort.Strings(unexpected)
		for _, k := range unexpected {
			errs = append(errs, fmt.Sprintf("%s.%s: Unexpected element", path, k))
		}
	}
	var changedFields map[string]any
	for _, k := range node.keys {
		field := node.fields[k]
		value, present := m[k]
		if !present {
			if v, ok := field.(*vsValidator); ok && !v.required {
				continue
			}
			errs = append(errs, fmt.Sprintf("%s.%s: Required field missing", path, k))
			continue
		}
		out, changed, fieldErrs := c.validate(field, value, path+"."+k, strict, convert)
		errs = append(errs, fieldErrs...)
		if changed {
			if changedFields == nil {
				changedFields = map[string]any{}
			}
			changedFields[k] = out
		}
	}
	if len(changedFields) == 0 {
		return data, false, errs
	}
	result := make(map[string]any, len(m))
	for k, v := range m {
		result[k] = v
	}
	for k, v := range changedFields {
		result[k] = v
	}
	return result, true, errs
}

// validateItems validates the items of a list or the values of a map: each
// must match one of the validators of the list or map.
func (c *vsCheck) validateItems(v *vsValidator, data any, path string, strict, convert bool) (any, bool, []string) {
	if len(v.children) == 0 {
		return data, false, nil
	}
	match := func(item any, itemPath string) (any, bool, []string) {
		var errs []string
		for _, child := range v.children {
			out, changed, childErrs := c.validate(child, item, itemPath, strict, convert)
			if len(childErrs) == 0 {
				return out, changed, nil
			}
			errs = append(errs, childErrs...)
		}
		return item, false, errs
	}
	var errs []string
	if list, ok := data.([]any); ok {
		var result []any
		for i, item := range list {
			out, changed, itemErrs := match(item, fmt.Sprintf("%s.%d", path, i))
			errs = append(errs, itemErrs...)
			if changed && result == nil {
				result = make([]any, len(list))
				copy(result, list)
			}
			if result != nil {
				result[i] = out
			}
		}
		if result == nil {
			return data, false, errs
		}
		return result, true, errs
	}
	m, _ := normalizeToMapStringAny(data)
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var result map[string]any
	for _, k := range keys {
		out, changed, itemErrs := match(m[k], path+"."+k)
		errs = append(errs, itemErrs...)
		if changed {
			if result == nil {
				result = make(map[string]any, len(m))
				for mk, mv := range m {
					result[mk] = mv
				}
			}
			result[k] = out
		}
	}
	if result == nil {
		return data, false, errs
	}
	return result, true, errs
}

// convertVSString converts a string to the declared int, num or bool, as the
// value of an !env tag would be: "8080" to 8080, "true" to true.
func convertVSString(s, target string) (any, bool) {
	text := strings.TrimSpace(s)
	if target == "bool" {
		switch strings.ToLower(text) {
		case "true":
			return true, true
		case "false":
			return false, true
		}
		return nil, false
	}
	if n, err := strconv.ParseInt(text, 10, 64); err == nil {
		return int(n), true
	}
	f, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, false
	}
	if target == "int" {
		if f != math.Trunc(f) || math.Abs(f) > math.MaxInt64 {
			return nil, false
		}
		return int(f), true
	}
	return f, true
}

// vsNumber returns a numeric value (not a bool) as a float64.
func vsNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	case uint64:
		return float64(n), true
	case float64:
		return n, true
	case float32:
		return float64(n), true
	}
	return 0, false
}

func vsIsInt(v any) bool {
	switch v.(type) {
	case int, int64, int32, uint64:
		return true
	}
	return false
}

// validatePrimitive checks the type of a value and the constraints of v,
// returning Yamale's messages.
func (v *vsValidator) validatePrimitive(data any) []string {
	fail := func() []string { return []string{fmt.Sprintf("'%s' is not a %s.", pyStr(data), v.name())} }
	var errs []string
	minMax := func(value float64, text string) {
		if v.min != nil && *v.min > value {
			errs = append(errs, fmt.Sprintf("%s is less than %s", text, pyNumber(*v.min, v.tag != "num")))
		}
		if v.max != nil && *v.max < value {
			errs = append(errs, fmt.Sprintf("%s is greater than %s", text, pyNumber(*v.max, v.tag != "num")))
		}
	}
	length := func(n int) {
		if v.min != nil && *v.min > float64(n) {
			errs = append(errs, fmt.Sprintf("Length of %s is less than %s", pyStr(data), pyNumber(*v.min, true)))
		}
		if v.max != nil && *v.max < float64(n) {
			errs = append(errs, fmt.Sprintf("Length of %s is greater than %s", pyStr(data), pyNumber(*v.max, true)))
		}
	}
	switch v.tag {
	case "unchecked":
		// Only null is rejected, with Yamale's messages
		if data == nil {
			if v.unchecked == "subset" {
				return []string{"'subset' may not be an empty set."}
			}
			return fail()
		}
	case "str":
		s, ok := data.(string)
		if !ok {
			return fail()
		}
		length(utf8.RuneCountInString(s))
		v.checkString(s, &errs)
	case "int":
		if !vsIsInt(data) {
			return fail()
		}
		n, _ := vsNumber(data)
		minMax(n, pyStr(data))
	case "num":
		n, ok := vsNumber(data)
		if !ok {
			return fail()
		}
		minMax(n, pyStr(data))
	case "bool":
		if _, ok := data.(bool); !ok {
			return fail()
		}
	case "null":
		if data != nil {
			return fail()
		}
	case "enum":
		for _, e := range v.args {
			if vsEqual(e, data) {
				return nil
			}
		}
		items := make([]string, len(v.args))
		for i, e := range v.args {
			items[i] = pyRepr(e)
		}
		tuple := "(" + strings.Join(items, ", ")
		if len(items) == 1 {
			tuple += ","
		}
		return []string{fmt.Sprintf("'%s' not in %s)", pyStr(data), tuple)}
	case "regex", "semver":
		s, ok := data.(string)
		if !ok {
			return fail()
		}
		regexes := v.regexes
		if v.tag == "semver" {
			regexes = []*regexp.Regexp{semverRegexp}
		}
		for _, re := range regexes {
			if re.MatchString(s) {
				return nil
			}
		}
		if v.skippedRegexes > 0 {
			// A skipped pattern might match
			return nil
		}
		return fail()
	case "mac":
		s, ok := data.(string)
		if !ok || !isMac(s) {
			return fail()
		}
	case "ip":
		s, ok := data.(string)
		if !ok {
			s = pyStr(data)
		}
		version, ok := ipInterfaceVersion(s)
		if !ok {
			return fail()
		}
		if v.ipVersion != 0 && version != v.ipVersion {
			errs = append(errs, fmt.Sprintf("IP version of %s is not %d", s, v.ipVersion))
		}
	case "list":
		list, ok := data.([]any)
		if !ok {
			return fail()
		}
		length(len(list))
	case "map":
		m, ok := normalizeToMapStringAny(data)
		if !ok {
			return fail()
		}
		length(len(m))
		if v.key != nil {
			keys := make([]string, 0, len(m))
			for k := range m {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				for _, e := range v.key.validatePrimitive(k) {
					errs = append(errs, "Key error - "+e)
				}
			}
		}
	}
	return errs
}

func (v *vsValidator) name() string {
	switch v.tag {
	case "unchecked":
		return v.unchecked
	case "regex":
		if v.regexName != "" {
			return v.regexName
		}
		return "regex match"
	case "semver", "mac":
		return v.tag + " match"
	}
	return v.tag
}

func (v *vsValidator) checkString(s string, errs *[]string) {
	fold := func(x string) string {
		if v.ignoreCase {
			return strings.ToLower(x)
		}
		return x
	}
	if v.exclude != nil {
		for _, ch := range *v.exclude {
			if strings.Contains(fold(s), fold(string(ch))) {
				*errs = append(*errs, fmt.Sprintf("'%s' contains excluded character '%c'", s, ch))
				break
			}
		}
	}
	if v.equals != nil && fold(s) != fold(*v.equals) {
		*errs = append(*errs, fmt.Sprintf("%s does not equal %s", s, *v.equals))
	}
	if v.startsWith != nil && !strings.HasPrefix(fold(s), fold(*v.startsWith)) {
		*errs = append(*errs, fmt.Sprintf("%s does not start with %s", s, *v.startsWith))
	}
	if v.endsWith != nil && !strings.HasSuffix(fold(s), fold(*v.endsWith)) {
		*errs = append(*errs, fmt.Sprintf("%s does not end with %s", s, *v.endsWith))
	}
	if v.matches != nil && !v.matches.MatchString(s) {
		*errs = append(*errs, fmt.Sprintf("%s is not a regex match.", s))
	}
}

// vsEqual compares an enum value with a value as Python's == would for
// constants: numbers by value, other values by type and value.
func vsEqual(a, b any) bool {
	if _, ok := a.(bool); ok {
		bb, ok := b.(bool)
		return ok && a == bb
	}
	if _, ok := b.(bool); ok {
		return false
	}
	if na, ok := vsNumber(a); ok {
		nb, ok := vsNumber(b)
		return ok && na == nb
	}
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	sa, okA := a.(string)
	sb, okB := b.(string)
	return okA && okB && sa == sb
}

// isMac reports whether s is a MAC address in one of the forms Yamale's mac()
// accepts: six groups of two hex digits or three groups of four, separated by
// the same separator (or none).
func isMac(s string) bool {
	hex := func(x string) bool {
		for _, c := range x {
			if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
				return false
			}
		}
		return true
	}
	groups := func(size, count int, seps string) bool {
		if len(s) == size*count {
			return hex(s)
		}
		if len(s) != size*count+count-1 {
			return false
		}
		sep := s[size]
		if !strings.ContainsRune(seps, rune(sep)) {
			return false
		}
		for i := 0; i < count; i++ {
			start := i * (size + 1)
			if !hex(s[start : start+size]) {
				return false
			}
			if i < count-1 && s[start+size] != sep {
				return false
			}
		}
		return true
	}
	return groups(2, 6, "-:") || groups(4, 3, "-.:")
}

// ipInterfaceVersion parses an IP address with an optional prefix length or
// netmask, as Python's ipaddress.ip_interface does, and returns its version.
func ipInterfaceVersion(s string) (int, bool) {
	addrText, prefix, hasPrefix := strings.Cut(s, "/")
	addr, err := netip.ParseAddr(addrText)
	if err != nil {
		return 0, false
	}
	version := 6
	if addr.Is4() {
		version = 4
	}
	if !hasPrefix {
		return version, true
	}
	if n, err := strconv.Atoi(prefix); err == nil && prefix != "" && prefix[0] != '+' && prefix[0] != '-' {
		return version, n >= 0 && n <= addr.BitLen()
	}
	if version == 4 {
		// A netmask or a host mask
		mask, err := netip.ParseAddr(prefix)
		if err != nil || !mask.Is4() {
			return 0, false
		}
		b := mask.As4()
		bits := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
		isMask := func(m uint32) bool { return m == 0 || (^m)&(^m+1) == 0 }
		return version, isMask(bits) || isMask(^bits)
	}
	return 0, false
}

// pyStr formats a value as Python's str() would, for messages.
func pyStr(v any) string {
	switch val := v.(type) {
	case nil:
		return "None"
	case bool:
		if val {
			return "True"
		}
		return "False"
	case string:
		return val
	case float64:
		return pyNumber(val, false)
	case []any:
		items := make([]string, len(val))
		for i, item := range val {
			items[i] = pyRepr(item)
		}
		return "[" + strings.Join(items, ", ") + "]"
	}
	if m, ok := normalizeToMapStringAny(v); ok {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		items := make([]string, len(keys))
		for i, k := range keys {
			items[i] = pyRepr(k) + ": " + pyRepr(m[k])
		}
		return "{" + strings.Join(items, ", ") + "}"
	}
	return fmt.Sprint(v)
}

// pyRepr formats a value as Python's repr() would, for messages.
func pyRepr(v any) string {
	if s, ok := v.(string); ok {
		return "'" + strings.ReplaceAll(s, "'", `\'`) + "'"
	}
	return pyStr(v)
}

// pyNumber formats a number, as an integer or as Python formats floats.
func pyNumber(f float64, integer bool) string {
	if integer || f != math.Trunc(f) || math.Abs(f) >= 1e16 {
		if integer {
			return strconv.FormatInt(int64(f), 10)
		}
		return strconv.FormatFloat(f, 'g', -1, 64)
	}
	return strconv.FormatFloat(f, 'f', 1, 64)
}

// --- Checking variables ------------------------------------------------------

// vsDeclaration is a declared variable and the template declaring it.
type vsDeclaration struct {
	template  string
	validator *vsValidator
}

// checkVariables checks the declared variables, looked up with lookup, and
// returns the variables whose values were converted, and the problems, each
// naming the template declaring the variable. hint names where a missing
// variable can be set. If resolveTags is set, !env tags are resolved before the
// values are checked.
func checkVariables(declared map[string]vsDeclaration, lookup func(string) (any, bool), resolveTags bool, c *vsCheck, hint string) (map[string]any, []string) {
	names := make([]string, 0, len(declared))
	for name := range declared {
		names = append(names, name)
	}
	sort.Strings(names)
	var changed map[string]any
	var problems []string
	for _, name := range names {
		d := declared[name]
		value, ok := lookup(name)
		if !ok {
			if d.validator.required {
				problems = append(problems, fmt.Sprintf("template %q: variable %q is required, set it in %s", d.template, name, hint))
			}
			continue
		}
		if resolveTags {
			value = resolveYamlTagsLenient(value)
		}
		out, converted, errs := c.validate(d.validator, value, name, true, true)
		for _, e := range errs {
			path, message, _ := strings.Cut(e, ": ")
			path = strings.TrimSuffix(path, " ")
			if message == "Required field missing" {
				problems = append(problems, fmt.Sprintf("template %q: variable %q is required", d.template, path))
			} else {
				problems = append(problems, fmt.Sprintf("template %q: variable %q: %s", d.template, path, message))
			}
		}
		if converted && len(errs) == 0 {
			if changed == nil {
				changed = map[string]any{}
			}
			changed[name] = out
		}
	}
	return changed, problems
}

// variableSchemaError formats the problems of the variables of a template.
func variableSchemaError(problems []string) error {
	return fmt.Errorf("variables do not match the variable_schema:\n  %s", strings.Join(problems, "\n  "))
}

// isUnresolvedTag reports whether a value is an !env tag not resolved (yet).
func isUnresolvedTag(s string) bool {
	return strings.HasPrefix(s, "!env ")
}
