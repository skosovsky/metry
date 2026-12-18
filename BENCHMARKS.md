# Integer stream folding

From the repository root, run

```sh
GOWORK=off go test -run '^$' -bench '^BenchmarkUsageFold$' -benchmem -benchtime=10x -count=3 ./genai
```

Each operation creates a new fold, generates one delta at a time with a
final marker, confirms EOF and checks the total. The generator has no
input slice, SDK or goroutine. The bytes/state metric is the retained
struct size, including two string headers. Unit and source refer to
canonical constants, so the fold retains no caller buffers. There is
no other per-sequence storage. B/op and allocs/op measure heap allocations
for the entire successful sequence. They do not measure process RSS or
the host iterator. Invalid input may allocate an error.

| Updates | State bytes | B/op | allocs/op |
|---:|---:|---:|---:|
| 10 | 56 | 0 | 0 |
| 1,000,000 | 56 | 0 | 0 |

Median of three runs with Go 1.27.5 on darwin/arm64, Apple M1 Max. An additional run with GOMAXPROCS=3
reported 0, 1 and 0 B/op on the longer sequence, all with 0 allocs/op.
Struct size depends on architecture. Time grows with the number of updates.
