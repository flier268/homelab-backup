package errs

import "testing"

// Expected messages recorded with CPython (bytes.decode('utf-8')).
func TestDecodeUTF8(t *testing.T) {
	cases := []struct{ in, want string }{
		{"\xff", "'utf-8' codec can't decode byte 0xff in position 0: invalid start byte"},
		{"a\xe0\x80", "'utf-8' codec can't decode byte 0xe0 in position 1: invalid continuation byte"},
		{"a\xe2\x82", "'utf-8' codec can't decode bytes in position 1-2: unexpected end of data"},
		{"\xed\xa0\x80", "'utf-8' codec can't decode byte 0xed in position 0: invalid continuation byte"},
		{"\xf0\x9f\x98", "'utf-8' codec can't decode bytes in position 0-2: unexpected end of data"},
		{"\xf0\x9fx", "'utf-8' codec can't decode bytes in position 0-1: invalid continuation byte"},
		{"\xc3", "'utf-8' codec can't decode byte 0xc3 in position 0: unexpected end of data"},
		{"\xe2(\xa1", "'utf-8' codec can't decode byte 0xe2 in position 0: invalid continuation byte"},
		{"\xf4\x90\x80\x80", "'utf-8' codec can't decode byte 0xf4 in position 0: invalid continuation byte"},
		{"\xf0\x80", "'utf-8' codec can't decode byte 0xf0 in position 0: invalid continuation byte"},
		{"\xe0\xa0", "'utf-8' codec can't decode bytes in position 0-1: unexpected end of data"},
		{"ab\xf0\x90\x80", "'utf-8' codec can't decode bytes in position 2-4: unexpected end of data"},
		{"é\x80", "'utf-8' codec can't decode byte 0x80 in position 2: invalid start byte"},
	}
	for _, c := range cases {
		_, err := DecodeUTF8([]byte(c.in))
		if err == nil || err.Error() != c.want {
			t.Errorf("DecodeUTF8(%q) = %v, want %q", c.in, err, c.want)
			continue
		}
		if !Is(err, UnicodeDecodeError) || !Is(err, ValueError) {
			t.Errorf("DecodeUTF8(%q): class %s", c.in, KindOf(err).Name())
		}
	}
	if s, err := DecodeUTF8([]byte("ok é")); err != nil || s != "ok é" {
		t.Errorf("valid input: %q, %v", s, err)
	}
}
