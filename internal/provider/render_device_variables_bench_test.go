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
	"strings"
	"testing"
)

// benchmarkVariablesModel returns a model with structured variables at every
// level, many devices in overlapping device groups, and templates with default
// variables. Every level sets complete maps, so that the model renders the same
// with shallow and deep merged variables, and with and without template
// defaults (for comparisons with earlier versions). With schemas, the templates
// declare every variable they use (earlier versions ignore the schemas).
func benchmarkVariablesModel(b *testing.B, devices, groups int, schemas bool) map[string]any {
	b.Helper()
	schema := func(s string) string {
		if !schemas {
			return ""
		}
		return s
	}
	var sb strings.Builder
	sb.WriteString(`nxos:
  templates:
    - name: syslog
      type: model
      variables:
        syslog: {server: 10.0.0.9, port: 514, vrf: management, level: 5}
` + schema(`      variable_schema:
        syslog: include('syslog_settings')
        syslog_settings:
          server: ip()
          port: int(min=1, max=65535)
          vrf: str()
          level: int(min=0, max=7)
`) + `      configuration:
        system:
          hostname: ${DEVICE.name}
          location: ${syslog.server}:${syslog.port}/${syslog.vrf}
    - name: ntp
      type: model
      configuration:
        system:
          contact: ${join(",", ntp.servers)}-${site.name}
` + schema(`      variable_schema:
        ntp: include('ntp_settings')
        site: include('site_settings')
        ntp_settings:
          servers: list(ip(), min=1)
          source: str()
        site_settings:
          name: str()
          id: int(min=0)
`) + `    - name: banner
      type: cli
      variables:
        banner: {text: hello}
` + schema(`      variable_schema:
        banner: include('banner_settings')
        site: map()
        banner_settings:
          text: str(min=1)
`) + `      content: banner ${banner.text} ${site.id}
  global:
    templates: [syslog, ntp, banner]
    variables:
      syslog: {server: 10.0.0.1, port: 514, vrf: management, level: 5}
      ntp: {servers: [10.0.0.1, 10.0.0.2], source: mgmt0}
      banner: {text: hi}
      site: {name: DC1, id: 0}
  device_groups:
`)
	for g := 0; g < groups; g++ {
		fmt.Fprintf(&sb, "    - name: G%d\n      variables:\n        syslog: {server: 10.%d.0.1, port: 514, vrf: management, level: 5}\n", g, g)
	}
	sb.WriteString("  devices:\n")
	for i := 0; i < devices; i++ {
		fmt.Fprintf(&sb, "    - name: leaf%d\n      device_groups: [G%d, G%d]\n      variables:\n        site: {name: DC-%d, id: %d}\n",
			i, i%groups, (i+1)%groups, i, i)
	}
	decoded, err := yamlDecode(sb.String())
	if err != nil {
		b.Fatal(err)
	}
	return orderedMapToPlainMap(decoded).(map[string]any)
}

func BenchmarkRenderDeviceConfigs_StructuredVariables(b *testing.B) {
	for name, schemas := range map[string]bool{"without-schemas": false, "with-schemas": true} {
		model := benchmarkVariablesModel(b, 500, 20, schemas)
		b.Run(name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				if _, err := renderDeviceConfigs(model, nil, nil, nil, nil, false); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
