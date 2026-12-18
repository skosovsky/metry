package genai

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/skosovsky/metry"
	"github.com/skosovsky/metry/metrytest"
	"github.com/skosovsky/metry/testutil"
)

func TestForeignContext(t *testing.T) {
	for _, shared := range []bool{false, true} {
		for _, mode := range []string{"protected", "raw", "noop"} {
			t.Run(fmt.Sprintf("%s/shared=%t", mode, shared), func(t *testing.T) {
				checkForeignContext(t, shared, mode)
			})
		}
	}
}

func checkForeignContext(t *testing.T, shared bool, mode string) {
	t.Helper()
	// Arrange.
	a, x := metrytest.NewTestProvider(t)
	var b *metry.Provider
	y := x
	if shared {
		var err error
		b, err = metry.FromSDK(a.SDK())
		require.NoError(t, err)
	} else {
		b, y = metrytest.NewTestProvider(t)
	}
	owner, err := NewRecorderFromProvider(a)
	require.NoError(t, err)
	owner = owner.ForProvider("openai")
	var opts []Option
	if mode == "raw" {
		opts = append(opts, WithRawPayloads())
	}
	sender, err := NewRecorderFromProvider(b, opts...)
	require.NoError(t, err)
	if mode == "noop" {
		sender = NoopRecorder()
	}
	sender = sender.ForProvider("gemini")
	payload := Payload{
		InputMessages: []Message{{Role: "user", Parts: []ContentPart{{Type: "text", Content: "B_MARKER"}}}},
	}
	op := Operation{Name: "chat", Locality: ExecutionRemote}
	// Act.
	var ids [2]trace.SpanID
	for i := range ids {
		ctx, h, startErr := owner.StartOperation(t.Context(), op, RecordingOptions{})
		require.NoError(t, startErr)
		ids[i] = trace.SpanContextFromContext(ctx).SpanID()
		if i == 1 {
			require.NoError(
				t,
				sender.RecordOperation(
					ctx,
					op,
					OperationResult{Status: OperationStatusOK, Duration: time.Second, Payload: payload},
				),
			)
		}
		require.NoError(t, h.Finish(OperationResult{Status: OperationStatusOK}))
	}
	require.NoError(t, a.ForceFlush(t.Context()))
	require.NoError(t, b.ForceFlush(t.Context()))
	// Assert.
	spans := x.GetSpans()
	if !shared {
		require.Len(t, spans, 2)
		spans = append(spans, y.GetSpans()...)
	}
	require.NotEqual(t, ids[0], ids[1])
	control := ownerSpan(t, spans, ids[0])
	observed := ownerSpan(t, spans, ids[1])
	require.ElementsMatch(t, control.Attributes, observed.Attributes)
	require.Equal(t, fingerprintPayloadLabel("openai"), testutil.SpanStubStringAttr(t, observed, ProviderName))
	require.NotContains(t, fmt.Sprint(observed.Attributes, observed.Events), "gemini")
	require.NotContains(t, fmt.Sprint(observed.Attributes, observed.Events), "B_MARKER")
	if mode == "noop" {
		require.Len(t, spans, 2)
		return
	}
	require.Len(t, spans, 3)
	children := 0
	for _, s := range spans {
		if s.SpanContext.SpanID() == ids[0] || s.SpanContext.SpanID() == ids[1] {
			continue
		}
		children++
		require.Equal(t, ids[1], s.Parent.SpanID())
		if mode == "raw" {
			require.Contains(t, fmt.Sprint(s.Attributes), "B_MARKER")
			require.Equal(t, "gemini", testutil.SpanStubStringAttr(t, s, ProviderName))
		} else {
			require.NotContains(t, fmt.Sprint(s.Attributes), "B_MARKER")
			require.Equal(t, fingerprintPayloadLabel("gemini"), testutil.SpanStubStringAttr(t, s, ProviderName))
		}
	}
	require.Equal(t, 1, children)
}

func ownerSpan(t *testing.T, spans tracetest.SpanStubs, id trace.SpanID) tracetest.SpanStub {
	t.Helper()
	for _, s := range spans {
		if s.SpanContext.SpanID() == id {
			return s
		}
	}
	t.Fatal("missing owner span")
	return tracetest.SpanStub{}
}

func TestOwnerRejectsWithoutWriting(t *testing.T) {
	for _, mode := range []string{"absent", "zero", "wrong", "ended", "ended-wrong", "invalid", "panic"} {
		t.Run(mode, func(t *testing.T) {
			checkOwnerRejection(t, mode)
		})
	}
}

func checkOwnerRejection(t *testing.T, mode string) {
	t.Helper()
	// Arrange.
	marker := new(int)
	policy := WithPayloadPolicy(oversizedPayloadPolicy{})
	if mode == "panic" {
		policy = WithPayloadPolicy(panickingPayloadPolicy{method: "payload", value: marker})
	}
	tracker, p, sink := newTestTracker(t, policy)
	ctx, target, grant, err := tracker.StartHostSpan(
		t.Context(),
		"host",
		"owned",
		trace.WithAttributes(attribute.String("keep", "value")),
	)
	require.NoError(t, err)
	_, other := p.SDK().TracerProvider.Tracer("host").Start(ctx, "other")
	patch := SpanEnrichment{Payload: testPayload(), Cache: &CacheObservation{Hit: true, Source: "secret"}}
	actual := target
	want := ErrSpanPermission
	switch mode {
	case "absent":
		grant = nil
	case "zero":
		grant = new(SpanEnricher)
	case "wrong":
		actual = other
	case "ended", "ended-wrong":
		if mode == "ended-wrong" {
			actual = other
		}
		target.End()
		want = ErrInactiveSpan
	case "invalid":
		want = ErrInvalidObservation
	}
	// Act.
	if mode == "panic" {
		require.PanicsWithValue(t, marker, func() { _ = grant.Apply(actual, patch) })
	} else {
		err = grant.Apply(actual, patch)
	}
	active := target.IsRecording()
	if active {
		target.End()
	}
	other.End()
	flushTestProvider(t, p)
	// Assert.
	if mode != "panic" {
		require.ErrorIs(t, err, want)
	}
	require.Equal(t, mode != "ended" && mode != "ended-wrong", active)
	spans := sink.GetSpans()
	require.Len(t, spans, 2)
	owned := testutil.SpanByName(t, spans, "owned")
	require.Equal(t, []attribute.KeyValue{attribute.String("keep", "value")}, owned.Attributes)
	require.Empty(t, testutil.SpanByName(t, spans, "other").Attributes)
	require.Equal(t, codes.Unset, owned.Status.Code)
}

func TestOwnerInactiveTarget(t *testing.T) {
	// Arrange.
	tracker, p, sink := newTestTrackerWithSampler(t, metry.NeverSample())
	_, target, grant, err := tracker.StartHostSpan(t.Context(), "host", "inactive")
	require.NoError(t, err)
	// Act.
	applyErr := grant.Apply(target, SpanEnrichment{Payload: testPayload()})
	target.End()
	flushTestProvider(t, p)
	// Assert.
	require.ErrorIs(t, applyErr, ErrInactiveSpan)
	require.Empty(t, sink.GetSpans())
}

type delegatedSDK struct{ trace.TracerProvider }
type aliasSpan struct{ trace.Span }

func TestOwnerRejectsDelegatedTarget(t *testing.T) {
	// Arrange.
	owner, p, sink := newTestTracker(t)
	ctx, span, grant, err := owner.StartHostSpan(t.Context(), "host", "owned")
	require.NoError(t, err)
	deps := p.SDK()
	deps.TracerProvider = delegatedSDK{deps.TracerProvider}
	wrapper, err := metry.FromSDK(deps)
	require.NoError(t, err)
	sender, err := NewTrackerFromProvider(wrapper, WithRawPayloads())
	require.NoError(t, err)
	// Act.
	_, target, permission, startErr := sender.StartHostSpan(ctx, "host", "sender")
	aliasErr := grant.Apply(aliasSpan{span}, SpanEnrichment{Cache: &CacheObservation{Hit: true, Source: "secret"}})
	span.End()
	flushTestProvider(t, p)
	// Assert.
	require.ErrorIs(t, startErr, ErrSpanPermission)
	require.Nil(t, target)
	require.Nil(t, permission)
	require.ErrorIs(t, aliasErr, ErrSpanPermission)
	spans := sink.GetSpans()
	require.Len(t, spans, 1)
	require.Empty(t, spans[0].Attributes)
}

type redirectPolicy struct {
	PayloadPolicy

	redirect func()
}

func (p redirectPolicy) SanitizePayload(in Payload) Payload { p.redirect(); return in }

func TestOwnerSnapshotAcrossCallback(t *testing.T) {
	// Arrange.
	var grant, otherGrant *SpanEnricher
	policy := redirectPolicy{PayloadPolicy: RawPayloadPolicy(), redirect: func() { *grant = *otherGrant }}
	tracker, p, sink := newTestTracker(t, WithPayloadPolicy(policy))
	_, target, grant, err := tracker.StartHostSpan(t.Context(), "host", "target")
	require.NoError(t, err)
	_, other, otherGrant, err := tracker.StartHostSpan(t.Context(), "host", "other")
	require.NoError(t, err)
	// Act.
	applyErr := grant.Apply(
		target,
		SpanEnrichment{Payload: testPayload(), Cache: &CacheObservation{Hit: false, Source: "secret"}},
	)
	target.End()
	other.End()
	flushTestProvider(t, p)
	// Assert.
	require.NoError(t, applyErr)
	spans := sink.GetSpans()
	require.Len(t, spans, 2)
	require.Empty(t, testutil.SpanByName(t, spans, "other").Attributes)
	original := testutil.SpanByName(t, spans, "target")
	require.False(t, testutil.SpanStubBoolAttr(t, original, CacheHit))
	require.Equal(t, fingerprintPayloadLabel("secret"), testutil.SpanStubStringAttr(t, original, RetrievalSource))
}

func TestOwnerGrantDoesNotRecordOperation(t *testing.T) {
	// Arrange.
	owner, p, metrics, sink := newTestTrackerWithMetrics(t)
	sender, err := NewTrackerFromProvider(p, WithRawPayloads())
	require.NoError(t, err)
	ctx, span, grant, err := owner.StartHostSpan(t.Context(), "host", "target")
	require.NoError(t, err)
	_, other, foreign, err := sender.StartHostSpan(ctx, "host", "other")
	require.NoError(t, err)
	change := SpanEnrichment{Payload: testPayload(), Cache: &CacheObservation{Hit: true, Source: "B_MARKER"}}
	// Act.
	denied := foreign.Apply(span, change)
	accepted := grant.Apply(span, change)
	active := span.IsRecording()
	span.End()
	other.End()
	flushTestProvider(t, p)
	// Assert.
	require.ErrorIs(t, denied, ErrSpanPermission)
	require.NoError(t, accepted)
	require.True(t, active)
	spans := sink.GetSpans()
	require.Len(t, spans, 2)
	observed := testutil.SpanByName(t, spans, "target")
	require.Equal(t, codes.Unset, observed.Status.Code)
	require.Len(t, observed.Attributes, 2)
	require.True(t, testutil.SpanStubBoolAttr(t, observed, CacheHit))
	require.Equal(t, fingerprintPayloadLabel("B_MARKER"), testutil.SpanStubStringAttr(t, observed, RetrievalSource))
	require.Empty(t, testutil.SpanByName(t, spans, "other").Attributes)
	if rm := metrics.LastResourceMetrics(); rm != nil {
		require.Empty(t, rm.ScopeMetrics)
	}
}
