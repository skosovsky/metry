package genai

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"

	"github.com/skosovsky/metry"
	"github.com/skosovsky/metry/testutil"
)

func TestRecordInteraction_WithPayloadAndUsage_SetsAttributes(t *testing.T) {
	tracker, provider, mem := newTestTracker(t, WithRawPayloads())

	ctx := context.Background()
	require.NoError(t, tracker.RecordInteraction(ctx, testMeta(), testPayload(), Usage{
		InputTokens: Observe(10, UnitTokens, SourceMeasured),

		OutputTokens: Observe(20, UnitTokens, SourceMeasured),

		ReasoningOutputTokens: Observe(4, UnitTokens, SourceMeasured),

		Cost: Observe(float64(0.25), UnitCurrency, SourceMeasured),

		Currency: "CREDITS",
	}))

	flushTestProvider(t, provider)
	spans := mem.GetSpans()
	require.Len(t, spans, 1)
	assert.Equal(t, "openai", testutil.SpanStubStringAttr(t, spans[0], ProviderName))
	assert.Equal(t, "chat", testutil.SpanStubStringAttr(t, spans[0], OperationName))
	assert.Equal(t, int64(10), testutil.SpanStubInt64Attr(t, spans[0], InputTokens))
	assert.Equal(t, int64(20), testutil.SpanStubInt64Attr(t, spans[0], OutputTokens))
	assert.Equal(t, int64(4), testutil.SpanStubInt64Attr(t, spans[0], UsageReasoningOutputTokens))
	assert.InDelta(t, 0.25, testutil.SpanStubFloat64Attr(t, spans[0], UsageCost), 1e-9)
	assert.Equal(t, "CREDITS", testutil.SpanStubStringAttr(t, spans[0], CostCurrency))
}

func TestRecordInteraction_TruncatesPayloadString(t *testing.T) {
	tracker, provider, mem := newTestTracker(t,
		WithRawPayloads(),
		WithPayloadByteLimit(96),
	)

	payload := Payload{
		InputMessages: []Message{{
			Role: "user",
			Parts: []ContentPart{{
				Type:    "text",
				Content: strings.Repeat("a", 2048),
			}},
		}},
	}

	require.NoError(t, tracker.RecordInteraction(context.Background(), testMeta(), payload, Usage{}))

	flushTestProvider(t, provider)
	spans := mem.GetSpans()
	require.Len(t, spans, 1)
	value := exportedPayload(t, spans[0], InputMessages)
	assert.LessOrEqual(t, len(value), 96)
	assert.True(t, utf8.ValidString(value))
}

func TestRecorderTool_SetToolAttributes(t *testing.T) {
	tracker, provider, mem := newTestTracker(t, WithRawPayloads(), WithPayloadByteLimit(64))
	recorder := tracker.Recorder()

	_, end, startErr := recorder.StartTool(context.Background(), ToolCall{
		Name:      "search",
		CallID:    "call-1",
		Arguments: "search query",
	})
	require.NoError(t, startErr)
	require.NoError(t, end.Finish(ToolResult{
		Result: `{"result":"` + strings.Repeat("b", 256) + `"}`,
		Err:    errors.New("tool execution failed"),
	}))

	flushTestProvider(t, provider)
	spans := mem.GetSpans()
	require.Len(t, spans, 1)
	assert.Equal(t, "execute_tool", testutil.SpanStubStringAttr(t, spans[0], OperationName))
	assert.Equal(t, "search", testutil.SpanStubStringAttr(t, spans[0], ToolName))
	assert.Equal(t, "call-1", testutil.SpanStubStringAttr(t, spans[0], ToolCallID))
	arguments := exportedPayload(t, spans[0], ToolCallArguments)
	assert.NotEmpty(t, arguments)
	var plainArguments map[string]string
	require.NoError(t, json.Unmarshal([]byte(arguments), &plainArguments))
	assert.Equal(t, "search query", plainArguments["metry.value"])
	assert.True(t, json.Valid([]byte(arguments)))
	assert.False(t, testutil.SpanStubHasAttr(spans[0], ToolCallResult))
	assert.True(t, testutil.SpanStubBoolAttr(t, spans[0], ToolError))
	testutil.AssertSpanStubErrorStatus(t, spans[0])
}

func TestToolHandle_ExplicitSuccess_SetsOkStatus(t *testing.T) {
	tracker, provider, mem := newTestTracker(t)
	recorder := tracker.Recorder()

	_, end, startErr := recorder.StartTool(context.Background(), ToolCall{
		Name:      "search",
		CallID:    "call-ok",
		Arguments: `{"q":"x"}`,
	})
	require.NoError(t, startErr)
	require.NoError(t, end.Finish(ToolResult{Status: OperationStatusOK, Result: `{"result":"ok"}`}))

	flushTestProvider(t, provider)
	spans := mem.GetSpans()
	require.Len(t, spans, 1)
	assert.False(t, testutil.SpanStubBoolAttr(t, spans[0], ToolError))
	testutil.AssertSpanStubOkStatus(t, spans[0])
}

func TestRecorderTool_CloseOnly_PreservesUnknownStatus(t *testing.T) {
	tracker, provider, mem := newTestTracker(t)
	recorder := tracker.Recorder()

	_, end, startErr := recorder.StartTool(context.Background(), ToolCall{
		Name:      "search",
		CallID:    "call-end-only",
		Arguments: `{"q":"x"}`,
	})
	require.NoError(t, startErr)
	require.NoError(t, end.Close())

	flushTestProvider(t, provider)
	spans := mem.GetSpans()
	require.Len(t, spans, 1)
	assert.Equal(t, codes.Unset, spans[0].Status.Code)
	assert.Equal(t, OperationStatusUnset, testutil.SpanStubStringAttr(t, spans[0], OperationStatus))
}

func TestRecordInteraction_ErrorType_SetsSpanErrorStatus(t *testing.T) {
	tracker, provider, mem := newTestTracker(t)

	require.NoError(t, tracker.RecordInteraction(context.Background(), Meta{
		Provider:  "openai",
		Operation: "chat",
		ErrorType: "timeout",
	}, Payload{}, Usage{InputTokens: Observe(1, UnitTokens, SourceMeasured)}))

	flushTestProvider(t, provider)
	spans := mem.GetSpans()
	require.Len(t, spans, 1)
	assert.Equal(t, "timeout", testutil.SpanStubStringAttr(t, spans[0], ErrorType))
	testutil.AssertSpanStubErrorStatus(t, spans[0])
}

func TestRecordInteraction_ErrorType_RejectsUnboundedTextBeforeWrites(t *testing.T) {
	// Arrange.
	tracker, provider, mem := newTestTracker(t)
	// Act.
	err := tracker.RecordInteraction(context.Background(), Meta{
		Provider: "openai", Operation: "chat", ErrorType: "timeout for user bob@example.com",
	}, Payload{}, Usage{InputTokens: Observe(1, UnitTokens, SourceMeasured)})
	flushTestProvider(t, provider)
	// Assert.
	require.ErrorIs(t, err, ErrInvalidObservation)
	assert.NotContains(t, err.Error(), "bob@example.com")
	assert.Empty(t, mem.GetSpans())
}

func TestRecordInteraction_Success_SetsOkStatus(t *testing.T) {
	tracker, provider, mem := newTestTracker(t)

	require.NoError(
		t,
		tracker.RecordInteraction(
			context.Background(),
			testMeta(),
			Payload{},
			Usage{InputTokens: Observe(1, UnitTokens, SourceMeasured)},
		),
	)

	flushTestProvider(t, provider)
	spans := mem.GetSpans()
	require.Len(t, spans, 1)
	testutil.AssertSpanStubOkStatus(t, spans[0])
}

func TestRecorderTool_WithKeepHint_ExportsSpanWhenBaseSamplerDrops(t *testing.T) {
	tracker, provider, mem := newTestTrackerWithSampler(t, NewHintSampler(metry.NeverSample()))
	recorder := tracker.Recorder()

	_, end, startErr := recorder.StartTool(
		context.Background(),
		ToolCall{
			Name:      "search",
			CallID:    "call-keep",
			Arguments: `{"q":"hint"}`,
		},
		WithSpanSamplingKeep(),
	)
	require.NoError(t, startErr)
	require.NoError(t, end.Close())

	flushTestProvider(t, provider)
	spans := mem.GetSpans()
	require.Len(t, spans, 1)
	assert.Equal(t, "search", testutil.SpanStubStringAttr(t, spans[0], ToolName))
	assert.True(t, spans[0].SpanContext.IsSampled())
}

func TestRecorderTool_WithCallerAttributes_PreservesBuiltInAttributes(t *testing.T) {
	// Arrange.
	tracker, provider, mem := newTestTracker(t)
	recorder := tracker.Recorder()

	// Act.
	_, end, startErr := recorder.StartTool(
		context.Background(),
		ToolCall{
			Name:      "search",
			CallID:    "",
			Arguments: `{"q":"hello"}`,
		},
		WithSpanAttributes(
			metry.StringAttribute("test.caller.attr", "present"),
			metry.StringAttribute(ToolCallID, "override"),
		),
	)
	require.NoError(t, startErr)
	require.NoError(t, end.Close())

	flushTestProvider(t, provider)
	// Assert.
	spans := mem.GetSpans()
	require.Len(t, spans, 1)
	assert.Equal(t, "search", testutil.SpanStubStringAttr(t, spans[0], ToolName))
	assert.Equal(t, "execute_tool", testutil.SpanStubStringAttr(t, spans[0], OperationName))
	assert.False(t, testutil.SpanStubHasAttr(spans[0], ToolCallID))
	assert.Equal(t, "present", testutil.SpanStubStringAttr(t, spans[0], "test.caller.attr"))
}

func TestRecorderTool_WithDuplicateCallerKeys_BuiltInWins(t *testing.T) {
	tracker, provider, mem := newTestTracker(t)
	recorder := tracker.Recorder()

	_, end, startErr := recorder.StartTool(
		context.Background(),
		ToolCall{
			Name:      "search",
			CallID:    "call-dup",
			Arguments: `{"q":"hello"}`,
		},
		WithSpanAttributes(
			metry.StringAttribute(OperationName, "override"),
			metry.StringAttribute(ToolName, "override"),
			metry.StringAttribute(ToolCallID, "override"),
		),
	)
	require.NoError(t, startErr)
	require.NoError(t, end.Close())

	flushTestProvider(t, provider)
	spans := mem.GetSpans()
	require.Len(t, spans, 1)
	assert.Equal(t, "execute_tool", testutil.SpanStubStringAttr(t, spans[0], OperationName))
	assert.Equal(t, "search", testutil.SpanStubStringAttr(t, spans[0], ToolName))
	assert.Equal(t, fingerprintPayloadLabel("call-dup"), testutil.SpanStubStringAttr(t, spans[0], ToolCallID))
}

func TestRecordInteraction_TruncatedPayloadRemainsValidJSON(t *testing.T) {
	tracker, provider, mem := newTestTracker(t,
		WithRawPayloads(),
		WithPayloadByteLimit(80),
	)

	payload := Payload{
		InputMessages: []Message{{
			Role: "user",
			Parts: []ContentPart{{
				Type:    "text",
				Content: strings.Repeat("你", 512),
			}},
		}},
	}

	require.NoError(t, tracker.RecordInteraction(context.Background(), testMeta(), payload, Usage{}))

	flushTestProvider(t, provider)
	spans := mem.GetSpans()
	require.Len(t, spans, 1)
	value := exportedPayload(t, spans[0], InputMessages)
	assert.LessOrEqual(t, len(value), 80)
	assert.True(t, utf8.ValidString(value))
	assert.Equal(t, "[]", value)
	assert.True(t, testutil.SpanStubBoolAttr(t, spans[0], "metry.gen_ai.payload.input_messages.truncated"))
	assert.True(t, json.Valid([]byte(value)))
}

func TestSpanEnricherCache(t *testing.T) {
	// Arrange.
	tracker, provider, mem := newTestTracker(t)
	_, span, grant, err := tracker.StartHostSpan(t.Context(), "genai-test", "span")
	require.NoError(t, err)
	// Act.
	err = grant.Apply(span, SpanEnrichment{Cache: &CacheObservation{Hit: true, Source: "pgvector_cache"}})
	span.End()
	// Assert.
	require.NoError(t, err)
	flushTestProvider(t, provider)
	spans := mem.GetSpans()
	require.Len(t, spans, 1)
	assert.True(t, testutil.SpanStubBoolAttr(t, spans[0], CacheHit))
	assert.Equal(
		t,
		fingerprintPayloadLabel("pgvector_cache"),
		testutil.SpanStubStringAttr(t, spans[0], RetrievalSource),
	)
	require.Empty(t, spans[0].Events)
}

func testMeta() Meta {
	return Meta{
		Status:        OperationStatusOK,
		Provider:      "openai",
		Operation:     "chat",
		RequestModel:  "gpt-4o-mini",
		ResponseModel: "gpt-4o-mini",
		Duration:      2 * time.Second,
	}
}

func testPayload() Payload {
	return Payload{
		SystemInstructions: []ContentPart{{
			Type:    "text",
			Content: "You are concise.",
		}},
		InputMessages: []Message{{
			Role: "user",
			Parts: []ContentPart{{
				Type:    "text",
				Content: "What is 2+2?",
			}},
		}},
		OutputMessages: []Message{{
			Role: "assistant",
			Parts: []ContentPart{{
				Type:    "text",
				Content: "4",
			}},
		}},
	}
}
