package inventory

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/flier268/homelab-backup/internal/errs"
)

// The validator works on a decoded JSON tree that keeps what pydantic sees:
// key order (the first error depends on it), the int/float distinction and
// integers of any size. A tree node is nil, bool, string, number, []any or
// *object.

type object struct {
	keys []string
	vals map[string]any
}

func newObject() *object { return &object{vals: map[string]any{}} }

// set stores a key; a repeated key keeps its first position and takes the
// last value, like a Python dict built from JSON.
func (o *object) set(key string, value any) {
	if _, seen := o.vals[key]; !seen {
		o.keys = append(o.keys, key)
	}
	o.vals[key] = value
}

// number is a JSON number. A JSON integer has no fraction or exponent
// ("1.0" and "1e2" are floats, as in Python's json and pydantic's parser).
type number struct {
	isInt    bool
	negative bool
	fits     bool // the integer fits in int64
	value    int64
}

func newNumber(text string) number {
	n := number{negative: strings.HasPrefix(text, "-")}
	if strings.ContainsAny(text, ".eE") {
		return n
	}
	n.isInt = true
	if value, err := strconv.ParseInt(text, 10, 64); err == nil {
		n.fits = true
		n.value = value
	}
	return n
}

func invalidJSON(detail string) error {
	return &ValidationError{Details: []ErrorDetail{{
		Loc: []any{}, Type: "json_invalid", Msg: "Invalid JSON: " + detail,
	}}}
}

// decodeJSON ports the JSON parsing of model_validate_json. Duplicate keys
// keep the last value. Messages after "Invalid JSON: " come from Go, not
// from pydantic's parser (outcome parity only).
func decodeJSON(payload []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	value, err := decodeValue(dec)
	if err != nil {
		return nil, invalidJSON(err.Error())
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, invalidJSON("trailing characters")
	}
	return value, nil
}

func decodeValue(dec *json.Decoder) (any, error) {
	token, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := token.(type) {
	case json.Delim:
		if t == '{' {
			obj := newObject()
			for dec.More() {
				keyToken, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, ok := keyToken.(string)
				if !ok {
					return nil, fmt.Errorf("expected object key")
				}
				value, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				obj.set(key, value)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return obj, nil
		}
		items := []any{}
		for dec.More() {
			value, err := decodeValue(dec)
			if err != nil {
				return nil, err
			}
			items = append(items, value)
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		return items, nil
	case json.Number:
		return newNumber(string(t)), nil
	default: // nil, bool, string
		return t, nil
	}
}

// normalize ports json.dumps(data) followed by parsing: it turns a Go value
// built the way Python builds the dict into a tree. Go maps have no order, so
// their keys are visited sorted. A Go float64 is a JSON float even when it
// holds a whole number, as Python's 1.0 is.
func normalize(value any) (any, error) {
	switch x := value.(type) {
	case nil, bool, string, number, *object:
		return x, nil
	case json.Number:
		return newNumber(string(x)), nil
	case []any:
		items := make([]any, len(x))
		for i, item := range x {
			n, err := normalize(item)
			if err != nil {
				return nil, err
			}
			items[i] = n
		}
		return items, nil
	case map[string]any:
		return normalizeMap(reflect.ValueOf(x))
	}
	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface:
		if rv.IsNil() {
			return nil, nil
		}
		return normalize(rv.Elem().Interface())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return number{isInt: true, fits: true, negative: rv.Int() < 0, value: rv.Int()}, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		u := rv.Uint()
		return number{isInt: true, fits: u <= math.MaxInt64, value: int64(u)}, nil
	case reflect.Float32, reflect.Float64:
		return number{negative: math.Signbit(rv.Float())}, nil
	case reflect.String:
		return rv.String(), nil
	case reflect.Bool:
		return rv.Bool(), nil
	case reflect.Slice, reflect.Array:
		items := make([]any, rv.Len())
		for i := range items {
			n, err := normalize(rv.Index(i).Interface())
			if err != nil {
				return nil, err
			}
			items[i] = n
		}
		return items, nil
	case reflect.Map:
		if rv.Type().Key().Kind() == reflect.String {
			return normalizeMap(rv)
		}
	}
	return nil, errs.Errorf(errs.TypeError, "Object of type %s is not JSON serializable", rv.Type())
}

func normalizeMap(rv reflect.Value) (any, error) {
	keys := make([]string, 0, rv.Len())
	for _, key := range rv.MapKeys() {
		keys = append(keys, key.String())
	}
	sort.Strings(keys)
	obj := newObject()
	for _, key := range keys {
		n, err := normalize(rv.MapIndex(reflect.ValueOf(key).Convert(rv.Type().Key())).Interface())
		if err != nil {
			return nil, err
		}
		obj.set(key, n)
	}
	return obj, nil
}
