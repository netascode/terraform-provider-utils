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
	"runtime"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

// renderDeviceConfigsWorkers renders with the given number of workers.
func renderDeviceConfigsWorkers(workers int, model map[string]any, fileTemplates map[string]string) (map[string]any, error) {
	saved := renderWorkers
	renderWorkers = func() int { return workers }
	defer func() { renderWorkers = saved }()
	return renderDeviceConfigs(model, fileTemplates, nil, nil, nil, false)
}

// setDeviceVariable sets a variable of the device at index i of a model of
// benchmarkVariablesModel.
func setDeviceVariable(model map[string]any, i int, name string, value any) {
	device := getSliceVal(getMapVal(model, "nxos"), "devices")[i].(map[string]any)
	vars := getMapVal(device, "variables")
	if vars == nil {
		vars = map[string]any{}
		device["variables"] = vars
	}
	vars[name] = value
}

// Rendering the devices in parallel gives the same configurations as
// rendering them one by one: with templates and template instances, ITEMS
// lookups, set directives evaluated once per device, variable schemas and
// plain models.
func TestRenderDeviceConfigs_ParallelSameAsSerial(t *testing.T) {
	plain, _, err := mergeRenderInputs(plainYamlStrings(30), types.DynamicNull(), plainDefaultsYaml)
	if err != nil {
		t.Fatal(err)
	}
	instanceTemplates := map[string]string{
		"templates/endpoint.yaml": "interfaces:\n  ethernets:\n    - id: \"${port}\"\n      description: \"${name}-${var1.name}\"\n",
	}
	for _, tc := range []struct {
		name      string
		model     map[string]any
		templates map[string]string
	}{
		{"global-lookups", lookupModel(t, 12, 40, 10), lookupTemplatesGlobal},
		{"items-lookups", lookupModel(t, 12, 40, 10), lookupTemplatesItems},
		{"placement", lookupModel(t, 12, 60, 10), placementTemplates},
		{"variables", benchmarkVariablesModel(t, 40, 5, false), nil},
		{"variable-schemas", benchmarkVariablesModel(t, 40, 5, true), nil},
		{"instances", benchmarkInstancesModel(t, 12, 20, 5), instanceTemplates},
		{"plain", plain, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serial, err := renderDeviceConfigsWorkers(1, tc.model, tc.templates)
			if err != nil {
				t.Fatal(err)
			}
			parallel, err := renderDeviceConfigsWorkers(8, tc.model, tc.templates)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(serial, parallel) {
				t.Fatal("parallel render differs from serial render")
			}
		})
	}
}

// Rendering the devices in parallel reports the same errors as rendering them
// one by one: the error of the first failing device in model order, and the
// variable schema problems of all devices, in model order.
func TestRenderDeviceConfigs_ParallelSameErrors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		schemas bool
		value   any
		want    []string
	}{
		// The site has no name: the ntp template fails, or with variable
		// schemas, its check
		{"template", false, map[string]any{"name": nil, "id": 1}, []string{"device leaf3: global model templates: "}},
		{"schema", true, map[string]any{"name": nil, "id": 1}, []string{"leaf3", "leaf7"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := benchmarkVariablesModel(t, 40, 5, tc.schemas)
			setDeviceVariable(model, 3, "site", tc.value)
			setDeviceVariable(model, 7, "site", tc.value)
			_, serialErr := renderDeviceConfigsWorkers(1, model, nil)
			_, parallelErr := renderDeviceConfigsWorkers(8, model, nil)
			if serialErr == nil || parallelErr == nil {
				t.Fatalf("expected errors, got %v and %v", serialErr, parallelErr)
			}
			if serialErr.Error() != parallelErr.Error() {
				t.Fatalf("parallel error differs from serial error:\n%s\n---\n%s", parallelErr, serialErr)
			}
			msg, last := serialErr.Error(), -1
			for _, want := range tc.want {
				i := strings.Index(msg, want)
				if i < 0 || i < last {
					t.Fatalf("expected %q in order in:\n%s", tc.want, msg)
				}
				last = i
			}
		})
	}
}

// BenchmarkRenderDeviceConfigs_Parallel measures the render pipeline with
// templates for many devices, rendering them one by one (workers=1) and on
// all CPUs: 100 leafs placing 200 network items by the networks of their 20
// endpoint items, and 500 devices with variable schemas.
func BenchmarkRenderDeviceConfigs_Parallel(b *testing.B) {
	for _, bc := range []struct {
		name      string
		model     map[string]any
		templates map[string]string
	}{
		{"placement-100-leafs", lookupModel(b, 100, 200, 20), placementTemplates},
		{"variable-schemas-500-devices", benchmarkVariablesModel(b, 500, 20, true), nil},
	} {
		for _, workers := range []int{1, runtime.GOMAXPROCS(0)} {
			b.Run(fmt.Sprintf("%s/workers=%d", bc.name, workers), func(b *testing.B) {
				withRenderWorkers(b, workers)
				for i := 0; i < b.N; i++ {
					if _, err := renderDeviceConfigs(bc.model, bc.templates, nil, nil, nil, false); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
