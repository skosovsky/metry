# Effective instrumentation contract

`NewContract(options...)` validates the same recorder configuration as
`NewTrackerFromProvider` without registering SDK instruments. `Tracker.Contract()`
returns the settings actually installed in that tracker. The zero contract is
invalid. The schema identity is `metry.genai.semconv.0.1.0.v1`.

`RawEnabled()` reports permitted raw content capture. `ReferenceRawEnabled()`
reports raw reference permission independently, including when content capture is
disabled. The contract exposes detached runtime settings through `Profile()` and the immutable fixed descriptor through `Schema()`. Fields and boundaries cannot configure the schema. `Enumerations()` resolves local error classes. It contains no
payloads, sanitizer callbacks or credentials. `PayloadChannels()` resolves each
channel's output byte limit and declares fixed input byte, depth and entry bounds.
Structured channels use `PayloadByteLimit()`; evaluation reasoning uses `EventTextByteLimit()`,
whether it is carried by a span attribute or a declared event. Text channels use
UTF-8 wire strings. Defaults are 65536 payload bytes and 4096 event text bytes. Explicit
payload budgets must range from the minimum `{"truncated":true}` envelope through
1048576 bytes; explicit event text budgets must range from 1 through 1048576 bytes.

`CheckConformance(contract, declarations, fixtures...)` rejects invalid composition
before executing fixtures. Fixtures derive `PayloadEvidence{Attribute, Value}`
from actual controlled exports. Controlled text on events additionally belongs in
`ObservedEvent.Payloads`. Every observed controlled field requires one named
payload witness; duplicates, missing witnesses, incompatible channels and values
above the effective output budget fail. JSON shape, enum, unit, ownership,
cardinality and accounting checks remain independent of the byte checks.

Expected scenario facts stay separate from exported observations. Counter sums
cannot prove write counts: fixtures need independent write witnesses when those
counts matter. Report diagnostics contain categorical results rather than raw
values or fixture error messages. A passing report establishes conformance of the
covered composition and scenarios; it does not certify arbitrary host exporters
or prove absence of PII in all host telemetry.

JSON numbers retain their original spelling until the policy runs. Numeric OTLP fields discard lexical formatting.
Upstream array channels retain a complete-element prefix with separate truncation
metadata. Tool maps may use an envelope, which counts toward depth/node
bounds; retained numeric values are never rounded. Custom policies
receive the original `RawMessage` bytes after bounded input validation; their own
transformations remain host responsibility, while metry bounds their output before
encoding.

Hash policy canonicalizes object ordering and JSON whitespace, then fingerprints
numeric lexemes without converting them to floating point. Adjacent integers above
2^53 remain distinguishable. Equivalent spellings such as `1`, `1.0` and `1e0` may
have different fingerprints; fingerprints are not a proof against hash collisions
or anonymity. Redaction intentionally replaces values rather than retaining them.

Metric assertions take `metrytest.MetricSelector`.
Use the complete exported instrumentation scope to select a known scope;
version, schema URL and attributes also participate in exact scope matching. A nil
scope requires one unique name across all scopes. Typed helpers verify aggregation;
duplicate candidates fail before conversion. Attribute helpers likewise require
exact OTel types, including when expected values are zero, false or empty.

Channel `BudgetSetting` names are `payload_byte_limit` and `event_text_byte_limit`,
matching `WithPayloadByteLimit` and `WithEventTextByteLimit`. These declaration
names do not change the fixed schema or exported telemetry names.

Host-owned usage/outcome/evaluation mapping and portable consumer gates: [integration mapping](INTEGRATION_MAPPING.md).

## GenAI v0.1.0 Development

The upstream subset and metry extensions are enumerated in [SEMANTICS](SEMANTICS.md).
Use one profile per binary. Only remote inference (chat, generate_content,
text_completion) and embeddings intervals enter their respective client durations.
Completed, local and custom durations use the observation extension.
Only failed inference or embeddings may supply a missing histogram value as zero
without a source. Known zero has a source. No placeholder changes Usage or billing.
Each failure retains the bounded error class even during series overflow.

PayloadEvidence carries OTel values. Messages, instructions and documents use
Slice, tool objects use Map. Text remains string. Measure each structured field
in UTF-8 bytes of its compact Go encoding/json representation, including delimiters
and escaping. Enforce the payload limit after numeric conversion too. Validate
input and policy output before truncation (1 MiB, 4096 nodes, depth 32).
Retain complete array elements. Reject duplicate object keys, unpaired surrogate escapes, null, malformed UTF-8 and numbers outside
signed int64 or round-trip decimal binary64 representation with a fixed
categorical error, without payload fragments or string fallback. Integral
values must fit int64. Numeric spelling is available to hashing before conversion.

For structured exports use `attribute.Value` from the actual SDK observation.
A non-object tool value (including plain text and whole-object fingerprints)
is carried in the extension property `metry.value` of the upstream object.
A numeric token is limited to 512 bytes with absolute exponent at most 1024.
Exceeding a conversion bound rejects the payload. Model validation returns
`ErrInvalidObservation`. Tool rejection omits that field and adds one
`metry.observation.rejected` event per rejected side, with only fixed field
and rule codes. No rejected content enters the diagnostic. Input, sanitized
output and truncation envelopes each respect the node and depth bounds.
Event text has its own byte limit. The diagnostic for structured conversion
is under 160 bytes, independent of input length.

Duration checks require positive evidence for the interval. Project
`metry.gen_ai.execution.locality` or the completed marker from the actual
span into Fields and Enums. Client model durations require remote locality
and a provider field. Local and completed observations use only the extension.
A remote agent also needs the provider field. Choose the instrument by locality.
Each enum witness must match an observed field. Structured member names are
case-sensitive. JSON decoding into a Go struct alone cannot prove key identity.

Project every measured field, its source and unit together with Usage. Supply
the corresponding enum witnesses. A listed series count requires independent
write evidence and cannot exceed the write count. Retrieval scores use
Float64 even for whole numbers. These checks apply to isolated fixtures.

The metric error allowlist normalizes metric dimensions only. Span error
classes use the standard vocabulary plus explicit WithAllowedToolErrorClasses
extensions. Contract.Enumerations returns this vocabulary as a detached copy.

For model evidence project the exported operation verbatim. The checker
recognizes protected standard names using the effective operation dimension.
Custom intervals, including remote ones, own only the extension duration.
A model carrying causal kind logical can still describe usage on its span,
but owns no measurement, including failure placeholders. Project it as model
or as logical with that causal marker. An invocation owns its own duration,
even when it groups logical work. Its kind must agree with its boundary.
An error class contradicts an explicitly successful or unset outcome.

Each projected span boundary needs at least one observed span. A zero-valued
AccountingEvidence cannot serve as proof. Use the metric reader separately
when tracing is disabled. An observed error.type is failure evidence even if
the optional status extension is absent. For structured JSON the OTLP numeric
type for every integral value is Int64. Retrieval score is a separate Float64
field. Protected operation dimensions must not allow a custom literal equal
to the fingerprint of a hidden standard model operation. Remove the conflicting
literal or explicitly permit both names before creating the recorder.

For inference set OperationResult.Streaming on known streaming responses,
including cancellations before the first token. Both this pointer and
RecordStreamingCompletion identify a streaming request. Only these explicit
facts set gen_ai.request.stream=true. An empty tool CallID means the
provider supplied no identifier. Extra attributes cannot set either field.

For inference, project the stream field whenever claiming TTFT or derived
streaming measurements. Per span there is at most one write to each of these
instruments. Derived rates require first-token evidence and output usage.
Mean interval additionally requires more than one output token. Tool payload
fields belong to the tool boundary, retrieval fields to retrieval, and model
messages to model observations. Model errors use the model outcome vocabulary.

Project locality for every invocation. A hosted agent ID requires remote
locality, a local agent ID requires local locality, and workflow identifiers
belong only to a local workflow. Never translate one of these IDs into another.

Only a model span may carry Usage and its provenance, including quantities
with no dedicated metric. Tool accounting means tool interval only. Do not
copy model usage onto an execute_tool, retrieval, evaluation or invocation
span. Metric dimensions and event-only fields are not span evidence.

## Request-local GenAI capture

Use `genai.WithoutPayloads(ctx)` to suppress bodies, including the retrieval
document list. Independently use `genai.WithoutRawReferences(ctx)` to protect GenAI
application IDs, labels and names on spans. OTel trace IDs, span IDs and links
are unaffected. The tool sanitizer receives a protected CallID in this mode. Linked feedback
protects WithLinkedPurpose before sampling. Combine both for sensitive requests. The latter
does not inspect identifiers embedded in free text or message bodies.
Safe declared labels remain literal. On raw trackers, restricting references
keeps the standard inference and embeddings operation names literal, even
with an empty operation dimension. These identify the client instrument.
Other undeclared operation names are fingerprinted. Hashing preserves equality, not anonymity.

| Tracker | Local restriction | Messages, instructions, tool arguments/results, query, reasoning, feedback | Retrieval documents | Span references and labels |
|---|---|---|---|---|
| Off | none or references | absent | protected metadata | protected |
| Off | bodies or both | absent | absent | protected |
| Sanitizing policy | none or references | sanitized | protected metadata | protected |
| Sanitizing policy | bodies or both | absent, zero sanitizer calls | absent | protected |
| Raw policy | none | raw if enabled | raw references | raw |
| Raw policy | bodies | absent | absent | raw |
| Raw policy | references | unchanged | protected metadata | protected |
| Raw policy | both | absent | absent | protected |

Body permission also requires recording enabled. Without a local restriction,
document references follow the configured reference policy even with body
capture off. Counts, timing, outcome, scores and usage remain observable.
Fact validation and bounds on retrieval, feedback and evaluation still apply.
Disabled model and tool bodies skip body validation and sanitation. Errors supplied to an error classifier and
host attributes are application inputs, never a safe channel for a body.
For opaque BYOT inputs, `RecordModelInteraction` rejects a local body ban
before invoking either parser. Extract facts in the application and pass them
to `RecordOperation` or `RecordInteraction` instead. No automatic retry.

Restrictions are additive local context values, absent from baggage, async
tokens and trace snapshots. Apply them again on a restored context and on
each independent async result, feedback or evaluation. Live handles and host
span grants freeze the start policy. Starting a child cannot restrict a grant
already issued to its parent. `Tracker.Contract()` describes the original
configuration. No local operation can grant capture on a disabled tracker.
Host-provided attributes, formatters, loggers, SDK processors and direct SDK
calls can still expose data. Protect them separately.

## Evaluation names and delivery

`Profile.EvaluationNames` is a list of up to 128 additional public
`EvaluationMetric` names, each matching `^[a-z][a-z0-9_]{0,79}$`.
Duplicates and redeclaring the four built-ins (faithfulness, answer_relevance,
context_precision, hallucination_index) are errors. WithProfile snapshots
the list. Profile.Validate, NewContract and tracker construction reject
invalid lists before instrument creation. Contract.EvaluationNames returns
a detached copy of the additions in declaration order. No evaluation name
is a metric dimension. In both root attributes and the result event,
built-ins and declared names are literal. Other names follow the reference
policy (fingerprinted by default). Listing a name grants no access to
reasoning, other fields or raw mode. Only declare public constants.

[GenAI v0.1.0](testdata/semconv/model/gen-ai/events.yaml) recommends parenting
the event to the evaluated operation when possible or using
`gen_ai.response.id` when the span ID is unavailable. Delayed evaluations
here are a deliberate deviation. Each Record starts a separate root with
the event and at most one Link to a valid target, including an unsampled one.
The target remains unchanged. A Link supplies neither parentage nor a
response ID. This API has no response ID field and never invents one.
ObservationID belongs to the host. Replays may create multiple spans or
none. Record provides no delivery receipt, deduplication, storage or upsert.
