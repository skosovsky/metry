package genai

import (
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"
)

// decodePayloadJSON preserves numeric lexemes and accepts exactly one JSON value.
// Structural bounds are checked before decoding, and nodes are bounded before a
// caller may invoke a custom sanitizer.
func decodePayloadJSON(raw string) (any, error) {
	if len(raw) > maxPayloadInputBytes || !boundedJSONDepth(raw) {
		return nil, invalidObservation("payload_json", "input_bounds")
	}
	if !utf8.ValidString(raw) || !json.Valid([]byte(raw)) || !pairedSurrogates(raw) {
		return nil, invalidObservation("payload_json", "invalid_encoding")
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	remaining := maxPayloadEntries
	return decodeNode(decoder, &remaining)
}

// encoding/json replaces unpaired surrogate escapes with the replacement
// character. Check the original bytes before that information is lost.
func pairedSurrogates(raw string) bool {
	const high = 0xd800
	const low = 0xdc00
	const end = 0xdfff
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] != 'u' {
			continue
		}
		code, _ := strconv.ParseUint(raw[i+1:i+5], 16, 16)
		i += 4
		if code < high || code > end {
			continue
		}
		if code >= low || !strings.HasPrefix(raw[i+1:], "\\u") {
			return false
		}
		second, _ := strconv.ParseUint(raw[i+3:i+7], 16, 16)
		if second < low || second > end {
			return false
		}
		i += 6
	}
	return true
}

// [json.Valid] has established the grammar. Check every name before insertion
// so a duplicate cannot silently erase an earlier numeric or sensitive value.
func decodeNode(decoder *json.Decoder, remaining *int) (any, error) {
	*remaining--
	if *remaining < 0 {
		return nil, invalidObservation("payload_json", "input_bounds")
	}
	token, err := decoder.Token()
	if err != nil {
		return nil, invalidObservation("payload_json", "invalid_encoding")
	}
	switch token {
	case json.Delim('{'):
		token, err = decodeObject(decoder, remaining)
		if err != nil {
			return nil, err
		}

	case json.Delim('['):
		items := make([]any, 0)
		for decoder.More() {
			value, valueErr := decodeNode(decoder, remaining)
			if valueErr != nil {
				return nil, valueErr
			}
			items = append(items, value)
		}
		token = items
	default:
		return token, nil
	}
	if _, err = decoder.Token(); err != nil {
		return nil, invalidObservation("payload_json", "invalid_encoding")
	}
	return token, nil
}

func jsonNodesWithinBudget(value any, remaining *int) bool {
	*remaining--
	if *remaining < 0 {
		return false
	}
	switch typed := value.(type) {
	case []any:
		for _, child := range typed {
			if !jsonNodesWithinBudget(child, remaining) {
				return false
			}
		}
	case map[string]any:
		for _, child := range typed {
			if !jsonNodesWithinBudget(child, remaining) {
				return false
			}
		}
	}
	return true
}

func decodeObject(decoder *json.Decoder, remaining *int) (map[string]any, error) {
	object := make(map[string]any)
	for decoder.More() {
		key, keyErr := decoder.Token()
		name, ok := key.(string)
		if keyErr != nil || !ok {
			return nil, invalidObservation("payload_json", "invalid_encoding")
		}
		if _, exists := object[name]; exists {
			return nil, invalidObservation("payload_json", "duplicate_key")
		}
		value, valueErr := decodeNode(decoder, remaining)
		if valueErr != nil {
			return nil, valueErr
		}
		object[name] = value
	}
	return object, nil
}
