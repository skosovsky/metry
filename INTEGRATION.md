# OTel integration contract

[Upgrading from v0.10.2 to v0.11.0](docs/releases/v0.11.0/NOTICE.md) covers API changes, module versions, data checks and rollback.

`metry.New(ctx, opts...)` creates and owns its SDK pipeline. `WithExporter` accepts
`sdktrace.SpanExporter`; `WithMetricExporter` accepts `sdkmetric.Exporter`;
`WithSampler` accepts `sdktrace.Sampler`. There are no opaque exporter/sampler
wrappers. Exporters supplied to a successful constructor transfer to its SDK
pipeline and are shut down with it. Invalid configuration does not transfer
ownership. Caller-created exporters must be cleaned up by the caller if creation
fails. Omitted exporters select a documented noop pipeline.

`metry.FromSDK(SDKDependencies{TracerProvider, MeterProvider, Propagator}, opts...)`
borrows dependencies. All three dependencies are required and must be non-nil,
including interfaces containing typed nils. It does not install globals, change
sampling, own resource attributes, close providers or start workers. The host
owns their lifecycle and configures exporters/sampling through the upstream SDK.
`Shutdown` and `ForceFlush` only operate on owned resources. To explicitly flush
borrowed resources, call `FlushDependencies(ctx)`; providers implementing
`ForceFlush(context.Context) error` are called, others are skipped. There is no
implicit ownership transfer for injected providers.

`Provider.SDK()` returns a detached `SDKDependencies` value for transport
instrumentation. Tracer/meter dependencies are references, not copies of SDK providers.
The propagator is wrapped by the provider-local trust policy: default trace-only,
no inbound business trust or outbound business baggage. Configure New through
`WithPropagationPolicy`; borrowed providers through `WithSDKPropagationPolicy`.
`WithDiagnosticPolicy` / `WithSDKDiagnosticPolicy` configure library-owned text.
See [privacy boundaries](PRIVACY.md). Direct tracer/meter writes and the original
host propagator remain host-owned integration boundaries. A nil or
zero Provider exposes noop providers and a secure W3C propagation wrapper for optional
instrumentation; this is not a constructor for an owned pipeline.

New validates service name, finite trace ratio in [0,1], nil options, and explicitly
supplied nil exporters/sampler before SDK construction. Shutdown is terminal and idempotent, including failure. Concurrent callers
wait for the first call and receive the same first result. Its context controls
a ten-second upper timeout, respecting an earlier deadline. An already cancelled
first call cannot be retried with a live context; supply a fresh live context for
shutdown after request cancellation. Provider owns lifecycle state and must not
be copied after first use. An explicit custom sampler is used as supplied. The default inherits a
valid parent's sampling decision and applies the ratio only to new roots. Links
do not count as parents. GenAI keep sampling is an explicit head-sampler opt-in.

`ExecutorWrap[Req, Res]` returns `(func(context.Context, Req) (Res, error), error)`.
Construction never invokes next. On failure the function is nil. Use errors.Is
with ErrNilProvider, ErrNilExecutor or ErrNilExecutorOption for missing inputs.
Registration errors wrap the Meter cause. A nil Meter, instrument or tracer
returned without a cause yields ErrInvalidSDKDependencies. Stop initialization or explicitly
use the original next if instrumentation is optional. A later construction can
retry on the same Provider. Concurrent constructors share only a complete,
successful instrument set. Panics from next are recorded through the diagnostic
policy and rethrown to the caller.

Finish calls before shutdown. Check ForceFlush on owned resources while they
are live. With the batch processor in SDK 1.47 and 1.48, a rejected pending batch can surface
through ForceFlush, or through the host OTel error handler during shutdown
while Shutdown returns nil. If a timer or full batch triggers an earlier background export,
the error goes to the OTel error handler and a later ForceFlush can return nil.
An exporter shutdown error is separate. Neither
successful shutdown nor sampled spans prove delivery. FromSDK leaves shutdown to the host. Only an explicit
FlushDependencies requests a flush of borrowed dependencies. metry adds no retry queue.

Request/response types remain caller-owned. Generic metric names and label values
must be static or otherwise bounded by the host; GenAI's vocabulary and series
budget do not automatically cover the generic registry or executor.

HTTP and generic executor use root `metry.HTTPHandler` and `metry.ExecutorWrap`.
The gRPC middleware API lives in `middleware/grpc` and uses the explicit SDK
bridge. The `integration/otlp` test module also depends on gRPC indirectly.
Core imports neither gRPC nor its OTel adapter.

TraceSnapshot and AsyncHandle tokens are bounded to 2048 encoded bytes and carry
trace references only, not baggage or business state. Supported tracestate is
W3C-compatible and limited to 512 serialized bytes. Oversized input is rejected
before decode; diagnostics do not contain token contents. Tokens are unsigned;
the host controls trust, persistence and delivery.

## Concurrency and method lifetime

Publish a successfully constructed Provider/Tracker once. The standard OTel SDK
supports concurrent instrumentation; custom injected dependencies must provide
the same required concurrency behavior. Do not copy Provider, Tracker or handles
after first use. Stop and join recording work before shutting down the SDK. Metry
does not reopen a terminal owned pipeline or guarantee delivery for new calls
after shutdown. Borrowed SDK lifetime remains entirely with the host.

| Object | Supported use | Caller responsibility |
|---|---|---|
| Provider | Concurrent instrumentation/registration; concurrent Shutdown waits for the first result | Fresh live shutdown context; do not race host disposal with recording |
| Tracker, Recorder, EvaluationRecorder | Shared app-scoped instrumentation; immutable configuration and synchronized dimension accounting | Custom payload policies/classifiers/adapters must support concurrent calls |
| Operation/Tool/Retrieval/Invocation handles | Finish/Close and streaming validation serialize on the local handle mutex | Ordinary invalid results can be corrected; valid finalization or callback panic is terminal |
| LinkedSpanWriter | Copies share synchronized state during one telemetry callback | Join worker goroutines before callback returns; late writes are inert; first non-nil SetError wins, callback return error has priority |
| TraceSnapshot, AsyncHandle, contract/profile snapshots | Detached value snapshots/references | Tokens are unsigned; host owns trust and durable delivery |

Pass non-nil contexts. DTOs and their slices/maps are consumed during recording;
do not mutate them concurrently with the call. Installed host callbacks and their
state remain host-owned; profile copies do not make those objects immutable.
`ObservationError` is a bounded telemetry diagnostic, not a wrapped business
error. Keep the original result/error for business handling. `ErrFinalized` means
the local recording is terminal; it proves neither successful export nor business
success. See [outcomes and callback failure](genai/OUTCOMES.md).

## Nil, zero and explicit noop

`NewTrackerFromProvider(nil)` and `NewRecorderFromProvider(nil)` return an error.
Choose `NoopRecorder()` explicitly for optional GenAI telemetry; it validates
supported recording DTO contracts while dropping exports, without running custom
payload/classifier callbacks. `NoopEvaluationRecorder()` validates ready results
and drops exports. Nil `Tracker.Recorder()` selects noop; nil `Tracker.Contract()`
returns an invalid zero contract. Do not infer nil safety for other direct
Tracker methods: for example, `Profile` and `RecordInteraction` require a valid
constructed Tracker. A nil/zero Tracker is not a general noop substitute.

Nil/zero `Provider.SDK()` exposes noop dependencies and secure default propagation;
`Shutdown`/`ForceFlush` are no-ops without owned SDK resources. This does not make
all methods nullable: `Provider.StartSpan` returns `ErrNilTracerProvider` without
a configured tracer, and `HTTPHandler(nil, ...)` panics. Constructors still reject
missing/typed-nil explicit SDK dependencies. Nil/zero recording handles report a
bounded missing-recording error. Disabled `NoopAsyncHandle()` is distinct from an
invalid zero handle: it contains no identity and cannot serialize; linked emission
drops it, while evaluation requires a real trace reference.

## Evidence scope

The loopback OTLP consumer in `integration/otlp` exercises real SDK exporters and
serialized protobuf names through the public API under `make test-integration`.
A transport-name assertion
alone does not establish numeric values, status, privacy or accounting.

`TestIntegrationPublicAPI_OTLPGenAISemantics` adds receiver-byte checks for the owned resource,
GenAI scope/version/schema, known-zero vs absent usage, histogram counts/sums,
currency/cost, a child parent and detached link, failed outcome and absence of a
raw sentinel in serialized trace/metric requests. This compact fixture is an
external public consumer and uses real OTLP exporters, not in-memory test SDKs.
OTLP sums alone cannot prove how many counter Add calls occurred, and this fixture
does not cover arbitrary host attributes or downstream collector transformations.
GenAI export-oracle/conformance fixtures cover their declared scenarios; neither layer
certifies arbitrary host attributes, custom exporters or external collector
transformations. [CONTRACT.md](genai/CONTRACT.md) defines independent expected
facts and exported witnesses for schema `metry.genai.semconv.0.1.0.v1`.

## Clear-break migration

| Previous API/behavior | Replacement |
|---|---|
| Opaque `SpanExporter`, `MetricExporter`, `TraceSampler` | SDK exporter/sampler interfaces at composition root |
| `metrytest.MetrySpanExporter` / `MetryMetricExporter` | Pass SDK exporters directly |
| Test-only dependency wiring | `metry.FromSDK` for production; partial test doubles remain test-only |
| Root `GRPC*` functions | Corresponding `middleware/grpc` functions |
| `middleware/http.Handler` | `metry.HTTPHandler` |
| `middleware/executor.Wrap` and options | `wrapped, err := metry.ExecutorWrap(provider, name, next, opts...)` and root options |
| Ratio used for every child | Parent inheritance; ratio for roots |
| Borrowed SDK pointers shut down incidentally | Borrowed lifecycle belongs to host; explicit flush available |

No deprecated aliases, legacy token-format branch, or compatibility package is
provided. Tokens retain their JSON shape; HTML escaping is disabled before base64
encoding so every supported W3C tracestate fits the corrected bounds.

Host-owned usage/outcome/evaluation mapping and portable consumer gates: [integration mapping](genai/INTEGRATION_MAPPING.md).

## Resource and scope schemas

With the default SDK detectors, the resource schema URL is
`https://opentelemetry.io/schemas/1.43.0` on SDK 1.47 and
`https://opentelemetry.io/schemas/1.45.0` on SDK 1.48. New merges schemaless
overrides into that SDK resource for both traces and metrics. Explicit service.name,
service.version and deployment.environment.name override detected values.
telemetry.sdk.language is go. Omitted optional values retain the SDK defaults.
Merge errors abort construction before exporter ownership transfers.

The GenAI instrumentation scope independently identifies 0.1.0 with
`https://opentelemetry.io/schemas/semconv-genai-dev/0.1.0-dev`.
Compare resource and scope schema URLs separately when migrating collectors.

For an application using `metry.New(ctx, metry.WithServiceName("shop"))`,
defer shutdown of the returned provider. For an application that already sets
its own resource on tp and mp, use
`metry.FromSDK(metry.SDKDependencies{TracerProvider: tp, MeterProvider: mp, Propagator: prop})`.
Set the service name on the host resource and keep both shutdown calls in the host.

## HTTP instrumentation migration

WithHTTPSpanNameFormatter receives a query-free view before and after routing.
Use Pattern for a bounded route name. Read query values and forms only in
the application handler. See [HTTP query boundary](PRIVACY.md#http-query-boundary)
for the receiver checks. Repeat them on every independently installed
otelhttp.NewHandler. Upgrading metry alone leaves those handlers unchanged.

## Transport acceptance matrix

Check each module with GOWORK=off before checking the workspace. The versions
below describe this release build. Consumer MVS may select newer versions.

| Module | Tested dependencies | Expected signals |
|---|---|---|
| root | OTel 1.48.0, otelhttp 0.73.0 | SDK resource schema 1.45.0, no automatic url.query, no gRPC or OTLP exporter package in the core consumer |
| middleware/grpc | grpc 1.86.0, otelgrpc 0.73.0 | client and server spans parented across RPC, original status for the caller, default diagnostics omit message text, cancelled streams stop |
| integration/otlp | HTTP trace and metric exporters and otlptrace 1.48.0, proto/otlp 1.12.0, grpc 1.86.0, grpc-gateway/v2 2.35.0 | decoded protobuf traces and metrics agree on resource, scope-specific schema and typed measurements, a rejected pending batch surfaces when ForceFlush sends it |

Transport checks target protobuf 1.36.12 and genproto/googleapis/api and rpc
v0.0.0-20261214173527-5f09e1c32006 where selected. The application chooses,
configures and pins its own exporters. The loopback module is a test consumer.
Installing it is unnecessary for applications using the core SDK.

## External consumer profiles

Both gates start outside the workspace with separate fresh module caches,
all three metry modules at one version, no replacements and no development
versions. Download the matching root example and README from that profile's
ZIP. Check resolved versions, manifests, checksums and module integrity
before and after running the consumer. Restore test-only module requirements
after tidy. A graph mismatch, absent module or failed program fails the gate.

* Live checks the immutable published v0.10.2 root, middleware/grpc and
  integration/otlp through checksum-verified module downloads. Only its
  historical mapping and runnable programs belong to this profile.
* Integration prepares local v0.11.0 ZIPs (including nested requirements),
  with an isolated local source for the unpublished modules. Run current
  mapping tests, quick start with Shutdown, executable programs and
  nested integration tests from these archives. Checkout examples are
  a separate check. During release the final prepared artifacts and source
  each undergo the full matrix.

These are separate processes. A successful historical check cannot certify
the new API. Each application owns its adapters and dashboards. The
metry profile governs metry instrumentation only.

See the [external graph matrix and HTTP migration](docs/releases/v0.11.0/consumers.md)
for independent SDK owners and evaluation policy.
