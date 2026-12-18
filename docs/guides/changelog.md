---
subcategory: ""
page_title: "Changelog"
description: |-
    Changelog
---

# Changelog

## Unreleased

- Improve `render_device_configs` performance for fully rendered models: devices with only their configuration (no templates, variables, device groups or global) skip the render pipeline, and the `resolved` output reuses the `raw` output when there are no `!env` tags
- Improve `render_device_configs` performance: `set` directives whose expression only uses `GLOBAL`, `DEVICES`, `DEVICE`, `ITEMS` and other such `set` directives are evaluated once per device instead of once per template, template instance item, CLI template and template value
- Improve `render_meraki_model` performance: the `resolved` output reuses the `raw` output when there are no `!env` tags in the model and in the rendered result
- Improve `yaml_merge`, `utils_yaml_merge`, `render_device_configs`, `render_meraki_model` and `render_model` performance: the YAML strings are decoded in parallel, `render_device_configs` renders its devices, `render_meraki_model` its networks and `render_model` its targets and target locals in parallel, on all CPUs; `render_device_configs`, `render_meraki_model`, `merge`, `yaml_decode` and `resolve_yaml_tags` convert large lists in their result (e.g. devices or networks) to Terraform values in parallel
- Add experimental `render_model` function (not covered by semantic versioning), which renders an abstract data model (e.g. a fabric) into lower-level models, one per target (e.g. an `nxos` device or a Meraki network), driven by a render spec in HCL with helper functions, targets, locals and templates

## 2.8.0

- Make the template functions `index`, `length`, `replace`, `coalesce` and `lookup` of `render_device_configs` and `render_meraki_model` work as in Terraform and OpenTofu, instead of as the go-cty stdlib functions of the same name: `index(list, value)` returns the position of the first element equal to the value (it returned the element at a position before, like `list[position]`, which remains available as an index expression), `length` also accepts strings (counting characters) and objects, `replace` replaces all matches of a regular expression if the search string is surrounded by slashes (e.g. `replace(name, "/^Ethernet([0-9])/", "eth$1")`), `coalesce` skips empty strings (e.g. `coalesce("", "b")` returns `b`, it returned `""` before) and the default of `lookup` is optional, a missing key without a default being an error. Templates using `index` with a position, `replace` with a literal search string surrounded by slashes or `coalesce` relying on empty strings need to be updated
- Remove the template functions `strlen` and `regexreplace` of `render_device_configs` and `render_meraki_model`, which Terraform and OpenTofu do not have: use `length`, which counts the characters of a string the same way, and `replace` with the pattern surrounded by slashes, e.g. `replace(name, "/(.{4})(.{4})(.{4})/", "$1.$2.$3")` instead of `regexreplace(name, "(.{4})(.{4})(.{4})", "$1.$2.$3")`
- Fix the description of the IP network template functions: like Terraform, `cidrhost`, `cidrsubnet` and `cidrsubnets` report host and subnet numbers that do not fit the prefix as errors; unlike Terraform, also negative subnet numbers and prefix extensions of `cidrsubnet`
- Check missing and null values of the `subset`, `day` and `timestamp` validators of variable schemas as Yamale (nac-validate) does: a `subset` is optional and may be null only with `allow_empty=True`, whatever its `required` and `none` keywords say (a missing `subset(..., required=False)` was accepted, and a missing `subset(..., allow_empty=True)` reported as required before), and a null value of a required `day`, `timestamp` or `subset` is an error (`'None' is not a day.`, `'subset' may not be an empty set.`)
- Report an include of a variable schema named like a built-in variable (`GLOBAL`, `DEVICES`, `DEVICE` or `ITEMS`) as an error, as nac-validate does, not only a variable of that name
- Fix the description of conditionals in templates: errors are only reported for the selected branch, while both branches are evaluated

## 2.7.0

- Add the `ITEMS` template variable to `render_device_configs`: the items of the template instances by template (e.g. `ITEMS.network`), in instance and item order, each with its `instance`, `name`, `index`, `variables` (instance and item variables deep merged, converted by the template's `variable_schema`, without template default variables) and the names of the `devices` it renders on (after instance targeting and narrowing by the item). Templates can refer to the items of other template instances where they are rendered, e.g. `[for n in ITEMS.network : n.variables.vlan_id if n.variables.name == v && contains(n.devices, DEVICE.name)]`, instead of rebuilding the items from `GLOBAL.template_instances` and re-implementing the targeting of instances and items. A user variable named `ITEMS` takes precedence, and a `variable_schema` can no longer declare a variable named `ITEMS`. Item `variables` that are a different kind of value (map, list or scalar) than the instance `variables` of the same name are now reported when the template instances are parsed, also for items not rendered on any device
- Add the `set` directive to the templates of `render_device_configs` and `render_meraki_model`: `%{ set name = expression }` binds a name to the value of an expression until the end of the enclosing `if` or `else` branch, `for` body or template, e.g. `%{ set leafs = [for d in DEVICES : d if contains(d.device_groups, "LEAF")] }`, instead of a `for` directive over a list with a single element. A `set` directive within a `for` directive is evaluated per iteration. It is available in model, file and CLI templates, configuration values and interface group configurations, and in computed variables of `render_meraki_model`. A template with a `variable_schema` may use the names of its `set` directives, while their expressions may only reference declared variables
- Render values with template directives but without interpolations in `render_device_configs` (model templates, configuration values and interface group configurations), e.g. `%{ if enabled }on%{ else }off%{ endif }`, as `render_meraki_model` does. They were returned unchanged before. Values containing a literal `%{` must now escape it as `%%{`
- Improve `render_device_configs` and `render_meraki_model` performance: templates are parsed once per provider run instead of every time they are rendered (e.g. per device and template instance item)
- Fix `render_device_configs` not finding a file template whose `file` path differs only in form from its key in `file_templates` (e.g. `./templates/t.yaml.tftpl` and `templates/t.yaml.tftpl`), although the variable schema check found it: file templates are now looked up by cleaned paths when rendering, as in `render_meraki_model`
- Explain in the error of `render_device_configs` for a file template that is not found that file templates must have the `.tftpl` extension to be loaded by modules such as nac-nxos, if its path lacks the extension

## 2.6.0

- Deep merge template variables in `render_device_configs`, with the rules of `render_meraki_model`. Map variables of `global`, device groups, devices, template instances and items are now merged recursively instead of replaced, so that e.g. a device can override a single key of a map variable (`syslog: {server: 10.2.0.1}`) and keep its other keys. A map variable no longer removes the keys of a lower level (also not an empty map): set the keys to `null` to remove them, or use a list for values that must be replaced as a whole. Lists and scalar values still replace the lower-level value, and `null` replaces any value. A variable that is a different kind of value (map, list or scalar) at different levels is now an error naming the conflicting variables. `DEVICES` and `DEVICE` contain the deep merged variables
- Add default variables (`variables` attribute of a template) to `render_device_configs`. They are deep merged below the variables the template sees otherwise and are only visible to the template itself (also when applied by a template instance), not to other templates, configuration values, interface groups, `DEVICES` or `DEVICE`
- Scope the default variables of templates in `render_meraki_model` to the template's family: the templates it is combined with by inheritance among the applied templates, i.e. its parents, the templates inheriting from it and their other parents (a template still overrides the defaults of its parents, also where the parents use them, and templates combined by a common child still see each other's defaults). Templates applied independently no longer see each other's defaults. Device templates still see the defaults of the network's templates, below their own. Template defaults are deep merged below the evaluated network and device `variables`, which are evaluated without template defaults: an expression in network or device `variables` referring to a variable that only a template defines is now an error. The rendered network and device `variables` no longer contain template defaults
- Add variable schemas (`variable_schema` attribute of a template) to `render_device_configs` and `render_meraki_model`, which declare the variables a template uses as one-line Yamale expressions, with includes for structured values. A template with a schema may only reference the variables it declares (on Meraki, also those of the templates it inherits from). Before the template is rendered, the variables it sees, with its default variables, are checked against the schema wherever it is applied: required variables and the values of the declared variables, also values only known when rendering (`!env` tags and Meraki's computed variables). String values are converted to a declared `int`, `num` or `bool` and rendered converted. The `variables` of template instances and their items must be declared by the schema of their template. The variables of all devices (on Meraki, of all templates of a network or device) are checked before templates are rendered, and every problem is reported once, with the devices it applies to. Templates without a `variable_schema` are not checked. What the renderer cannot check is skipped, as `nac validate` checks it before: the values of `day`, `timestamp` and `subset`, and regular expressions Go cannot compile (e.g. with lookarounds)
- Remove the doubled period at the end of error messages of `render_device_configs` and `render_meraki_model` (e.g. `'x' is not a int..`)
- Improve `render_device_configs` performance: the merged global and device group variables are cached by set of device groups, and only the variables that differ are converted for templates with default variables, template instances and their items. `render_meraki_model` converts only the variables that differ for templates with literal default variables

## 2.5.0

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

