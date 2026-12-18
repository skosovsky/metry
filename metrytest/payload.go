package metrytest

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/skosovsky/metry/internal/genaiwire"
)

// StructuredAttr requires exactly one typed structured field in an exported span.
func StructuredAttr(t *testing.T, span tracetest.SpanStub, key string) attribute.Value {
	t.Helper()
	var value attribute.Value
	count := 0
	for _, kv := range span.Attributes {
		if string(kv.Key) == key {
			value = kv.Value
			count++
		}
	}
	require.Equal(t, 1, count, "field %s", key)
	require.Contains(t, []attribute.Type{attribute.SLICE, attribute.MAP}, value.Type(), key)
	return value
}

// CompactPayload projects an exported Slice or Map for JSON Schema assertions.
// Serialized string attributes are deliberately rejected.
func CompactPayload(t *testing.T, value attribute.Value) string {
	t.Helper()
	require.Contains(t, []attribute.Type{attribute.SLICE, attribute.MAP}, value.Type())
	const maxBytes = 1 << 20
	const maxDepth = 32
	const maxNodes = 4096
	data, ok := genaiwire.Compact(value, maxBytes, maxDepth, maxNodes)
	require.True(t, ok)
	return string(data)
}
