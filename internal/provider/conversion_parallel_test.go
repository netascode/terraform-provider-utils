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
	"runtime"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

// convertWorkers converts a value with the given number of workers.
func convertWorkers(workers int, v any) (types.Dynamic, error) {
	saved := renderWorkers
	renderWorkers = func() int { return workers }
	defer func() { renderWorkers = saved }()
	return convertNativeToDynamic(context.Background(), v)
}

// testDevices returns n devices as render_device_configs renders them, each
// with a list of 30 interfaces (a large list of maps within an element).
func testDevices(n int) []any {
	devices := make([]any, n)
	for d := range devices {
		ethernets := make([]any, 30)
		for p := range ethernets {
			ethernets[p] = map[string]any{"id": fmt.Sprintf("1/%d", p+1), "mtu": 9216, "shutdown": p%2 == 0}
		}
		om := NewOrderedMap(2)
		om.Set("hostname", fmt.Sprintf("LEAF%d", d))
		om.Set("vlans", []any{1, 2, 3})
		devices[d] = map[string]any{
			"name":          fmt.Sprintf("LEAF%d", d),
			"configuration": map[string]any{"interfaces": map[string]any{"ethernets": ethernets}, "system": om},
		}
	}
	return devices
}

// Converting the outermost large list of maps in parallel gives the same value
// as converting it serially: devices, Meraki networks nested in domains and
// organizations below the threshold, and a single device with a large list.
func TestConvertNativeToDynamic_ParallelSameAsSerial(t *testing.T) {
	orgs := make([]any, 3)
	for o := range orgs {
		orgs[o] = map[string]any{"name": fmt.Sprintf("Org%d", o), "networks": testDevices(40)}
	}
	for name, v := range map[string]any{
		"devices":    map[string]any{"nxos": map[string]any{"devices": testDevices(50)}},
		"networks":   map[string]any{"meraki": map[string]any{"domains": []any{map[string]any{"name": "D1", "organizations": orgs}}}},
		"one-device": map[string]any{"nxos": map[string]any{"devices": testDevices(1)}},
		"scalars":    []any{1, "a", true, 2.5, nil},
	} {
		t.Run(name, func(t *testing.T) {
			serial, err := convertWorkers(1, v)
			if err != nil {
				t.Fatal(err)
			}
			parallel, err := convertWorkers(8, v)
			if err != nil {
				t.Fatal(err)
			}
			if !serial.Equal(parallel) {
				t.Fatal("parallel conversion differs from serial conversion")
			}
		})
	}
}

// Of several failing elements of a list converted in parallel, the error of
// the first one is returned, as in a serial conversion.
func TestConvertNativeToDynamic_ParallelFirstError(t *testing.T) {
	devices := testDevices(40)
	devices[30].(map[string]any)["bad"] = math.NaN()
	devices[7].(map[string]any)["bad"] = math.NaN()
	_, serialErr := convertWorkers(1, devices)
	_, parallelErr := convertWorkers(8, devices)
	if serialErr == nil || parallelErr == nil {
		t.Fatalf("expected errors, got %v and %v", serialErr, parallelErr)
	}
	if serialErr.Error() != parallelErr.Error() || !strings.HasPrefix(parallelErr.Error(), "error converting list element 7: ") {
		t.Fatalf("expected the error of element 7, got %q (serial %q)", parallelErr, serialErr)
	}
}

// Lists with enough map elements are converted in parallel; lists of scalars
// and short lists are not.
func TestParallelList(t *testing.T) {
	scalars := make([]any, 100)
	for i := range scalars {
		scalars[i] = i
	}
	mixed := append(append([]any{}, scalars[:50]...), testDevices(parallelListMinMaps-1)...)
	orderedMaps := make([]any, parallelListMinMaps)
	for i := range orderedMaps {
		orderedMaps[i] = NewOrderedMap(0)
	}
	for _, tc := range []struct {
		name string
		list []any
		want bool
	}{
		{"maps", testDevices(parallelListMinMaps), true},
		{"few-maps", testDevices(parallelListMinMaps - 1), false},
		{"scalars", scalars, false},
		{"mixed-few-maps", mixed, false},
		{"ordered-maps", orderedMaps, true},
	} {
		if got := parallelList(tc.list); got != tc.want {
			t.Errorf("%s: parallelList = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// BenchmarkConvertNativeToDynamic measures converting 500 devices (each with
// 30 interfaces) one by one (workers=1) and on all CPUs.
func BenchmarkConvertNativeToDynamic(b *testing.B) {
	v := map[string]any{"nxos": map[string]any{"devices": testDevices(500)}}
	for _, workers := range []int{1, runtime.GOMAXPROCS(0)} {
		b.Run(fmt.Sprintf("workers=%d", workers), func(b *testing.B) {
			withRenderWorkers(b, workers)
			for i := 0; i < b.N; i++ {
				if _, err := convertNativeToDynamic(context.Background(), v); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
