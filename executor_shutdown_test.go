package metry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

const auditMarker = "SYNTHETIC-AUDIT-MARKER"

type auditExporter struct {
	mu                   sync.Mutex
	ids                  map[string]int
	leaked               bool
	failure, stopFailure error
	stopped              atomic.Int32
	wait                 bool
	budget               chan time.Duration
}

func (a *auditExporter) ExportSpans(_ context.Context, spans []sdktrace.ReadOnlySpan) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, s := range spans {
		a.ids[s.SpanContext().TraceID().String()]++
		if strings.Contains(
			fmt.Sprint(
				s.Name(),
				s.Attributes(),
				s.Events(),
				s.Status(),
				s.Links(),
				s.Resource(),
				s.InstrumentationScope(),
			),
			auditMarker,
		) {
			a.leaked = true
		}
	}
	return a.failure
}
func (a *auditExporter) Shutdown(ctx context.Context) error {
	a.stopped.Add(1)
	deadline, _ := ctx.Deadline()
	a.budget <- time.Until(deadline)
	if a.wait {
		<-ctx.Done()
		return ctx.Err()
	}
	return a.stopFailure
}

// Keep the global handler and batch settings private to a child test binary.
func TestAuditShutdown(t *testing.T) {
	if os.Getenv("METRY_AUDIT_CHILD") == "1" {
		for _, mode := range []string{"success", "batch-failure", "flush-failure", "stop-failure", "disabled", "deadline", "cancelled"} {
			t.Run(mode, func(t *testing.T) { auditShutdown(t, mode) })
		}
		return
	}
	// Arrange.
	exe, err := os.Executable()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestAuditShutdown$", "-test.v")
	cmd.Env = append(
		os.Environ(),
		"METRY_AUDIT_CHILD=1",
		"OTEL_BSP_SCHEDULE_DELAY=600000",
		"OTEL_BSP_MAX_QUEUE_SIZE=2048",
		"OTEL_BSP_MAX_EXPORT_BATCH_SIZE=512",
	)
	// Act.
	output, err := cmd.CombinedOutput()
	// Assert.
	t.Log(string(output))
	require.NoError(t, err)
	require.Contains(t, string(output), "PASS: TestAuditShutdown/cancelled")
}

func auditProvider(t *testing.T, mode string, a *auditExporter) *Provider {
	t.Helper()
	if mode == "cancelled" {
		// An already-cancelled SDK shutdown never reaches the processor. Use
		// synchronous export so that this witness cannot strand a batch worker.
		tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(a))
		return &Provider{tp: tp, otelTracer: tp, propagator: propagation.TraceContext{}}
	}
	opts := []Option{WithServiceName("audit"), WithExporter(a)}
	if mode == "disabled" {
		opts = append(opts, WithSampler(sdktrace.NeverSample()))
	}
	p, err := New(t.Context(), opts...)
	require.NoError(t, err)
	return p
}

func auditCalls(t *testing.T, p *Provider, logs *bytes.Buffer) {
	t.Helper()
	// Arrange.
	marker := errors.New(auditMarker)
	var calls atomic.Int32
	run, err := ExecutorWrap(p, "audit", func(ctx context.Context, _ string) (string, error) {
		calls.Add(1)
		return trace.SpanContextFromContext(ctx).TraceID().String(), marker
	}, WithExecutorLogger(slog.New(slog.NewJSONHandler(logs, nil))))
	require.NoError(t, err)
	// Act.
	var workers sync.WaitGroup
	for i := range 32 {
		workers.Go(func() {
			id := fmt.Sprintf("%032x", i+1)
			ctx := p.ExtractFromMap(t.Context(), map[string]any{"traceparent": "00-" + id + "-0123456789abcdef-01"})
			got, runErr := run(ctx, id)
			assert.Equal(t, id, got)
			assert.Same(t, marker, runErr)
		})
	}
	workers.Wait()
	// Assert.
	require.EqualValues(t, 32, calls.Load())
	require.NotContains(t, logs.String(), auditMarker)
	require.Equal(t, 32, strings.Count(logs.String(), "executor error"))
}

func auditStop(t *testing.T, p *Provider, mode string) error {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if mode == "cancelled" {
		cancel()
	}
	results := make([]error, 8)
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() { results[i] = p.Shutdown(ctx) })
	}
	wg.Wait()
	for _, result := range results[1:] {
		if results[0] == nil {
			require.NoError(t, result)
		} else {
			require.Same(t, results[0], result)
		}
	}
	if mode == "cancelled" {
		require.ErrorIs(t, results[0], context.Canceled)
		require.Same(t, results[0], p.Shutdown(t.Context()))
	}
	return results[0]
}

func auditShutdown(t *testing.T, mode string) {
	// Arrange.
	a := new(auditExporter)
	a.ids = make(map[string]int)
	a.budget = make(chan time.Duration, 8)
	a.wait = mode == "deadline"
	if mode == "batch-failure" || mode == "flush-failure" {
		a.failure = errors.New("rejected batch")
	}
	if mode == "stop-failure" {
		a.stopFailure = errors.New("stop failed")
	}
	var rejected, unexpected atomic.Int32
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		if a.failure != nil && errors.Is(err, a.failure) {
			rejected.Add(1)
		} else {
			unexpected.Add(1)
		}
	}))
	p := auditProvider(t, mode, a)
	var logs bytes.Buffer
	// Act.
	auditCalls(t, p, &logs)
	var flush error
	if mode == "flush-failure" {
		flush = p.ForceFlush(t.Context())
	}
	stop := auditStop(t, p, mode)
	// Assert.
	if mode == "flush-failure" {
		require.ErrorIs(t, flush, a.failure)
	}
	require.Zero(t, unexpected.Load())
	if mode == "batch-failure" {
		require.EqualValues(t, 1, rejected.Load())
	} else {
		require.Zero(t, rejected.Load())
	}
	assertAuditStop(t, mode, a, stop)
	a.mu.Lock()
	defer a.mu.Unlock()
	require.False(t, a.leaked)
	if mode == "disabled" {
		require.Empty(t, a.ids)
	} else {
		require.Len(t, a.ids, 32)
		for i := range 32 {
			require.Equal(t, 1, a.ids[fmt.Sprintf("%032x", i+1)])
		}
	}
	t.Logf(
		"ids=%d flush=%v handler=%d shutdown=8x%v closed=%d",
		len(a.ids),
		flush,
		rejected.Load(),
		stop,
		a.stopped.Load(),
	)
}

func assertAuditStop(t *testing.T, mode string, a *auditExporter, stop error) {
	t.Helper()
	switch mode {
	case "cancelled":
		require.ErrorIs(t, stop, context.Canceled)
		require.Zero(t, a.stopped.Load())
		return
	case "deadline":
		require.ErrorIs(t, stop, context.DeadlineExceeded)
	case "stop-failure":
		require.ErrorIs(t, stop, a.stopFailure)
	default:
		require.NoError(t, stop)
	}
	require.EqualValues(t, 1, a.stopped.Load())
	budget := <-a.budget
	require.Positive(t, budget)
	require.LessOrEqual(t, budget, 10*time.Second)
	if a.wait {
		require.Greater(t, budget, 9*time.Second)
	}
}
