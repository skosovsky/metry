package genai

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/baggage"

	"github.com/skosovsky/metry"
	"github.com/skosovsky/metry/metrytest"
	"github.com/skosovsky/metry/testutil"
)

type captureProbe struct{ calls atomic.Int32 }

func (p *captureProbe) SanitizePayload(v Payload) Payload          { p.calls.Add(1); return v }
func (p *captureProbe) SanitizeToolCall(v ToolCall) ToolCall       { p.calls.Add(1); return v }
func (p *captureProbe) SanitizeToolResult(v ToolResult) ToolResult { p.calls.Add(1); return v }
func (p *captureProbe) ParseRequest(any) (Payload, Meta, error) {
	p.calls.Add(1)
	return Payload{}, Meta{Operation: "chat"}, nil
}
func (p *captureProbe) ParseResponse(any) (ResponseObservation, error) {
	p.calls.Add(1)
	return ResponseObservation{}, nil
}

func sampleCapture() Payload {
	return Payload{
		InputMessages: []Message{{Role: "user", Parts: []ContentPart{{Type: "text", Content: "private-body"}}}},
	}
}

func TestCaptureSkipsCallbacks(t *testing.T) {
	// Arrange.
	probe := new(captureProbe)
	tr, p, out := newTestTracker(t, WithPayloadPolicy(probe))
	ctx := WithoutPayloads(t.Context())
	r := tr.Recorder()
	payload := sampleCapture()
	// Act.
	require.NoError(t, tr.RecordInteraction(ctx, Meta{Operation: "chat"}, payload, Usage{}))
	require.NoError(
		t,
		r.RecordOperation(ctx, Operation{Name: "chat"}, OperationResult{Payload: payload, Duration: time.Second}),
	)
	nested, h, err := r.StartOperation(ctx, Operation{Name: "chat", Locality: ExecutionRemote}, RecordingOptions{})
	require.NoError(t, err)
	require.NoError(t, h.Finish(OperationResult{Payload: payload}))
	_, span, grant, err := tr.StartHostSpan(nested, "host", "owner")
	require.NoError(t, err)
	require.NoError(t, grant.Apply(span, SpanEnrichment{Payload: payload}))
	span.End()
	_, tool, err := r.StartTool(nested, ToolCall{Name: "lookup", Arguments: `{"q":"private-body"}`})
	require.NoError(t, err)
	require.NoError(t, tool.Finish(ToolResult{Status: OperationStatusOK, Result: `{"result":"private-body"}`}))
	_, retrieval, err := r.StartRetrieval(
		nested,
		"find",
		RetrievalRequest{Locality: ExecutionLocal, Query: "private-body"},
	)
	require.NoError(t, err)
	require.NoError(
		t,
		retrieval.Finish(RetrievalResult{ReturnedDocuments: 1, Documents: []RetrievalDocument{{ID: "private-body"}}}),
	)
	handle, err := r.StartAsync(nested, "origin")
	require.NoError(t, err)
	require.NoError(t, tr.RecordAsyncFeedback(nested, handle, 1, "private-body"))
	evaluation := successfulEvaluation()
	evaluation.Reasoning = "private-body"
	require.NoError(t, tr.EvaluationRecorder().Record(nested, evaluation))
	adapterErr := tr.RecordModelInteraction(nested, probe, "private-body", "private-body")
	flushTestProvider(t, p)
	// Assert.
	require.ErrorIs(t, adapterErr, ErrInvalidObservation)
	require.Zero(t, probe.calls.Load())
	require.Len(t, out.GetSpans(), 9)
	for _, s := range out.GetSpans() {
		for _, k := range []string{InputMessages, ToolCallArguments, ToolCallResult, RetrievalQuery, RetrievalDocuments, EvaluationExplanation} {
			require.False(t, testutil.SpanStubHasAttr(s, k), s.Name)
		}
	}
	require.NoError(t, tr.RecordInteraction(t.Context(), Meta{Operation: "chat"}, payload, Usage{}))
	require.EqualValues(t, 1, probe.calls.Load())
}

func TestCaptureReferenceIndependence(t *testing.T) {
	for _, tc := range []struct {
		name      string
		body, ref bool
	}{
		{"none", true, true}, {"body", false, true}, {"reference", true, false}, {"both", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			tr, p, out := newTestTracker(t, WithRawPayloads())
			ctx := t.Context()
			if !tc.body {
				ctx = WithoutPayloads(ctx)
			}
			if !tc.ref {
				ctx = WithoutRawReferences(ctx)
			}
			// Act.
			child, tool, err := tr.Recorder().
				StartTool(ctx, ToolCall{Name: "lookup", CallID: "private-ref", Arguments: `{"k":"private-body"}`})
			require.NoError(t, err)
			snapshot, err := metry.TraceSnapshotFromContext(child)
			require.NoError(t, err)
			require.NoError(t, tool.Close())
			origin, err := tr.Recorder().StartAsync(child, "private-ref")
			require.NoError(t, err)
			require.NoError(t, tr.Recorder().RecordAsyncResult(child, origin, AsyncResult{Name: "private-ref"}))
			restored, err := p.ContextWithTraceSnapshot(t.Context(), snapshot)
			require.NoError(t, err)
			require.NoError(t, tr.RecordInteraction(restored, Meta{Operation: "chat"}, sampleCapture(), Usage{}))
			flushTestProvider(t, p)
			// Assert.
			require.True(t, tr.Contract().RawEnabled())
			require.True(t, tr.Contract().ReferenceRawEnabled())
			require.Zero(t, baggage.FromContext(child).Len())
			spans := out.GetSpans()
			require.Len(t, spans, 4)
			require.Equal(t, tc.body, testutil.SpanStubHasAttr(spans[0], ToolCallArguments))
			require.Equal(t, tc.ref, testutil.SpanStubStringAttr(t, spans[0], ToolCallID) == "private-ref")
			require.Equal(t, tc.ref, spans[1].Name == "private-ref")
			require.Equal(t, tc.ref, spans[2].Name == "private-ref")
			require.True(t, testutil.SpanStubHasAttr(spans[3], InputMessages))
		})
	}
}

func TestCaptureCannotElevate(t *testing.T) {
	// Arrange.
	tr, p, out := newTestTracker(t)
	ctx := context.WithoutCancel(WithoutRawReferences(t.Context()))
	// Act.
	require.NoError(t, tr.RecordInteraction(ctx, Meta{Operation: "chat"}, sampleCapture(), Usage{}))
	_, tool, err := tr.Recorder().StartTool(WithoutPayloads(ctx), ToolCall{Name: "lookup", CallID: "private-ref"})
	require.NoError(t, err)
	require.NoError(t, tool.Close())
	flushTestProvider(t, p)
	// Assert.
	require.False(t, tr.Contract().RawEnabled())
	require.NotContains(t, fmt.Sprint(out.GetSpans()), "private-")
	require.False(t, testutil.SpanStubHasAttr(out.GetSpans()[0], InputMessages))
}

func TestCaptureHostOwnsExtraAttributes(t *testing.T) {
	// Arrange.
	tr, p, out := newTestTracker(t, WithRawPayloads())
	ctx := WithoutRawReferences(WithoutPayloads(t.Context()))
	// Act.
	err := tr.Recorder().
		RecordOperation(ctx, Operation{Name: "chat"}, OperationResult{Payload: sampleCapture()}, metry.StringAttribute("host.field", "direct"))
	require.NoError(t, err)
	flushTestProvider(t, p)
	// Assert.
	s := out.GetSpans()
	require.Len(t, s, 1)
	require.Equal(t, "direct", testutil.SpanStubStringAttr(t, s[0], "host.field"))
	require.False(t, testutil.SpanStubHasAttr(s[0], InputMessages))
}

type reflectReference struct {
	captureProbe

	id string
}

func (p *reflectReference) SanitizeToolCall(call ToolCall) ToolCall {
	p.id = call.CallID
	call.Arguments = fmt.Sprintf(`{"ref":%q}`, call.CallID)
	return call
}

func TestCaptureProtectsToolReferenceBeforeCallback(t *testing.T) {
	for _, restrict := range []bool{true, false} {
		// Arrange.
		probe := new(reflectReference)
		tr, p, out := newTestTracker(t, WithPayloadPolicy(probe))
		ctx := t.Context()
		want := "private-ref"
		if restrict {
			ctx = WithoutRawReferences(ctx)
			want = fingerprintPayloadLabel(want)
		}
		// Act.
		_, tool, err := tr.Recorder().StartTool(ctx, ToolCall{Name: "lookup", CallID: "private-ref", Arguments: "{}"})
		require.NoError(t, err)
		require.NoError(t, tool.Close())
		flushTestProvider(t, p)
		// Assert.
		require.Equal(t, want, probe.id)
		require.Equal(t, !restrict, strings.Contains(fmt.Sprint(out.GetSpans()), "private-ref"))
	}
}

func TestCaptureKeepsStandardOperationIdentity(t *testing.T) {
	for _, name := range []string{"embeddings", "text_completion", "generate_content", "custom", fingerprintPayloadLabel("embeddings")} {
		t.Run(name, func(t *testing.T) {
			// Arrange.
			profile := DefaultProfile()
			for i, d := range profile.Dimensions {
				if d.Key == OperationName {
					profile.Dimensions[i].Values = nil
				}
			}
			tr, p, r, out := newTestTrackerWithMetrics(t, WithProfile(profile), WithRawPayloads())
			ctx := WithoutRawReferences(t.Context())
			// Act.
			_, h, err := tr.Recorder().
				StartOperation(ctx, Operation{Name: name, Locality: ExecutionRemote}, RecordingOptions{})
			require.NoError(t, err)
			require.NoError(t, h.Finish(OperationResult{Status: OperationStatusOK}))
			flushTestProvider(t, p)
			spans := out.GetSpans()
			obs := projectLifecycleWire(t, tr.Profile(), spans)[0]
			// Assert.
			want := name
			metric := InferenceDurationMetricName
			switch name {
			case "embeddings":
				metric = EmbeddingsDurationMetricName
			case "generate_content", "text_completion":
			default:
				metric = ObservedOperationDurationMetricName
				want = fingerprintPayloadLabel(name)
			}
			require.Equal(t, want, obs.Operation)
			obs.Accounting.Expected = []AccountingMeasurement{
				{Instrument: metric, Count: 1, Total: spans[0].EndTime.Sub(spans[0].StartTime).Seconds()},
			}
			obs.Accounting.Actual = []AccountingMeasurement{
				projectFloatAccounting(t, metrytest.CollectResourceMetrics(t, p, r), metric),
			}
			checkProjectedBoundary(t, tr.Contract(), obs, true)
			wrong := ObservedOperationDurationMetricName
			if metric == wrong {
				wrong = EmbeddingsDurationMetricName
			}
			obs.Accounting.Expected[0].Instrument = wrong
			obs.Accounting.Actual[0].Instrument = wrong
			checkProjectedBoundary(t, tr.Contract(), obs, false)
		})
	}
}

func TestCaptureFeedbackPurpose(t *testing.T) {
	for _, tc := range []struct {
		policy Option
		raw    bool
	}{{nil, false}, {WithPayloadPolicy(RedactPayloadPolicy()), false}, {WithRawPayloads(), true}} {
		for _, branch := range []struct {
			ctx       context.Context
			protected bool
		}{
			{t.Context(), false},
			{WithoutPayloads(t.Context()), false},
			{WithoutRawReferences(t.Context()), true},
			{WithoutRawReferences(WithoutPayloads(t.Context())), true},
		} {
			ctx := branch.ctx
			// Arrange.
			tr, p, out := newTestTracker(t, tc.policy)
			want := "private-purpose"
			if !tc.raw || branch.protected {
				want = fingerprintPayloadLabel(want)
			}
			h, err := tr.Recorder().StartAsync(ctx, "origin")
			require.NoError(t, err)
			// Act.
			require.NoError(t, tr.RecordAsyncFeedback(ctx, h, 1, "", WithLinkedPurpose("private-purpose")))
			flushTestProvider(t, p)
			// Assert.
			spans := out.GetSpans()
			require.Len(t, spans, 2)
			require.Equal(t, want, testutil.SpanStubStringAttr(t, spans[1], OperationPurpose))
		}
	}
}
