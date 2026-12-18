package genaiwire

import (
	"encoding/json"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
)

// Compact measures a typed witness in compact JSON bytes. Bound the walk
// before marshaling, including cyclic or shared host-provided structures.
func Compact(value attribute.Value, limit, depth, nodes int) ([]byte, bool) {
	b := budget{bytes: limit, nodes: nodes}
	native, ok := b.unpack(value, depth)
	if !ok {
		return nil, false
	}
	data, err := json.Marshal(native)
	return data, err == nil && len(data) <= limit
}

type budget struct{ bytes, nodes int }

func (b *budget) text(s string) bool {
	b.bytes -= len(s)
	return b.bytes >= 0 && utf8.ValidString(s)
}

func (b *budget) unpack(v attribute.Value, depth int) (any, bool) {
	b.nodes--
	if b.nodes < 0 {
		return nil, false
	}
	switch v.Type() {
	case attribute.EMPTY,
		attribute.BOOLSLICE,
		attribute.INT64SLICE,
		attribute.FLOAT64SLICE,
		attribute.STRINGSLICE,
		attribute.BYTESLICE:
		return nil, false
	case attribute.STRING:
		return v.AsString(), b.text(v.AsString())
	case attribute.BOOL:
		return v.AsBool(), true
	case attribute.INT64:
		return v.AsInt64(), true
	case attribute.FLOAT64:
		return v.AsFloat64(), true
	case attribute.MAP:
		return b.object(v.AsMap(), depth)
	case attribute.SLICE:
		items := v.AsSlice()
		if depth <= 0 || len(items) > b.nodes {
			return nil, false
		}
		result := make([]any, len(items))
		for i, child := range items {
			item, ok := b.unpack(child, depth-1)
			if !ok {
				return nil, false
			}
			result[i] = item
		}
		return result, true
	default:
		return nil, false
	}
}

func (b *budget) object(attrs []attribute.KeyValue, depth int) (any, bool) {
	if depth <= 0 || len(attrs) > b.nodes {
		return nil, false
	}
	result := make(map[string]any, len(attrs))
	for _, kv := range attrs {
		k := string(kv.Key)
		if _, exists := result[k]; exists || !b.text(k) {
			return nil, false
		}
		item, ok := b.unpack(kv.Value, depth-1)
		if !ok {
			return nil, false
		}
		result[k] = item
	}
	return result, true
}
