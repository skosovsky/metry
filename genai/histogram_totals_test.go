package genai

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric"

	"github.com/skosovsky/metry/testutil"

	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/skosovsky/metry/metrytest"
)

// Split inclusive token instruments carry no token-component dimension.
func testInt64HistogramSum(
	t *testing.T,
	metrics metricdata.ResourceMetrics,
	selector metrytest.MetricSelector,
) float64 {
	t.Helper()
	histogram := metrytest.FindInt64Histogram(t, metrics, selector)
	var total int64
	for _, point := range histogram.DataPoints {
		total += point.Sum
	}
	return float64(total)
}

type countedHistogram struct {
	metric.Int64Histogram

	writes int
}

func (h *countedHistogram) Record(ctx context.Context, value int64, opts ...metric.RecordOption) {
	h.writes++
	h.Int64Histogram.Record(ctx, value, opts...)
}

func TestFailureHistogramEvidence(t *testing.T) {
	// Arrange.
	tr, p, reader, spans := newTestTrackerWithMetrics(t)
	input := &countedHistogram{Int64Histogram: tr.metrics.InputTokenUsage}
	output := &countedHistogram{Int64Histogram: tr.metrics.OutputTokenUsage}
	tr.metrics.InputTokenUsage = input
	tr.metrics.OutputTokenUsage = output
	cases := []OperationResult{
		{
			Status: OperationStatusOK,
			Usage: Usage{
				InputTokens:  Observe(4, UnitTokens, SourceMeasured),
				OutputTokens: Observe(5, UnitTokens, SourceProvider),
			},
		},
		{Status: OperationStatusOK, Usage: Usage{InputTokens: Observe(0, UnitTokens, SourceProvider)}},
		{
			Status:    OperationStatusError,
			ErrorType: "timeout",
			Usage:     Usage{OutputTokens: Observe(2, UnitTokens, SourceMeasured)},
		},
		{Status: OperationStatusError, ErrorType: "unavailable"},
		{Status: OperationStatusError, ErrorType: "cancelled"},
	}
	// Act.
	for _, result := range cases {
		_, h, err := tr.Recorder().
			StartOperation(t.Context(), Operation{Name: "chat", Locality: ExecutionRemote}, RecordingOptions{})
		require.NoError(t, err)
		require.NoError(t, h.Finish(result))
		require.ErrorIs(t, h.Finish(result), ErrFinalized)
	}
	flushTestProvider(t, p)
	rm := metrytest.CollectResourceMetrics(t, p, reader)
	// Assert.
	require.Equal(t, 5, input.writes)
	require.Equal(t, 4, output.writes)
	require.Len(t, spans.GetSpans(), 5)
	for i, span := range spans.GetSpans() {
		require.Equal(t, cases[i].Usage.InputTokens.Present, testutil.SpanStubHasAttr(span, InputTokens))
		require.Equal(t, cases[i].Usage.OutputTokens.Present, testutil.SpanStubHasAttr(span, OutputTokens))
	}
	assertTokenPoints(
		t,
		rm,
		InputTokenUsageMetricName,
		map[string]int64{"/measured": 4, "/provider_reported": 0, "timeout/": 0, "unavailable/": 0, "cancelled/": 0},
	)
	assertTokenPoints(
		t,
		rm,
		OutputTokenUsageMetricName,
		map[string]int64{"/provider_reported": 5, "timeout/measured": 2, "unavailable/": 0, "cancelled/": 0},
	)
	metrytest.AssertMetricAbsent(t, rm, metrytest.MetricSelector{Name: CostMetricName})
}

func assertTokenPoints(t *testing.T, rm metricdata.ResourceMetrics, name string, want map[string]int64) {
	t.Helper()
	hist := metrytest.FindInt64Histogram(t, rm, metrytest.MetricSelector{Name: name})
	bounds := []float64{1, 4, 16, 64, 256, 1024, 4096, 16384, 65536, 262144, 1048576, 4194304, 16777216, 67108864}
	require.Len(t, hist.DataPoints, len(want))
	for _, point := range hist.DataPoints {
		class, _ := point.Attributes.Value(ErrorType)
		source, _ := point.Attributes.Value(usageSourceKey)
		key := class.AsString() + "/" + source.AsString()
		require.Contains(t, want, key)
		require.Equal(t, want[key], point.Sum)
		require.Equal(t, uint64(1), point.Count)
		require.Equal(t, bounds, point.Bounds)
		buckets := make([]uint64, len(bounds)+1)
		index, _ := slices.BinarySearch(bounds, float64(want[key]))
		buckets[index] = 1
		require.Equal(t, buckets, point.BucketCounts)
		delete(want, key)
	}
	require.Empty(t, want)
}

func TestNewInstrumentOverflow(t *testing.T) {
	// Arrange.
	profile := DefaultProfile()
	profile.SeriesBudget = minSeriesBudget
	require.Error(t, profile.Validate())
	restrictTestErrorClasses(&profile)
	for i, d := range profile.Dimensions {
		if d.Key == RequestModel || d.Key == AgentName {
			for j := range 40 {
				profile.Dimensions[i].Values = append(profile.Dimensions[i].Values, fmt.Sprintf("label%d", j))
			}
		}
	}
	tr, p, reader, _ := newTestTrackerWithMetrics(t, WithProfile(profile))
	// Act.
	for i := range 40 {
		name := fmt.Sprintf("label%d", i)
		for _, op := range []string{"chat", "embeddings"} {
			_, h, err := tr.Recorder().
				StartOperation(t.Context(), Operation{Name: op, Locality: ExecutionRemote, Model: name}, RecordingOptions{})
			require.NoError(t, err)
			require.NoError(t, h.Finish(OperationResult{Status: OperationStatusError, ErrorType: "cancelled"}))
		}
		for _, locality := range []ExecutionLocality{ExecutionLocal, ExecutionRemote} {
			_, h, err := tr.StartAgent(t.Context(), AgentInvocation{Name: name, Locality: locality}, RecordingOptions{})
			require.NoError(t, err)
			require.NoError(
				t,
				h.Finish(InvocationResult{Status: OperationStatusError, ErrorClass: ErrorClassCancelled}),
			)
		}
	}
	flushTestProvider(t, p)
	rm := metrytest.CollectResourceMetrics(t, p, reader)
	// Assert.
	for _, name := range []string{InferenceDurationMetricName, EmbeddingsDurationMetricName, InvokeAgentDurationMetricName, ClientInvokeAgentDurationMetricName} {
		hist := metrytest.FindFloat64Histogram(t, rm, metrytest.MetricSelector{Name: name})
		assertFailedOverflow(t, hist.DataPoints)
	}
	for _, name := range []string{InputTokenUsageMetricName, OutputTokenUsageMetricName, EmbeddingsInputTokenUsageMetricName} {
		hist := metrytest.FindInt64Histogram(t, rm, metrytest.MetricSelector{Name: name})
		assertFailedOverflow(t, hist.DataPoints)
	}
}

func assertFailedOverflow[N int64 | float64](t *testing.T, points []metricdata.HistogramDataPoint[N]) {
	t.Helper()
	require.LessOrEqual(t, len(points), minSeriesBudget)
	var count uint64
	overflow := false
	for _, point := range points {
		count += point.Count
		require.Equal(t, "cancelled", testutil.SpanStringAttr(t, point.Attributes, ErrorType))
		overflow = overflow || point.Attributes.HasValue(overflowKey)
	}
	require.True(t, overflow)
	require.Equal(t, uint64(40), count)
}
func TestIntervalHistogramMatchesSpanOnFinishAndClose(t *testing.T) {
	for _, tc := range []struct {
		name, metric string
		close        bool
	}{
		{"chat", InferenceDurationMetricName, false},
		{"chat", InferenceDurationMetricName, true},
		{"embeddings", EmbeddingsDurationMetricName, false},
		{"embeddings", EmbeddingsDurationMetricName, true},
		{"tool", ToolDurationMetricName, false},
		{"tool", ToolDurationMetricName, true},
	} {
		t.Run(fmt.Sprintf("%s_close=%t", tc.name, tc.close), func(t *testing.T) {
			// Arrange.
			tr, p, reader, exporter := newTestTrackerWithMetrics(t)
			ctx := t.Context()
			// Act.
			var finish, closeHandle func() error
			if tc.name == "tool" {
				_, h, err := tr.Recorder().StartTool(ctx, ToolCall{Name: "lookup"})
				require.NoError(t, err)
				closeHandle = h.Close
				finish = func() error { return h.Finish(ToolResult{Status: OperationStatusOK}) }
			} else {
				_, h, err := tr.Recorder().
					StartOperation(ctx, Operation{Name: tc.name, Locality: ExecutionRemote}, RecordingOptions{})
				require.NoError(t, err)
				closeHandle = h.Close
				finish = func() error { return h.Finish(OperationResult{Status: OperationStatusOK}) }
			}
			if tc.close {
				finish = closeHandle
			}
			require.NoError(t, finish())
			flushTestProvider(t, p)
			rm := metrytest.CollectResourceMetrics(t, p, reader)
			// Assert.
			spans := exporter.GetSpans()
			require.Len(t, spans, 1)
			point := projectFloatAccounting(t, rm, tc.metric)
			require.Equal(t, uint64(1), point.Count)
			spanSeconds := spans[0].EndTime.Sub(spans[0].StartTime).Seconds()
			require.InDelta(t, spanSeconds, point.Total, 0)
		})
	}
}
