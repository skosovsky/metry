# Repository verification

Start with `bash scripts/setup.sh` on Debian 13 or `make setup` with Make installed. Run `make check` from the repository root.
Make calls Go and golangci-lint directly. Modules are discovered from `go.mod`,
excluding hidden directories and vendor. Every command uses `GOWORK=off`.
All discovered modules are tested and published, including `integration/otlp`.
scripts/profile.py compares tagged discovery with ordinary Go tests, reports exclusions and emits JSON events including skip reasons. A new tagged test outside its prefix fails the run.

| Command | Scope |
|---|---|
| `make setup` | Prepare local Go and lint tools and verify module dependencies. |
| `make check` | Build, vet, lint and ordinary race tests across all modules. |
| `make build`, `make vet` | Compile or analyze each module. |
| `make fmt` | Apply configured formatters without automatic lint fixes. |
| `make run` | Run the in-memory enrichment example. |
| `make modules` | Sorted module inventory. |
| `make lint` | Config verification, formatting diff and lint; no source changes. |
| `make test` | Fresh ordinary tests with the race detector in every module. |
| `make test-integration` | `integration` tag and `TestIntegration` prefix. |
| `make test-e2e` | `e2e` tag and `TestE2E` prefix. |
| `make test-live` | `live` tag and `TestLive` prefix; external services or published artifacts. |
| `make vuln` | govulncheck v1.11.0, public database version and findings per module. |
| `make fix` | Go fixes, formatting and automatic lint fixes; modifies files. |
| `make cover` | Temporary per-module profile and coverage report. |
| `make bench` | Benchmarks with allocation statistics. |
| `make fuzz` | Every discovered fuzz target separately, 30 seconds per target. |

Both the build tag and function prefix are required for profile tests. A module
without tests for a profile executes none; the repository's integration and e2e
profiles contain real scenarios. A selected test that skips blocks release.
A package with no selected tests is listed separately. Tool failures propagate immediately.

Integration covers real loopback OTLP HTTP and gRPC transports, GenAI SDK
composition, runnable examples and candidate artifacts. Candidate tests construct
standard Go module ZIPs from current package inputs, prepare internal manifests,
and resolve them in fresh temporary consumers with no replacements. Semantic
observation mapping, gRPC and OTLP fixtures run against these artifacts. Downloaded ZIPs in the current Go cache may serve as a local mirror before the
public proxy; consumer module caches remain fresh. Third-party modules retain
public checksum verification; only unpublished candidate module
paths are exempted. This validates source artifacts, not a production publication.

E2E covers producer/worker trace snapshot flows, propagation, async feedback,
evaluations, GenAI scope and metrics. Ordinary tests retain lower-level validation,
concurrency, privacy and mapping contracts. `scripts/` contains Go Make/release
regressions in the existing root module.

Live verifies the published v0.10.2 root, gRPC and OTLP modules in a separate
consumer. Both profiles use the mapping, runnable examples and README setup
from their own archive, call Shutdown, run nested integration tests and check
requirements, selected versions and checksums before and after testing.
The release candidate uses the prepared file proxy. No paid provider test
is currently implemented. See [consumer results](releases/v0.11.0/consumers.md).

Prerequisites are Bash, Git with `show-ref --exists`, Make, Go, golangci-lint, a C toolchain for race tests,
loopback networking and public Go module proxy/checksum access. Missing selected
prerequisites fail tests; no prerequisite-based skip is used. Python 3.10+ is required. No PDF runtime, observability credentials or external collector is required. Docker is
needed only to reproduce the Linux checks from macOS.

CI pins Go 1.27.5 and golangci-lint 2.16.0, downloads dependencies for every discovered
module and caches all module sums. CI runs the release checks in order except
for live, which requires an approved test environment. The SHA pins correspond to
[checkout v7.0.1](https://github.com/actions/checkout/releases/tag/v7.0.1)
and [setup-go v7.1.0](https://github.com/actions/setup-go/releases/tag/v7.1.0).
Build [golangci-lint v2.16.0](https://github.com/golangci/golangci-lint/releases/tag/v2.16.0)
and [govulncheck v1.11.0](https://pkg.go.dev/golang.org/x/vuln/cmd/govulncheck@v1.11.0)
with the pinned Go compiler. The linter uses the v2 configuration schema.
Make uses PATH tools and verifies govulncheck v1.11.0 and the database timestamp. CI checks main,
main pull requests and root `v*` tags with read-only permissions and no persisted
Git credentials.

Release regressions use disposable local bare repositories and isolate user Git
configuration. Fixtures use local file transport. The release script permits HTTPS and file. Run another Bash implementation
with `METRY_TEST_BASH=/bin/bash GOWORK=off go test -race -count=1 -run '^TestRelease' ./scripts`.
Performance measurements, fuzz campaigns and live tests remain separate. Historical
reports keep their original commands. See [release runbook](release/runbook.md).

On a tag checkout without the release file proxy, the integration test
rebuilds local archives from the Git index. CI can add checksums during
`go mod download all`. Only the indexed manifests and sums identify the tag.
During preparation of a release, a missing archive in the first file proxy
fails the check, including with a pipe-separated proxy chain.
