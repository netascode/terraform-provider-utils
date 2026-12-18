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
	"reflect"
	"strconv"
	"strings"
)

// Variables of the device models.
//
// The variables of a device are deep merged (see mergeVariables) in increasing
// order of precedence: the global variables, the variables of the device groups
// the device belongs to (in device group order) and the device variables.
// Templates of a device group additionally see the group's own variables on
// top, and template instances their instance and item variables. The default
// variables of a template (its own `variables`) are deep merged below the
// variables the template sees otherwise, and are only visible to that template.
// The merged global and device group variables are cached by set of device
// groups, and the device variables are merged on top per device.

// deviceLevels are the variable levels of a device below its own variables:
// the device groups the device belongs to, in device group order.
type deviceLevels struct {
	groups []map[string]any
	// key identifies the set of device groups (their indexes), for caching
	key string
}

// levelsOf returns the device groups of a device.
func (rctx *renderContext) levelsOf(device map[string]any) deviceLevels {
	var lv deviceLevels
	var key strings.Builder
	for i, dgRaw := range rctx.deviceGroups {
		dg, ok := dgRaw.(map[string]any)
		if !ok || !deviceMatchesGroup(device, dg) {
			continue
		}
		lv.groups = append(lv.groups, dg)
		key.WriteString(strconv.Itoa(i))
		key.WriteByte(',')
	}
	lv.key = key.String()
	return lv
}

// cachedVariables is a cached result of a variable merge.
type cachedVariables struct {
	vars map[string]any
	err  error
}

// groupSetVariables returns the global variables with the variables of the
// device groups merged on top. The result is cached by set of device groups,
// as it is the same for all devices in the same device groups; it is shared,
// so it must not be modified. Devices rendered concurrently may merge the
// variables of the same set at the same time; the first result cached is kept.
func (rctx *renderContext) groupSetVariables(lv deviceLevels) (map[string]any, error) {
	rctx.varsMu.Lock()
	c, ok := rctx.groupSetVars[lv.key]
	rctx.varsMu.Unlock()
	if ok {
		return c.vars, c.err
	}
	vars, err := rctx.mergeGroupSetVariables(lv)
	c = &cachedVariables{vars: vars, err: err}
	rctx.varsMu.Lock()
	defer rctx.varsMu.Unlock()
	if cached, ok := rctx.groupSetVars[lv.key]; ok {
		return cached.vars, cached.err
	}
	if rctx.groupSetVars == nil {
		rctx.groupSetVars = make(map[string]*cachedVariables)
	}
	rctx.groupSetVars[lv.key] = c
	return c.vars, c.err
}

func (rctx *renderContext) mergeGroupSetVariables(lv deviceLevels) (map[string]any, error) {
	vars := getMapVal(rctx.global, "variables")
	var err error
	for _, dg := range lv.groups {
		if vars, err = mergeDeviceVariables(vars, getMapVal(dg, "variables")); err != nil {
			return nil, fmt.Errorf("variables of device group %q: %w", getStringVal(dg, "name", ""), err)
		}
	}
	return vars, nil
}

// cachedDevice holds the device groups and variables of a device.
type cachedDevice struct {
	levels deviceLevels
	vars   map[string]any
	err    error
}

// deviceVariables returns the device groups of a device and its variables
// without template defaults: the global, device group and device variables,
// deep merged in increasing order of precedence. They are cached per device,
// as both the rendering of the device and DEVICES need them. The variables may
// share values with the model and the cache, so they must not be modified.
// Like groupSetVariables, the first result cached is kept.
func (rctx *renderContext) deviceVariables(device map[string]any) (deviceLevels, map[string]any, error) {
	key := reflect.ValueOf(device).Pointer()
	rctx.varsMu.Lock()
	c, ok := rctx.deviceVars[key]
	rctx.varsMu.Unlock()
	if ok {
		return c.levels, c.vars, c.err
	}
	c = &cachedDevice{levels: rctx.levelsOf(device)}
	base, err := rctx.groupSetVariables(c.levels)
	if err == nil {
		c.vars, err = mergeDeviceVariables(base, getMapVal(device, "variables"))
		if err != nil {
			err = fmt.Errorf("device variables: %w", err)
		} else if c.vars == nil {
			c.vars = map[string]any{}
		}
	}
	c.err = err
	rctx.varsMu.Lock()
	defer rctx.varsMu.Unlock()
	if cached, ok := rctx.deviceVars[key]; ok {
		return cached.levels, cached.vars, cached.err
	}
	if rctx.deviceVars == nil {
		rctx.deviceVars = make(map[uintptr]*cachedDevice)
	}
	rctx.deviceVars[key] = c
	return c.levels, c.vars, c.err
}

// buildDeviceVariables merges the global, device group and device variables of
// a device (see deviceVariables). GLOBAL is not part of the result: varsToCty
// adds it as a cty value converted once per render (a user variable named
// GLOBAL takes precedence).
func buildDeviceVariables(rctx *renderContext, device map[string]any) (map[string]any, error) {
	_, vars, err := rctx.deviceVariables(device)
	return vars, err
}

// mergeDeviceVariables is mergeVariables, returning base itself if overlay is
// empty and overlay itself if base is empty, without copying.
func mergeDeviceVariables(base, overlay map[string]any) (map[string]any, error) {
	if len(overlay) == 0 {
		return base, nil
	}
	if len(base) == 0 {
		return overlay, nil
	}
	return mergeVariables(base, overlay)
}

// templateDefaults returns the default variables of the named template.
func (rctx *renderContext) templateDefaults(name string) (map[string]any, error) {
	v, ok := rctx.templates[name]["variables"]
	if !ok || v == nil {
		return nil, nil
	}
	defaults := toMapStringAny(v)
	if defaults == nil {
		return nil, fmt.Errorf("template %q: 'variables' must be a map", name)
	}
	return defaults, nil
}

// varSource provides the variables of a template.
type varSource interface {
	forTemplate(name string) (*templateVars, error)
}

// forTemplate returns the variables themselves: they already include the
// default variables of the template (see renderTemplateInstances).
func (v *templateVars) forTemplate(string) (*templateVars, error) {
	return v, nil
}

// varScope provides the variables of the templates applied to a device by
// global, a device group or the device: the variables of the device (with the
// group's own variables on top for a device group), with the default variables
// of the template below them.
type varScope struct {
	rctx   *renderContext
	device map[string]any
	levels deviceLevels
	// vars are the variables without template defaults
	vars       *templateVars
	byTemplate map[string]*templateVars
}

// forTemplate returns the variables of the named template (see withDefaults),
// checked against its variable schema (see checkTemplateVars).
func (s *varScope) forTemplate(name string) (*templateVars, error) {
	if tv, ok := s.byTemplate[name]; ok {
		return tv, nil
	}
	tv, err := s.vars.withDefaults(s.rctx, name)
	if err != nil {
		return nil, err
	}
	if tv, err = s.rctx.checkTemplateVars(name, tv, deviceVariablesHint); err != nil {
		return nil, err
	}
	if s.byTemplate == nil {
		s.byTemplate = make(map[string]*templateVars)
	}
	s.byTemplate[name] = tv
	return tv, nil
}

// withDefaults returns v with the default variables of the named template deep
// merged below them. Only the variables whose values differ because of the
// defaults are added (and converted to cty); without defaults, or if the
// defaults are overridden, v itself is returned.
func (v *templateVars) withDefaults(rctx *renderContext, name string) (*templateVars, error) {
	defaults, err := rctx.templateDefaults(name)
	if err != nil || len(defaults) == 0 {
		return v, err
	}
	var changed map[string]any
	for k, d := range defaults {
		value, ok := v.lookup(k)
		if ok && defaultOverridden(d, value) {
			continue
		}
		if ok {
			if d, err = mergeVariableValue(k, d, value); err != nil {
				return nil, fmt.Errorf("template %q defaults vs variables: %w", name, err)
			}
		}
		if changed == nil {
			changed = make(map[string]any, len(defaults))
		}
		changed[k] = d
	}
	if len(changed) == 0 {
		return v, nil
	}
	return v.derive(fmt.Sprintf("%s (template %q)", v.label, name), changed), nil
}

// defaultOverridden reports whether deep merging value onto the default value
// def gives value itself: value is null, or both are maps and every key of def
// is overridden by value. It returns false for values of different kinds, so
// that merging them reports the conflict.
func defaultOverridden(def, value any) bool {
	if value == nil || def == nil {
		return true
	}
	defMap, defIsMap := normalizeToMapStringAny(def)
	valueMap, valueIsMap := normalizeToMapStringAny(value)
	if !defIsMap || !valueIsMap {
		return !defIsMap && !valueIsMap && shapeLabel(def) == shapeLabel(value)
	}
	for k, d := range defMap {
		vv, ok := valueMap[k]
		if !ok || !defaultOverridden(d, vv) {
			return false
		}
	}
	return true
}

// mergeVariableValue deep merges the value overlay of variable k onto base
// (see mergeVariables).
func mergeVariableValue(k string, base, overlay any) (any, error) {
	merged, err := mergeVariables(map[string]any{k: base}, map[string]any{k: overlay})
	if err != nil {
		return nil, err
	}
	return merged[k], nil
}

// groupScope returns the scope of the templates of a device group: the device
// variables with the group's own variables on top.
func (s *varScope) groupScope(group map[string]any) (*varScope, error) {
	own := getMapVal(group, "variables")
	label := fmt.Sprintf("group %q vars", getStringVal(group, "name", ""))
	vars, err := s.vars.overlay(label, own)
	if err != nil {
		return nil, err
	}
	return &varScope{rctx: s.rctx, device: s.device, levels: s.levels, vars: vars}, nil
}

// derive returns the variables of v with the changed variables replacing them.
func (v *templateVars) derive(label string, changed map[string]any) *templateVars {
	return &templateVars{rctx: v.rctx, label: label, native: changed, device: v.device, base: v}
}

// lookup returns the native value of a variable.
func (v *templateVars) lookup(k string) (any, bool) {
	for t := v; t != nil; t = t.base {
		if val, ok := t.native[k]; ok {
			return val, true
		}
	}
	return nil, false
}

// overlay returns v with overlay deep merged on top (v itself if overlay is empty).
func (v *templateVars) overlay(label string, overlay map[string]any) (*templateVars, error) {
	if len(overlay) == 0 {
		return v, nil
	}
	base := make(map[string]any, len(overlay))
	for k := range overlay {
		if b, ok := v.lookup(k); ok {
			base[k] = b
		}
	}
	changed, err := mergeVariables(base, overlay)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	return v.derive(label, changed), nil
}
