# Privacy and trust boundaries

Metry observes host operations and decisions. It does not infer business rights,
tenants or sensitive-data categories, and does not execute security enforcement.
Privacy guarantees apply to the library-controlled channels below.
HTTP spans are ended before an original panic is re-raised, preventing the SDK
from adding a second raw exception. RPC stats completion evidence is copied and
sanitized before OTel; the original RPC error/event and machine status code remain
with the host. Direct host SDK writes and framework error logs are host-owned.

| Channel | Default and explicit policy | Boundary |
|---|---|---|
| GenAI message/tool/retrieval payload | Capture disabled until an explicit payload policy or raw opt-in; bounded JSON/text before and after sanitation | GenAI contract governs these channels; diagnostic policy does not replace it |
| GenAI references, labels and IDs | Declared safe labels or bounded fingerprints according to reference policy | Hashing is not anonymity; host controls original labels and artifact storage |
| GenAI metadata (operation/model/provider/server/purpose) | Declared safe values stay literal; other bounded values are fingerprinted in non-raw spans; metric labels use finite allowlists | Local scope retains originals privately; direct host attributes bypass this route |
| Executor/HTTP panic and RPC completion error text | Neutral diagnostic policy suppresses arbitrary text; explicit sanitizer or raw mode required | Original error/result/panic identity remains with caller; default does not format arbitrary objects |
| Exception message, stacktrace, trace status, slog err/panic | The same processed diagnostic result reaches every library-owned sink | Sanitation precedes fanout; exporter-side masking is not the library privacy mechanism |
| Security reason | Same diagnostic policy; suppressed by default | Action/validator/code/severity are host-supplied bounded machine metadata, not content-scanned text |
| Local Enrich span/log fields | Trusted local typed values copied into context | Host must choose safe values; local logging permission does not imply network permission |
| HTTP path, route and user-agent attributes | Upstream HTTP instrumentation behavior; these ordinary request fields do not pass through diagnostic.Policy | Host must choose safe routes/formatters and review/redact request metadata; default panic/error sanitation does not sanitize every HTTP attribute |
| Inbound baggage and GenAI scope | No imported trust by default; explicit ingress key allowlist | A typed marker or manual OTel baggage is not evidence of trusted local origin |
| GenAI WithScope defaults | Stored privately without span/log/baggage writes; each tracker applies metadata policy at emission | Local trust does not grant raw export; explicit Meta wins over defaults |
| Outbound baggage | No business keys by default; explicit egress allowlist | Trace acceptance/rejection is independent of business baggage permissions |
| Custom attributes, direct SDK calls, custom handlers/exporters | Host-owned | These can bypass all library-controlled content routes |

GenAI context propagation provides lineage only. A recorder writes its own
span even when two clients share an SDK. Sharing an exporter still exposes
both clients' spans to that exporter. `ForProvider` changes the label only.
`Detached` preserves a link, so remove the source reference entirely when
correlation is forbidden. Host enrichment requires the separate permission
returned by `Tracker.StartHostSpan` and the exact active target. Never forward
that permission as context data. The owner controls payload sanitation and
cache source protection. No sender policy can override them in `Apply`.

`diagnostic.NewPolicy` validates immutable configuration. Input strings are valid
UTF-8 and at most 65536 bytes; output is at most 4096 bytes. Positive configured
limits can lower these maxima. Oversized or invalid text is rejected before a
sanitizer receives it. Callback errors/panics and invalid output become bounded
categorical diagnostics; callback error text is never echoed. Explicit raw/custom
mode may call host Error/String formatters before string bounds can be checked;
arbitrary formatter behavior, callback runtime and callback side effects belong
to the host. The library cannot bound execution of arbitrary host code.

Security observation metadata is checked before any span/event writes. Invalid
reason input returns a bounded diagnostic before writes. A sanitizer failure
omits reason content and adds the categorical `metry.diagnostic.status=suppressed`
attribute while retaining the already made host decision. Sampling still applies, including to a child of an unsampled
remote parent; security events are not an audit delivery guarantee.

Propagation is local to a Provider/transport, never a global OTel mutation.
`propagation.NewPolicy` independently configures accepted remote trace context,
ingress baggage keys, egress baggage keys and additional reserved host keys.
Default accepted trace parents preserve normal parent-aware sampling. Explicit
trace rejection does not erase a pre-existing trusted local parent. Detached
trace continuation remains governed by its explicit resume contract.

Trusted local enrichment wins over allowed inbound values. Remote collisions with
`msg`, `time`, `level`, `source`, `trace_id`, `span_id` and configured reserved keys
are rejected.

ContextHandler suppresses imported keys matching local record or WithAttrs
fields at the same JSON path. Names are compared as decoded from JSON, with
one replacement character per malformed UTF-8 byte. Anonymous groups inline
recursively. Named groups
reserve their own name in the parent. WithGroup moves injection to the child
object unless the name already belongs to a bound field or a built-in root key
(including optional source). ContextHandler adds nothing under a reused name,
including trace correlation. Even a different remote leaf could cause JSONHandler
to emit a second object hiding the first. Explicit `trace_id` and `span_id`
fields take precedence over automatic correlation. Avoid reusing names for local
fields, as host fields themselves can still produce duplicates.

An inline `*slog.Source` reserves its non-empty JSON fields from a snapshot.
LogValuers inspected for collisions are resolved once, at binding for WithAttrs
and at logging for record attributes. An error returned by an anonymous
LogValuer is indistinguishable from a panic reported by Resolve. In either
case imported fields are withheld on the affected path and below it. This
rule concerns attribution only. Custom handlers or ReplaceAttr transformations
can change the output path after this check.

Plain manual OTel baggage and its type markers cannot create provenance. Local Enrich
is not content sanitation and should receive host-approved values.

Allowlisted ordinary W3C members without `metry.attr.type` are admitted as
strings. An explicitly supplied invalid/empty marker is rejected; an allowlist
is still required. `Enrich` takes raw UTF-8 values: spaces, Unicode, commas and
literal percent escapes survive local spans/logs and permitted wire roundtrips.
Keys remain W3C tokens; invalid keys and invalid UTF-8 values are skipped.

Visible baggage and egress select a lexicographically sorted key prefix after
last-wins deduplication, stopping at the first member that would exceed 64 members
or 8192 encoded bytes (commas and properties included). These are the pinned OTel
v1.48.0 bounds. The SDK/transport may serialize the selected members in any order.
The trusted private ledger keeps omitted values for local spans/logs and later
allowlisted egress. A recording span receives one `metry.baggage.dropped` event
per affected call with only a channel and dropped count; diagnostics contain no
keys, values or SDK error text. With no recording span no event is emitted.
Extraction reports on the original recording span, if present; it never mutates
a remote span. Library-owned overflow does not delegate retention to an unordered
SDK partial result.

Provider SDK composition exposes a wrapped propagator. Map, HTTP and gRPC paths
apply the same local ingress/egress policy. Custom propagator declared Fields are
used coherently for both directions; injection clears only those declared fields
in a reused carrier. A nil carrier/base is a no-op and nil extraction retains the
input context. Custom callbacks deliberately writing other data, mutating globals,
or direct host SDK/exporter writes remain outside this wrapper's guarantee.

There is no authentication, authorization, token cryptography, moderation,
validator execution, durable audit store or framework-specific policy engine.

Host-owned usage/outcome/evaluation mapping and portable consumer gates: [integration mapping](genai/INTEGRATION_MAPPING.md).

## HTTP query boundary

HTTPHandler gives the application its complete URL, original RequestURI, form
state and instrumented body and context. Only the instrumentation view omits
the query, even for an empty trailing question mark. WithHTTPSpanNameFormatter
now receives a separate view on both initial and post-routing calls. Use
operation, method and Pattern. The post-routing call preserves PathValue
for matched wildcards. Treat path values as application data. RequestURI ends before the question mark,
RawQuery and ForceQuery are cleared, and the formatter has no body, replay
function or parsed forms. Do not depend on formatter mutations reaching next.
The wrapper never stores the original request in the formatter context.

This guarantee covers automatic query collection. Review paths, patterns,
headers, application context values, custom log fields, explicit diagnostics
and other middleware independently. Direct otelhttp.NewHandler users must
protect their own boundary. Test each final receiver with GET
`/start?q=AUDIT_MARKER` under sampling. Require the value in next, a server
span with the expected parent, and nonempty request metrics. Reject url.query
and the marker in names, attributes, events, links, status, logs and metrics
after decoding the final payload. Repeat with the production formatter and
routing, including error paths. Empty output proves nothing.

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

## Two local receivers

[The synthetic invoice example](examples/genai_recorder/main.go) narrows one
branch of a shared recorder. [The FromSDK experiment](examples/genai_recorder/receivers_test.go)
uses synchronous SDK processors on the same completed observation. An internal
receiver sees the host-formatted name, resource, scope, custom attributes, event
and event detail, link attributes and status text. The second receiver builds a
new value using only a fixed operation category and an error flag. The filter
receives only the flag. A second internal snapshot verifies that projection
does not change the original. The test also changes the projection after delivery.

| Synthetic case | Internal spans | Restricted receipts | Private fields in restricted copy |
|---|---:|---:|---:|
| Allowed | 1 | 1 | 0 |
| Filter error | 1 | 0 | 0 |
| Filter panic | 1 | 0 | 0 |
| NeverSample | 0 | 0 | 0 |

The explicit projection preserves a useful classification on success and
fails closed on refusal. Sampling drops the entire observation before either
receiver. Keep this as an example. No deployment with two actual recipients
has requested a platform integration. The test measures local copies only.
