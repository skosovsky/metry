package genai

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/skosovsky/metry/metrytest"
)

func exportedPayload(t *testing.T, span tracetest.SpanStub, key string) string {
	t.Helper()
	return metrytest.CompactPayload(t, metrytest.StructuredAttr(t, span, key))
}

func fixtureValue(t *testing.T, raw string) attribute.Value {
	t.Helper()
	value, err := structuredValue(raw, maxPayloadInputBytes)
	require.NoError(t, err)
	return value
}

// Build adversarial witnesses without runtime depth or node checks.
func uncheckedEvidence(t *testing.T, raw string) attribute.Value {
	t.Helper()
	var decoded any
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	require.NoError(t, decoder.Decode(&decoded))
	value, ok := typedValue(decoded)
	require.True(t, ok)
	return value
}

func TestStructuredFailuresAreCategorical(t *testing.T) {
	for _, raw := range []string{"9223372036854775808", "-9223372036854775809", "1e999999999", "1e-999", "0.1234567890123456789", "null", string([]byte{34, 255, 34})} {
		// Arrange.
		tr, p, spans := newTestTracker(t, WithRawPayloads())
		payload := Payload{
			SystemInstructions: []ContentPart{{Type: "tool_call", Name: "lookup", Arguments: json.RawMessage(raw)}},
		}
		// Act.
		err := tr.RecordInteraction(t.Context(), testMeta(), payload, Usage{})
		flushTestProvider(t, p)
		// Assert.
		require.ErrorIs(t, err, ErrInvalidObservation)
		require.NotContains(t, err.Error(), raw)
		require.Less(t, len(err.Error()), 160)
		require.Empty(t, spans.GetSpans())
	}
}

func TestStructuredEvidenceRejectsString(t *testing.T) {
	// Arrange.
	contract, err := NewContract(WithRawPayloads())
	require.NoError(t, err)
	// Act.
	valid := validPayloadEvidence(
		contract,
		PayloadEvidence{Attribute: InputMessages, Value: attribute.StringValue("[]")},
	)
	// Assert.
	require.False(t, valid)
}

func TestCustomOperationsDoNotImplyInference(t *testing.T) {
	// Arrange.
	tr, p, reader, spans := newTestTrackerWithMetrics(t)
	// Act.
	_, h, err := tr.Recorder().
		StartOperation(t.Context(), Operation{Name: "expand_query", Locality: ExecutionRemote}, RecordingOptions{})
	require.NoError(t, err)
	require.NoError(
		t,
		h.Finish(
			OperationResult{
				Status: OperationStatusOK,
				Usage:  Usage{InputTokens: Observe(3, UnitTokens, SourceMeasured)},
			},
		),
	)
	flushTestProvider(t, p)
	// Assert.
	rm := metrytest.CollectResourceMetrics(t, p, reader)
	for _, name := range []string{InputTokenUsageMetricName, OutputTokenUsageMetricName, InferenceDurationMetricName, EmbeddingsDurationMetricName} {
		metrytest.AssertMetricAbsent(t, rm, metrytest.MetricSelector{Name: name})
	}
	require.Equal(t, int64(3), oracleAttrs(spans.GetSpans()[0].Attributes)[InputTokens].AsInt64())
}

func TestMissingToolResponseRejectedBeforeExport(t *testing.T) {
	// Arrange.
	tr, p, spans := newTestTracker(t, WithRawPayloads())
	payload := Payload{
		OutputMessages: []Message{{Role: "assistant", Parts: []ContentPart{{Type: "tool_call_response"}}}},
	}
	// Act.
	err := tr.RecordInteraction(t.Context(), testMeta(), payload, Usage{})
	flushTestProvider(t, p)
	// Assert.
	require.ErrorIs(t, err, ErrInvalidObservation)
	require.Empty(t, spans.GetSpans())
}

func TestTypedBudgetAfterExponentExpansion(t *testing.T) {
	// Arrange.
	input := json.RawMessage(`[{"n":1e18},{"n":1}]`)
	// Act.
	v, truncated, err := structuredArray(input, 18)
	// Assert.
	require.NoError(t, err)
	require.True(t, truncated)
	require.Equal(t, "[]", metrytest.CompactPayload(t, v))
}

func TestInvalidStructuredNumbersBeforeTruncation(t *testing.T) {
	// Arrange.
	input := json.RawMessage(`[{"n":1},{"n":9223372036854775808}]`)
	// Act.
	_, _, err := structuredArray(input, 18)
	// Assert.
	require.ErrorIs(t, err, ErrInvalidObservation)
}

func TestStructuredRejectsAmbiguousValues(t *testing.T) {
	for _, raw := range []string{`{"n":9007199254740993,"n":1}`, `{"n":"\ud800"}`, `{"n":"\udc00"}`} {
		// Arrange.
		policy := &countingPayloadPolicy{}
		tr, _, _ := newTestTracker(t, WithPayloadPolicy(policy))
		payload := Payload{SystemInstructions: []ContentPart{{Arguments: json.RawMessage(raw)}}}
		// Act.
		err := tr.RecordInteraction(t.Context(), testMeta(), payload, Usage{})
		// Assert.
		require.ErrorIs(t, err, ErrInvalidObservation)
		require.Zero(t, policy.calls)
	}
}

type reservedPolicy struct{ rawPayloadPolicy }

func (reservedPolicy) SanitizePayload(p Payload) Payload {
	p.InputMessages[0].Parts[0].Type = "file"
	return p
}

func TestReservedMessageParts(t *testing.T) {
	for _, kind := range []string{"file", "uri", "blob", "server_tool_call", "server_tool_call_response", "tool_call_response"} {
		// Arrange.
		tr, p, spans := newTestTracker(t, WithRawPayloads())
		payload := Payload{
			InputMessages: []Message{{Role: "user", Parts: []ContentPart{{Type: kind, Content: "urn:demo"}}}},
		}
		wire, err := json.Marshal(payload.InputMessages)
		require.NoError(t, err)
		// Act.
		err = tr.RecordInteraction(t.Context(), testMeta(), payload, Usage{})
		flushTestProvider(t, p)
		// Assert.
		require.ErrorIs(t, err, ErrInvalidObservation)
		require.Empty(t, spans.GetSpans())
		for _, schema := range []string{"input-messages", "output-messages"} {
			require.Error(t, oracleSchema(t, schema, "").Validate(oracleJSON(t, string(wire))))
		}
		for _, channel := range []string{InputMessages, OutputMessages} {
			require.False(
				t,
				validPayloadEvidence(
					tr.Contract(),
					PayloadEvidence{Attribute: channel, Value: fixtureValue(t, string(wire))},
				),
			)
		}
	}
}
func TestPolicyCannotIntroduceReservedMessagePart(t *testing.T) {
	// Arrange.
	tr, p, spans := newTestTracker(t, WithPayloadPolicy(reservedPolicy{}))
	payload := Payload{
		InputMessages: []Message{{Role: "user", Parts: []ContentPart{{Type: "text", Content: "urn:demo"}}}},
	}
	// Act.
	err := tr.RecordInteraction(t.Context(), testMeta(), payload, Usage{})
	flushTestProvider(t, p)
	// Assert.
	require.ErrorIs(t, err, ErrInvalidObservation)
	require.Empty(t, spans.GetSpans())
}
