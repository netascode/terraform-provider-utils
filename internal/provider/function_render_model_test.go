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
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/tfversion"
)

// testAccRenderModelLocals renders two switches with a spec function, a
// target local, a defaults value, an inline template and a file template.
// SW1's mgmt_ip is an !env tag, which is passed through unresolved to the
// device model.
const testAccRenderModelLocals = `
locals {
  model = <<-EOT
    defaults:
      fabric:
        mtu: 9000
    fabric:
      loopback_pool: 10.0.0.0/24
      switches:
        - name: SW1
          id: 1
          mgmt_ip: !env TF_ACC_RENDER_MODEL_IP
        - name: SW2
          id: 2
          mgmt_ip: 10.1.0.2
  EOT

  defaults = <<-EOT
    defaults:
      fabric:
        mtu: 1500
        description: managed
  EOT

  spec = <<-EOT
    spec {
      version = 1
    }

    function "loopback" {
      parameter "pool" {
        type = string
      }
      parameter "id" {
        type = number
        validation {
          condition     = param.id > 0
          error_message = "The id must be positive"
        }
      }
      return = "$${cidrhost(param.pool, param.id)}/32"
    }

    targets {
      value = model.fabric.switches
    }

    target_locals {
      loopback = loopback(model.fabric.loopback_pool, target.id)
    }

    template "base" {
      value = {
        system     = { hostname = target.name, mtu = defaults.fabric.mtu }
        interfaces = { loopbacks = [{ id = 0, ip = { address = target.loopback } }] }
      }
    }

    template "mgmt" {
      file = "templates/mgmt.yaml.tftpl"
    }

    output {
      path  = "nxos.devices"
      value = { name = target.name, host = target.mgmt_ip }
    }
  EOT

  template = <<-EOT
    system:
      description: $${defaults.fabric.description}
  EOT

  files = {
    "render.hcl"                 = local.spec
    "templates/mgmt.yaml.tftpl" = local.template
  }
}
`

func TestRenderModelFunction_Basic(t *testing.T) {
	t.Setenv("TF_ACC_RENDER_MODEL_IP", "10.1.0.1")
	resource.UnitTest(t, resource.TestCase{
		TerraformVersionChecks: []tfversion.TerraformVersionCheck{
			tfversion.SkipBelow(tfversion.Version1_8_0),
		},
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: testAccRenderModelLocals + `
locals {
  rendered = provider::utils::render_model([local.model], local.defaults, local.files)
  sw1      = yamldecode(local.rendered.targets["SW1"]).nxos.devices[0]
  sw2      = yamldecode(local.rendered.targets["SW2"]).nxos.devices[0]
  facts    = jsondecode(local.rendered.facts)
}

output "device_names" {
  value = join(",", sort(keys(local.rendered.targets)))
}
output "sw1_host" {
  value = local.sw1.host
}
output "sw2_host" {
  value = local.sw2.host
}
output "sw2_loopback" {
  value = local.sw2.configuration.interfaces.loopbacks[0].ip.address
}
output "sw2_mtu" {
  value = local.sw2.configuration.system.mtu
}
output "sw2_description" {
  value = local.sw2.configuration.system.description
}
output "facts_loopback" {
  value = local.facts.targets[0].loopback
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckOutput("device_names", "SW1,SW2"),
					resource.TestCheckOutput("sw1_host", "!env TF_ACC_RENDER_MODEL_IP"),
					resource.TestCheckOutput("sw2_host", "10.1.0.2"),
					resource.TestCheckOutput("sw2_loopback", "10.0.0.2/32"),
					resource.TestCheckOutput("sw2_mtu", "9000"),
					resource.TestCheckOutput("sw2_description", "managed"),
					resource.TestCheckOutput("facts_loopback", "10.0.0.1/32"),
				),
			},
		},
	})
}

func TestRenderModelFunction_Error(t *testing.T) {
	resource.UnitTest(t, resource.TestCase{
		TerraformVersionChecks: []tfversion.TerraformVersionCheck{
			tfversion.SkipBelow(tfversion.Version1_8_0),
		},
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: testAccRenderModelLocals + `
output "rendered" {
  value = provider::utils::render_model([replace(local.model, "id: 2", "id: 0")], local.defaults, local.files)
}
`,
				ExpectError: regexp.MustCompile(`SW2: target_locals.loopback:[\s\S]*parameter "id":\s+The id must be positive`),
			},
		},
	})
}
