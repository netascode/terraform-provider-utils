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
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
)

// fabricModuleFiles returns the files of a fabric abstraction module
// (render.hcl and templates/*.tftpl, such as terraform-nxos-nac-fabric-tpl),
// keyed by their path in the module as the module passes them to render_model,
// and its defaults (defaults/defaults.yaml). The module is not part of this
// repository: the directory is given by FABRIC_MODULE_DIR, and the test or
// benchmark is skipped without it.
func fabricModuleFiles(tb testing.TB) (map[string]string, string) {
	tb.Helper()
	dir := os.Getenv("FABRIC_MODULE_DIR")
	if dir == "" {
		tb.Skip("FABRIC_MODULE_DIR is not set")
	}
	files := map[string]string{}
	paths, err := filepath.Glob(filepath.Join(dir, "templates", "*.tftpl"))
	if err != nil {
		tb.Fatal(err)
	}
	specs, err := filepath.Glob(filepath.Join(dir, "*.hcl"))
	if err != nil {
		tb.Fatal(err)
	}
	for _, p := range append(paths, specs...) {
		content, err := os.ReadFile(p)
		if err != nil {
			tb.Fatal(err)
		}
		rel, _ := filepath.Rel(dir, p)
		files[filepath.ToSlash(rel)] = string(content)
	}
	defaults, err := os.ReadFile(filepath.Join(dir, "defaults", "defaults.yaml"))
	if err != nil {
		tb.Fatal(err)
	}
	return files, string(defaults)
}

// fabricModelYaml returns the abstract model of a fabric with 4 spines, the
// given (even) number of leafs in vPC pairs and 2 border leafs, as the YAML
// files of a user's data directory: 10 VRFs with 20 anycast gateway networks
// each plus 20 layer-2 networks, 4 endpoints per vPC pair plus one per leaf,
// and VRF-lite handoffs of 4 VRFs on the border leafs.
func fabricModelYaml(leafs int) []string {
	const spines, vrfs, netsPerVrf, l2Nets = 4, 10, 20, 20

	var fabric strings.Builder
	fabric.WriteString(`fabric:
  settings:
    name: DC1
    bgp_asn: 65000
    underlay:
      routing_protocol: ospf
      bum_replication: multicast
      anycast_rp_range: 10.254.254.0/24
      multicast_group_subnet: 239.1.1.0/25
    pools:
      routing_loopback: 10.2.0.0/22
      vtep_loopback: 10.3.0.0/22
      subnets: 10.4.0.0/16
    fabric_links:
      spine_downlink_interfaces: 1/1-128
      leaf_uplink_interfaces: 1/1-2,1/5-64
      spine_first_id: 201
    overlay:
      anycast_gateway_mac: 00:00:22:22:33:33
  switches:
`)
	for s := 1; s <= spines; s++ {
		fmt.Fprintf(&fabric, "    - {name: SPINE%d, role: spine, id: %d, mgmt_ip: 10.48.1.%d}\n", s, 200+s, s)
	}
	for l := 1; l <= leafs; l++ {
		fmt.Fprintf(&fabric, "    - {name: LEAF%d, role: leaf, id: %d, mgmt_ip: 10.48.2.%d}\n", l, l, l)
	}
	for b := 1; b <= 2; b++ {
		fmt.Fprintf(&fabric, "    - {name: BL%d, role: border, id: %d, mgmt_ip: 10.48.3.%d}\n", b, leafs+b, b)
	}
	fabric.WriteString("  vpc_pairs:\n")
	for p := 1; p <= leafs/2; p++ {
		fmt.Fprintf(&fabric, "    - {name: LEAF_PAIR%d, switches: [LEAF%d, LEAF%d]}\n", p, 2*p-1, 2*p)
	}

	netName := func(v, n int) string { return fmt.Sprintf("VRF%d_NET%d", v, n) }
	var services strings.Builder
	services.WriteString("fabric:\n  vrfs:\n")
	for v := 1; v <= vrfs; v++ {
		fmt.Fprintf(&services, "    - {name: VRF%d, id: %d}\n", v, v)
	}
	services.WriteString("  networks:\n")
	for v := 1; v <= vrfs; v++ {
		for n := 1; n <= netsPerVrf; n++ {
			fmt.Fprintf(&services, "    - {name: %s, vlan_id: %d, vrf: VRF%d, gateway: 10.%d.%d.1/24}\n", netName(v, n), 1000+(v-1)*netsPerVrf+n, v, 100+v, n)
		}
	}
	for n := 1; n <= l2Nets; n++ {
		fmt.Fprintf(&services, "    - {name: L2_NET%d, vlan_id: %d}\n", n, 3000+n)
	}

	var endpoints strings.Builder
	endpoints.WriteString("fabric:\n  endpoints:\n")
	for p := 1; p <= leafs/2; p++ {
		a, b := 2*p-1, 2*p
		v1, v2 := p%vrfs+1, (p+1)%vrfs+1
		var trunk []string
		for n := 1; n <= netsPerVrf; n++ {
			trunk = append(trunk, netName(v1, n))
		}
		for n := 1; n <= netsPerVrf/2; n++ {
			trunk = append(trunk, netName(v2, n))
		}
		fmt.Fprintf(&endpoints, "    - {name: ESX%d, switches: [LEAF%d, LEAF%d], ports: [\"1/10\"], port_channel: 10, mode: trunk, vlans: [%s]}\n", p, a, b, strings.Join(trunk, ", "))
		fmt.Fprintf(&endpoints, "    - {name: DB%d, switches: [LEAF%d, LEAF%d], ports: [\"1/11\"], port_channel: 11, mode: access, vlans: [%s]}\n", p, a, b, netName(v1, 3))
		fmt.Fprintf(&endpoints, "    - {name: APP%d, switches: [LEAF%d, LEAF%d], ports: [\"1/20-23\"], mode: access, vlans: [%s]}\n", p, a, b, netName(v1, 2))
		fmt.Fprintf(&endpoints, "    - {name: STORAGE%d, switches: [LEAF%d, LEAF%d], ports: [\"1/30-31\"], port_channel: 30, mode: trunk, vlans: [L2_NET1, L2_NET2, \"3003-3005\"]}\n", p, a, b)
	}
	for l := 1; l <= leafs; l++ {
		fmt.Fprintf(&endpoints, "    - {name: BACKUP%d, switches: [LEAF%d], ports: [\"1/12\"], mode: trunk, vlans: [L2_NET10, \"3011-3012\"]}\n", l, l)
	}

	var external strings.Builder
	external.WriteString("fabric:\n  external:\n")
	for v := 1; v <= 4; v++ {
		fmt.Fprintf(&external, "    - vrf: VRF%d\n      peer_asn: 65100\n      links:\n", v)
		for b := 1; b <= 2; b++ {
			fmt.Fprintf(&external, "        - {switch: BL%d, interface: \"1/49\", vlan: %d, ip_address: 10.20.%d.%d/30, peer_ip: 10.20.%d.%d}\n", b, 10+v, v, 4*b-3, v, 4*b-2)
		}
	}

	return []string{fabric.String(), services.String(), endpoints.String(), external.String()}
}

// TestRenderModel_Fabric renders the fabric abstraction module (see
// fabricModuleFiles) for a fabric with 100 leafs and checks a few rendered
// values of a leaf.
func TestRenderModel_Fabric(t *testing.T) {
	files, defaults := fabricModuleFiles(t)
	result, err := renderModel(fabricModelYaml(100), defaults, files)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := len(result.targets), 4+100+2; got != want {
		t.Fatalf("got %d targets, want %d", got, want)
	}
	leaf := result.targets["LEAF7"]
	for _, want := range []string{"name: LEAF7", "domain_id: 4", "description: ESX4", "vn_segment: 31101"} {
		if !strings.Contains(leaf, want) {
			t.Errorf("LEAF7 does not contain %q:\n%s", want, leaf)
		}
	}
}

// withRenderWorkers sets the number of render workers for the rest of the test.
func withRenderWorkers(tb testing.TB, workers int) {
	tb.Helper()
	saved := renderWorkers
	renderWorkers = func() int { return workers }
	tb.Cleanup(func() { renderWorkers = saved })
}

// testModelInputGroups returns the input of testModelSpec with 2 spines,
// the given number of leafs (all peers of each other) and 50 VLANs; the leafs
// in broken have overrides that are not a map, which fails their output.
func testModelInputGroups(leafs int, broken ...int) string {
	var b strings.Builder
	b.WriteString("fabric:\n  vlans:\n")
	for v := 1; v <= 50; v++ {
		fmt.Fprintf(&b, "    - {id: %d, name: VLAN%d}\n", v, v)
	}
	b.WriteString("  groups:\n    - name: SPINES\n      nodes:\n")
	for s := 1; s <= 2; s++ {
		fmt.Fprintf(&b, "        - {name: S%d, id: %d, mgmt_ip: 10.1.0.%d}\n", s, s, s)
	}
	b.WriteString("    - name: LEAFS\n      loopback_pool: 10.0.1.0/24\n      nodes:\n")
	for l := 1; l <= leafs; l++ {
		overrides := ""
		if slices.Contains(broken, l) {
			overrides = ", overrides: bad"
		}
		fmt.Fprintf(&b, "        - {name: L%d, id: %d, mgmt_ip: 10.1.1.%d%s}\n", l, l, l, overrides)
	}
	return b.String()
}

// TestRenderModel_ParallelSameAsSerial checks that rendering the targets in
// parallel gives the same documents and facts as rendering them one by one,
// and the same errors, reported for all failing targets in target order.
func TestRenderModel_ParallelSameAsSerial(t *testing.T) {
	files := testModelFiles(testModelSpec)
	render := func(workers int, input string) (*renderModelResult, error) {
		saved := renderWorkers
		renderWorkers = func() int { return workers }
		defer func() { renderWorkers = saved }()
		return renderModel([]string{input}, testModelDefaults, files)
	}

	input := testModelInputGroups(40)
	serial, err := render(1, input)
	if err != nil {
		t.Fatal(err)
	}
	parallel, err := render(8, input)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(serial, parallel) {
		t.Fatal("parallel render differs from serial render")
	}

	// Leafs whose overrides are not a map fail their output; leafs whose id is
	// not a number fail the target local router_id
	badIDs := testModelInputGroups(40)
	for _, l := range []int{5, 6, 23, 24} {
		badIDs = strings.Replace(badIDs, fmt.Sprintf("{name: L%d, id: %d,", l, l), fmt.Sprintf("{name: L%d, id: x%d,", l, l), 1)
	}
	for name, broken := range map[string]string{
		"output":        testModelInputGroups(40, 5, 6, 23, 24),
		"target-locals": badIDs,
	} {
		t.Run(name, func(t *testing.T) {
			_, serialErr := render(1, broken)
			_, parallelErr := render(8, broken)
			if serialErr == nil || parallelErr == nil {
				t.Fatalf("expected errors, got %v and %v", serialErr, parallelErr)
			}
			if serialErr.Error() != parallelErr.Error() {
				t.Fatalf("parallel error differs from serial error:\n%s\n---\n%s", parallelErr, serialErr)
			}
			msg := "\n" + serialErr.Error()
			order := []string{"\nL5: ", "\nL6: ", "\nL23: ", "\nL24: "}
			last := -1
			for _, want := range order {
				i := strings.Index(msg, want)
				if i < 0 || i < last {
					t.Fatalf("expected the errors of %q in target order:\n%s", order, msg)
				}
				last = i
			}
		})
	}
}

// BenchmarkRenderModel_Fabric measures render_model with the fabric
// abstraction module (see fabricModuleFiles), for fabrics of different sizes, rendering the targets
// one by one (workers=1) and on all CPUs.
func BenchmarkRenderModel_Fabric(b *testing.B) {
	files, defaults := fabricModuleFiles(b)
	for _, leafs := range []int{20, 100} {
		yamlStrings := fabricModelYaml(leafs)
		for _, workers := range []int{1, runtime.GOMAXPROCS(0)} {
			b.Run(fmt.Sprintf("leafs=%d/workers=%d", leafs, workers), func(b *testing.B) {
				withRenderWorkers(b, workers)
				for i := 0; i < b.N; i++ {
					if _, err := renderModel(yamlStrings, defaults, files); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

// BenchmarkRenderModel_FabricPhases measures the phases of render_model with
// the fabric abstraction module, for a fabric with 100 leafs: merging the
// input, evaluating targets, target locals and locals, and rendering the
// targets (one by one and on all CPUs).
func BenchmarkRenderModel_FabricPhases(b *testing.B) {
	files, defaults := fabricModuleFiles(b)
	yamlStrings := fabricModelYaml(100)
	spec, err := parseRenderModelSpec(files)
	if err != nil {
		b.Fatal(err)
	}
	data, defaultsData, err := mergeRenderModelInput(yamlStrings, defaults)
	if err != nil {
		b.Fatal(err)
	}
	env, err := newRenderModelEnv(spec, files, data, defaultsData)
	if err != nil {
		b.Fatal(err)
	}

	b.Run("merge-input", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, _, err := mergeRenderModelInput(yamlStrings, defaults); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("evaluate", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := newRenderModelEnv(spec, files, data, defaultsData); err != nil {
				b.Fatal(err)
			}
		}
	})
	for _, workers := range []int{1, runtime.GOMAXPROCS(0)} {
		b.Run(fmt.Sprintf("render-targets/workers=%d", workers), func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				if _, err := env.renderTargets(workers); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkRenderDeviceConfigs_FabricOutput measures render_device_configs
// with the device configurations that the fabric abstraction module renders
// for a fabric with 100 leafs, as nac-nxos receives them (106 YAML strings),
// decoding them one by one (workers=1) and on all CPUs.
func BenchmarkRenderDeviceConfigs_FabricOutput(b *testing.B) {
	files, defaults := fabricModuleFiles(b)
	result, err := renderModel(fabricModelYaml(100), defaults, files)
	if err != nil {
		b.Fatal(err)
	}
	names := make([]string, 0, len(result.targets))
	for name := range result.targets {
		names = append(names, name)
	}
	sort.Strings(names)
	yamlStrings := make([]string, len(names))
	for i, name := range names {
		yamlStrings[i] = result.targets[name]
	}
	for _, workers := range []int{1, runtime.GOMAXPROCS(0)} {
		b.Run(fmt.Sprintf("workers=%d", workers), func(b *testing.B) {
			withRenderWorkers(b, workers)
			for i := 0; i < b.N; i++ {
				runRenderDeviceConfigs(b, yamlStrings, plainDefaultsYaml)
			}
		})
	}
}
