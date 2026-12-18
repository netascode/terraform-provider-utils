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

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/function"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

// provider satisfies the tfsdk.Provider interface and usually is included
// with all Resource and DataSource implementations.
type utilsProvider struct {
	// configured is set to true at the end of the Configure method.
	// This can be used in Resource and DataSource implementations to verify
	// that the provider was previously configured.
	configured bool

	// version is set to the provider version on release, "dev" when the
	// provider is built and ran locally, and "test" when running acceptance
	// testing.
	version string
}

// Metadata returns the provider type name.
func (p *utilsProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "utils"
}

func (p *utilsProvider) Schema(ctx context.Context, req provider.SchemaRequest, resp *provider.SchemaResponse) {
}

func (p *utilsProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	p.configured = true
}

func (p *utilsProvider) Resources(ctx context.Context) []func() resource.Resource {
	return nil
}

func (p *utilsProvider) DataSources(ctx context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		NewYamlMergeDataSource,
	}
}

func (p *utilsProvider) Functions(ctx context.Context) []func() function.Function {
	return []func() function.Function{
		NewYamlMergeFunction,
		NewNormalizeVlansFunction,
		NewNormalizeMaskFunction,
		NewNormalizeMacFunction,
		NewMergeFunction,
		NewNormalizeBgpRdFunction,
		NewNormalizeBgpRtFunction,
		NewYamlEncodeFunction,
		NewYamlDecodeFunction,
		NewResolveYamlTagsFunction,
		NewRenderDeviceConfigsFunction,
		NewRenderMerakiModelFunction,
		NewRenderModelFunction,
		NewVersionCompareFunction,
	}
}

func New(version string) func() provider.Provider {
	return func() provider.Provider {
		return &utilsProvider{
			version: version,
		}
	}
}
