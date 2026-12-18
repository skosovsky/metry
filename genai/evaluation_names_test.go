package genai

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"

	"github.com/skosovsky/metry/metrytest"
	"github.com/skosovsky/metry/testutil"
)

const schemaCheck = "tool_schema_validity"

func TestEvaluationDeclaredNames(t *testing.T) {
	for _, declared := range []bool{false, true} {
		// Arrange.
		p := DefaultProfile()
		if declared {
			p.EvaluationNames = []EvaluationMetric{schemaCheck}
		}
		option := WithProfile(p)
		tr, provider, out := newTestTracker(t, option)
		c, err := NewContract(option)
		require.NoError(t, err)
		want := fingerprintPayloadLabel(string(schemaCheck))
		if declared {
			want = string(schemaCheck)
			for _, names := range [][]EvaluationMetric{p.EvaluationNames, tr.Profile().EvaluationNames, c.Profile().EvaluationNames, c.EvaluationNames(), tr.Contract().EvaluationNames()} {
				require.Equal(t, []EvaluationMetric{schemaCheck}, names)
				names[0] = "other"
			}
			require.Equal(t, []EvaluationMetric{schemaCheck}, c.EvaluationNames())
			require.Equal(t, []EvaluationMetric{schemaCheck}, tr.Contract().EvaluationNames())
		}
		zero := 0.0
		e := Evaluation{
			ObservationID: "attempt-1",
			Metric:        schemaCheck,
			Status:        EvaluationSucceeded,
			Score:         &zero,
			Reasoning:     "private",
		}
		// Act.
		for range 2 {
			require.NoError(t, tr.EvaluationRecorder().Record(t.Context(), e))
		}
		flushTestProvider(t, provider)
		// Assert.
		spans := out.GetSpans()
		require.Len(t, spans, 2)
		for _, s := range spans {
			require.Len(t, s.Events, 1)
			for _, attrs := range [][]attribute.KeyValue{s.Attributes, s.Events[0].Attributes} {
				set := attribute.NewSet(attrs...)
				name, ok := set.Value(EvaluationMetricName)
				require.True(t, ok)
				require.Equal(t, want, name.AsString())
				score, ok := set.Value(EvaluationScore)
				require.True(t, ok)
				require.Equal(t, attribute.Float64Value(0), score)
				require.False(t, set.HasValue(EvaluationExplanation))
			}
			require.Equal(
				t,
				fingerprintPayloadLabel(e.ObservationID),
				testutil.SpanStubStringAttr(t, s, evaluationObservationKey),
			)
		}
	}
}

func TestEvaluationNameValidation(t *testing.T) {
	// Arrange.
	_, provider, out := newTestTracker(t)
	p := DefaultProfile()
	p.Dimensions = append(p.Dimensions, Dimension{Key: EvaluationMetricName, Values: []string{string(schemaCheck)}})
	require.ErrorIs(t, p.Validate(), ErrInvalidObservation)
	names := make([]EvaluationMetric, 129)
	for i := range names {
		names[i] = EvaluationMetric(string(rune('a'+i/26)) + string(rune('a'+i%26)))
	}
	names[0] = EvaluationMetric(strings.Repeat("a", 80))
	p = DefaultProfile()
	p.EvaluationNames = names[:128]
	require.NoError(t, p.Validate())
	for _, bad := range [][]EvaluationMetric{names, {schemaCheck, schemaCheck}, {EvaluationFaithfulness}, {""}, {"A"}, {"a.b"}, {"a\n"}, {"1a"}, {"ασ"}, {EvaluationMetric(strings.Repeat("a", 81))}} {
		p.EvaluationNames = bad
		// Act.
		_, contractErr := NewContract(WithProfile(p))
		_, trackerErr := NewTrackerFromProvider(provider, WithProfile(p))
		// Assert.
		require.ErrorIs(t, p.Validate(), ErrInvalidObservation)
		require.ErrorIs(t, contractErr, ErrInvalidObservation)
		require.ErrorIs(t, trackerErr, ErrInvalidObservation)
	}
	flushTestProvider(t, provider)
	require.Empty(t, out.GetSpans())
}

func TestEvaluationLinkedRootLeavesCompletedTargetIntact(t *testing.T) {
	// Arrange.
	tr, p, out := newTestTracker(t)
	h := metrytest.AsyncHandleFromSpan(t, p, "app", "target")
	flushTestProvider(t, p)
	before := out.GetSpans()
	require.Len(t, before, 1)
	e := successfulEvaluation()
	e.TraceReference = &h
	// Act.
	require.NoError(t, tr.EvaluationRecorder().Record(t.Context(), e))
	flushTestProvider(t, p)
	// Assert.
	spans := out.GetSpans()
	require.Len(t, spans, 2)
	require.Equal(t, before[0], spans[0])
	testutil.AssertLinkBasedAsyncSpan(t, spans[1], spans[0])
}

func TestEvaluationNamesDoNotInheritProviderSentinel(t *testing.T) {
	// Arrange.
	tr, p, out := newTestTracker(t)
	e := successfulEvaluation()
	e.Metric = "unknown"
	// Act.
	require.NoError(t, tr.EvaluationRecorder().Record(t.Context(), e))
	flushTestProvider(t, p)
	// Assert.
	spans := out.GetSpans()
	require.Len(t, spans, 1)
	require.Len(t, spans[0].Events, 1)
	for _, attrs := range [][]attribute.KeyValue{spans[0].Attributes, spans[0].Events[0].Attributes} {
		set := attribute.NewSet(attrs...)
		value, ok := set.Value(EvaluationMetricName)
		require.True(t, ok)
		require.Equal(t, fingerprintPayloadLabel(string(e.Metric)), value.AsString())
	}
}
