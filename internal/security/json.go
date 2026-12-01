package security

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"

	"github.com/flier268/homelab-backup/internal/errs"
)

// JSONObject is a JSON object that keeps insertion order, the Go form of a
// Python dict on its way to json.dumps. State and inventory files are
// compared byte for byte, and Python writes keys in dict order (insertion
// order, with reassignment keeping the original position), so AtomicWriteJSON
// accepts objects only as *JSONObject and refuses Go maps, whose iteration
// order is random.
//
// The zero value is an empty object ready to use. UnmarshalJSON decodes in
// document order (nested objects become *JSONObject, arrays []any, numbers
// json.Number), so a loaded file can be modified and written back in the
// order Python would produce.
type JSONObject struct {
	keys   []string
	values map[string]any
}

// NewJSONObject returns an object holding the given key, value pairs in
// order. It panics if pairs has odd length or a key is not a string
// (programming errors).
func NewJSONObject(pairs ...any) *JSONObject {
	if len(pairs)%2 != 0 {
		panic("security.NewJSONObject: odd number of arguments")
	}
	o := &JSONObject{}
	for i := 0; i < len(pairs); i += 2 {
		key, ok := pairs[i].(string)
		if !ok {
			panic(fmt.Sprintf("security.NewJSONObject: key %v is not a string", pairs[i]))
		}
		o.Set(key, pairs[i+1])
	}
	return o
}

// Set is d[key] = value: a new key goes last, an existing key keeps its
// position.
func (o *JSONObject) Set(key string, value any) {
	if o.values == nil {
		o.values = make(map[string]any)
	}
	if _, ok := o.values[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.values[key] = value
}

// Get is d.get(key).
func (o *JSONObject) Get(key string) (any, bool) {
	if o == nil {
		return nil, false
	}
	value, ok := o.values[key]
	return value, ok
}

// Delete is d.pop(key, None).
func (o *JSONObject) Delete(key string) {
	if o == nil {
		return
	}
	if _, ok := o.values[key]; !ok {
		return
	}
	delete(o.values, key)
	for i, k := range o.keys {
		if k == key {
			o.keys = append(o.keys[:i:i], o.keys[i+1:]...)
			break
		}
	}
}

// Keys returns the keys in order.
func (o *JSONObject) Keys() []string {
	if o == nil {
		return nil
	}
	return append([]string(nil), o.keys...)
}

// Len is len(d).
func (o *JSONObject) Len() int {
	if o == nil {
		return 0
	}
	return len(o.keys)
}

// UnmarshalJSON decodes a JSON object keeping document order. Duplicate
// keys keep the first position and the last value, as json.loads does.
func (o *JSONObject) UnmarshalJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if delim, ok := token.(json.Delim); !ok || delim != '{' {
		return fmt.Errorf("security.JSONObject: expected a JSON object")
	}
	*o = JSONObject{}
	return o.decodeMembers(decoder)
}

func (o *JSONObject) decodeMembers(decoder *json.Decoder) error {
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		key, ok := token.(string)
		if !ok {
			return fmt.Errorf("security.JSONObject: object key is not a string")
		}
		value, err := decodeValue(decoder)
		if err != nil {
			return err
		}
		o.Set(key, value)
	}
	_, err := decoder.Token() // '}'
	return err
}

func decodeValue(decoder *json.Decoder) (any, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return token, nil
	}
	switch delim {
	case '{':
		object := &JSONObject{}
		return object, object.decodeMembers(decoder)
	case '[':
		list := []any{}
		for decoder.More() {
			item, err := decodeValue(decoder)
			if err != nil {
				return nil, err
			}
			list = append(list, item)
		}
		_, err := decoder.Token() // ']'
		return list, err
	}
	return nil, fmt.Errorf("security.JSONObject: unexpected %v", delim)
}

// dumpJSON is json.dumps(data, ensure_ascii=False, indent=2) + "\n",
// encoded as UTF-8.
//
// Accepted values: nil, bool, strings, integers, floats (Python repr, with
// NaN and Infinity as Python writes them), json.Number (integer text is
// kept, other numbers are formatted as a Python float), *JSONObject /
// JSONObject, and slices or arrays of accepted values (Python lists and
// tuples). Anything else, in particular any Go map, is a TypeError.
func dumpJSON(data any) ([]byte, error) {
	var b bytes.Buffer
	if err := encodeJSON(&b, reflect.ValueOf(data), 0); err != nil {
		return nil, err
	}
	b.WriteByte('\n')
	return b.Bytes(), nil
}

var (
	jsonObjectType    = reflect.TypeOf(JSONObject{})
	jsonObjectPtrType = reflect.TypeOf(&JSONObject{})
	jsonNumberType    = reflect.TypeOf(json.Number(""))
)

func encodeJSON(b *bytes.Buffer, v reflect.Value, level int) error {
	if !v.IsValid() {
		b.WriteString("null")
		return nil
	}
	switch v.Type() {
	case jsonObjectPtrType:
		if v.IsNil() {
			b.WriteString("null")
			return nil
		}
		return encodeObject(b, v.Interface().(*JSONObject), level)
	case jsonObjectType:
		object := v.Interface().(JSONObject)
		return encodeObject(b, &object, level)
	case jsonNumberType:
		text, err := pyNumberText(json.Number(v.String()))
		if err != nil {
			return err
		}
		b.WriteString(text)
		return nil
	}
	switch v.Kind() {
	case reflect.Interface:
		if v.IsNil() {
			b.WriteString("null")
			return nil
		}
		return encodeJSON(b, v.Elem(), level)
	case reflect.Bool:
		if v.Bool() {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case reflect.String:
		writeJSONString(b, v.String())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		b.WriteString(strconv.FormatInt(v.Int(), 10))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		b.WriteString(strconv.FormatUint(v.Uint(), 10))
	case reflect.Float32, reflect.Float64:
		b.WriteString(pyJSONFloat(v.Float()))
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.Uint8 {
			return notSerializable(v)
		}
		if v.Kind() == reflect.Slice && v.IsNil() {
			// A nil slice is an empty Python list, not None.
			b.WriteString("[]")
			return nil
		}
		return encodeList(b, v, level)
	default:
		return notSerializable(v)
	}
	return nil
}

func notSerializable(v reflect.Value) error {
	detail := ""
	if v.Kind() == reflect.Map {
		detail = ": Go maps have no key order; use *security.JSONObject"
	}
	return errs.New(errs.TypeError, fmt.Sprintf("Object of type %s is not JSON serializable%s", v.Type(), detail))
}

func newlineIndent(b *bytes.Buffer, level int) {
	b.WriteByte('\n')
	b.WriteString(strings.Repeat("  ", level))
}

func encodeList(b *bytes.Buffer, v reflect.Value, level int) error {
	if v.Len() == 0 {
		b.WriteString("[]")
		return nil
	}
	b.WriteByte('[')
	for i := 0; i < v.Len(); i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		newlineIndent(b, level+1)
		if err := encodeJSON(b, v.Index(i), level+1); err != nil {
			return err
		}
	}
	newlineIndent(b, level)
	b.WriteByte(']')
	return nil
}

func encodeObject(b *bytes.Buffer, o *JSONObject, level int) error {
	if o.Len() == 0 {
		b.WriteString("{}")
		return nil
	}
	b.WriteByte('{')
	for i, key := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		newlineIndent(b, level+1)
		writeJSONString(b, key)
		b.WriteString(": ")
		if err := encodeJSON(b, reflect.ValueOf(o.values[key]), level+1); err != nil {
			return err
		}
	}
	newlineIndent(b, level)
	b.WriteByte('}')
	return nil
}

// writeJSONString is json's encode_basestring (ensure_ascii=False): only
// '"', '\\' and control characters below 0x20 are escaped.
func writeJSONString(b *bytes.Buffer, s string) {
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			if c < 0x20 {
				fmt.Fprintf(b, `\u%04x`, c)
			} else {
				b.WriteByte(c)
			}
		}
	}
	b.WriteByte('"')
}

// pyJSONFloat is json's floatstr: float.__repr__, and NaN, Infinity,
// -Infinity for the non-finite values (allow_nan=True).
func pyJSONFloat(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	}
	return pyFloatRepr(f)
}

// pyFloatRepr is float.__repr__: the shortest round-tripping digits,
// positional when the decimal exponent is in [-4, 16), otherwise
// scientific with a signed two-digit-minimum exponent; positional values
// always have a fractional part ("1.0").
func pyFloatRepr(f float64) string {
	s := strconv.FormatFloat(f, 'e', -1, 64) // [-]d[.ddd]e±dd
	sign := ""
	if strings.HasPrefix(s, "-") {
		sign, s = "-", s[1:]
	}
	mantissa, expText, _ := strings.Cut(s, "e")
	exp, _ := strconv.Atoi(expText)
	digits := strings.Replace(mantissa, ".", "", 1)
	decpt := exp + 1 // digits are 0.d1d2... times 10**decpt
	if decpt > -4 && decpt <= 16 {
		switch {
		case decpt <= 0:
			return sign + "0." + strings.Repeat("0", -decpt) + digits
		case decpt >= len(digits):
			return sign + digits + strings.Repeat("0", decpt-len(digits)) + ".0"
		default:
			return sign + digits[:decpt] + "." + digits[decpt:]
		}
	}
	out := sign + digits[:1]
	if len(digits) > 1 {
		out += "." + digits[1:]
	}
	expSign := "+"
	if exp < 0 {
		expSign, exp = "-", -exp
	}
	return fmt.Sprintf("%se%s%02d", out, expSign, exp)
}

// pyNumberText formats a decoded JSON number as Python would write it back
// after json.loads: integers keep their digits (Python ints are unbounded;
// "-0" becomes "0"), other numbers become floats.
func pyNumberText(n json.Number) (string, error) {
	text := string(n)
	if !strings.ContainsAny(text, ".eE") {
		digits := strings.TrimPrefix(text, "-")
		if digits == "" || strings.Trim(digits, "0123456789") != "" {
			return "", errs.New(errs.ValueError, fmt.Sprintf("invalid JSON number %q", text))
		}
		trimmed := strings.TrimLeft(digits, "0")
		if trimmed == "" {
			return "0", nil
		}
		if strings.HasPrefix(text, "-") {
			return "-" + trimmed, nil
		}
		return trimmed, nil
	}
	f, err := strconv.ParseFloat(text, 64)
	if err != nil {
		// Out of range parses as ±Inf in Python as well.
		var numErr *strconv.NumError
		if !(asNumError(err, &numErr) && numErr.Err == strconv.ErrRange) {
			return "", errs.New(errs.ValueError, fmt.Sprintf("invalid JSON number %q", text))
		}
	}
	return pyJSONFloat(f), nil
}

func asNumError(err error, target **strconv.NumError) bool {
	ne, ok := err.(*strconv.NumError)
	if ok {
		*target = ne
	}
	return ok
}
