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
	"fmt"
	"math"
	"math/big"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// convertDynamicToNative converts a types.Dynamic to a native Go type
func convertDynamicToNative(d types.Dynamic) (any, error) {
	val := d.UnderlyingValue()

	switch v := val.(type) {
	case types.String:
		if v.IsNull() {
			return nil, nil
		}
		return v.ValueString(), nil
	case types.Number:
		if v.IsNull() {
			return nil, nil
		}
		// Try to get as int first, fallback to float64
		if intVal, exact := v.ValueBigFloat().Int64(); exact == big.Exact {
			return int(intVal), nil
		}
		floatVal, _ := v.ValueBigFloat().Float64()
		return floatVal, nil
	case types.Bool:
		if v.IsNull() {
			return nil, nil
		}
		return v.ValueBool(), nil
	case types.List:
		if v.IsNull() {
			return nil, nil
		}
		var result []any
		for _, elem := range v.Elements() {
			if dynElem, ok := elem.(types.Dynamic); ok {
				nativeElem, err := convertDynamicToNative(dynElem)
				if err != nil {
					return nil, err
				}
				result = append(result, nativeElem)
			} else {
				// Handle non-dynamic elements by wrapping them
				nativeElem, err := convertDynamicToNative(types.DynamicValue(elem))
				if err != nil {
					return nil, err
				}
				result = append(result, nativeElem)
			}
		}
		return result, nil
	case types.Map:
		if v.IsNull() {
			return nil, nil
		}
		result := make(map[string]any)
		for key, elem := range v.Elements() {
			if dynElem, ok := elem.(types.Dynamic); ok {
				nativeElem, err := convertDynamicToNative(dynElem)
				if err != nil {
					return nil, err
				}
				result[key] = nativeElem
			} else {
				// Handle non-dynamic elements by wrapping them
				nativeElem, err := convertDynamicToNative(types.DynamicValue(elem))
				if err != nil {
					return nil, err
				}
				result[key] = nativeElem
			}
		}
		return result, nil
	case types.Object:
		if v.IsNull() {
			return nil, nil
		}
		result := make(map[string]any)
		for key, elem := range v.Attributes() {
			if dynElem, ok := elem.(types.Dynamic); ok {
				nativeElem, err := convertDynamicToNative(dynElem)
				if err != nil {
					return nil, err
				}
				result[key] = nativeElem
			} else {
				// Handle non-dynamic elements by wrapping them
				nativeElem, err := convertDynamicToNative(types.DynamicValue(elem))
				if err != nil {
					return nil, err
				}
				result[key] = nativeElem
			}
		}
		return result, nil
	case types.Tuple:
		if v.IsNull() {
			return nil, nil
		}
		var result []any
		for _, elem := range v.Elements() {
			if dynElem, ok := elem.(types.Dynamic); ok {
				nativeElem, err := convertDynamicToNative(dynElem)
				if err != nil {
					return nil, err
				}
				result = append(result, nativeElem)
			} else {
				// Handle non-dynamic elements by wrapping them
				nativeElem, err := convertDynamicToNative(types.DynamicValue(elem))
				if err != nil {
					return nil, err
				}
				result = append(result, nativeElem)
			}
		}
		return result, nil
	default:
		// For any other type, try to extract the underlying value directly
		return val, nil
	}
}

// convertNativeToDynamic converts a native Go type to types.Dynamic with proper type handling.
// The outermost large list of maps (see parallelListMinMaps), such as the
// devices of render_device_configs or the networks of an organization of
// render_meraki_model, is converted in parallel.
func convertNativeToDynamic(ctx context.Context, val any) (types.Dynamic, error) {
	return convertNativeToDynamicWithDepth(ctx, val, 0, true)
}

// parallelListMinMaps is the number of map elements from which a list is
// converted on up to renderWorkers goroutines, one element per task: maps,
// such as devices or networks, are worth a task, scalars and small lists are
// not.
const parallelListMinMaps = 16

// parallelList reports whether a list has enough map elements to convert it
// in parallel (see parallelListMinMaps).
func parallelList(list []any) bool {
	if len(list) < parallelListMinMaps {
		return false
	}
	maps := 0
	for _, elem := range list {
		switch elem.(type) {
		case map[string]any, *OrderedMap:
			if maps++; maps >= parallelListMinMaps {
				return true
			}
		}
	}
	return false
}

// convertNativeToDynamicWithDepth converts a native Go type to types.Dynamic with recursion depth tracking.
// If parallel is set, the first large list of maps found (see parallelList) is
// converted in parallel, and the values within its elements serially, so that
// lists within them do not start goroutines of their own. Elements keep their
// position, and of failing elements, the error of the first one is returned,
// as in a serial conversion.
func convertNativeToDynamicWithDepth(ctx context.Context, val any, depth int, parallel bool) (types.Dynamic, error) {
	// Security control: prevent stack overflow from deep recursion
	if depth > 100 {
		return types.DynamicNull(), fmt.Errorf("maximum recursion depth exceeded (100 levels)")
	}

	if val == nil {
		return types.DynamicNull(), nil
	}

	switch v := val.(type) {
	case string:
		return types.DynamicValue(types.StringValue(v)), nil
	case int:
		return types.DynamicValue(types.NumberValue(big.NewFloat(float64(v)))), nil
	case int32:
		return types.DynamicValue(types.NumberValue(big.NewFloat(float64(v)))), nil
	case int64:
		return types.DynamicValue(types.NumberValue(big.NewFloat(float64(v)))), nil
	case float32:
		if math.IsNaN(float64(v)) {
			return types.DynamicNull(), fmt.Errorf("NaN is not a supported number value")
		}
		return types.DynamicValue(types.NumberValue(big.NewFloat(float64(v)))), nil
	case float64:
		if math.IsNaN(v) {
			return types.DynamicNull(), fmt.Errorf("NaN is not a supported number value")
		}
		return types.DynamicValue(types.NumberValue(big.NewFloat(v))), nil
	case bool:
		return types.DynamicValue(types.BoolValue(v)), nil
	case []any:
		elements := make([]attr.Value, len(v))
		elementTypes := make([]attr.Type, len(v))
		workers := 1
		if parallel && parallelList(v) {
			workers, parallel = renderWorkers(), false
		}
		errs := make([]error, len(v))
		forEachParallel(len(v), workers, func(i int) {
			elements[i], errs[i] = convertNativeToDynamicWithDepth(ctx, v[i], depth+1, parallel)
			elementTypes[i] = types.DynamicType
		})
		for i, err := range errs {
			if err != nil {
				return types.DynamicNull(), fmt.Errorf("error converting list element %d: %w", i, err)
			}
		}
		// Use TupleValue for arrays with potentially mixed-type elements
		tupleVal, diag := types.TupleValue(elementTypes, elements)
		if diag.HasError() {
			return types.DynamicNull(), fmt.Errorf("error creating tuple value: %s", diag.Errors()[0].Summary())
		}
		return types.DynamicValue(tupleVal), nil
	case map[string]any:
		attrs := make(map[string]attr.Value)
		attrTypes := make(map[string]attr.Type)
		for key, elem := range v {
			dynElem, err := convertNativeToDynamicWithDepth(ctx, elem, depth+1, parallel)
			if err != nil {
				return types.DynamicNull(), fmt.Errorf("error converting map element '%s': %w", key, err)
			}
			attrs[key] = dynElem
			attrTypes[key] = types.DynamicType
		}
		// Use ObjectValue for mixed-type maps
		objVal, diag := types.ObjectValue(attrTypes, attrs)
		if diag.HasError() {
			return types.DynamicNull(), fmt.Errorf("error creating object value: %s", diag.Errors()[0].Summary())
		}
		return types.DynamicValue(objVal), nil
	case *OrderedMap:
		// Convert OrderedMap to Terraform object (ordering is not preserved in Terraform types)
		attrs := make(map[string]attr.Value)
		attrTypes := make(map[string]attr.Type)
		for _, e := range v.Entries() {
			dynElem, err := convertNativeToDynamicWithDepth(ctx, e.Value, depth+1, parallel)
			if err != nil {
				return types.DynamicNull(), fmt.Errorf("error converting map element '%s': %w", e.Key, err)
			}
			attrs[e.Key] = dynElem
			attrTypes[e.Key] = types.DynamicType
		}
		objVal, diag := types.ObjectValue(attrTypes, attrs)
		if diag.HasError() {
			return types.DynamicNull(), fmt.Errorf("error creating object value: %s", diag.Errors()[0].Summary())
		}
		return types.DynamicValue(objVal), nil
	default:
		return types.DynamicNull(), fmt.Errorf("unsupported type: %T", val)
	}
}