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
)

// merakiNetworksModel returns a Meraki model with 2 domains of orgs
// organizations each, with networks networks of devices devices each. The
// networks use a template inheriting from another one, with computed
// variables (and a variable schema if schemas is set), and the devices a
// device template using network variables. The networks (by global index)
// in broken have APs that are not a list, which fails their template.
func merakiNetworksModel(tb testing.TB, orgs, networks, devices int, schemas bool, broken ...int) map[string]any {
	tb.Helper()
	var sb strings.Builder
	sb.WriteString(`meraki:
  templates:
    networks:
      - name: base
        type: model
        variables:
          site_prefix: NET
          vlan_base: 100
        configuration:
          product_types: [appliance, wireless]
          notes: '${site_prefix} VLAN ${vlan_base}'
      - name: branch
        type: model
        templates: [base]
        variables:
          ap_names: '${[for i, ap in aps : format("%s-AP-%02d", site_prefix, i + 1)]}'
          subnet: "10.${site_octet}.0.0/24"
`)
	if schemas {
		sb.WriteString("        variable_schema:\n          ap_names: list(str(), min=1)\n          subnet: ip()\n")
	}
	sb.WriteString(`        configuration:
          tags: ['${join(",", ap_names)}', '${subnet}']
    devices:
      - name: ap
        type: model
        variables:
          ap_notes: "${site_prefix}-${subnet}"
        configuration:
          notes: "${ap_notes} ${name}"
  domains:
`)
	index := 0
	for d := 1; d <= 2; d++ {
		fmt.Fprintf(&sb, "    - name: D%d\n      organizations:\n", d)
		for o := 1; o <= orgs; o++ {
			fmt.Fprintf(&sb, "        - name: D%d-Org%d\n          networks:\n", d, o)
			for n := 1; n <= networks; n++ {
				aps := "[{serial: Q1}, {serial: Q2}, {serial: Q3}]"
				for _, b := range broken {
					if b == index {
						aps = "bad"
					}
				}
				fmt.Fprintf(&sb, "            - name: D%d-Org%d-Net%d\n              templates: [branch]\n              variables: {site_prefix: N%d, site_octet: %d, aps: %s}\n              devices:\n", d, o, n, n, n%250, aps)
				for i := 1; i <= devices; i++ {
					fmt.Fprintf(&sb, "                - {name: AP%d, serial: Q%d-%d-%d, templates: [ap], variables: {name: AP%d}}\n", i, o, n, i, i)
				}
				index++
			}
		}
	}
	return mustYamlModel(tb, sb.String())
}

// renderMerakiModelWorkers renders with the given number of workers.
func renderMerakiModelWorkers(workers int, model map[string]any) (map[string]any, error) {
	saved := renderWorkers
	renderWorkers = func() int { return workers }
	defer func() { renderWorkers = saved }()
	return renderMerakiModel(model, nil, false)
}

// Rendering the networks in parallel gives the same model as rendering them
// one by one, and the error of the first failing network in model order.
func TestRenderMerakiModel_ParallelSameAsSerial(t *testing.T) {
	for _, schemas := range []bool{false, true} {
		t.Run(fmt.Sprintf("schemas=%v", schemas), func(t *testing.T) {
			model := merakiNetworksModel(t, 3, 10, 3, schemas)
			serial, err := renderMerakiModelWorkers(1, model)
			if err != nil {
				t.Fatal(err)
			}
			parallel, err := renderMerakiModelWorkers(8, model)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(serial, parallel) {
				t.Fatal("parallel render differs from serial render")
			}
			item := func(m map[string]any, key string, i int) map[string]any {
				return getSliceVal(m, key)[i].(map[string]any)
			}
			domain := item(getMapVal(serial, "meraki"), "domains", 1)
			device := item(item(item(domain, "organizations", 2), "networks", 4), "devices", 1)
			notes := getStringVal(device, "notes", "")
			if notes != "N5-10.5.0.0/24 AP2" {
				t.Errorf("notes of D2-Org3-Net5 AP2 = %q", notes)
			}
		})
	}

	// Networks 17 (D1-Org2-Net8) and 42 (D2-Org2-Net3) fail
	model := merakiNetworksModel(t, 3, 10, 3, false, 42, 17)
	_, serialErr := renderMerakiModelWorkers(1, model)
	_, parallelErr := renderMerakiModelWorkers(8, model)
	if serialErr == nil || parallelErr == nil {
		t.Fatalf("expected errors, got %v and %v", serialErr, parallelErr)
	}
	if serialErr.Error() != parallelErr.Error() {
		t.Fatalf("parallel error differs from serial error:\n%s\n---\n%s", parallelErr, serialErr)
	}
	if want := `domain "D1": organization "D1-Org2": network "D1-Org2-Net8": `; !strings.HasPrefix(serialErr.Error(), want) {
		t.Fatalf("expected the error of the first failing network, %q, got:\n%s", want, serialErr)
	}
}

// BenchmarkRenderMerakiModel_Networks measures render_meraki_model with
// thousands of networks (2 domains of 10 organizations), rendering them one by
// one (workers=1) and on all CPUs.
func BenchmarkRenderMerakiModel_Networks(b *testing.B) {
	for _, networks := range []int{50, 150} {
		for _, schemas := range []bool{false, true} {
			model := merakiNetworksModel(b, 10, networks, 5, schemas)
			for _, workers := range []int{1, runtime.GOMAXPROCS(0)} {
				b.Run(fmt.Sprintf("networks=%d/schemas=%v/workers=%d", 20*networks, schemas, workers), func(b *testing.B) {
					withRenderWorkers(b, workers)
					for i := 0; i < b.N; i++ {
						if _, err := renderMerakiModel(model, nil, false); err != nil {
							b.Fatal(err)
						}
					}
				})
			}
		}
	}
}

// BenchmarkRenderMerakiModelFunction_Networks measures the render_meraki_model
// function, from the YAML string to its outputs, with 3,000 networks.
func BenchmarkRenderMerakiModelFunction_Networks(b *testing.B) {
	model, err := yamlEncode(merakiNetworksModel(b, 10, 150, 5, false))
	if err != nil {
		b.Fatal(err)
	}
	for i := 0; i < b.N; i++ {
		runRenderMerakiModel(b, []string{model})
	}
}
