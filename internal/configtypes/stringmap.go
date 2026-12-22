package configtypes

import (
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/go-viper/mapstructure/v2"
)

type MapStringString map[string]string

func (s *MapStringString) Decode(value string) error {
	var m map[string]string
	err := json.Unmarshal([]byte(value), &m)
	if err != nil {
		return err
	}

	err = expandEnvVars(m, ExpandEnvVars)
	if err != nil {
		return err
	}

	*s = m
	return nil
}

func StringToMapStringStringHookFunc(expand ExpandFunc) mapstructure.DecodeHookFunc {
	return func(f reflect.Type, t reflect.Type, data any) (any, error) {
		if t != reflect.TypeOf(MapStringString{}) {
			return data, nil
		}

		switch v := data.(type) {

		// Old behavior: map[string]any – it's case-insensitive, and does not support dot (key delimiter in Viper) in the key.
		case map[string]any:
			m := make(map[string]string)
			for key, value := range v {
				strValue, ok := value.(string)
				if !ok {
					return nil, fmt.Errorf("expected string value for key %q, got %T", key, value)
				}
				m[key] = strValue
			}
			if err := expandEnvVars(m, expand); err != nil {
				return nil, err
			}
			return MapStringString(m), nil

		// Slice of key/value objects is the recommended way to define maps now.
		case []any:
			m := make(map[string]string)
			for i, item := range v {
				kvMap, ok := item.(map[string]any)
				if !ok {
					return nil, fmt.Errorf("expected map for element %d, got %T", i, item)
				}

				keyI, ok := kvMap["key"].(string)
				if !ok {
					return nil, fmt.Errorf("missing or invalid key in element %d", i)
				}

				if _, exists := m[keyI]; exists {
					return nil, fmt.Errorf("duplicate key %q at element %d", keyI, i)
				}

				valI, ok := kvMap["value"].(string)
				if !ok {
					return nil, fmt.Errorf("missing or invalid value in element %d", i)
				}

				m[keyI] = valI
			}
			if err := expandEnvVars(m, expand); err != nil {
				return nil, err
			}
			return MapStringString(m), nil

		default:
			return nil, fmt.Errorf("unsupported type %T for MapStringString", data)
		}
	}
}
