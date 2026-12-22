package config

import (
	"reflect"
	"testing"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"
)

// TestEveryStringOptionHasExposeTag checks that somebody decided for every option
// with text whether its value may be shown, see package configredact: "full",
// "url" (credentials are masked), "secret", or "-" for an option which is not
// shown at all. An option which may hold a secret in any setup is "secret".
func TestEveryStringOptionHasExposeTag(t *testing.T) {
	seen := map[reflect.Type]bool{}
	checked := 0
	var walk func(typ reflect.Type, path string)
	walk = func(typ reflect.Type, path string) {
		if seen[typ] {
			return
		}
		seen[typ] = true
		for i := range typ.NumField() {
			field := typ.Field(i)
			expose := field.Tag.Get("expose")
			if !field.IsExported() || configtypes.JSONKey(field) == "-" || expose == "-" {
				continue
			}
			elem := field.Type
			for elem.Kind() == reflect.Pointer || elem.Kind() == reflect.Slice || elem.Kind() == reflect.Array || elem.Kind() == reflect.Map {
				elem = elem.Elem()
			}
			switch elem.Kind() {
			case reflect.String:
				checked++
				if expose != "full" && expose != "url" && expose != "secret" {
					t.Errorf("%s%s: expose tag %q, must be full, url, secret or -", path, field.Name, expose)
				}
			case reflect.Struct:
				walk(elem, path+field.Name+".")
			}
		}
	}
	walk(reflect.TypeFor[Config](), "")
	if checked < 100 {
		t.Fatalf("checked only %d options, the walk is broken", checked)
	}
}
