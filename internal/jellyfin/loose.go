package jellyfin

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
)

// decodeLoose is json.Unmarshal for clients that are careless about types:
// numbers and booleans may arrive as strings and the other way round, which
// Jellyfin accepts too.
func decodeLoose(b []byte, v any) error {
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.UseNumber()
	var raw any
	if err := d.Decode(&raw); err != nil {
		return err
	}
	fixed, err := json.Marshal(conform(raw, reflect.TypeOf(v).Elem()))
	if err != nil {
		return err
	}
	return json.Unmarshal(fixed, v)
}

func conform(v any, t reflect.Type) any {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch x := v.(type) {
	case map[string]any:
		switch t.Kind() {
		case reflect.Struct:
			for k, y := range x {
				if f, ok := t.FieldByNameFunc(func(n string) bool { return strings.EqualFold(n, k) }); ok {
					x[k] = conform(y, f.Type)
				}
			}
		case reflect.Map:
			for k, y := range x {
				x[k] = conform(y, t.Elem())
			}
		}
	case []any:
		if t.Kind() == reflect.Slice {
			for i, y := range x {
				x[i] = conform(y, t.Elem())
			}
		}
	case string:
		s := strings.TrimSpace(x)
		switch t.Kind() {
		case reflect.Int, reflect.Int64:
			f, err := strconv.ParseFloat(s, 64)
			if err != nil {
				return nil
			}
			return int64(f)
		case reflect.Float64:
			f, err := strconv.ParseFloat(s, 64)
			if err != nil {
				return nil
			}
			return f
		case reflect.Bool:
			b, err := strconv.ParseBool(strings.ToLower(s))
			if err != nil {
				return nil
			}
			return b
		}
	case json.Number:
		switch t.Kind() {
		case reflect.String:
			return x.String()
		case reflect.Int, reflect.Int64:
			if f, err := x.Float64(); err == nil && strings.ContainsAny(x.String(), ".eE") {
				return int64(f)
			}
		}
	case bool:
		if t.Kind() == reflect.String {
			return strconv.FormatBool(x)
		}
	}
	return v
}
