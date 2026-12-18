package metry_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/trace"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	"github.com/skosovsky/metry"
	"github.com/skosovsky/metry/genai"
	"github.com/skosovsky/metry/internal/async"
	"github.com/skosovsky/metry/metrytest"
)

type setupProvider struct {
	metric.MeterProvider

	m *setupMeter
}

func (p setupProvider) Meter(string, ...metric.MeterOption) metric.Meter { return p.m }

type setupMeter struct {
	metric.Meter

	nilHist, nilCount                   bool
	failHist, failCount                 atomic.Bool
	histograms, counters, records, adds atomic.Int32
}
type setupHistogram struct {
	metric.Float64Histogram

	m *setupMeter
}

func (h setupHistogram) Record(context.Context, float64, ...metric.RecordOption) { h.m.records.Add(1) }

type setupCounter struct {
	metric.Int64Counter

	m *setupMeter
}

func (c setupCounter) Add(context.Context, int64, ...metric.AddOption) { c.m.adds.Add(1) }

var errSetupMeter = errors.New("synthetic meter failure")

func (m *setupMeter) Float64Histogram(
	name string,
	opts ...metric.Float64HistogramOption,
) (metric.Float64Histogram, error) {
	m.histograms.Add(1)
	if m.nilHist {
		var h *setupHistogram
		return h, nil
	}
	if m.failHist.Load() {
		return nil, errSetupMeter
	}
	h, err := m.Meter.Float64Histogram(name, opts...)
	return setupHistogram{h, m}, err
}
func (m *setupMeter) Int64Counter(name string, opts ...metric.Int64CounterOption) (metric.Int64Counter, error) {
	m.counters.Add(1)
	if m.nilCount {
		var c *setupCounter
		return c, nil
	}
	if m.failCount.Load() {
		return nil, errSetupMeter
	}
	c, err := m.Meter.Int64Counter(name, opts...)
	return setupCounter{c, m}, err
}
func setupClient(t *testing.T) (*metry.Provider, *setupMeter) {
	t.Helper()
	deps := new(metry.Provider).SDK()
	m := new(setupMeter)
	m.Meter = noop.NewMeterProvider().Meter("test")
	deps.MeterProvider = setupProvider{deps.MeterProvider, m}
	p, err := metry.FromSDK(deps)
	require.NoError(t, err)
	return p, m
}

func TestCtorError(t *testing.T) {
	// Arrange.
	p, m := setupClient(t)
	m.failHist.Store(true)
	var calls atomic.Int32
	next := func(_ context.Context, n int) (int, error) { calls.Add(1); return n, nil }
	// Act.
	recorder, err := genai.NewRecorderFromProvider(p)
	failed, wrapErr := metry.ExecutorWrap(p, "test", next)
	// Assert.
	require.Nil(t, recorder)
	require.ErrorIs(t, err, errSetupMeter)
	require.Nil(t, failed)
	require.ErrorIs(t, wrapErr, errSetupMeter)
	require.Zero(t, calls.Load())
}

func TestExecutorRegistrationRetry(t *testing.T) {
	for _, step := range []string{"histogram", "counter"} {
		t.Run(step, func(t *testing.T) {
			// Arrange.
			p, m := setupClient(t)
			m.failHist.Store(step == "histogram")
			m.failCount.Store(step == "counter")
			var calls atomic.Int32
			next := func(_ context.Context, n int) (int, error) { calls.Add(1); return n, nil }
			var results [32]int
			var failures [32]error
			var wg sync.WaitGroup
			// Act.
			failed, err := metry.ExecutorWrap(p, "test", next)
			initialCalls := calls.Load()
			m.failHist.Store(false)
			m.failCount.Store(false)
			for n := range results {
				wg.Go(func() {
					run, setupErr := metry.ExecutorWrap(p, "test", next)
					if setupErr != nil {
						failures[n] = setupErr
						return
					}
					results[n], failures[n] = run(t.Context(), n)
				})
			}
			wg.Wait()
			// Assert.
			require.ErrorIs(t, err, errSetupMeter)
			require.Nil(t, failed)
			require.Zero(t, initialCalls)
			for n, got := range results {
				require.NoError(t, failures[n])
				require.Equal(t, n, got)
			}
			require.EqualValues(t, 32, calls.Load())
			require.EqualValues(t, 32, m.records.Load())
			require.EqualValues(t, 32, m.adds.Load())
			require.EqualValues(t, 2, m.histograms.Load())
			wantCounters := 1
			if step == "counter" {
				wantCounters++
			}
			require.EqualValues(t, wantCounters, m.counters.Load())
		})
	}
}

func TestIsolation(t *testing.T) {
	// Arrange.
	type order struct{ ID int }
	type receipt struct{ Ref int }
	type account struct{ User string }
	type reply struct{ Accepted bool }
	a, x := metrytest.NewTestProvider(t, metry.WithServiceName("orders"))
	b, y := metrytest.NewTestProvider(t, metry.WithServiceName("profiles"))
	failure := errors.New("synthetic")
	first, second := 0, 0
	place, err := metry.ExecutorWrap(
		a,
		"place",
		func(_ context.Context, r order) (receipt, error) { first++; return receipt{r.ID}, nil },
	)
	require.NoError(t, err)
	notify, err := metry.ExecutorWrap(
		b,
		"notify",
		func(context.Context, account) (reply, error) { second++; return reply{false}, failure },
	)
	require.NoError(t, err)
	// Act.
	got, err := place(t.Context(), order{42})
	flushA := a.ForceFlush(t.Context())
	before := x.GetSpans()
	stopA := a.Shutdown(t.Context())
	other, runErr := notify(t.Context(), account{"example.invalid"})
	flushB := b.ForceFlush(t.Context())
	after := y.GetSpans()
	// Assert.
	require.NoError(t, err)
	require.NoError(t, flushA)
	require.NoError(t, stopA)
	require.NoError(t, flushB)
	require.Equal(t, 42, got.Ref)
	require.False(t, other.Accepted)
	require.Same(t, failure, runErr)
	require.Equal(t, 1, first)
	require.Equal(t, 1, second)
	require.Len(t, before, 1)
	require.Len(t, after, 1)
	require.Equal(t, "place", before[0].Name)
	require.Equal(t, "notify", after[0].Name)
}

type setupTraceProvider struct {
	trace.TracerProvider

	ends *atomic.Int32
}

func (p setupTraceProvider) Tracer(name string, opts ...trace.TracerOption) trace.Tracer {
	return setupTracer{p.TracerProvider.Tracer(name, opts...), p.ends}
}

type setupTracer struct {
	trace.Tracer

	ends *atomic.Int32
}

func (tr setupTracer) Start(
	ctx context.Context,
	_ string,
	_ ...trace.SpanStartOption,
) (context.Context, trace.Span) {
	return ctx, setupSpan{nooptrace.Span{}, tr.ends}
}

type setupSpan struct {
	trace.Span

	ends *atomic.Int32
}

func (s setupSpan) End(opts ...trace.SpanEndOption) { s.ends.Add(1); s.Span.End(opts...) }

func TestExecutorPanicEndsOnce(t *testing.T) {
	// Arrange.
	var ends atomic.Int32
	deps := new(metry.Provider).SDK()
	deps.TracerProvider = setupTraceProvider{deps.TracerProvider, &ends}
	p, err := metry.FromSDK(deps)
	require.NoError(t, err)
	marker := errors.New("synthetic panic")
	run, err := metry.ExecutorWrap(p, "panic", func(context.Context, int) (int, error) { panic(marker) })
	require.NoError(t, err)
	// Act.
	require.PanicsWithValue(t, marker, func() { _, _ = run(t.Context(), 0) })
	// Assert.
	require.EqualValues(t, 1, ends.Load())
}

func TestExecutorRejectsIncompleteSet(t *testing.T) {
	for _, step := range []string{"histogram", "counter"} {
		t.Run(step, func(t *testing.T) {
			// Arrange.
			p, m := setupClient(t)
			m.nilHist = step == "histogram"
			m.nilCount = step == "counter"
			next := func(context.Context, int) (int, error) { return 1, nil }
			// Act.
			failed, err := metry.ExecutorWrap(p, "test", next)
			m.nilHist = false
			m.nilCount = false
			ready, retryErr := metry.ExecutorWrap(p, "test", next)
			// Assert.
			require.ErrorIs(t, err, metry.ErrInvalidSDKDependencies)
			require.Nil(t, failed)
			require.NoError(t, retryErr)
			require.NotNil(t, ready)
		})
	}
}

func TestExecutorLinkedPanicEndsOnce(t *testing.T) {
	// Arrange.
	var ends atomic.Int32
	deps := new(metry.Provider).SDK()
	deps.TracerProvider = setupTraceProvider{deps.TracerProvider, &ends}
	p, err := metry.FromSDK(deps)
	require.NoError(t, err)
	marker := errors.New("synthetic panic")
	run, err := metry.ExecutorWrap(p, "panic", func(context.Context, int) (int, error) { panic(marker) })
	require.NoError(t, err)
	ctx := p.ExtractFromMap(
		t.Context(),
		map[string]any{"traceparent": "00-0123456789abcdef0123456789abcdef-0123456789abcdef-01"},
	)
	handle, err := metry.NewAsyncHandle(ctx)
	require.NoError(t, err)
	internal, err := async.NewHandle(ctx)
	require.NoError(t, err)
	invoke := func() error { _, runErr := run(ctx, 0); return runErr }
	// Act.
	require.PanicsWithValue(t, marker, func() {
		_ = handle.RecordLinkedSpan(ctx, p, "linked", func(metry.LinkedSpanWriter) error { return invoke() })
	})
	first := ends.Load()
	require.PanicsWithValue(t, marker, func() {
		_ = internal.RunLinkedSpan(
			ctx,
			deps.TracerProvider.Tracer("test"),
			"linked",
			func(trace.Span) error { return invoke() },
		)
	})
	// Assert.
	require.EqualValues(t, 2, first)
	require.EqualValues(t, 2, ends.Load()-first)
}
