package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/capability/catalog"
)

type JSONPointerCompensationMapper struct{}

var _ broker.CompensationMapper = JSONPointerCompensationMapper{}

func (JSONPointerCompensationMapper) Map(ctx context.Context, compensation catalog.Compensation, result broker.Result) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(compensation.InputMap) == 0 || !json.Valid(result.Output) {
		return nil, errors.New("platform: compensation input map and valid provider result are required")
	}
	input := make(map[string]json.RawMessage, len(compensation.InputMap))
	for target, encodedPointer := range compensation.InputMap {
		var pointer string
		if err := json.Unmarshal(encodedPointer, &pointer); err != nil {
			return nil, fmt.Errorf("platform: compensation map for %q must be a JSON Pointer string", target)
		}
		value, err := resolveCompensationPointer(result.Output, pointer)
		if err != nil {
			return nil, fmt.Errorf("platform: compensation map for %q: %w", target, err)
		}
		input[target] = value
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return nil, fmt.Errorf("platform: encode compensation input: %w", err)
	}
	return encoded, nil
}

func resolveCompensationPointer(document json.RawMessage, pointer string) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(document))
	decoder.UseNumber()
	var current any
	if err := decoder.Decode(&current); err != nil {
		return nil, err
	}
	if pointer != "" && !strings.HasPrefix(pointer, "/") {
		return nil, errors.New("JSON Pointer must be empty or start with slash")
	}
	if pointer != "" {
		for _, rawToken := range strings.Split(pointer[1:], "/") {
			token, err := decodeJSONPointerToken(rawToken)
			if err != nil {
				return nil, err
			}
			switch value := current.(type) {
			case map[string]any:
				next, ok := value[token]
				if !ok {
					return nil, fmt.Errorf("JSON Pointer member %q does not exist", token)
				}
				current = next
			case []any:
				index, err := parseJSONPointerIndex(token)
				if err != nil || index >= len(value) {
					return nil, fmt.Errorf("JSON Pointer array index %q is invalid", token)
				}
				current = value[index]
			default:
				return nil, fmt.Errorf("JSON Pointer token %q traverses a scalar", token)
			}
		}
	}
	encoded, err := json.Marshal(current)
	if err != nil {
		return nil, err
	}
	return encoded, nil
}

func decodeJSONPointerToken(token string) (string, error) {
	var decoded strings.Builder
	for i := 0; i < len(token); i++ {
		if token[i] != '~' {
			decoded.WriteByte(token[i])
			continue
		}
		if i+1 >= len(token) {
			return "", errors.New("JSON Pointer has an incomplete escape")
		}
		i++
		switch token[i] {
		case '0':
			decoded.WriteByte('~')
		case '1':
			decoded.WriteByte('/')
		default:
			return "", errors.New("JSON Pointer contains an invalid escape")
		}
	}
	return decoded.String(), nil
}

func parseJSONPointerIndex(token string) (int, error) {
	if token == "" || token == "-" || (len(token) > 1 && token[0] == '0') {
		return 0, errors.New("invalid array index")
	}
	for _, char := range token {
		if char < '0' || char > '9' {
			return 0, errors.New("invalid array index")
		}
	}
	index, err := strconv.Atoi(token)
	if err != nil || index < 0 {
		return 0, errors.New("invalid array index")
	}
	return index, nil
}
