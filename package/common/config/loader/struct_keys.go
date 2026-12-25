package loader

import (
	"reflect"
	"strings"
	"time"
)

// extractStructKeys recursively extracts all keys from a struct using mapstructure tags.
// Returns a flat list of keys in dot notation.
//
// Example:
//
//	type Config struct {
//	    Server struct {
//	        Host string `mapstructure:"host"`
//	        Port int    `mapstructure:"port"`
//	    } `mapstructure:"server"`
//	}
//
//	keys := extractStructKeys(reflect.TypeOf(Config{}), "")
//	// Returns: ["server.host", "server.port"]
func extractStructKeys(t reflect.Type, prefix string) []string {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	if t.Kind() != reflect.Struct {
		return nil
	}

	var keys []string

	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)

		if !field.IsExported() {
			continue
		}

		tag, options, _ := strings.Cut(field.Tag.Get("mapstructure"), ",")
		if tag == "" {
			tag = strings.ToLower(field.Name)
		}

		if tag == "-" {
			continue
		}

		var fullKey string
		if prefix == "" {
			fullKey = tag
		} else {
			fullKey = prefix + "." + tag
		}

		fieldType := field.Type
		if fieldType.Kind() == reflect.Pointer {
			fieldType = fieldType.Elem()
		}

		if strings.Contains(options, "squash") {
			keys = append(keys, extractStructKeys(fieldType, prefix)...)
			continue
		}

		if fieldType.Kind() == reflect.Struct && fieldType != reflect.TypeFor[time.Time]() {
			nestedKeys := extractStructKeys(fieldType, fullKey)
			keys = append(keys, nestedKeys...)
		} else {
			keys = append(keys, fullKey)
		}
	}

	return keys
}

// ExtractKeysFromType extracts all config keys from a struct type.
// Accepts any type (value or pointer) and returns all keys in dot notation.
func ExtractKeysFromType(example interface{}) []string {
	t := reflect.TypeOf(example)
	return extractStructKeys(t, "")
}
