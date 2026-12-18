package metry_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/skosovsky/metry"
	"github.com/skosovsky/metry/metrytest"
	"github.com/skosovsky/metry/testutil"
)

func TestWrapInvalidInputs(t *testing.T) {
	// Arrange.
	p, _ := metrytest.NewTestProvider(t)
	calls := 0
	next := func(context.Context, int) (int, error) { calls++; return 0, nil }
	// Act.
	noProvider, providerErr := metry.ExecutorWrap(nil, "op", next)
	noNext, nextErr := metry.ExecutorWrap[int, int](p, "op", nil)
	noOption, optionErr := metry.ExecutorWrap(p, "op", next, metry.WithExecutorLogStart(true), nil)
	// Assert.
	require.Nil(t, noProvider)
	require.ErrorIs(t, providerErr, metry.ErrNilProvider)
	require.Nil(t, noNext)
	require.ErrorIs(t, nextErr, metry.ErrNilExecutor)
	require.Nil(t, noOption)
	require.ErrorIs(t, optionErr, metry.ErrNilExecutorOption)
	require.Zero(t, calls)
}

func TestWrap_Success_RecordsSpanAndMetrics(t *testing.T) {
	ctx := context.Background()
	traceMem := testutil.NewInMemoryTraceExporter()
	metricMem := testutil.NewInMemoryMetricExporter()

	provider, err := metry.New(
		ctx,
		metry.WithServiceName("test-exec-ok"),
		metry.WithExporter(traceMem.SDKSpanExporter()),
		metry.WithMetricExporter(metricMem.SDKExporter()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = provider.Shutdown(ctx) })

	const op = "test.operation.ok"
	wrapped, wrappedErr := metry.ExecutorWrap(provider, op, func(_ context.Context, x int) (int, error) {
		return x * 2, nil
	})
	require.NoError(t, wrappedErr)

	got, err := wrapped(ctx, 21)
	require.NoError(t, err)
	require.Equal(t, 42, got)

	require.NoError(t, provider.ForceFlush(ctx))
	require.NoError(t, provider.ForceFlush(ctx))

	spans := traceMem.GetSpans()
	require.Len(t, spans, 1)
	require.Equal(t, op, spans[0].Name)
	require.Equal(t, codes.Ok, spans[0].Status.Code)

	rm := metricMem.LastResourceMetrics()
	require.NotNil(t, rm)
	assert.InDelta(t, 1, int64CounterValue(t, *rm, op, "success"), 0)
	h := float64HistogramFor(t, *rm, metry.ExecutorDurationMetricName, op, "success")
	require.GreaterOrEqual(t, h.Count, uint64(1))
	assert.Greater(t, h.Sum, 0.0)
}

func TestWrap_Error_RecordsSpanErrorAndMetrics(t *testing.T) {
	ctx := context.Background()
	traceMem := testutil.NewInMemoryTraceExporter()
	metricMem := testutil.NewInMemoryMetricExporter()

	provider, err := metry.New(
		ctx,
		metry.WithServiceName("test-exec-err"),
		metry.WithExporter(traceMem.SDKSpanExporter()),
		metry.WithMetricExporter(metricMem.SDKExporter()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = provider.Shutdown(ctx) })

	wantErr := errors.New("boom")
	const op = "test.operation.err"
	wrapped, wrappedErr := metry.ExecutorWrap(provider, op, func(context.Context, struct{}) (struct{}, error) {
		return struct{}{}, wantErr
	})
	require.NoError(t, wrappedErr)

	_, err = wrapped(ctx, struct{}{})
	require.ErrorIs(t, err, wantErr)

	require.NoError(t, provider.ForceFlush(ctx))
	require.NoError(t, provider.ForceFlush(ctx))

	spans := traceMem.GetSpans()
	require.Len(t, spans, 1)
	require.Equal(t, codes.Error, spans[0].Status.Code)

	rm := metricMem.LastResourceMetrics()
	require.NotNil(t, rm)
	assert.InDelta(t, 1, int64CounterValue(t, *rm, op, "error"), 0)
	h := float64HistogramFor(t, *rm, metry.ExecutorDurationMetricName, op, "error")
	require.GreaterOrEqual(t, h.Count, uint64(1))
}

func TestWrap_Panic_RecordsMetricsAndReraises(t *testing.T) {
	ctx := context.Background()
	traceMem := testutil.NewInMemoryTraceExporter()
	metricMem := testutil.NewInMemoryMetricExporter()

	provider, err := metry.New(
		ctx,
		metry.WithServiceName("test-exec-panic"),
		metry.WithExporter(traceMem.SDKSpanExporter()),
		metry.WithMetricExporter(metricMem.SDKExporter()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = provider.Shutdown(ctx) })

	const op = "test.operation.panic"
	wrapped, wrappedErr := metry.ExecutorWrap(provider, op, func(context.Context, int) (int, error) {
		panic("abort")
	})
	require.NoError(t, wrappedErr)

	require.Panics(t, func() { _, _ = wrapped(ctx, 0) })

	require.NoError(t, provider.ForceFlush(ctx))
	require.NoError(t, provider.ForceFlush(ctx))

	spans := traceMem.GetSpans()
	require.Len(t, spans, 1)
	require.Equal(t, codes.Error, spans[0].Status.Code)

	rm := metricMem.LastResourceMetrics()
	require.NotNil(t, rm)
	assert.InDelta(t, 1, int64CounterValue(t, *rm, op, "panic"), 0)
	h := float64HistogramFor(t, *rm, metry.ExecutorDurationMetricName, op, "panic")
	require.GreaterOrEqual(t, h.Count, uint64(1))
}

func TestWrap_StartLog_ContainsTraceID(t *testing.T) {
	ctx := context.Background()
	provider, err := metry.New(ctx, metry.WithServiceName("test-exec-start-log"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = provider.Shutdown(ctx) })

	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))

	wrapped, wrappedErr := metry.ExecutorWrap(
		provider,
		"start.op",
		func(context.Context, int) (int, error) {
			return 42, nil
		},
		metry.WithExecutorLogger(log),
		metry.WithExecutorLogStart(true),
	)
	require.NoError(t, wrappedErr)

	got, err := wrapped(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, 42, got)

	var rec map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &rec))
	assert.Equal(t, "executor start", rec["msg"])
	assert.Contains(t, rec, "trace_id")
	assert.NotEmpty(t, rec["trace_id"])
}

func TestWrap_ErrorLog_ContainsTraceID(t *testing.T) {
	ctx := context.Background()
	traceMem := testutil.NewInMemoryTraceExporter()

	provider, err := metry.New(
		ctx,
		metry.WithServiceName("test-exec-log"),
		metry.WithExporter(traceMem.SDKSpanExporter()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = provider.Shutdown(ctx) })

	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))

	wrapped, wrappedErr := metry.ExecutorWrap(
		provider,
		"log.op",
		func(context.Context, int) (int, error) {
			return 0, errors.New("fail")
		},
		metry.WithExecutorLogger(log),
	)
	require.NoError(t, wrappedErr)

	_, err = wrapped(ctx, 1)
	require.Error(t, err)

	var rec map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &rec))
	assert.Equal(t, "executor error", rec["msg"])
	assert.Contains(t, rec, "trace_id")
	assert.NotEmpty(t, rec["trace_id"])
}

// TestWrap_TwoWrapsSameProvider_ShareInstrumentCache ensures multiple Wrap calls on one MeterProvider
// still record distinct operations (shared cached instruments per provider+scope).
func TestWrap_TwoWrapsSameProvider_ShareInstrumentCache(t *testing.T) {
	ctx := context.Background()
	metricMem := testutil.NewInMemoryMetricExporter()

	provider, err := metry.New(
		ctx,
		metry.WithServiceName("test-exec-shared-instr"),
		metry.WithMetricExporter(metricMem.SDKExporter()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = provider.Shutdown(ctx) })

	wA, wAErr := metry.ExecutorWrap(provider, "op.a", func(context.Context, int) (int, error) { return 1, nil })
	require.NoError(t, wAErr)
	wB, wBErr := metry.ExecutorWrap(provider, "op.b", func(context.Context, int) (int, error) { return 2, nil })
	require.NoError(t, wBErr)

	_, err = wA(ctx, 0)
	require.NoError(t, err)
	_, err = wB(ctx, 0)
	require.NoError(t, err)

	require.NoError(t, provider.ForceFlush(ctx))

	rm := metricMem.LastResourceMetrics()
	require.NotNil(t, rm)
	assert.InDelta(t, 1, int64CounterValue(t, *rm, "op.a", "success"), 0)
	assert.InDelta(t, 1, int64CounterValue(t, *rm, "op.b", "success"), 0)
}

func TestWrap_WithLogErrorFalse_SkipsErrorLog(t *testing.T) {
	ctx := context.Background()
	provider, err := metry.New(ctx, metry.WithServiceName("test-exec-no-log"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = provider.Shutdown(ctx) })

	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))

	wrapped, wrappedErr := metry.ExecutorWrap(
		provider,
		"silent.op",
		func(context.Context, int) (int, error) {
			return 0, errors.New("fail")
		},
		metry.WithExecutorLogger(log),
		metry.WithExecutorLogError(false),
	)
	require.NoError(t, wrappedErr)

	_, err = wrapped(ctx, 1)
	require.Error(t, err)
	assert.Empty(t, buf.Bytes())
}

func int64CounterValue(t *testing.T, rm metricdata.ResourceMetrics, operation, status string) int64 {
	t.Helper()
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != metry.ExecutorCallsMetricName {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			for _, dp := range sum.DataPoints {
				if int64SumAttrString(t, dp, "operation") == operation &&
					int64SumAttrString(t, dp, "status") == status {
					return dp.Value
				}
			}
		}
	}
	t.Fatalf("counter %q for operation=%q status=%q not found", metry.ExecutorCallsMetricName, operation, status)
	return 0
}

func float64HistogramFor(
	t *testing.T,
	rm metricdata.ResourceMetrics,
	name, operation, status string,
) metricdata.HistogramDataPoint[float64] {
	t.Helper()
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			hist, ok := m.Data.(metricdata.Histogram[float64])
			require.True(t, ok)
			for _, dp := range hist.DataPoints {
				if metricAttrString(t, dp, "operation") == operation &&
					metricAttrString(t, dp, "status") == status {
					return dp
				}
			}
		}
	}
	t.Fatalf("histogram %q for operation=%q status=%q not found", name, operation, status)
	return metricdata.HistogramDataPoint[float64]{}
}

func int64SumAttrString(t *testing.T, dp metricdata.DataPoint[int64], key string) string {
	t.Helper()
	if !testutil.SpanHasAttr(dp.Attributes, key) {
		return ""
	}
	return testutil.SpanStringAttr(t, dp.Attributes, key)
}

func metricAttrString(t *testing.T, dp metricdata.HistogramDataPoint[float64], key string) string {
	t.Helper()
	if !testutil.SpanHasAttr(dp.Attributes, key) {
		return ""
	}
	return testutil.SpanStringAttr(t, dp.Attributes, key)
}
