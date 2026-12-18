# Counting completed checks

Run `go run ./examples/evaluation_delivery` and `go test -v ./examples/evaluation_delivery`
from the module root. The command records one synthetic model operation
and four independent check results with one retry. Both recorders come
from one tracker. The [mapping](../observation_mapping) and
[registry](../metrics_registry) examples cover the underlying APIs.

Allocate a distinct call ID before generation. Save that ID, the check
identity and version (here encoded together as `message_usability_v1`),
and the trial number with the completed result. Reuse the resulting key
on delivery retries even if no trace exists. This serial example stores
the results in memory. The host owns persistence, concurrency and recovery
across restarts. The key is opaque on the wire and fingerprinted by default.

The host accepts a numeric score at or above 0.8 as pass. A successful
measurement of zero is a fail. A skipped check and a checker error have
no score. Call Add once on completion and retry only Record. Sampling,
delivery failures and retries can change span counts. Adding again really
does count twice. Neither path guarantees delivery or deduplication.
For the four checks alone, tests measure four series of one each with
both samplers. Five evaluation spans survive AlwaysSample and zero survive
NeverSample. The deliberate extra Add raises the total to five.

## Dashboard

Use [these two ratios](dashboard.sql) on counter increases in the same
interval. Compute reset-aware increases per source series before summing.
The query expects the host view counter_increases(metric, check_version,
verdict, delta), already scoped to the deployment and time window.
On the four outcomes the pass rate is 1/2 and coverage is 2/4.
Render SQL NULL as **no data**. A skipped-only window has zero coverage
and undefined pass rate. Missing telemetry cannot establish completeness.

Give prepared message usability its own version. Track generation failures
before a check separately. For schema validity count every validation,
including successes, under a separate version. If nine of ten messages
were usable and 99 of 100 documents valid, logging only the validator's
failure alongside the ten messages yields 9/11. It omits 99 successes
and mixes two questions. Keep old mixed series out of both dashboards.
Change the version whenever the rule or threshold changes.

## Corrections

The [host fixture](revisions_test.go) accepts revisions 1, 2 and a late
replay of 1 for one key. Revision 2 remains current and both versions are
readable. All three Record calls produce spans under AlwaysSample.
An immutable revision number is assigned by the host. There is no metry
upsert. No consumer requiring edits or second application needing a shared
package was confirmed. Keep the fixture local. The product owner chooses
the authoritative dataset and migrates the application.
