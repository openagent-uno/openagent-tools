package providers

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"unicode/utf8"
)

// Bounded token parsing rejects duplicates before Go maps can erase them. The
// same parser guards the JSON-RPC envelope and any nested text JSON separately.
func decodeUniqueMCPJSON(raw []byte, maximum int) (any, error) {
	invalid := errors.New("invalid bounded MCP JSON")
	if len(raw) == 0 || len(raw) > maximum || !utf8.Valid(raw) {
		return nil, invalid
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	budget := 10000
	var read func(int) (any, error)
	read = func(depth int) (any, error) {
		budget--
		if depth > 16 || budget < 0 {
			return nil, invalid
		}
		token, err := decoder.Token()
		if err != nil {
			return nil, invalid
		}
		delimiter, nested := token.(json.Delim)
		if !nested {
			if number, ok := token.(json.Number); ok {
				value, err := number.Float64()
				if err != nil || math.IsInf(value, 0) || math.IsNaN(value) {
					return nil, invalid
				}
			}
			return token, nil
		}
		switch delimiter {
		case '{':
			object := map[string]any{}
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return nil, invalid
				}
				key, ok := keyToken.(string)
				if !ok || len(key) > 2048 || len(object) >= 1024 {
					return nil, invalid
				}
				if _, exists := object[key]; exists {
					return nil, invalid
				}
				value, err := read(depth + 1)
				if err != nil {
					return nil, err
				}
				object[key] = value
			}
			end, err := decoder.Token()
			if err != nil || end != json.Delim('}') {
				return nil, invalid
			}
			return object, nil
		case '[':
			array := []any{}
			for decoder.More() {
				value, err := read(depth + 1)
				if err != nil {
					return nil, err
				}
				array = append(array, value)
			}
			end, err := decoder.Token()
			if err != nil || end != json.Delim(']') {
				return nil, invalid
			}
			return array, nil
		default:
			return nil, invalid
		}
	}
	value, err := read(0)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, invalid
	}
	return value, nil
}
