# External consumers of v0.11.0

Local synthetic checks with Go 1.27.5, separate module caches and GOWORK=off.
Every metry archive in a profile uses the same version. The base uses
v0.10.2, the candidate uses v0.11.0. Development replacements stay outside
the published and candidate consumer graphs.

| Owner and channel | Published base | Candidate |
|---|---|---|
| metry root, gRPC, OTLP | Own README setup, shutdown, ten programs, mapping and both nested integration suites | Own README setup, shutdown, twelve programs, mapping and both nested integration suites. Old one-result ExecutorWrap call rejected |
| Application report (nine, kosmify, latest, runtime) | 12 scenarios per build | 12 per build with only metry upgraded |
| Application contracts across seven packages | 44 passing checks | 44 with only metry upgraded |
| flowy v0.14.3, routery v0.7.3, prompty v0.17.3 OTel adapters | Three nested spans and one after borrower shutdown, zero with NeverSample | Same ancestry, no synthetic content marker, four calls in both modes |
| evaly and recipes v0.4.3 with prompty v0.17.3 | 15/15 with SDK 1.47, otelhttp 0.72 | 15/15 with SDK 1.48, otelhttp 0.73 |
| Same recipes with a local flowy v0.14.3 copy requiring OTel 1.48 | 11/15 at 0.72 and 0.73. New fails to merge schemas 1.43.0 and 1.45.0. At 0.73 the borrowed HTTP span also exposes url.query. | 15/15, New succeeds, neither HTTP path exports the marker |

Separate adapter controls used each owner’s own tests in isolated copies.
toolsy/ext/toolsyotel v0.20.9 passed 27, guardy/ext/guardyotel v0.14.3
passed 11 and ragy/adapters/observability/otel v0.11.1 passed 32.
The first read-only toolsy run lacked a checksum. The copy resolved it
using the public checksum database.

A separate development graph used explicit local copies of the nine
neighbor libraries and the candidate metry ZIP. The unchanged diagnostics
passed 43/44. TestRoutedTextReleaseRequiresOutcome expected the old
text helper to deliver incomplete and refused output. In the local copy,
prompty.GenerateText blocked both. Requiring ErrResponseOutcome and an
empty sink on both paths passed 44/44. Keep the explicit outcome check
for published adapters.

The report exercises host behavior. Some packages are import checks only.
A diagnostic can pass by reproducing a lost error or unsafe scope. These
results give no guarantee about application policy or the wire profile
of third-party extensions. The experimental flowy v0.14.4-rc.1 archive
changes only module metadata. It stays in the local test proxy.

## Host policy

Map a known zero input, leave an unconfirmed 12-token output absent.
Map completed explicitly to OperationStatusOK. A raw status cast fails.
Block refusal and incomplete output even after transport success.
For two ten-unit reservations, unknown plus known zero retains ten units.
At one unit per token, partial, zero plus zero and two plus three retain
10, 0 and 5 respectively. Use one final snapshot with comparable units.

The host persists the experiment, restores the same revision and checks
ExperimentID and TrialID. Require quality, health and coverage independently.
Failed cleanup blocks a good score. A missing evidence kind or failed
assertion also blocks release. All trials, target, grader and cleanup
counts survive NeverSample. Keep the judge instruction separate from data.
The recipes projection has no TraceReference. A separate host adapter
using a real recorder adds one link only for a permitted target in the
same scope. Denied, foreign and standalone cases have zero links.
The application owns these decisions, dashboard migration and adapters.
Changes to the recipes package belong to evaly.

## Replacing direct HTTP instrumentation

Remove the direct otelhttp.NewHandler wrapper on this route. Use one
boundary and let the host keep the SDK and exporter lifecycle.

```go
func instrument(deps metry.SDKDependencies, next http.Handler) (http.Handler, *metry.Provider, error) {
    p, err := metry.FromSDK(deps)
    if err != nil {
        return nil, nil, err
    }
    return metry.HTTPHandler(p, next, "reports"), p, nil
}
```

After draining requests call p.Shutdown(ctx), then flush and stop the
host SDK. Repeat TestIntegrationHTTPQuery from integration/otlp at the
final span and metric receivers, including encoded and repeated query
keys, errors, cancellation and panic. Check both the decoded OTLP export
and memory. The direct wrapper with 0.73 exposes the marker even if the
host also constructs a metry provider. Independently redact other host
instrumentation, logs and request data.
