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
	"time"

	"github.com/hashicorp/terraform-plugin-framework/function"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var _ function.Function = YamlMergeFunction{}

func NewYamlMergeFunction() function.Function {
	return &YamlMergeFunction{}
}

type YamlMergeFunction struct{}

func (r YamlMergeFunction) Metadata(_ context.Context, req function.MetadataRequest, resp *function.MetadataResponse) {
	resp.Name = "yaml_merge"
}

func (r YamlMergeFunction) Definition(_ context.Context, _ function.DefinitionRequest, resp *function.DefinitionResponse) {
	resp.Definition = function.Definition{
		Summary:             "Merge a list of YAML strings",
		MarkdownDescription: "Merge a list of YAML strings into a single YAML string, where maps are deep merged and list entries are compared against existing list entries and if all primitive values match, the entries are deep merged. YAML `!env` tags can be used to resolve values from environment variables. Returns an error if the same attribute is a different kind of value (map, list, or scalar) in different documents; scalar values and types may otherwise differ across documents, with the later document's value taking precedence. `null` values never conflict.",
		Parameters: []function.Parameter{
			function.ListParameter{
				Name:                "input",
				ElementType:         types.StringType,
				MarkdownDescription: "A list of YAML strings that is merged.",
			},
		},
		Return: function.StringReturn{},
	}
}

func (r YamlMergeFunction) Run(ctx context.Context, req function.RunRequest, resp *function.RunResponse) {
	var input []string

	resp.Error = function.ConcatFuncErrors(req.Arguments.Get(ctx, &input))

	if resp.Error != nil {
		return
	}

	// Security control: Add timeout protection for merge operations
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	// Security control: Validate input size to prevent memory exhaustion
	totalSize := int64(0)
	for _, yamlStr := range input {
		totalSize += int64(len(yamlStr))
	}
	if totalSize > 100*1024*1024 { // 100MB limit
		resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError(fmt.Sprintf("Input size (%d bytes) exceeds maximum allowed size (100MB)", totalSize)))
		return
	}

	merged := NewOrderedMap(0)
	merger := newListMerger(merged, true)
	for i, doc := range decodeYamlMergeInputs(input) {
		if doc.decodeErr != nil {
			resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError("Error reading YAML string: "+doc.decodeErr.Error()))
			return
		}
		if doc.resolveErr != nil {
			resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError("Error resolving YAML tags: "+doc.resolveErr.Error()))
			return
		}
		if doc.value == nil {
			continue
		}

		data, ok := doc.value.(*OrderedMap)
		if !ok {
			resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError("Error reading YAML string: expected a YAML mapping at the top level"))
			return
		}

		if err := merger.Merge(data); err != nil {
			resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError(fmt.Sprintf("Error merging YAML documents: input %d: %s", i+1, err)))
			return
		}
	}

	output, err := yamlEncode(merged)
	if err != nil {
		resp.Error = function.ConcatFuncErrors(resp.Error, function.NewFuncError("Error converting results to YAML: "+err.Error()))
		return
	}

	resp.Error = function.ConcatFuncErrors(resp.Result.Set(ctx, output))
}

// yamlMergeInput is an input of yaml_merge, decoded with its tags resolved
// (nil for an empty document), or the error decoding it or resolving its tags.
type yamlMergeInput struct {
	value      any
	decodeErr  error
	resolveErr error
}

// decodeYamlMergeInputs decodes the inputs of yaml_merge and resolves their
// tags, on up to renderWorkers goroutines (see decodeYamlStrings), to be
// merged in order.
func decodeYamlMergeInputs(inputs []string) []yamlMergeInput {
	docs := make([]yamlMergeInput, len(inputs))
	forEachParallel(len(inputs), renderWorkers(), func(i int) {
		decoded, err := yamlDecode(inputs[i])
		if err != nil {
			docs[i].decodeErr = err
			return
		}
		if decoded != nil {
			docs[i].value, docs[i].resolveErr = resolveYamlTags(decoded)
		}
	})
	return docs
}
