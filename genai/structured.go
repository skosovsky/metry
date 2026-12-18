package genai

import (
	"encoding/json"
	"maps"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel/attribute"

	"github.com/skosovsky/metry/internal/genaiwire"
)

func structuredValue(encoded string, limit int) (attribute.Value, error) {
	if encoded == "" {
		return attribute.Value{}, nil
	}
	decoded, err := decodePayloadJSON(encoded)
	if err != nil {
		return attribute.Value{}, err
	}
	value, ok := typedValue(decoded)
	if !ok {
		return attribute.Value{}, invalidObservation("payload", "unrepresentable")
	}
	if _, fits := genaiwire.Compact(value, limit, maxPayloadJSONDepth, maxPayloadEntries); !fits {
		return attribute.Value{}, invalidObservation("payload", "output_bounds")
	}
	return value, nil
}

func typedValue(decoded any) (attribute.Value, bool) {
	switch v := decoded.(type) {
	case bool:
		return attribute.BoolValue(v), true
	case string:
		return attribute.StringValue(v), true
	case json.Number:
		return typedNumber(v)
	case []any:
		items := make([]attribute.Value, len(v))
		for i, entry := range v {
			item, ok := typedValue(entry)
			if !ok {
				return attribute.Value{}, false
			}
			items[i] = item
		}
		return attribute.SliceValue(items...), true
	case map[string]any:
		items := make([]attribute.KeyValue, 0, len(v))
		for _, key := range slices.Sorted(maps.Keys(v)) {
			item, ok := typedValue(v[key])
			if !ok {
				return attribute.Value{}, false
			}
			items = append(items, attribute.KeyValue{Key: attribute.Key(key), Value: item})
		}
		return attribute.MapValue(items...), true
	default:
		return attribute.Value{}, false
	}
}

// Bound both mantissa and exponent before allocating arbitrary precision
// integers. Compare decimal values, so an intermediate float cannot silently
// collapse adjacent large integers or high-precision fractions.
func typedNumber(n json.Number) (attribute.Value, bool) {
	const maxLiteral = 512
	const maxExponent = 1024
	if i, err := n.Int64(); err == nil {
		return attribute.Int64Value(i), true
	}
	raw := n.String()
	if len(raw) > maxLiteral {
		return attribute.Value{}, false
	}
	if at := strings.IndexAny(raw, "eE"); at >= 0 {
		exponent, err := strconv.Atoi(raw[at+1:])
		if err != nil || exponent > maxExponent || exponent < -maxExponent {
			return attribute.Value{}, false
		}
	}
	exact, ok := new(big.Rat).SetString(raw)
	if !ok {
		return attribute.Value{}, false
	}
	if exact.IsInt() {
		if !exact.Num().IsInt64() {
			return attribute.Value{}, false
		}
		return attribute.Int64Value(exact.Num().Int64()), true
	}
	f, err := n.Float64()
	if err != nil {
		return attribute.Value{}, false
	}
	decimal, ok := new(big.Rat).SetString(strconv.FormatFloat(f, 'g', -1, 64))
	if !ok || decimal.Cmp(exact) != 0 {
		return attribute.Value{}, false
	}
	return attribute.Float64Value(f), true
}

// Convert the entire sanitized payload before choosing a prefix. The byte
// budget applies to canonical OTLP values even when exponents expand.
func compactStructured(input any) (json.RawMessage, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return nil, invalidObservation("payload_json", "invalid_encoding")
	}
	decoded, err := decodePayloadJSON(string(raw))
	if err != nil {
		return nil, err
	}
	value, ok := typedValue(decoded)
	if !ok {
		return nil, invalidObservation("payload", "unrepresentable")
	}
	compact, fits := genaiwire.Compact(value, maxPayloadInputBytes, maxPayloadJSONDepth, maxPayloadEntries)
	if !fits {
		return nil, invalidObservation("payload", "output_bounds")
	}
	return compact, nil
}

func structuredArray(input any, limit int) (attribute.Value, bool, error) {
	switch items := input.(type) {
	case []Message:
		if len(items) == 0 {
			return attribute.Value{}, false, nil
		}
	case []ContentPart:
		if len(items) == 0 {
			return attribute.Value{}, false, nil
		}
	}
	compact, err := compactStructured(input)
	if err != nil {
		return attribute.Value{}, false, err
	}
	encoded, truncated, err := boundedJSONArray(compact, limit)
	if err != nil {
		return attribute.Value{}, false, err
	}
	v, err := structuredValue(encoded, limit)
	return v, truncated, err
}
