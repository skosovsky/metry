package main

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/skosovsky/metry"
	"github.com/skosovsky/metry/genai"
	"github.com/skosovsky/metry/metrytest"
	"github.com/skosovsky/metry/testutil"
)

func TestCompletionAndDelivery(t *testing.T) {
	for _, sample := range []bool{true, false} {
		// Arrange.
		sampler, want := metry.NeverSample(), 0
		if sample {
			sampler, want = metry.AlwaysSample(), 5
		}
		mem := testutil.NewInMemoryMetricExporter()
		p, out := metrytest.NewTestProvider(t, metry.WithSampler(sampler), metry.WithMetricExporter(mem.SDKExporter()))
		h, err := newHost(p)
		require.NoError(t, err)
		// Act.
		require.NoError(t, h.demo(t.Context()))
		require.NoError(t, p.ForceFlush(t.Context()))
		// Assert.
		require.Len(t, out.GetSpans(), want)
		require.Len(t, h.completed, 4)
		sum := metrytest.FindInt64Sum(t, *mem.LastResourceMetrics(), metrytest.MetricSelector{Name: counterName})
		require.Len(t, sum.DataPoints, 4)
		counts := map[string]int64{}
		for _, point := range sum.DataPoints {
			require.Equal(t, 2, point.Attributes.Len())
			require.True(t, point.Attributes.HasValue("verdict"))
			v, _ := point.Attributes.Value("check_version")
			require.Equal(t, attribute.StringValue(version), v)
			verdict, _ := point.Attributes.Value("verdict")
			counts[verdict.AsString()] += point.Value
		}
		require.Equal(t, map[string]int64{"pass": 1, "fail": 1, "skipped": 1, "error": 1}, counts)
		// Negative control. An incorrect second Add increments the cumulative total.
		h.counter.Add(t.Context(), 1, labels("error"))
		require.NoError(t, p.ForceFlush(t.Context()))
		require.EqualValues(
			t,
			5,
			metrytest.Int64SumValue(t, *mem.LastResourceMetrics(), metrytest.MetricSelector{Name: counterName}),
		)
	}
}

func TestStandaloneIdentityAndGrouping(t *testing.T) {
	// Arrange.
	ctx := t.Context()
	require.False(t, trace.SpanContextFromContext(ctx).IsValid())
	p, out := metrytest.NewTestProvider(t)
	h, err := newHost(p)
	require.NoError(t, err)
	zero := 0.0
	a := assessment("a", 1, genai.EvaluationSucceeded, &zero)
	b := assessment("b", 1, genai.EvaluationSucceeded, &zero)
	skipped := assessment("b", 1, genai.EvaluationSkipped, nil)
	require.NotEqual(t, a.ObservationID, b.ObservationID)
	require.NotEqual(t, a.ObservationID, assessment("a", 2, genai.EvaluationSucceeded, &zero).ObservationID)
	// Act.
	require.NoError(t, h.complete(ctx, a))
	require.NoError(t, h.complete(ctx, skipped))
	require.NoError(t, h.deliver(ctx, a.ObservationID))
	require.NoError(t, p.ForceFlush(ctx))
	// Assert.
	spans := out.GetSpans()
	require.Len(t, spans, 3)
	grouped := map[string]bool{}
	for _, s := range spans {
		require.Empty(t, s.Links)
		require.False(t, s.Parent.IsValid())
		id := testutil.SpanStubStringAttr(t, s, "metry.evaluation.observation_id")
		grouped[id] = testutil.SpanStubHasAttr(s, genai.EvaluationScore)
	}
	require.Len(t, grouped, 2)
	require.Equal(t, 1, numberScored(grouped))
	require.InDelta(t, 0.0, testutil.SpanStubFloat64Attr(t, spans[2], genai.EvaluationScore), 0)
}

func numberScored(grouped map[string]bool) int {
	n := 0
	for _, present := range grouped {
		if present {
			n++
		}
	}
	return n
}

func TestSameOutcomeSeparateCalls(t *testing.T) {
	// Arrange.
	ctx := t.Context()
	require.False(t, trace.SpanContextFromContext(ctx).IsValid())
	p, out := metrytest.NewTestProvider(t)
	h, err := newHost(p)
	require.NoError(t, err)
	one := 1.0
	// Act.
	for _, call := range []string{"first", "second"} {
		require.NoError(t, h.complete(ctx, assessment(call, 1, genai.EvaluationSucceeded, &one)))
	}
	require.NoError(t, p.ForceFlush(ctx))
	// Assert.
	require.Len(t, h.completed, 2)
	spans := out.GetSpans()
	require.Len(t, spans, 2)
	const key = "metry.evaluation.observation_id"
	require.NotEqual(t, testutil.SpanStubStringAttr(t, spans[0], key), testutil.SpanStubStringAttr(t, spans[1], key))
}
