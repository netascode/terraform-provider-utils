terraform {
  required_providers {
    utils = {
      source = "netascode/utils"
    }
  }
}

provider "utils" {}

locals {
  # Abstract model: two switches, numbered by id
  model = <<-EOT
    fabric:
      loopback_pool: 10.0.0.0/24
      switches:
        - name: SW1
          id: 1
          mgmt_ip: 10.1.0.1
        - name: SW2
          id: 2
          mgmt_ip: 10.1.0.2
  EOT

  # Render spec (HCL): one nxos device per switch, with a computed loopback address
  spec = <<-EOT
    spec {
      version = 1
    }

    # A helper function, usable in all expressions and templates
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
        system     = { hostname = target.name }
        interfaces = { loopbacks = [{ id = 0, ip = { address = target.loopback } }] }
      }
    }

    output {
      path  = "nxos.devices"
      value = { name = target.name, url = "https://$${target.mgmt_ip}" }
    }
  EOT

  # A module passes its defaults file, e.g. file("${path.module}/defaults/defaults.yaml"),
  # and its spec and template files, e.g. { for f in fileset(path.module, "**/*.{hcl,tftpl}") : f => file("${path.module}/${f}") }
  rendered = provider::utils::render_model([local.model], "", { "render.hcl" = local.spec })
}

output "targets" {
  value = local.rendered.targets
  # Output: one YAML document per switch, SW2 like SW1 with its own values
  # {
  #   "SW1" = <<-EOT
  #     nxos:
  #       devices:
  #         - name: SW1
  #           url: https://10.1.0.1
  #           configuration:
  #             interfaces:
  #               loopbacks:
  #                 - id: 0
  #                   ip:
  #                     address: 10.0.0.1/32
  #             system:
  #               hostname: SW1
  #   EOT
  #   "SW2" = ...
  # }
}
