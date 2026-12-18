# Host observation mapping

This contract is demonstrated by the runnable `examples/observation_mapping`.
The host retains its request, response, stream and assessment types. Mapping is
explicit; metry observes completed facts and does not run or reconcile execution.
`OperationHandle.Finish` now accepts optional host attributes. No automatic cross-producer conversion occurs.

## Model outcomes

`host.model.provider_outcome` is a host-owned string attribute with the finite
values `completed`, `refusal`, `incomplete`, `failed`, `cancelled`, `deadline`,
`unknown`. `host.model.domain_success` is an optional host-owned boolean; false
is known failure, absence is unknown. Neither is a metric dimension.

| Host state | Error evidence | Operation status | error.type | Provider fact |
|---|---|---|---|---|
| completed | absent | ok | absent | completed |
| refusal / incomplete | absent | ok | absent | refusal / incomplete |
| failed | any | error | unknown or observed class | failed |
| cancelled | any | error | cancelled | cancelled |
| deadline | any | error | deadline_exceeded | deadline |
| unknown | absent | unset | absent | unknown |
| completed / refusal / incomplete / unknown | present | error | bounded class | original state |
| unsupported state | any | reject before recording | none | none |

Operation success means the invocation returned successfully, not that its answer
satisfied the domain. Refusal and incomplete remain observable with successful
transport. Result+error preserves response, known usage and provider fact. Error
classification uses `errors.Is` for cancellation/deadline, otherwise `unknown`;
raw errors are never attributes. Mapping returns telemetry separately from the
business result and original error.

Completed observations pass these attributes to `RecordOperation`. Live handles
pass them to `Finish(result, attrs...)`. Its mutex commits host attributes together
with the accepted terminal result after all result validation. Invalid, repeated
or losing concurrent callers do not write terminal metadata. Host fields remain
outside the controlled payload policy: the host must sanitize arbitrary fields
before passing them, and must avoid metry-owned keys. The example permits only
the finite provider enum and an optional boolean, never arbitrary metadata.

## Usage and terminal ownership

| Host evidence | Mapping / rejection | Export |
|---|---|---|
| no measurement | zero `Measurement` | no measured usage. Failed inference and embeddings emit applicable histogram zeros without provenance |
| known zero | `Observe(0, unit, source)` | typed zero, one observation |
| partial result | retain only present measurements | no inferred missing total |
| inclusive input/output | validate unit/source | token totals |
| cache/reasoning component | retain separately | components, never added to totals |
| caller cost | explicit currency/source | cost counter, no pricing lookup |
| cumulative stream updates | validate, never add | no intermediate accounting |
| complete ordered delta sequence | UsageFold adds with checked int arithmetic | final usage only |
| delta duplicate/gap/out-of-order/mixed mode | reject normalization | no fabricated total |
| absent terminal usage | absence, even after partial updates | no inferred accounting |

Use one single-owner `NewUsageFold(mode, unit, source)` per integer
sequence. Choose `UsageDelta` or `UsageCumulative`, tokens/images/frames,
and measured, provider-reported or estimated source. Construct before use. Do not copy after starting or call concurrently.
The fold needs no SDK, input buffer or worker.
The host reads its iterator, translates types, validates snapshots on the
handle, owns cancellation and passes only numeric updates to the fold.

* Open: Push(sequence, mode, measurement, final) requires a present
  nonnegative measurement and contiguous uint64 numbers starting at 1.
  Identity is fixed. Add deltas or replace a nondecreasing snapshot
  (equal values with distinct numbers are valid). Reject int overflow
  and a sequence requiring a successor beyond MaxUint64.
* Pending: a final marker still exposes no result. Any further update
  invalidates the sequence. Only the host can confirm clean EOF with End.
* Failed: invalid input or End without a final marker permanently rejects
  the sequence with ErrInvalidObservation. No partial result is available.
* Done: End returns one present measurement, including a known zero.
  Further calls return ErrFinalized. The helper never records anything.

On iterator error or cancellation discard the fold without confirming
EOF. Finish the handle once without inferred totals, retaining an
independently reported price and first-token evidence when available.
Only the host processes messages or decides whether the input is complete.

One physical model attempt has one accounting owner and one `OperationHandle`.
The host rejects multiple owners before starting a recording. Logical operation
and step IDs are distinct from attempt IDs. Logical summaries use
`IdentityLogical`; workflow step observations are not model accounting owners.
Separate real attempts, including failed attempts, retain their own known costs.
Do not combine `RecordOperation`, `RecordStreamingCompletion` and `Finish` for
one boundary. `Finish` commits once; an invalid result can be corrected and a
concurrent/repeated successful terminal is rejected with `ErrFinalized`.
Returning a route handler does not finish a stream. The host explicitly accepts
its terminal event; cancellation alone does not finalize the handle. Observed
TTFT before cancellation survives without inventing final usage.

## Ready assessments and host delivery

| Host assessment | Evaluation status | Result |
|---|---|---|
| scored, including zero | succeeded | Score pointer |
| assertion, including false | succeeded | Outcome `true` / `false` |
| unavailable or grader_error | failed | no Score/Outcome |
| skipped | skipped | no Score/Outcome |
| unsupported state | reject | no observation |

One metric/assertion per observation. The host supplies a stable ObservationID
per metric and trial; delivery retry reuses it. Different metrics/trials have
different IDs. The optional experiment/dataset/case/trial tuple is all-or-none;
target and grader references are independent, may be absent and are opaque.
Score has no universal range. Validate before recording. Standalone evaluations
are new roots; linked roots link the supplied valid reference without mutating
the target or depending on its export. IDs/references, including string outcome,
are fingerprinted unless explicit raw capture is enabled; reasoning follows the
recorder's payload policy and event text budget. False is a valid result even
when its exported label is fingerprinted.

Repeated `EvaluationRecorder.Record` emits repeated observations with stable
identity. It is not a deduplication service. The example host sink atomically
stores one measurement per ID and rejects a conflicting replay; an acknowledgement
lost after commit can be retried safely against this sink. It is an in-memory
protocol illustration, not durable storage or a production outbox. A real host
owns persistence, transactions, reconciliation and all retry decisions. Sink
idempotency does not make telemetry transport exactly-once.

## Export assertions, SDK and privacy

Metry fields, types, units and scope/schema remain as declared by
[SEMANTICS.md](SEMANTICS.md) and the executable `Contract`. Token span values
are integers with `metry.gen_ai.measurement.<field>.source` and
`metry.gen_ai.measurement.<field>.unit` provenance; token histogram units are
`{token}`, duration `s`, and cost uses the declared currency unit. Tests assert
actual exported data, counts and sums, not names alone or input DTO equality.
Host scopes retain their own schema identity; shared ancestry does not make
scope schemas interchangeable. See [CONTRACT.md](CONTRACT.md).

`FromSDK` borrows providers. Its `Shutdown`/`ForceFlush` do not close/flush the
host SDK; `FlushDependencies` is explicit. No global SDK mutation is needed.
Each sink has its own capture policy and SDK routing. Metry policy covers only
its controlled channels, not a host span or arbitrary extra metadata, even on a
shared SDK. Host data outside those channels requires host redaction before
writing. See [privacy](../PRIVACY.md) and [SDK ownership](../INTEGRATION.md).

## Consumer gates and migration

`make test-integration` prepares module artifacts from the current source and
runs the same observation mapping and OTLP/gRPC semantics against fresh consumers
with `GOWORK=off` and no replacements. Every discovered module participates.
`make test-live` separately verifies an explicit published baseline (`v0.10.0`);
`METRY_PUBLISHED_VERSION` selects another published version. Historical baseline
success does not certify the current candidate. Expectations are literals justified
by this contract; changing dependencies cannot regenerate them. See
[verification](../docs/verification.md). No source protocol JSON is introduced.

Consumers should replace status casts with the outcome table, pass explicit
measurements, assign one owner per attempt, and finish streams on terminal events.
Preserve result+error, provide stable assessment identities and explicit tuple
and independent references, and implement dedup/privacy in their own host.
Update custom interfaces/method values that described `Finish(OperationResult)`
to `Finish(OperationResult, ...metry.Attribute) error`. Existing single-result
calls continue to compile; the method type has changed. Migration also affects
host glue and telemetry queries: query provider outcome and domain success separately from `metry.gen_ai.operation.status`.

### Live terminal migration

Previously, setting SDK attributes before a separate `Finish(result)` could
publish metadata from a losing terminal caller. Remove that separate SDK write
and pass only checked host metadata to `handle.Finish(result, attrs...)` instead.
No compatibility wrapper or second recording path is introduced.

| Consumer dependency set | Expected result |
|---|---|
| Checkout / newly published contract | All mapping and OTLP fixtures pass |
| Older contract lacking variadic Finish | Live terminal fixture does not compile; this is the declared API break |

The source artifact gate must pass against the current contract; historical published
baselines are separate evidence and expectations are not relaxed.

## Pricing physical attempts before Finish

In [the host example](../examples/observation_mapping/pricing.go), validate
the usage first. Preserve a reported price, including a known zero. For a
missing price only, use the host's matching tariff when currency, reference
and all billable quantities are known. The example text rule requires a
proven partition of inclusive input into ordinary and cache-read tokens
and inclusive output. Reasoning is already in output. Overlapping caches
or incomplete evidence cannot establish a partition. Character billing
requires a separate character count, never a token conversion.
An estimate has SourceEstimated, Currency and PriceReference. Reject
invalid final measurements with Usage.Validate before committing anything.
Use configured currencies. An invalid reported price is an error, never
permission to replace it with a guess.

Count each physical attempt once as reported, estimated or unknown, even
on cancellation. On a dashboard use increases for the same window and
service of app_attempt_prices_total grouped by category. Display
(reported + estimated) / (reported + estimated + unknown) with no data
for a zero denominator. A reported zero counts as known. Display increases
of metry.gen_ai.cost separately by metry.gen_ai.cost.currency and
metry.usage.source. Keep tariff references out of labels. Neither this
coverage nor sampled spans establish the bill. Reconcile charges in the
owner's accounting system.

Share RunID and OperationID across attempts and give each its own AttemptID
and IdentityAttempt. Logical summaries add no cost. Record host-observed
wait seconds and bounded reason separately from provider time. Overlapping
attempts without a reported wait have unknown delay. Never derive it by
subtracting durations. The host owns retry policy, scheduling and prices.

## Host experiments and decision criteria

1. [Incident review](../examples/host_evidence/case_test.go). A TraceSnapshot
   carries context only. An approved synthetic question, reference, reporting
   period, P&L revision, grader version and sealed dataset revision come from
   the host. Missing authorization, input or reference keeps an item in review.
   Store the revision, trial and verdict outside tracing. Compare enabled
   and disabled tracing. Only two repeatable permitted production cases
   with a reference source would justify revisiting automation. The host
   and evaly own datasets, execution, storage and migration.
2. [Ranking](../examples/host_evidence/rank_test.go). Two local adapters map
   distinct types onto ordered retrieval documents. Host positions are one-based.
   Only an explicitly complete response proves removal. Missing items in
   partial responses remain unknown. Reject duplicate identities, duplicate
   selections and invalid indexes before recording. Do not export document
   text. The host or ragy owns the ranking. Reconsider a public type only
   after two independent real rankers agree on completeness guarantees
   and cannot represent them with current fields.
3. [Instruction use](../examples/agent_workflow/instruction_test.go).
   The host owns the version list, access and loading. Set PromptIdentity
   only when a successfully loaded version is used. Carry trace context,
   protected references and links across branches and resumption, without
   retaining text. Require a demonstrated missing distinction before
   proposing an additional contract.

Run `go test -v ./examples/host_evidence ./examples/agent_workflow`.
These are offline fixtures with no export of real incidents.

### Observations and decisions

| Fixture | Measured outcome | Expand metry now? |
|---|---|---|
| Same approved synthetic profit question for Q1 (P&L pl-v1) and Q2 (pl-v2), integer grader exact-int-v1 | Distinct CaseID and target per period. Controls with Q1/pl-v2 distinguish changes to period alone and version alone, including the protected wire references for the two Q1 versions. Scores 1 and 0. The same dataset revision, two trial IDs and verdicts round-trip with AlwaysSample, NeverSample and the no-op recorder (2/0/0 spans). An incomplete association fails before export. Restoring a snapshot does not restore the input. | No. No two authorized repeatable real cases with verified references were established. |
| Two result types, ordered A, B, C | Complete C (0.9), A (0) gives 3→1, 1→2 and B excluded. Partial C leaves both others unknown. Protected document fields use 185 and 94 bytes respectively. With a 256-byte budget the three-item control exports only two documents and a truncation flag while retaining the host count of three. | No. Both adapters are synthetic. Never infer completeness from a bounded export. |
| Two available instructions, only v2 used | Seven spans including the model, its tool, the other branch, join, workflow, linked resumption and late evaluation. Only the model carries the protected v2 identity. Failed load exports zero spans. | No. The existing identity and links express the tested distinction. |

The separate upstream control was the unmodified Example_evalyPromptyRun
in its published graph (evaly v0.4.3, prompty v0.17.3, metry v0.10.2).
Its synthetic addition case restored an identical experiment revision,
the same trial ID (quickstart/addition/0/0) and a passing verdict without
requiring trace export. The local P&L fixture compares the preservation
of these facts, not equality of unrelated IDs. Its revision identifies
the dataset. The upstream revision identifies a saved run. No production
dataset, external service, trace dump or migration is part of the fixtures.
