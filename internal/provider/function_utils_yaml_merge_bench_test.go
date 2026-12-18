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
	"runtime"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/function"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// runYamlMerge runs the yaml_merge function with the given inputs and returns
// its result.
func runYamlMerge(tb testing.TB, inputs []string) *function.RunResponse {
	tb.Helper()
	values := make([]attr.Value, len(inputs))
	for i, s := range inputs {
		values[i] = types.StringValue(s)
	}
	req := function.RunRequest{Arguments: function.NewArgumentsData([]attr.Value{
		types.ListValueMust(types.StringType, values),
	})}
	resp := &function.RunResponse{Result: function.NewResultData(types.StringUnknown())}
	NewYamlMergeFunction().Run(context.Background(), req, resp)
	if resp.Error != nil {
		tb.Fatal(resp.Error)
	}
	return resp
}

// TestYamlMergeFunction_ParallelSameAsSerial checks that decoding the inputs
// in parallel gives the same result as decoding them one by one, and the
// error of the first failing input.
func TestYamlMergeFunction_ParallelSameAsSerial(t *testing.T) {
	inputs := plainYamlStrings(40)
	withRenderWorkers(t, 1)
	serial := runYamlMerge(t, inputs).Result
	withRenderWorkers(t, 8)
	parallel := runYamlMerge(t, inputs).Result
	if !serial.Value().Equal(parallel.Value()) {
		t.Fatal("parallel merge differs from serial merge")
	}

	broken := append([]string{}, inputs...)
	broken[5] = "a: [1"
	broken[30] = "b: !env"
	values := make([]attr.Value, len(broken))
	for i, s := range broken {
		values[i] = types.StringValue(s)
	}
	resp := &function.RunResponse{Result: function.NewResultData(types.StringUnknown())}
	NewYamlMergeFunction().Run(context.Background(), function.RunRequest{Arguments: function.NewArgumentsData([]attr.Value{
		types.ListValueMust(types.StringType, values),
	})}, resp)
	if resp.Error == nil || !strings.HasPrefix(resp.Error.Text, "Error reading YAML string") {
		t.Fatalf("expected the error of the first failing input, got %v", resp.Error)
	}
}

// BenchmarkYamlMergeFunction measures yaml_merge with many large inputs (the
// configurations of 100 and 500 devices), decoding them one by one
// (workers=1) and on all CPUs.
func BenchmarkYamlMergeFunction(b *testing.B) {
	for _, devices := range []int{100, 500} {
		inputs := plainYamlStrings(devices)
		for _, workers := range []int{1, runtime.GOMAXPROCS(0)} {
			b.Run(fmt.Sprintf("%d-inputs/workers=%d", devices, workers), func(b *testing.B) {
				withRenderWorkers(b, workers)
				for i := 0; i < b.N; i++ {
					runYamlMerge(b, inputs)
				}
			})
		}
	}
}
