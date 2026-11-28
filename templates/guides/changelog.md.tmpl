---
subcategory: ""
page_title: "Changelog"
description: |-
    Changelog
---

# Changelog

## Unreleased

- Order keys of list items in `yaml_encode` output: the first present of `id`, `order`, `sequence`, `seq`, `sequence_number`, `sequence_id`, `name`, `number`, `ip`, `address`, `prefix` and `vrf` comes first, and items of a `devices` list start with `name`, `url`, `managed`, `configuration` and `cli_templates`. All other keys remain sorted alphabetically

## 2.4.0

- Add the IP network template functions `cidrhost`, `cidrnetmask`, `cidrsubnet` and `cidrsubnets`, which work like the Terraform functions of the same name, and `cidrcontains`, which works like the OpenTofu function, to `render_meraki_model` and `render_device_configs` (model, file and CLI templates and template instances). Unlike Terraform, inputs outside the address space of the prefix (host numbers or subnet numbers that do not fit, negative `newbits` or `netnum`, `newbits` too large for the address) are reported as errors instead of returning addresses outside the prefix or panicking, IPv4-mapped IPv6 prefixes are supported in `cidrhost`, and `cidrsubnets` can allocate subnets at the start of the address space (`0.0.0.0`)
- Deep merge template variables in `render_meraki_model`. Map variables of template defaults, networks and devices are now merged recursively instead of replaced, so that a network or device can override a single key of a map variable (e.g. `wireless: {guest_ssid: Guest-1}`) and keep its other keys. A map variable of a network or device no longer removes the keys of a template default (also not an empty map); use a list for variables that a network or device must be able to replace as a whole. Lists and scalar values still replace the lower-level value as a whole, and `null` still replaces any value
- Report an error in `render_meraki_model` if a template variable is a different kind of value (map, list or scalar) at different levels (template defaults, network and device `variables`), naming the conflicting variables
- Add computed variables to `render_meraki_model`: string values of template defaults, network and device `variables` (also nested in maps and lists) containing `${...}` or `%{...}` are evaluated with the merged variables of the network or device before the templates are rendered, e.g. `infra_subnet: 10.${site_octet}.255.0/24` as a template default, or a list of AP names built from a list of APs. Expressions can refer to other computed variables, also to other keys of the same map; cycles and evaluation errors are reported for all variables at once, with their path. All variables are evaluated, also those not used by a template (use `try()` for optional variables), and the rendered `variables` contain the evaluated values. Computed values are merged like literal values once evaluated, so that a map can override single keys of a computed map, while a literal list or scalar replaces a computed value without evaluating it. Values of `!env` tags are never evaluated. For device templates, network-level expressions are evaluated with the device's variables. Variable values containing a literal `${` or `%{` must now escape it as `$${` or `%%{`
- Improve `render_meraki_model` performance for networks with many devices: the variables of devices without own variables are merged and converted once per network and template list

## 2.3.0

- Remove the unused `GLOBAL` template variable from `render_meraki_model`
- Add template inheritance (`templates` attribute of a template) to `render_meraki_model`
- Add default variables (`variables` attribute of a template) to `render_meraki_model`
- Ignore `templates` and `variables` within the `configuration` of templates in `render_meraki_model`
- Add `DEVICES` and `DEVICE` template variables to `render_device_configs`, available in model, file and CLI templates, configuration values and interface group configurations. `DEVICES` lists all devices of the model (also devices not managed in this run) with their `name`, `device_groups` (membership in either direction) and merged `variables`, e.g. to refer to a vPC peer or to the spines. `DEVICE` is the element of `DEVICES` of the device being rendered, e.g. to select the entries of a global list that apply to the device in a single template attached to a device group (`contains(e.switches, DEVICE.name)`). User variables named `DEVICES` or `DEVICE` take precedence
- Add template instances (`<arch>.template_instances`) to `render_device_configs`, which apply a `file`, `model` or `cli` template to `devices` and `device_groups` with their own `variables`, only visible to the instance (e.g. one instance per service instead of a device group per service). `items` render the template once per item with item `variables`, optionally narrowed to some of the instance's devices and named for stable CLI template names. Instances are merged after device group configurations and before device templates. `DEVICES` and `DEVICE` list the instances of each device (`template_instances`). Unknown attributes, templates, devices and device groups, and conflicting values of instances are reported as errors
- Fix `render_device_configs` not rendering template expressions and not removing null values nested in `file` template output
- Fix duplicate CLI template names in `render_device_configs`: the most specific entry with the same name now replaces earlier ones
- Add `parse_vlans` and `expand_interfaces` template functions to `render_device_configs`, converting VLAN and interface ranges in CLI notation
- Add `fail` template function to `render_device_configs` and `render_meraki_model`, which stops rendering with a custom error message
- Report unknown templates in the `templates` lists of `global`, device groups and devices as errors in `render_device_configs`, instead of ignoring them
- Improve `render_device_configs` and `render_meraki_model` performance with many devices or large models

## 2.2.0

- Add `render_meraki_model` function, which merges a Meraki Network-as-Code model and applies network (`meraki.templates.networks`) and device (`meraki.templates.devices`) templates, including `model` and `file` templates, `GLOBAL` variable and inheritance of network variables in device templates
- Fix `render_device_configs` crashing when a template expression evaluates to a list or map (e.g. `${my_list}`): the value is now returned as a list or map
- Fix `render_device_configs` crashing when the model contains a `.nan` value: an error is returned instead
- Fix `render_device_configs` not resolving `!env` tags of variables used within template strings (e.g. `Bearer ${token}` rendered as `Bearer !env TOKEN`): the `resolved` output now renders templates with resolved variables, while the `raw` output keeps the tags. Variables referencing unset environment variables are only an error if the unresolved tag ends up in the output, as before. If a template only fails with the resolved values (e.g. `tonumber(token)`), all resolved `!env` values are masked as `***` in the error message, so that they do not end up in Terraform output or logs
- Change `yaml_encode` to emit string values of the form `!env VAR` (e.g. from the `raw` output of `render_device_configs`) as YAML `!env` tags instead of quoted strings (`"!env VAR"`), so that YAML loaders with `!env` support (e.g. `nac-yaml`) resolve them. YAML loaders without `!env` support, such as Terraform's `yamldecode`, can no longer read such output

## 2.1.0

- Add `stage` attribute to CLI templates collected by `render_device_configs` (from `<arch>.templates` and direct device `cli_templates`), defaulting to `defaults.<arch>.templates.stage` or `post`, so modules can apply CLI templates before (`pre`) or after (`post`) the modeled configuration
- Add stricter validation to `yaml_merge` (data source and function), `merge`, and `render_device_configs`: they now return an error naming the attribute path if the same attribute is a map, a list, or a scalar in one document/layer and a different one of these in another, instead of silently letting one side win. Scalar value and type differences (e.g. string vs. integer) are unaffected — the later value still wins — and `null` values never conflict. Inputs that previously merged with mismatched structure now fail.
- Fix `yaml_merge`, `merge` and `render_device_configs` panicking with `index out of range` when a document appends non-map items or map items without primitive values to a list, followed by map items
- Improve `yaml_merge` (data source and function) and `merge` performance with many inputs by caching the duplicate status of merged lists instead of rescanning them for every input

## 2.0.3

- Fix `yaml_merge` and `yaml_encode` losing string type for leading-zero all-digit strings (e.g. `030752180500`) that were emitted unquoted, causing downstream YAML parsers to interpret them as numbers and drop the leading zero (e.g. Cisco type-7 passwords)

## 2.0.2

- Fix `render_device_configs` function corrupting shared configuration when nested maps (e.g. `ip`, `ntp`) appear in both a source config (interface group, device group, or global) and a higher-precedence config — causing later devices or interfaces to inherit values from earlier ones
- Fix `render_device_configs` dropping `host` and `protocol` from `provider_devices` — only `url` was forwarded, so devices declared with `host` (the non-deprecated connection field) had no connection target in the provider devices list

## 2.0.1

- Fix `yaml_merge` data source and function to silently skip empty or comment-only YAML documents instead of returning an error
- Fix `yaml_merge` and `yaml_encode` losing string type for integer-form scientific notation values (e.g. `1e10`, `23211e010211`) that were emitted unquoted, causing downstream YAML parsers to interpret them as numbers
- Fix `yaml_merge` and `yaml_encode` losing control characters (`\r`, `\t`, NEL) in string values — they are now preserved via double-quoted YAML scalars

## 2.0.0

- BREAKING CHANGE: Rework list merge logic — within-file duplicates are now preserved; if any file contains duplicate dict items in a list, merging is disabled for that entire list and items are concatenated instead
- BREAKING CHANGE: Two dict items in a list now merge when all shared primitive fields match, even if both sides have additional unique primitive fields (previously this was blocked)
- BREAKING CHANGE: Empty strings and null values in source now overwrite destination values during merge (previously they were silently skipped)
- Add `render_device_configs` function
- Add `yaml_encode` function
- Add `yaml_decode` function
- Add `resolve_yaml_tags` function
- Add `normalize_bgp_rd` function
- Add `normalize_bgp_rt` function
- Add `normalize_vlans` function
- Add `merge` function
- Add `normalize_mask` function
- Add `normalize_mac` function
- Retain map ordering in `yaml_merge`
- Handle merging of scalars and maps in the same list gracefully
- Fix `yaml_merge` losing string type for values that look like scientific notation, numbers, booleans, or timestamps
- Add `version_compare` function

## 1.0.2

- Fix merging of boolean values in YAML dictionaries

## 1.0.1

- Fix error handling in `yaml_merge` provider function

## 1.0.0

- BREAKING CHANGE: Do not deduplicate items in a list of primitive values, for example a list of strings
- BREAKING CHANGE: Deduplicate items in a list of dictionaries consistently, regardless of whether they are in the same YAML string or not

## 0.2.6

- Add `yaml_merge` provider function

## 0.2.5

- Do not overwrite existing values with empty/null values

## 0.2.4

- Fix deadlock when resolving environment variables

## 0.2.3

- Fix crash due to concurrency issue

## 0.2.2

- Do not merge YAML dictionary list items, where each list item has unique attributes with primitive values

## 0.2.1

- Add support for YAML `!env` tags to resolve values from environment variables

## 0.2.0

- Append matching primitive list items if `merge_list_items` set to `false`
- Deep merge list items with extra primitive values if `merge_list_items` set to `true`

## 0.1.4

- Fix default value of `merge_list_items` attribute

## 0.1.3

- Introduce `merge_list_items` flag (default value is `true`) to disable merging of list items

## 0.1.2

- Fix merging of non-string type lists

## 0.1.1

- Fix list item value comparison

## 0.1.0

- Initial release

