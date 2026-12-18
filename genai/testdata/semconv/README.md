# Selected upstream fixtures

The files from tag v0.1.0 under `model/`, `docs/` and `LICENSE` are unmodified copies from
[OpenTelemetry GenAI semantic conventions, commit d0e74ba6c48bcc4ded473b1828a8212f06b23753](https://github.com/open-telemetry/semantic-conventions-genai/tree/d0e74ba6c48bcc4ded473b1828a8212f06b23753).
`PIN.json` records each SHA-256 digest, the Development schema URL and the
independent standard semantic conventions dependency. No network access is
required by these tests.

`pinned_oracle_test.go` validates actual SDK exports against literal names,
kinds, key types, instrument units and these JSON schemas. Recognized text,
tool-call and tool-response parts also use the corresponding `$defs` branch:
GenericPart excludes the reserved types listed by each schema. The branch
checks independently verify the required fields of known parts.
Mutation fixtures cover names, kinds, keys, attribute types, metric units and
aggregation types, as well as malformed JSON structures. The tests do not use
metry Profile declarations as their upstream oracle.

Tool attributes use typed objects. The upstream schemas allow additional
properties. Metry uses `metry.value` for non-object input and sanitized scalars.

The schema validator is the test-only
[`github.com/santhosh-tekuri/jsonschema/v6` v6.0.3](https://github.com/santhosh-tekuri/jsonschema/tree/v6.0.3).
