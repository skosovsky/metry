//go:build integration

package otlp_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/skosovsky/metry/genai"
)

func TestIntegrationGenAICaptureIsolation(t *testing.T) {
	for _, mode := range []string{"ok", "error", "cancel", "panic"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange.
			received, p := newSemanticReceiver(t)
			profile := genai.DefaultProfile()
			for i, d := range profile.Dimensions {
				if d.Key == genai.ProviderName || d.Key == genai.ToolName {
					profile.Dimensions[i].Values = []string{"restricted", "open"}
				}
			}
			tr, err := genai.NewTrackerFromProvider(p, genai.WithProfile(profile), genai.WithRawPayloads())
			require.NoError(t, err)
			// Act.
			t.Run("concurrent", func(t *testing.T) {
				for _, deny := range []bool{false, true} {
					t.Run(fmt.Sprint(deny), func(t *testing.T) {
						t.Parallel()
						ctx := t.Context()
						marker := "visible-"
						if deny {
							ctx = genai.WithoutPayloads(genai.WithoutPayloads(ctx))
							marker = semanticSentinel
						}
						runNestedCapture(ctx, t, tr, mode, marker)
					})
				}
			})
			require.NoError(t, p.ForceFlush(t.Context()))
			// Assert. Decoders reject the private marker anywhere in either protobuf.
			received.mu.Lock()
			defer received.mu.Unlock()
			var res *resourcepb.Resource
			spans := decodedSemanticSpans(t, received.traces, &res)
			metrics := decodedSemanticMetrics(t, received.metrics, res)
			require.Len(t, spans, 8)
			assertCaptureSpans(t, spans, mode)
			require.NotContains(t, fmt.Sprint(metrics), "visible-")
			for _, name := range []string{genai.InferenceDurationMetricName, genai.InputTokenUsageMetricName, genai.ToolDurationMetricName} {
				key := genai.ProviderName
				if name == genai.ToolDurationMetricName {
					key = genai.ToolName
				}
				var labels []string
				var count uint64
				var total float64
				for _, point := range metrics[name].GetHistogram().GetDataPoints() {
					labels = append(labels, wireAttribute(point.GetAttributes(), key).GetStringValue())
					require.EqualValues(t, 1, point.GetCount())
					require.Positive(t, point.GetSum())
					if name == genai.InputTokenUsageMetricName {
						require.InDelta(t, 5, point.GetSum(), 0)
					}
					count += point.GetCount()
					total += point.GetSum()
				}
				require.ElementsMatch(t, []string{"open", "restricted"}, labels)
				require.Equal(t, uint64(2), count, name)
				require.Positive(t, total)
				if name == genai.InputTokenUsageMetricName {
					require.InDelta(t, 10, total, 0)
				}
			}
		})
	}
}

func runNestedCapture(ctx context.Context, t *testing.T, tr *genai.Tracker, mode, marker string) {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	branch := "open"
	if marker == semanticSentinel {
		branch = "restricted"
	}
	r := tr.Recorder().ForProvider(branch)
	child, h, err := r.StartOperation(
		ctx,
		genai.Operation{Name: "chat", Locality: genai.ExecutionRemote},
		genai.RecordingOptions{},
	)
	require.NoError(t, err)
	_, tool, err := r.StartTool(
		child,
		genai.ToolCall{Name: branch, Arguments: fmt.Sprintf(`{"x":"%sargument"}`, marker)},
	)
	require.NoError(t, err)
	require.NoError(
		t,
		tool.Finish(genai.ToolResult{Status: genai.OperationStatusOK, Result: fmt.Sprintf(`{"x":"%sresult"}`, marker)}),
	)
	_, find, err := r.StartRetrieval(
		child,
		"find",
		genai.RetrievalRequest{Provider: branch, Query: marker + "query", Locality: genai.ExecutionLocal},
	)
	require.NoError(t, err)
	require.NoError(
		t,
		find.Finish(
			genai.RetrievalResult{
				ReturnedDocuments: 1,
				Documents:         []genai.RetrievalDocument{{ID: marker + "document"}},
			},
		),
	)
	require.NoError(
		t,
		tr.EvaluationRecorder().
			Record(child, genai.Evaluation{ObservationID: branch, Metric: genai.EvaluationFaithfulness, Status: genai.EvaluationSucceeded, Outcome: "pass", Reasoning: marker + "reasoning"}),
	)
	parts := func(s string) []genai.ContentPart { return []genai.ContentPart{{Type: "text", Content: marker + s}} }
	result := genai.OperationResult{Status: genai.OperationStatusOK, Payload: genai.Payload{
		SystemInstructions: parts("instructions"),
		InputMessages:      []genai.Message{{Role: "user", Parts: parts("input")}},
		OutputMessages:     []genai.Message{{Role: "assistant", Parts: parts("output")}},
	}, Usage: genai.Usage{InputTokens: genai.Observe(5, genai.UnitTokens, genai.SourceMeasured)}}
	invalid := result
	invalid.ErrorType = marker + "invalid"
	diagnostic := h.Finish(invalid)
	require.ErrorIs(t, diagnostic, genai.ErrInvalidObservation)
	require.NotContains(t, diagnostic.Error(), marker)
	defer func() { require.ErrorIs(t, h.Finish(result), genai.ErrFinalized) }()
	if mode != "ok" {
		result.Status = genai.OperationStatusError
		result.ErrorType = "internal"
	}
	switch mode {
	case "cancel":
		cancel()
		result.ErrorType = "cancelled"
	case "panic":
		require.PanicsWithValue(t, marker+"panic", func() {
			defer func() { require.NoError(t, h.Finish(result)) }()
			panic(marker + "panic")
		})
		return
	}
	require.NoError(t, h.Finish(result))
}

func assertCaptureSpans(t *testing.T, spans []*tracepb.Span, mode string) {
	t.Helper()
	markers := map[string][]string{
		"chat":         {"instructions", "input", "output"},
		"execute_tool": {"argument", "result"},
		"retrieval":    {"query", "document"},
		"evaluation":   {"reasoning"},
	}
	seen := make(map[string]bool)
	for _, span := range spans {
		attrs := span.GetAttributes()
		op := wireAttribute(attrs, genai.OperationName).GetStringValue()
		require.Contains(t, markers, op)
		branch := wireAttribute(attrs, genai.ProviderName).GetStringValue()
		if op == "evaluation" {
			branch = wireAttribute(attrs, "metry.evaluation.observation_id").GetStringValue()
		}
		require.Contains(t, []string{"open", "restricted"}, branch)
		require.False(t, seen[branch+op])
		seen[branch+op] = true
		if branch == "restricted" {
			require.NotContains(t, span.String(), "visible-")
			for _, key := range []string{genai.SystemInstructions, genai.InputMessages, genai.OutputMessages, genai.ToolCallArguments, genai.ToolCallResult, genai.RetrievalQuery, genai.RetrievalDocuments, genai.EvaluationExplanation} {
				require.Nil(t, wireAttribute(attrs, key))
				for _, event := range span.GetEvents() {
					require.Nil(t, wireAttribute(event.GetAttributes(), key))
				}
			}
		} else {
			for _, suffix := range markers[op] {
				require.Contains(t, span.String(), "visible-"+suffix)
			}
		}
		if op == "chat" {
			require.EqualValues(t, 5, wireAttribute(attrs, genai.InputTokens).GetIntValue())
			require.Greater(t, span.GetEndTimeUnixNano(), span.GetStartTimeUnixNano())
			status := genai.OperationStatusOK
			if mode != "ok" {
				status = genai.OperationStatusError
			}
			require.Equal(t, status, wireAttribute(attrs, genai.OperationStatus).GetStringValue())
		}
	}
}
