# Supported GenAI semantics

Metry implements a checked subset of the OpenTelemetry GenAI Development registry
v0.1.0 pinned to [d0e74ba6c48bcc4ded473b1828a8212f06b23753](https://github.com/open-telemetry/semantic-conventions-genai/tree/d0e74ba6c48bcc4ded473b1828a8212f06b23753).
The GenAI schema is `https://opentelemetry.io/schemas/semconv-genai-dev/0.1.0-dev`;
its standard semantic-conventions dependency is v1.45.0. Development definitions
can change. This pin describes the supported exported subset, not all agent
frameworks or every upstream instrument.

Schema/Contract identity is `metry.genai.semconv.0.1.0.v1`. GenAI tracer and
meter scope are `metry/genai`, version `semconv-genai-0.1.0+metry-v1`, with the
pinned GenAI schema URL. Resource schema URL remains independently host-owned.
Vendored fixture sources, license and hashes support offline export-oracle tests.
Host SDK attributes and arbitrary exporter transformations are outside this contract.

## Boundaries

| Observation | Canonical name | Kind | Meaning |
|---|---|---|---|
| Real model interval | operation + protected request model, when present | CLIENT remote; INTERNAL local | Explicit `ExecutionLocality`; never inferred from provider |
| Completed model/stream | same | INTERNAL | `metry.observation.kind=completed`; timestamps are recording time |
| Tool interval | `execute_tool` + protected tool name | INTERNAL | Single host tool call |
| Retrieval interval | `retrieval` + protected source, when present | CLIENT remote; INTERNAL local | Local naming with protected source is a metry extension |
| Agent interval | `invoke_agent` + protected name | CLIENT remote; INTERNAL local | Remote hosted or local agent invocation |
| Workflow interval | `invoke_workflow` + protected name | INTERNAL | Application-owned workflow interval |
| Ready evaluation | `evaluation` | INTERNAL linked root | Completed-result extension; event is `gen_ai.evaluation.result` |
| Feedback/async | protected extension observation name | INTERNAL | No inference, execution-store or export guarantee |

The pin deprecates `gen_ai.retrieval.client`. Metry retains CLIENT as
an explicit locality decision for its remote retrieval boundary. Applications
instrumenting database clients should use the relevant database conventions.

The `evaluation` operation value and linked completed root are explicit metry
extensions permitted by the registry's open operation vocabulary; the result event
and its score/name/explanation fields use upstream definitions.

Logical/operation/attempt identity changes resource accounting, never locality
or span kind. Logical summaries do not add model duration, usage or cost; actual
attempts account their own known final facts once. Invocation spans never aggregate
child token usage or model durations. Host code owns scheduling, retries, tool
execution, retrieval, grading, handoffs, checkpoint state and delivery.

## Controlled fields

U means the pinned GenAI registry; S means its standard dependency; E means an
explicit metry extension. Types describe OTel attribute values. Structured fields use native OTLP arrays and key-value lists.

| Controlled keys | Type | Classification and scope |
|---|---|---|
| `gen_ai.provider.name`, `gen_ai.operation.name`, `gen_ai.request.model`, `gen_ai.response.model` | string | U; explicit provider/request/observed-response facts |
| `server.address`, `server.port`, `error.type` | string, int, string | S; bounded endpoint and error taxonomy |
| `exception.type`, `exception.message`, `exception.stacktrace` | string | S exception event; diagnostic privacy applies |
| `gen_ai.usage.input_tokens`, `output_tokens`, `cache_write.input_tokens`, `cache_read.input_tokens`, `reasoning.output_tokens` | int | U; inclusive totals and optional components; known zero preserved |
| `gen_ai.system_instructions`, `gen_ai.input.messages`, `gen_ai.output.messages` | Slice | U; schema-valid arrays after whole-element truncation |
| `gen_ai.request.stream` | boolean | U, true only for explicitly streaming inference, including aborted streams |
| `gen_ai.tool.name`, `gen_ai.tool.call.id` | string | U, protected finite machine name and span-only reference only when a call ID was supplied |
| `gen_ai.tool.call.arguments`, `gen_ai.tool.call.result` | Map | U object schemas. Only successful executions emit results. E `metry.value` wraps non-object values |
| `metry.gen_ai.tool.error` | bool | E outcome auxiliary field |
| `gen_ai.evaluation.name`, `score.value`, `score.label`, `explanation` | string, double, string, string | U ready-result vocabulary; no universal score range |
| `gen_ai.data_source.id`, `gen_ai.retrieval.query.text`, `gen_ai.retrieval.top_k`, `gen_ai.retrieval.documents` | string, string, int, Slice | U; references protected, query opt-in, optional provenance |
| `metry.gen_ai.retrieval.name` | string | E optional caller label; never replaces canonical span name |
| `metry.gen_ai.retrieval.returned_documents` | int | E host returned count; no inferred correspondence with provenance list |
| document object `id`, `score`; `metry.document.version`, `metry.document.digest` | string, double; string, string | U id/score; E opaque version/digest properties |
| `gen_ai.agent.name`, `gen_ai.agent.version`, `gen_ai.agent.id`, `gen_ai.conversation.id` | string | U; agent.id only stable hosted resource identity, conversation existing caller identity |
| `metry.gen_ai.agent.id`, `metry.gen_ai.workflow.id`, `metry.gen_ai.workflow.version` | string | E local agent/workflow references |
| `metry.gen_ai.execution.locality`, `metry.gen_ai.invocation.kind`, `metry.gen_ai.operation.status` | string | E fixed locality, invocation-kind and outcome enums |
| `metry.gen_ai.operation.purpose`, `metry.gen_ai.usage.cost`, `metry.gen_ai.cost.currency` | string, double, string | E host purpose/cost/currency; no pricing calculation |
| `metry.gen_ai.usage.audio_seconds`, `image_count`, `video.seconds`, `video.frames` | double, int, double, int | E observed media usage, separate from token components |
| `metry.gen_ai.sampling.keep`, `metry.gen_ai.cache.hit`, `metry.gen_ai.embedding.model` | bool, bool, string | E sampling hint/cache/auxiliary embedding metadata |
| `metry.gen_ai.measurement.<field>.source`, `.unit` | string | E explicit provenance/unit; fields input_tokens/output_tokens/cache_write_input_tokens/cache_read_input_tokens/reasoning_output_tokens/cost/audio_seconds/image_count/video_seconds/video_frames |
| `metry.gen_ai.stream.calculation` | string | E fixed formula identity for derived streaming metrics |
| `metry.gen_ai.token.component`, `metry.usage.source` | string | E component enum and measured/provider/estimated metric provenance |
| `metry.usage.mapping`, `metry.usage.price_reference` | string | E inclusive mapping and external price reference |
| `metry.causal.run_id`, `parent_run_id`, `operation_id`, `step_id`, `attempt_id`, `kind`, `prompt_identity`, `predecessor` | string | E caller-owned span-only causal identity/evidence |
| `metry.observation.kind`, `metry.dimension.overflow` | string, bool | E completed observation and cardinality overflow evidence |
| `metry.evaluation.status`, `observation_id`, `experiment_id`, `dataset_reference`, `case_id`, `trial_id`, `target_reference`, `grader_reference`, `artifact_reference` | string | E result identity, optional complete experiment tuple and independent target/grader provenance; no dataset/artifact retrieval or grader execution |
| `metry.diagnostic.field`, `metry.diagnostic.rule` | string | E bounded rejected-observation diagnostic |
| `metry.gen_ai.payload.<channel>.truncated`, `metry.gen_ai.retrieval.documents.truncated` | bool | E separate truncation evidence for array channels |

Abbreviated suffix lists in this table retain the first key's namespace. The
executable `Schema().Fields()` catalogue supplies exact names/types and required
contract declarations. `Schema().Events()` covers standard `exception`, upstream
`gen_ai.evaluation.result` and extension `metry.observation.rejected` event fields.

## Instruments

| Name | Instrument / unit | Classification and accounting |
|---|---|---|
| `gen_ai.client.inference.operation.input_tokens` / `output_tokens` | Int64Histogram / `{token}` | U final inclusive totals, known value or failure placeholder |
| `metry.gen_ai.client.token.component.usage` | Int64Histogram / `{token}` | E optional components; never sum into totals |
| `gen_ai.client.inference.duration` | Float64Histogram / `s` | U actual remote chat, generate_content and text_completion only |
| `gen_ai.client.embeddings.duration` | Float64Histogram / `s` | U remote embeddings interval |
| `gen_ai.client.embeddings.operation.input_tokens` | Int64Histogram / `{token}` | U embeddings input only, same failure rule |
| `metry.gen_ai.operation.duration` | Float64Histogram / `s` | E local, completed and unclassified model observations |
| `gen_ai.execute_tool.duration` | Float64Histogram / `s` | U single tool interval; canonical tool/status/error dimensions |
| `gen_ai.invoke_agent.duration` | Float64Histogram / `s` | U local agent and invoke_workflow |
| `gen_ai.client.invoke_agent.duration` | Float64Histogram / `s` | U remote agent only |
| `metry.gen_ai.cost` | Float64Counter / currency dimension | E explicit host cost, no cross-currency sums |
| `metry.gen_ai.client.ttft` | Float64Histogram / `s` | E first-token observation, not upstream first-chunk |
| `metry.gen_ai.client.derived.output_tokens_per_second` | Float64Histogram / `{token}/s` | E output_tokens/(total−TTFT) |
| `metry.gen_ai.client.derived.mean_output_token_interval` | Float64Histogram / `s` | E (total−TTFT)/(output_tokens−1), requires >1 output token |
| `metry.gen_ai.client.video.seconds` / `video.frames` | Float64Histogram / `s`; Int64Histogram / `{frame}` | E host video usage |

### Metric dimensions

The base model set **B** contains required `gen_ai.provider.name`,
`gen_ai.operation.name` and optional `gen_ai.request.model`,
`gen_ai.response.model`, `server.address`, `server.port`. Optional dimensions are
emitted only when those facts exist. Server address requires a known positive port. All string dimensions use finite allowlists;
unlisted values become `unknown`, unlisted integer ports become 0. Provider
absence uses explicit bounded `unknown`, not inferred backend identity.

| Instruments | Normal dimension keys | Dimensions retained on overflow |
|---|---|---|
| Input/output token histograms | B + source if known + error.type on failure | source if known + error.type on failure |
| Token component histogram | B + `metry.usage.source` + `metry.gen_ai.token.component` | source + component |
| Remote and local/completed duration histograms | B + `metry.gen_ai.operation.status` + optional `error.type` | status and error.type on failure |
| Tool duration histogram | `gen_ai.tool.name` + `metry.gen_ai.operation.status` + optional `error.type` | status and error.type on failure |
| Invocation duration histogram | `metry.gen_ai.invocation.kind` + `metry.gen_ai.execution.locality` + `metry.gen_ai.operation.status` + operation, agent, provider when present and error on failure | fixed enums, operation and error class |
| Cost counter | B + `metry.gen_ai.operation.purpose` + `metry.gen_ai.cost.currency` + `metry.usage.source` | currency + source |
| TTFT histogram | B | none |
| Derived output-token rate / mean interval histograms | B + `metry.usage.source` + `metry.gen_ai.stream.calculation` | source + calculation |
| Video seconds / frames histograms | B + `metry.usage.source` | source |

Every overflow row also emits `metry.dimension.overflow=true` and uses bounded placeholders
for required names (unknown provider, agent or tool, embeddings operation
for embeddings and unknown for grouped inference). This keeps bounded semantics such as known provenance, currency,
component and outcome distinct instead of merging them into misleading totals.
Allowlist agent names only for safe machine labels. Workflow and agent share
`gen_ai.agent.name`. Remote agents use explicit provider, recorder, scope,
then the open-vocabulary extension `unknown`, in that order. Normal series and reserved overflow combinations
share the configured per-instrument budget.

Calculation values are `output_tokens_over_generation_window` and
`generation_window_over_output_token_intervals`, respectively. Component values
are `input_cache_write`, `input_cache_read`, `output_reasoning`; provenance values
are `measured`, `provider_reported`, `estimated`. Sources represent the producer's
actual evidence, not confidence inferred by metry.

Derived streaming instruments require known output tokens and a positive window;
they carry output-token provenance and calculation identity. They cannot show
actual gaps, stalls or first output chunk. Invocation metrics contain no IDs, versions, conversations or document references. All other metric
labels use finite profile allowlists and per-instrument series budgets; cost
currency is explicit. No references/IDs become metric labels.

## Content and privacy

`ContentPart.Content` serializes `content`; `ContentPart.Response` serializes
`response`; tool responses use type `tool_call_response`. The obsolete message
finish-reason field is removed. Recognized text/tool vocabulary has independent
checks because upstream GenericPart permits extension objects. Message parts with reserved types file, uri, blob, server_tool_call
and server_tool_call_response require fields absent from ContentPart. They are
rejected before and after policy. Generic media references use the metry
image, image_url, audio and video labels. A tool_call_response requires a
response. The upstream instruction schema only reserves text. Metry also
checks the tool vocabulary on instructions. Metry
bounds and sanitizes references and never fetches media.

Array channels retain complete top-level elements and emit separate truncation
markers. Tool maps retain whole fields in truncation envelopes. Hashing sees numeric lexemes before conversion. Default reference protection applies
when content capture is disabled, including retrieval provenance and invocation
IDs. `Contract.RawEnabled()` describes content capture permission; `Contract.ReferenceRawEnabled()` reports reference raw
permission independently. Raw or custom callbacks do not certify anonymity.
See [CONTRACT.md](CONTRACT.md), [MIGRATION.md](MIGRATION.md) and root [PRIVACY.md](../PRIVACY.md).

Host-owned usage/outcome/evaluation mapping and portable consumer gates: [integration mapping](INTEGRATION_MAPPING.md).

## Histogram rules

The Development subset uses the pinned [metric definitions](testdata/semconv/model/gen-ai/metrics.yaml)
and [token rules](testdata/semconv/model/gen-ai/token-metrics.yaml).
For failed inference or embeddings each applicable missing total produces
one histogram zero with error.type and no source. Known zero has provenance.
Successful absent totals stay absent. Completed and local calls with a known
operation report token facts separately from interval duration. Custom names
never imply inference. A logical summary adds no resource observations.
The application supplies billable counts where the provider distinguishes them.

Both inference histograms follow the recommended powers of four from 1 to
67,108,864 inclusive. The [embeddings reference](testdata/semconv/docs/gen-ai/client-embeddings.md) specifies the same bounds. Local
invocations use the upstream list from 0.1 through 86,400 seconds in
[the metric reference](testdata/semconv/docs/gen-ai/gen-ai-metrics.md).
[Inference](testdata/semconv/docs/gen-ai/client-inference.md), embeddings,
[client agent](testdata/semconv/docs/gen-ai/client-invoke-agent.md) and
[tool execution](testdata/semconv/docs/gen-ai/execute-tool.md) durations
use the recommended 14 doubling bounds from 0.01 to 81.92 seconds. The
observed duration extension uses the same bounds by local choice. The SDK owner may override aggregation with Views.

Error classes follow [OUTCOMES](OUTCOMES.md) and the configured finite profile.
Reserve 3 + 4E overflow series for token totals where E includes the unknown
fallback. Reserve 2 + E for duration and twice that for local invocation.
The budget must exceed the reserve. Use a smaller error allowlist with small budgets.

For live model, invocation and tool intervals, Finish and Close use a common
end timestamp for the span and histogram. The duration excludes time spent
recording the metric. Completed observations retain their supplied duration.
