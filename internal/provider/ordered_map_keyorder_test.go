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
	"strings"
	"testing"
)

func TestYamlEncode_ListItemKeyOrder(t *testing.T) {
	input := map[string]any{
		"nxos": map[string]any{
			"devices": []any{
				map[string]any{
					"cli_templates": []any{
						map[string]any{"stage": "a", "order": 1, "name": "t", "content": "c"},
					},
					"configuration": map[string]any{"x": 1},
					"url":           "https://1.1.1.1",
					"managed":       true,
					"name":          "leaf1",
					"extra":         "e",
				},
			},
			"vlans": []any{
				map[string]any{"name": "v", "id": 10, "description": "d"},
				map[string]any{"name": "w", "order": 2, "description": "d"},
				map[string]any{"name": "x", "description": "d"},
			},
			"zeta": map[string]any{"name": "zz", "id": 1},
		},
	}
	want := `nxos:
  devices:
    - name: leaf1
      url: https://1.1.1.1
      managed: true
      configuration:
        x: 1
      cli_templates:
        - order: 1
          content: c
          name: t
          stage: a
      extra: e
  vlans:
    - id: 10
      description: d
      name: v
    - order: 2
      description: d
      name: w
    - name: x
      description: d
  zeta:
    id: 1
    name: zz
`
	got, err := yamlEncode(input)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("unexpected output:\n%s\nwant:\n%s", got, want)
	}
}

func TestSortedMapKeys(t *testing.T) {
	cases := []struct {
		name      string
		val       map[string]any
		parentKey string
		inList    bool
		want      []string
	}{
		{"not in list", map[string]any{"name": 1, "id": 2, "a": 3}, "", false, []string{"a", "id", "name"}},
		{"id over name", map[string]any{"name": 1, "id": 2, "a": 3}, "x", true, []string{"id", "a", "name"}},
		{"sequence over name", map[string]any{"name": 1, "sequence": 2, "a": 3}, "x", true, []string{"sequence", "a", "name"}},
		{"seq", map[string]any{"action": 1, "seq": 2}, "x", true, []string{"seq", "action"}},
		{"sequence_number", map[string]any{"action": 1, "sequence_number": 2}, "x", true, []string{"sequence_number", "action"}},
		{"sequence_id", map[string]any{"action": 1, "sequence_id": 2}, "x", true, []string{"sequence_id", "action"}},
		{"name over number", map[string]any{"number": 1, "name": 2, "a": 3}, "x", true, []string{"name", "a", "number"}},
		{"number", map[string]any{"a": 1, "number": 2}, "x", true, []string{"number", "a"}},
		{"ip over vrf", map[string]any{"vrf": 1, "ip": 2, "a": 3}, "x", true, []string{"ip", "a", "vrf"}},
		{"address", map[string]any{"a": 1, "address": 2}, "x", true, []string{"address", "a"}},
		{"prefix over vrf", map[string]any{"vrf": 1, "prefix": 2}, "x", true, []string{"prefix", "vrf"}},
		{"vrf", map[string]any{"a": 1, "vrf": 2}, "x", true, []string{"vrf", "a"}},
		{"no leading key", map[string]any{"b": 1, "a": 2}, "x", true, []string{"a", "b"}},
		{"devices without device keys", map[string]any{"b": 1, "id": 2}, "devices", true, []string{"id", "b"}},
		{"devices partial", map[string]any{"configuration": 1, "name": 2, "z": 3, "a": 4}, "devices", true, []string{"name", "configuration", "a", "z"}},
	}
	for _, c := range cases {
		got := sortedMapKeys(c.val, c.parentKey, c.inList)
		if strings.Join(got, ",") != strings.Join(c.want, ",") {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestYamlEncode_OrderedMapInListKeepsSourceOrder(t *testing.T) {
	item := NewOrderedMap(3)
	item.Set("z", 1)
	item.Set("name", "zz")
	item.Set("id", 2)
	input := map[string]any{"items": []any{item}}
	want := "items:\n  - z: 1\n    name: zz\n    id: 2\n"
	got, err := yamlEncode(input)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("unexpected output:\n%s\nwant:\n%s", got, want)
	}
}
