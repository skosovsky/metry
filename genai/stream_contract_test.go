package genai

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/skosovsky/metry"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/skosovsky/metry/metrytest"
	"github.com/skosovsky/metry/testutil"
)

func TestStreamUpdatesCommitOnlyFinalUsage(t *testing.T) {
	// Arrange.
	tracker, provider, metricExporter, traceExporter := newTestTrackerWithMetrics(t)
	_, handle, err := tracker.Recorder().
		StartOperation(context.Background(), Operation{Locality: ExecutionRemote, Name: profileChatOperation}, RecordingOptions{})
	require.NoError(t, err)
	// Act: cumulative updates do not add counters or infer final usage.
	for _, count := range []int{2, 5, 10, 10} {
		require.NoError(
			t,
			handle.ValidateStreamingUpdate(Usage{OutputTokens: Observe(count, UnitTokens, SourceProvider)}),
		)
	}
	require.NoError(
		t,
		handle.Finish(
			OperationResult{
				Usage: Usage{
					OutputTokens: Observe(10, UnitTokens, SourceProvider),
					Cost:         Observe(0.5, UnitCurrency, SourceProvider),
					Currency:     "USD",
				},
				Streaming: &StreamTimings{TTFT: 0, FirstTokenPresent: true},
			},
		),
	)
	require.ErrorIs(t, handle.Finish(OperationResult{}), ErrFinalized)
	require.ErrorIs(t, handle.ValidateStreamingUpdate(Usage{}), ErrFinalized)
	flushTestProvider(t, provider)
	metrics := metrytest.CollectResourceMetrics(t, provider, metricExporter)
	// Assert.
	require.Len(t, traceExporter.GetSpans(), 1)
	assert.InDelta(
		t,
		10.0,
		testInt64HistogramSum(t, metrics, metrytest.MetricSelector{Name: OutputTokenUsageMetricName}),
		1e-9,
	)
	assert.InDelta(t, 0.5, metrytest.Float64SumValue(t, metrics, metrytest.MetricSelector{Name: CostMetricName}), 1e-9)
	histogram := metrytest.FindInt64Histogram(t, metrics, metrytest.MetricSelector{Name: OutputTokenUsageMetricName})
	require.Len(t, histogram.DataPoints, 1)
	assert.Equal(t, uint64(1), histogram.DataPoints[0].Count)
	ttft := metrytest.FindFloat64Histogram(t, metrics, metrytest.MetricSelector{Name: TTFTMetricName})
	require.Len(t, ttft.DataPoints, 1)
	assert.Equal(t, uint64(1), ttft.DataPoints[0].Count)
	assert.InDelta(t, 0.0, ttft.DataPoints[0].Sum, 1e-9)
}

func TestAbortedStreamDoesNotInferMissingTotal(t *testing.T) {
	// Arrange.
	tracker, provider, metricExporter, traceExporter := newTestTrackerWithMetrics(t)
	_, handle, err := tracker.Recorder().
		StartOperation(context.Background(), Operation{Locality: ExecutionRemote, Name: profileChatOperation}, RecordingOptions{})
	require.NoError(t, err)
	// Act.
	require.NoError(t, handle.ValidateStreamingUpdate(Usage{OutputTokens: Observe(100, UnitTokens, SourceProvider)}))
	require.NoError(
		t,
		handle.Finish(
			OperationResult{Status: OperationStatusError, ErrorType: "stream_aborted", Streaming: &StreamTimings{}},
		),
	)
	flushTestProvider(t, provider)
	metrics := metrytest.CollectResourceMetrics(t, provider, metricExporter)
	// Assert.
	for _, name := range []string{InputTokenUsageMetricName, OutputTokenUsageMetricName} {
		hist := metrytest.FindInt64Histogram(t, metrics, metrytest.MetricSelector{Name: name})
		require.Len(t, hist.DataPoints, 1)
		point := hist.DataPoints[0]
		require.Equal(t, uint64(1), point.Count)
		require.Zero(t, point.Sum)
		require.Equal(t, uint64(1), point.BucketCounts[0])
		require.Equal(t, "stream_aborted", testutil.SpanStringAttr(t, point.Attributes, ErrorType))
		require.False(t, point.Attributes.HasValue(usageSourceKey))
	}
	metrytest.AssertMetricAbsent(t, metrics, metrytest.MetricSelector{Name: CostMetricName})
	metrytest.AssertMetricAbsent(t, metrics, metrytest.MetricSelector{Name: TTFTMetricName})
	span := traceExporter.GetSpans()[0]
	assert.False(t, testutil.SpanStubHasAttr(span, OutputTokens))
}

func TestInvalidStreamIntervalsRejectBeforeRecording(t *testing.T) {
	for _, event := range []StreamingCompletion{
		{TTFT: -time.Second, TotalDuration: time.Second, FirstTokenPresent: true},
		{TTFT: time.Second, TotalDuration: 0, FirstTokenPresent: true},
		{TTFT: time.Second, TotalDuration: time.Second, FirstTokenPresent: false},
		{TotalDuration: -time.Second},
	} {
		// Arrange.
		tracker, provider, metricExporter, _ := newTestTrackerWithMetrics(t)
		event.Meta.Operation = profileChatOperation
		event.Usage = Usage{InputTokens: Observe(10, UnitTokens, SourceMeasured)}
		// Act.
		err := tracker.Recorder().RecordStreamingCompletion(context.Background(), event)
		metrics := metrytest.CollectResourceMetrics(t, provider, metricExporter)
		// Assert.
		require.ErrorIs(t, err, ErrInvalidObservation)
		metrytest.AssertMetricAbsent(t, metrics, metrytest.MetricSelector{Name: InputTokenUsageMetricName})
		metrytest.AssertMetricAbsent(t, metrics, metrytest.MetricSelector{Name: OutputTokenUsageMetricName})
		metrytest.AssertMetricAbsent(t, metrics, metrytest.MetricSelector{Name: InferenceDurationMetricName})
		metrytest.AssertMetricAbsent(t, metrics, metrytest.MetricSelector{Name: ObservedOperationDurationMetricName})
	}
}

func TestInvalidFinalTimingCanBeCorrected(t *testing.T) {
	// Arrange.
	tracker, _, _ := newTestTracker(t)
	_, handle, err := tracker.Recorder().
		StartOperation(context.Background(), Operation{Locality: ExecutionRemote, Name: profileChatOperation}, RecordingOptions{})
	require.NoError(t, err)
	// Act.
	err = handle.Finish(OperationResult{Streaming: &StreamTimings{TTFT: time.Hour, FirstTokenPresent: true}})
	// Assert.
	require.ErrorIs(t, err, ErrInvalidObservation)
	require.NoError(t, handle.Finish(OperationResult{Streaming: &StreamTimings{}}))
}

func TestCompletedOperationValidatesTimingsIncludingNoop(t *testing.T) {
	// Arrange.
	tracker, provider, metricExporter, traceExporter := newTestTrackerWithMetrics(t)
	invalid := []OperationResult{
		{Duration: -time.Second},
		{Duration: time.Second, Streaming: &StreamTimings{TTFT: 2 * time.Second, FirstTokenPresent: true}},
		{Duration: time.Second, Usage: Usage{OutputTokens: Observe(-1, UnitTokens, SourceProvider)}},
	}
	// Act.
	for _, result := range invalid {
		require.ErrorIs(t, tracker.Recorder().RecordOperation(
			context.Background(),
			Operation{Locality: ExecutionRemote, Name: profileChatOperation}, result),
			ErrInvalidObservation)
		require.ErrorIs(t, NoopRecorder().RecordOperation(
			context.Background(),
			Operation{Locality: ExecutionRemote, Name: profileChatOperation}, result),
			ErrInvalidObservation)
	}
	require.ErrorIs(t, tracker.RecordInteraction(context.Background(),
		Meta{Duration: -time.Second}, Payload{}, Usage{}), ErrInvalidObservation)
	flushTestProvider(t, provider)
	metrics := metrytest.CollectResourceMetrics(t, provider, metricExporter)
	// Assert: invalid completed observations don't create even partial writes.
	require.Empty(t, traceExporter.GetSpans())
	metrytest.AssertMetricAbsent(t, metrics, metrytest.MetricSelector{Name: InputTokenUsageMetricName})
	metrytest.AssertMetricAbsent(t, metrics, metrytest.MetricSelector{Name: OutputTokenUsageMetricName})
	metrytest.AssertMetricAbsent(t, metrics, metrytest.MetricSelector{Name: InferenceDurationMetricName})
	metrytest.AssertMetricAbsent(t, metrics, metrytest.MetricSelector{Name: ObservedOperationDurationMetricName})
}

func TestCompletedOperationEmitsFinalStreamingQuality(t *testing.T) {
	// Arrange.
	tracker, provider, metricExporter, _ := newTestTrackerWithMetrics(t)
	result := OperationResult{
		Duration:  3 * time.Second,
		Usage:     Usage{OutputTokens: Observe(10, UnitTokens, SourceProvider)},
		Streaming: &StreamTimings{TTFT: time.Second, FirstTokenPresent: true},
	}
	// Act.
	require.NoError(t, tracker.Recorder().RecordOperation(
		context.Background(), Operation{Locality: ExecutionRemote, Name: profileChatOperation}, result))
	metrics := metrytest.CollectResourceMetrics(t, provider, metricExporter)
	// Assert: the completed DTO path doesn't silently ignore streaming metadata.
	assert.InDelta(
		t,
		1,
		metrytest.Float64HistogramSum(t, metrics, metrytest.MetricSelector{Name: TTFTMetricName}),
		1e-9,
	)
	assert.InDelta(
		t,
		5,
		metrytest.Float64HistogramSum(
			t,
			metrics,
			metrytest.MetricSelector{Name: DerivedOutputTokensPerSecondMetricName},
		),
		1e-9,
	)
	assert.InDelta(
		t,
		10,
		testInt64HistogramSum(t, metrics, metrytest.MetricSelector{Name: OutputTokenUsageMetricName}),
		1e-9,
	)
}

func TestCancelledStreamPreservesObservedFirstTokenWithoutFinalUsage(t *testing.T) {
	for _, present := range []bool{false, true} {
		t.Run(map[bool]string{false: "before first token", true: "after first token"}[present], func(t *testing.T) {
			// Arrange: caller-observed stream cancellation at 100ms. First token, when
			// observed, arrived at 20ms. Completed DTOs need no wall-clock sleeps.
			tracker, provider, metricExporter, traceExporter := newTestTrackerWithMetrics(t)
			streamCtx, cancel := context.WithCancel(t.Context())
			cancel()
			event := StreamingCompletion{
				Meta: Meta{
					Operation: profileChatOperation,
					Status:    OperationStatusError,
					ErrorType: string(ErrorClassCancelled),
				},
				TotalDuration:     100 * time.Millisecond,
				FirstTokenPresent: present,
			}
			if present {
				event.TTFT = 20 * time.Millisecond
			}
			// Act: the cancelled context still supplies explicit telemetry facts.
			require.NoError(t, tracker.Recorder().RecordStreamingCompletion(streamCtx, event))
			flushTestProvider(t, provider)
			metrics := metrytest.CollectResourceMetrics(t, provider, metricExporter)
			// Assert: outcome and final measurement presence are independent of TTFT.
			spans := traceExporter.GetSpans()
			require.Len(t, spans, 1)
			require.Equal(t, "Error", spans[0].Status.Code.String())
			require.Equal(t, string(ErrorClassCancelled), testutil.SpanStubStringAttr(t, spans[0], ErrorType))
			for _, key := range []string{InputTokens, OutputTokens, UsageCost} {
				require.False(t, testutil.SpanStubHasAttr(spans[0], key))
			}
			for _, name := range []string{InputTokenUsageMetricName, OutputTokenUsageMetricName} {
				hist := metrytest.FindInt64Histogram(t, metrics, metrytest.MetricSelector{Name: name})
				require.Len(t, hist.DataPoints, 1)
				require.Zero(t, hist.DataPoints[0].Sum)
				require.Equal(t, "cancelled", testutil.SpanStringAttr(t, hist.DataPoints[0].Attributes, ErrorType))
			}
			for _, name := range []string{CostMetricName, DerivedOutputTokensPerSecondMetricName, DerivedMeanOutputTokenIntervalMetricName} {
				metrytest.AssertMetricAbsent(t, metrics, metrytest.MetricSelector{Name: name})
			}
			require.InDelta(
				t,
				0.100,
				metrytest.Float64HistogramSum(
					t,
					metrics,
					metrytest.MetricSelector{Name: ObservedOperationDurationMetricName},
				),
				1e-9,
			)
			if present {
				histogram := metrytest.FindFloat64Histogram(t, metrics, metrytest.MetricSelector{Name: TTFTMetricName})
				require.Len(t, histogram.DataPoints, 1)
				require.Equal(t, uint64(1), histogram.DataPoints[0].Count)
				require.InDelta(t, 0.020, histogram.DataPoints[0].Sum, 1e-9)
			} else {
				metrytest.AssertMetricAbsent(t, metrics, metrytest.MetricSelector{Name: TTFTMetricName})
			}
		})
	}
}

func streamFixture(t *testing.T) (*Tracker, *tracetest.InMemoryExporter, func() metricdata.ResourceMetrics) {
	t.Helper()
	out := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(out))
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() {
		require.NoError(t, tp.Shutdown(context.Background()))
		require.NoError(t, mp.Shutdown(context.Background()))
	})
	p, err := metry.FromSDK(
		metry.SDKDependencies{TracerProvider: tp, MeterProvider: mp, Propagator: propagation.TraceContext{}},
	)
	require.NoError(t, err)
	tr, err := NewTrackerFromProvider(p)
	require.NoError(t, err)
	return tr, out, func() metricdata.ResourceMetrics {
		var data metricdata.ResourceMetrics
		require.NoError(t, reader.Collect(t.Context(), &data))
		return data
	}
}

func TestFoldedStreamCancelled(t *testing.T) {
	for _, tc := range []struct {
		name   string
		first  bool
		delay  time.Duration
		priced bool
	}{
		{"before", false, 0, false}, {"after", true, 20 * time.Millisecond, true}, {"zero", true, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Arrange.
				tr, out, collect := streamFixture(t)
				ctx, cancel := context.WithCancel(t.Context())
				start := time.Now()
				_, h, err := tr.Recorder().
					StartOperation(ctx, Operation{Name: "chat", Locality: ExecutionRemote}, RecordingOptions{})
				require.NoError(t, err)
				fold, err := NewUsageFold(UsageDelta, UnitTokens, SourceProvider)
				require.NoError(t, err)
				time.Sleep(tc.delay)
				result := OperationResult{
					Status:    OperationStatusError,
					ErrorType: "cancelled",
					Streaming: &StreamTimings{FirstTokenPresent: tc.first, TTFT: time.Since(start)},
				}
				if tc.first {
					v := Observe(2, UnitTokens, SourceProvider)
					require.NoError(t, h.ValidateStreamingUpdate(Usage{OutputTokens: v}))
					require.NoError(t, fold.Push(1, UsageDelta, v, false))
				}
				if tc.priced {
					result.Usage.Cost = Observe(0.7, UnitCurrency, SourceProvider)
					result.Usage.Currency = "USD"
				}
				// Act.
				time.Sleep(100*time.Millisecond - tc.delay)
				cancel()
				require.Empty(t, out.GetSpans())
				require.Empty(t, collect().ScopeMetrics)
				require.NoError(t, h.Finish(result))
				// Assert.
				data := collect()
				require.Len(t, out.GetSpans(), 1)
				require.False(t, testutil.SpanStubHasAttr(out.GetSpans()[0], OutputTokens))
				assertCancelledStream(t, data, tc.first, tc.delay, tc.priced)
			})
		})
	}
}

func TestFoldedStreamConcurrentFinish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Arrange.
		tr, out, collect := streamFixture(t)
		_, h, err := tr.Recorder().
			StartOperation(t.Context(), Operation{Name: "chat", Locality: ExecutionRemote}, RecordingOptions{})
		require.NoError(t, err)
		fold, err := NewUsageFold(UsageDelta, UnitTokens, SourceProvider)
		require.NoError(t, err)
		for i, v := range []int{2, 3} {
			m := Observe(v, UnitTokens, SourceProvider)
			require.NoError(t, h.ValidateStreamingUpdate(Usage{OutputTokens: m}))
			require.NoError(t, fold.Push(uint64(i+1), UsageDelta, m, i == 1))
			require.Empty(t, collect().ScopeMetrics)
		}
		total, err := fold.End()
		require.NoError(t, err)
		time.Sleep(time.Second)
		result := OperationResult{
			Status:    OperationStatusOK,
			Streaming: &StreamTimings{FirstTokenPresent: true},
			Usage:     Usage{OutputTokens: total},
		}
		// Act.
		var wg sync.WaitGroup
		outcomes := make(chan error, 32)
		for range cap(outcomes) {
			wg.Go(func() { outcomes <- h.Finish(result) })
		}
		wg.Wait()
		close(outcomes)
		// Assert.
		wins := 0
		for err := range outcomes {
			if err == nil {
				wins++
			} else {
				require.ErrorIs(t, err, ErrFinalized)
			}
		}
		require.Equal(t, 1, wins)
		require.ErrorIs(t, h.Finish(result), ErrFinalized)
		data := collect()
		spans := out.GetSpans()
		require.Len(t, spans, 1)
		obs := projectLifecycleWire(t, tr.Profile(), spans)[0]
		obs.Accounting.ActualSpans = len(spans)
		obs.Accounting.Expected = []AccountingMeasurement{
			{Instrument: InferenceDurationMetricName, Count: 1, Total: 1},
			{Instrument: TTFTMetricName, Count: 1},
			{Instrument: DerivedOutputTokensPerSecondMetricName, Count: 1, Total: 5},
			{Instrument: DerivedMeanOutputTokenIntervalMetricName, Count: 1, Total: 0.25},
			{Instrument: OutputTokenUsageMetricName, Count: 1, IntegerTotal: 5},
		}
		for _, name := range []string{InferenceDurationMetricName, TTFTMetricName, DerivedOutputTokensPerSecondMetricName, DerivedMeanOutputTokenIntervalMetricName} {
			obs.Accounting.Actual = append(obs.Accounting.Actual, projectFloatAccounting(t, data, name))
		}
		hist := metrytest.FindInt64Histogram(t, data, metrytest.MetricSelector{Name: OutputTokenUsageMetricName})
		require.Len(t, hist.DataPoints, 1)
		point := hist.DataPoints[0]
		obs.Accounting.Actual = append(
			obs.Accounting.Actual,
			AccountingMeasurement{Instrument: OutputTokenUsageMetricName, Count: point.Count, IntegerTotal: point.Sum},
		)
		checkProjectedBoundary(t, tr.Contract(), obs, true)
		obs.Accounting.Actual[len(obs.Accounting.Actual)-1].Count++
		checkProjectedBoundary(t, tr.Contract(), obs, false)
	})
}

func assertCancelledStream(
	t *testing.T,
	data metricdata.ResourceMetrics,
	first bool,
	delay time.Duration,
	priced bool,
) {
	t.Helper()
	require.InDelta(t, 0.1, projectFloatAccounting(t, data, InferenceDurationMetricName).Total, 0)
	for _, name := range []string{DerivedOutputTokensPerSecondMetricName, DerivedMeanOutputTokenIntervalMetricName} {
		metrytest.AssertMetricAbsent(t, data, metrytest.MetricSelector{Name: name})
	}
	for _, name := range []string{InputTokenUsageMetricName, OutputTokenUsageMetricName} {
		hist := metrytest.FindInt64Histogram(t, data, metrytest.MetricSelector{Name: name})
		require.Len(t, hist.DataPoints, 1)
		point := hist.DataPoints[0]
		require.EqualValues(t, 1, point.Count)
		require.Zero(t, point.Sum)
		require.False(t, point.Attributes.HasValue(usageSourceKey))
		require.Equal(t, "cancelled", testutil.SpanStringAttr(t, point.Attributes, ErrorType))
	}
	if first {
		point := projectFloatAccounting(t, data, TTFTMetricName)
		require.EqualValues(t, 1, point.Count)
		require.InDelta(t, delay.Seconds(), point.Total, 0)
	} else {
		metrytest.AssertMetricAbsent(t, data, metrytest.MetricSelector{Name: TTFTMetricName})
	}
	if priced {
		require.InDelta(
			t,
			0.7,
			metrytest.Float64SumValue(t, data, metrytest.MetricSelector{Name: CostMetricName}),
			0,
		)
	} else {
		metrytest.AssertMetricAbsent(t, data, metrytest.MetricSelector{Name: CostMetricName})
	}
}
