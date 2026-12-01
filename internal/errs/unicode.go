package errs

import (
	"fmt"
	"unicode/utf8"
)

// UnicodeError and UnicodeDecodeError are Python's classes
// (UnicodeDecodeError < UnicodeError < ValueError). Reading a text file with
// encoding='utf-8' raises UnicodeDecodeError on invalid input, so code
// that catches ValueError around such a read also catches it.
var (
	UnicodeError       = NewKind("UnicodeError", ValueError)
	UnicodeDecodeError = NewKind("UnicodeDecodeError", UnicodeError)
)

// DecodeUTF8 is bytes.decode('utf-8') (strict): it returns data as a
// string, or a UnicodeDecodeError with CPython's message for the first
// invalid sequence, for example
// "'utf-8' codec can't decode byte 0xff in position 0: invalid start byte".
func DecodeUTF8(data []byte) (string, error) {
	if utf8.Valid(data) {
		return string(data), nil
	}
	for i := 0; i < len(data); {
		if data[i] < 0x80 {
			i++
			continue
		}
		size, reason, end := utf8Sequence(data, i)
		if reason == "" {
			i += size
			continue
		}
		var msg string
		if end-i == 1 {
			msg = fmt.Sprintf("'utf-8' codec can't decode byte 0x%02x in position %d: %s", data[i], i, reason)
		} else {
			msg = fmt.Sprintf("'utf-8' codec can't decode bytes in position %d-%d: %s", i, end-1, reason)
		}
		return "", New(UnicodeDecodeError, msg)
	}
	return string(data), nil // unreachable: utf8.Valid was false
}

// utf8Sequence checks the sequence starting at data[i] (a byte >= 0x80)
// the way CPython's decoder does. It returns the sequence size when valid,
// otherwise the reason and the exclusive end of the reported byte range.
func utf8Sequence(data []byte, i int) (size int, reason string, end int) {
	b := data[i]
	var lo, hi byte = 0x80, 0xBF // allowed range of the second byte
	switch {
	case b >= 0xC2 && b <= 0xDF:
		size = 2
	case b >= 0xE0 && b <= 0xEF:
		size = 3
		if b == 0xE0 {
			lo = 0xA0
		} else if b == 0xED {
			hi = 0x9F
		}
	case b >= 0xF0 && b <= 0xF4:
		size = 4
		if b == 0xF0 {
			lo = 0x90
		} else if b == 0xF4 {
			hi = 0x8F
		}
	default:
		return 0, "invalid start byte", i + 1
	}
	for k := 1; k < size; k++ {
		if i+k >= len(data) {
			// Every byte so far was valid: the data ends mid-sequence.
			return 0, "unexpected end of data", len(data)
		}
		c := data[i+k]
		if k == 1 && (c < lo || c > hi) || k > 1 && (c < 0x80 || c > 0xBF) {
			// CPython reports the valid prefix (at least the start byte).
			if k == 1 {
				return 0, "invalid continuation byte", i + 1
			}
			return 0, "invalid continuation byte", i + k
		}
	}
	return size, "", 0
}
