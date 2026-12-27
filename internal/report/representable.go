package report

import (
	"fmt"
	"reflect"
	"time"
	"unicode/utf8"
)

// The standard encoder silently replaces invalid UTF-8 (including map
// keys) and truncates RFC3339 zone offsets to minutes. Neither conversion
// is acceptable for an immutable decision. Inspect the typed values before
// encoding, while those differences are still observable.
func checkRepresentable(v reflect.Value) error {
	switch v.Kind() {
	case reflect.String:
		if !utf8.ValidString(v.String()) {
			return fmt.Errorf("report contains invalid UTF-8")
		}
	case reflect.Pointer:
		if !v.IsNil() {
			return checkRepresentable(v.Elem())
		}
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			_, offset := v.Interface().(time.Time).Zone()
			if offset%60 != 0 {
				return fmt.Errorf("report timestamp offset is not a whole minute")
			}
			return nil
		}
		for i := 0; i < v.NumField(); i++ {
			field := v.Type().Field(i)
			if !field.IsExported() || field.Tag.Get("json") == "-" {
				continue
			}
			if err := checkRepresentable(v.Field(i)); err != nil {
				return fmt.Errorf("%s: %w", field.Name, err)
			}
		}
	case reflect.Map:
		it := v.MapRange()
		for it.Next() {
			if err := checkRepresentable(it.Key()); err != nil {
				return err
			}
			if err := checkRepresentable(it.Value()); err != nil {
				return err
			}
		}
	case reflect.Array, reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			if err := checkRepresentable(v.Index(i)); err != nil {
				return err
			}
		}
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
	default:
		return fmt.Errorf("unsupported report field type %s", v.Type())
	}
	return nil
}
