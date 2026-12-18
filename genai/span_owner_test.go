package genai

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/skosovsky/metry/testutil"
)

func TestSpanEnricher_WritesInputAndOutputAttributes(t *testing.T) {
	// Arrange.
	tracker, provider, mem := newTestTracker(t, WithRawPayloads())

	input := Payload{
		InputMessages: []Message{{Role: "user", Parts: []ContentPart{{Type: "text", Content: "question"}}}},
	}
	output := Payload{
		OutputMessages: []Message{{Role: "assistant", Parts: []ContentPart{{Type: "text", Content: "answer"}}}},
	}

	_, span, grant, err := tracker.StartHostSpan(context.Background(), "trace-io", "mirror")
	require.NoError(t, err)
	// Act.
	require.NoError(
		t,
		grant.Apply(
			span,
			SpanEnrichment{Payload: Payload{InputMessages: input.InputMessages, OutputMessages: output.OutputMessages}},
		),
	)
	span.End()

	flushTestProvider(t, provider)
	// Assert.
	spans := mem.GetSpans()
	require.Len(t, spans, 1)
	assert.Contains(t, testutil.SpanStubStringAttr(t, spans[0], InputMessages), "question")
	assert.Contains(t, testutil.SpanStubStringAttr(t, spans[0], OutputMessages), "answer")
}

func TestSpanEnricher_PayloadRecordingDisabled_SkipsAttributes(t *testing.T) {
	// Arrange.
	tracker, provider, mem := newTestTracker(t)

	_, span, grant, err := tracker.StartHostSpan(context.Background(), "trace-io", "mirror")
	require.NoError(t, err)
	// Act.
	require.NoError(t, grant.Apply(span, SpanEnrichment{Payload: testPayload()}))
	span.End()

	flushTestProvider(t, provider)
	// Assert.
	spans := mem.GetSpans()
	require.Len(t, spans, 1)
	assert.False(t, testutil.SpanStubHasAttr(spans[0], InputMessages))
}

func TestSpanEnricher_TruncatesLongPayload(t *testing.T) {
	const limit = 128
	// Arrange.
	tracker, provider, mem := newTestTracker(t,
		WithRawPayloads(),
		WithPayloadByteLimit(limit),
	)

	longText := strings.Repeat("x", limit+50)
	input := Payload{
		InputMessages: []Message{{Role: "user", Parts: []ContentPart{{Type: "text", Content: longText}}}},
	}

	_, span, grant, err := tracker.StartHostSpan(context.Background(), "trace-io", "mirror")
	require.NoError(t, err)
	// Act.
	require.NoError(t, grant.Apply(span, SpanEnrichment{Payload: input}))
	span.End()

	flushTestProvider(t, provider)
	// Assert.
	spans := mem.GetSpans()
	require.Len(t, spans, 1)
	out := testutil.SpanStubStringAttr(t, spans[0], InputMessages)
	assert.LessOrEqual(t, len(out), limit)
	assert.Equal(t, "[]", out)
	assert.True(t, testutil.SpanStubBoolAttr(t, spans[0], "metry.gen_ai.payload.input_messages.truncated"))
	assert.True(t, utf8.ValidString(out))
}

func TestSpanEnricherReplacesTruncationEvidence(t *testing.T) {
	// Arrange.
	tracker, p, sink := newTestTracker(t, WithRawPayloads(), WithPayloadByteLimit(128))
	_, span, grant, err := tracker.StartHostSpan(t.Context(), "host", "repeat")
	require.NoError(t, err)
	payload := func(content string) SpanEnrichment {
		return SpanEnrichment{
			Payload: Payload{
				InputMessages: []Message{{Role: "user", Parts: []ContentPart{{Type: "text", Content: content}}}},
			},
		}
	}
	// Act.
	first := grant.Apply(span, payload(strings.Repeat("x", 256)))
	second := grant.Apply(span, payload("ok"))
	span.End()
	flushTestProvider(t, p)
	// Assert.
	require.NoError(t, first)
	require.NoError(t, second)
	spans := sink.GetSpans()
	require.Len(t, spans, 1)
	require.Contains(t, testutil.SpanStubStringAttr(t, spans[0], InputMessages), "ok")
	require.False(t, testutil.SpanStubBoolAttr(t, spans[0], payloadTruncationKey(InputMessages)))
}
